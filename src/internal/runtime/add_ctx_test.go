package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// countdownCtx reports context.Canceled from the (after+1)th call of Err on,
// which lets a test cancel at an exact point inside Add.
type countdownCtx struct {
	context.Context
	after int64
	calls atomic.Int64
}

func newCountdown(after int64) *countdownCtx {
	return &countdownCtx{Context: context.Background(), after: after}
}

func (c *countdownCtx) Err() error {
	if c.calls.Add(1) > c.after {
		return context.Canceled
	}
	return nil
}

func manyZip(e *env) string {
	ents := []ent{{name: "llama-server.exe", data: "S", mode: 0o755}, {name: "LICENSE", data: "L"}}
	for i := 0; i < 8; i++ {
		ents = append(ents, ent{name: fmt.Sprintf("lib/f%d.dll", i), data: "data"})
	}
	return e.zip("l.zip", ents...)
}

func manyTgz(e *env) string {
	ents := []tent{{name: "llama-server", data: "S", mode: 0o755}, {name: "LICENSE", data: "L"}}
	for i := 0; i < 8; i++ {
		ents = append(ents, tent{name: fmt.Sprintf("lib/f%d.so", i), data: "data"})
	}
	return e.tgz("l.tar.gz", ents...)
}

func TestAddContextCancelledBeforeStart(t *testing.T) {
	e := newEnv(t)
	o := e.opts(manyZip(e))
	before := e.snapshot()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o.Context = ctx
	_, err := Add(o)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	e.assertSame(before)
}

func TestAddContextNilBehavesAsBefore(t *testing.T) {
	e := newEnv(t)
	o := e.opts(manyZip(e))
	if o.Context != nil {
		t.Fatal("the default Context must be nil")
	}
	rt, err := Add(o)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != "bin/windows/cpu" || !e.exists("bin/windows/cpu/llama-server.exe") {
		t.Fatalf("unexpected result %+v", rt)
	}
	if len(e.manifest().Runtimes) != 1 {
		t.Fatal("the runtime was not registered")
	}
}

// cancelSweep cancels Add at every possible check, one after the other, and
// verifies each cancelled run leaves nothing behind. It returns how many
// cancelled runs it saw.
func cancelSweep(t *testing.T, mk func(*env) string, osName string) {
	t.Helper()
	cancelled := 0
	for n := int64(0); n < 200; n++ {
		e := newEnv(t)
		o := e.optsOS(mk(e), osName)
		before := e.snapshot()
		beforeManifest := e.read("pack.json")
		ctx := newCountdown(n)
		o.Context = ctx
		_, err := Add(o)
		if err == nil {
			if cancelled < 5 {
				t.Fatalf("only %d cancelled runs before Add succeeded", cancelled)
			}
			if !e.exists("bin/" + osName + "/cpu") {
				t.Fatal("successful run has no bin folder")
			}
			return
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("n=%d: want context.Canceled, got %v", n, err)
		}
		cancelled++
		e.assertSame(before)
		if got := e.read("pack.json"); got != beforeManifest {
			t.Fatalf("n=%d: pack.json changed after a cancel", n)
		}
		if e.exists("bin") {
			t.Fatalf("n=%d: bin/ was left behind", n)
		}
		if ents, _ := os.ReadDir(filepath.Join(e.root, "data")); len(ents) > 0 {
			t.Fatalf("n=%d: data/ still holds %d entries", n, len(ents))
		}
	}
	t.Fatal("Add never completed")
}

func TestAddContextCancelMidExtractionZip(t *testing.T) {
	cancelSweep(t, manyZip, "windows")
}

func TestAddContextCancelMidExtractionTarGz(t *testing.T) {
	cancelSweep(t, manyTgz, "linux")
}

func TestAddContextCancelKeepsPreviousRuntime(t *testing.T) {
	e := newEnv(t)
	if _, err := Add(e.opts(manyZip(e))); err != nil {
		t.Fatal(err)
	}
	before := e.snapshot()
	beforeManifest := e.read("pack.json")
	o := e.opts(e.zip("l2.zip",
		ent{name: "llama-server.exe", data: "NEW", mode: 0o755}, ent{name: "LICENSE", data: "L"}))
	before = e.snapshot() // includes the second zip
	for n := int64(0); n < 100; n++ {
		o.Context = newCountdown(n)
		if _, err := Add(o); err == nil {
			return
		}
		e.assertSame(before)
		if e.read("pack.json") != beforeManifest {
			t.Fatalf("n=%d: pack.json changed", n)
		}
	}
	t.Fatal("Add never completed")
}

func TestFetchArchiveCancelMidDownload(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "dl", "archive")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-started:
		case <-time.After(10 * time.Second):
		}
		cancel()
	}()
	err := FetchArchive(ctx, srv.URL+"/x", dest, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Dir(dest)); len(ents) != 0 {
		t.Fatalf("the download folder still holds %d entries", len(ents))
	}
}

func TestFetchArchiveNilContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "a")
	//lint:ignore SA1012 a nil context is deliberately accepted
	if err := FetchArchive(nil, srv.URL, dest, ""); err != nil { //nolint:staticcheck
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "hello" {
		t.Fatalf("got %q", b)
	}
}
