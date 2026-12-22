package hf

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testRepo = "acme/tiny-gguf"

// testToken is a recognisable fake token used to prove it never leaks.
const testToken = "hf_" + "SECRETTOKEN0123456789"

func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*7 + i/251) % 256)
	}
	return b
}

func sumHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// serveFile answers like a normal server with Range support.
func serveFile(data []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "model.gguf", time.Time{}, bytes.NewReader(data))
	})
}

func newOpts(srv *httptest.Server) Options {
	return Options{BaseURL: srv.URL, Repo: testRepo, File: "model.gguf"}
}

func writePart(t *testing.T, dest string, data []byte) {
	t.Helper()
	if err := os.WriteFile(dest+".part", data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestDownloadFull(t *testing.T) {
	data := payload(300_000)
	var gotPath, gotRange, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotRange, gotAuth = r.URL.EscapedPath(), r.Header.Get("Range"), r.Header.Get("Authorization")
		serveFile(data).ServeHTTP(w, r)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "models", "m.gguf")
	opts := newOpts(srv)
	opts.File = "sub dir/my model.gguf"
	var lastDone, lastTotal int64
	opts.Progress = func(done, total int64) { lastDone, lastTotal = done, total }

	sum, size, err := Download(context.Background(), opts, dest)
	if err != nil {
		t.Fatal(err)
	}
	if sum != sumHex(data) || size != int64(len(data)) {
		t.Fatalf("got %s/%d", sum, size)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("content mismatch")
	}
	if exists(dest + ".part") {
		t.Fatal(".part should be gone")
	}
	if want := "/acme/tiny-gguf/resolve/main/sub%20dir/my%20model.gguf"; gotPath != want {
		t.Fatalf("path %q, want %q", gotPath, want)
	}
	if gotRange != "" || gotAuth != "" {
		t.Fatalf("unexpected headers range=%q auth=%q", gotRange, gotAuth)
	}
	if lastDone != int64(len(data)) || lastTotal != int64(len(data)) {
		t.Fatalf("progress %d/%d", lastDone, lastTotal)
	}
}

func TestDownloadSendsBearerToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		serveFile([]byte("hello")).ServeHTTP(w, r)
	}))
	defer srv.Close()
	opts := newOpts(srv)
	opts.Token = testToken
	if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer "+testToken {
		t.Fatalf("auth header %q", gotAuth)
	}
}

func TestDownloadResumesTruncatedPart(t *testing.T) {
	data := payload(200_000)
	var gotRange string
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		gotRange = r.Header.Get("Range")
		serveFile(data).ServeHTTP(w, r)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, data[:70_000])
	opts := newOpts(srv)
	opts.ExpectedSHA256 = sumHex(data)
	var first, total int64 = -1, 0
	opts.Progress = func(done, tot int64) {
		if first < 0 {
			first = done
		}
		total = tot
	}

	sum, size, err := Download(context.Background(), opts, dest)
	if err != nil {
		t.Fatal(err)
	}
	if gotRange != "bytes=70000-" {
		t.Fatalf("range %q", gotRange)
	}
	if sum != sumHex(data) || size != int64(len(data)) {
		t.Fatalf("got %s/%d", sum, size)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("content mismatch after resume")
	}
	if first != 70_000 || total != int64(len(data)) {
		t.Fatalf("progress first=%d total=%d", first, total)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("calls %d", calls)
	}
}

func TestDownloadServerIgnoresRange(t *testing.T) {
	data := payload(150_000)
	var gotRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		_, _ = w.Write(data) // plain 200, no Range support
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, []byte("garbage that must be discarded"))
	sum, size, err := Download(context.Background(), newOpts(srv), dest)
	if err != nil {
		t.Fatal(err)
	}
	if gotRange == "" {
		t.Fatal("client should have sent a Range header")
	}
	if sum != sumHex(data) || size != int64(len(data)) {
		t.Fatalf("got %s/%d", sum, size)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("content mismatch")
	}
}

func TestDownload416CompletePartWithExpectedHash(t *testing.T) {
	data := payload(50_000)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		serveFile(data).ServeHTTP(w, r)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, data)
	opts := newOpts(srv)
	opts.ExpectedSHA256 = sumHex(data)
	sum, size, err := Download(context.Background(), opts, dest)
	if err != nil {
		t.Fatal(err)
	}
	if sum != sumHex(data) || size != int64(len(data)) || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("got %s/%d calls=%d", sum, size, calls)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) || exists(dest+".part") {
		t.Fatal("final file wrong or .part left")
	}
}

func TestDownload416CompletePartWithoutExpectedHash(t *testing.T) {
	data := payload(50_000)
	srv := httptest.NewServer(serveFile(data))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, data)
	sum, size, err := Download(context.Background(), newOpts(srv), dest)
	if err != nil {
		t.Fatal(err)
	}
	if sum != sumHex(data) || size != int64(len(data)) {
		t.Fatalf("got %s/%d", sum, size)
	}
}

func TestDownload416MatchingHashButWrongSizeIsNotPublished(t *testing.T) {
	data := payload(90)
	srv := httptest.NewServer(serveFile(data))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, data) // the whole file the server has, but the listing announced 100 bytes
	opts := newOpts(srv)
	opts.ExpectedSHA256 = sumHex(data)
	opts.ExpectedSize = 100
	_, _, err := Download(context.Background(), opts, dest)
	if err == nil || !strings.Contains(err.Error(), "announced") {
		t.Fatalf("want an error about the announced size, got %v", err)
	}
	if exists(dest) {
		t.Fatal("a file of the wrong size must not be published")
	}
}

func TestDownload416WrongPartRestarts(t *testing.T) {
	data := payload(40_000)
	var ranges []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		mu.Unlock()
		serveFile(data).ServeHTTP(w, r)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, bytes.Repeat([]byte{0xAB}, 90_000)) // longer than the real file
	opts := newOpts(srv)
	opts.ExpectedSHA256 = sumHex(data)
	sum, size, err := Download(context.Background(), opts, dest)
	if err != nil {
		t.Fatal(err)
	}
	if sum != sumHex(data) || size != int64(len(data)) {
		t.Fatalf("got %s/%d", sum, size)
	}
	if len(ranges) != 2 || ranges[0] != "bytes=90000-" || ranges[1] != "" {
		t.Fatalf("ranges %q", ranges)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("content mismatch")
	}
}

func TestDownloadHashMismatchDeletesPart(t *testing.T) {
	data := payload(10_000)
	srv := httptest.NewServer(serveFile(data))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	opts := newOpts(srv)
	opts.ExpectedSHA256 = strings.Repeat("0", 64)
	_, _, err := Download(context.Background(), opts, dest)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), opts.ExpectedSHA256) || !strings.Contains(err.Error(), sumHex(data)) {
		t.Fatalf("error should show both hashes: %v", err)
	}
	if exists(dest) || exists(dest+".part") {
		t.Fatal("neither dest nor .part should exist")
	}
}

func TestDownloadRejectsMalformedExpectedHash(t *testing.T) {
	srv := httptest.NewServer(serveFile([]byte("x")))
	defer srv.Close()
	opts := newOpts(srv)
	opts.ExpectedSHA256 = "nothex"
	if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err == nil {
		t.Fatal("expected an error")
	}
}

// cdnPair returns a "hub" that redirects to a separate "cdn" like Hugging Face does.
func cdnPair(t *testing.T, data []byte, linkedETag string, cdnAuth *string) *httptest.Server {
	t.Helper()
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cdnAuth != nil {
			*cdnAuth = r.Header.Get("Authorization")
		}
		serveFile(data).ServeHTTP(w, r)
	}))
	t.Cleanup(cdn.Close)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if linkedETag != "" {
			w.Header().Set("X-Linked-ETag", linkedETag)
		}
		http.Redirect(w, r, cdn.URL+"/blob/abc", http.StatusFound)
	}))
	t.Cleanup(hub.Close)
	return hub
}

func TestDownloadXLinkedETagVerified(t *testing.T) {
	data := payload(30_000)
	hub := cdnPair(t, data, `"`+sumHex(data)+`"`, nil)
	sum, _, err := Download(context.Background(), newOpts(hub), filepath.Join(t.TempDir(), "m.gguf"))
	if err != nil || sum != sumHex(data) {
		t.Fatalf("sum=%s err=%v", sum, err)
	}
}

func TestDownloadXLinkedETagMismatch(t *testing.T) {
	data := payload(30_000)
	hub := cdnPair(t, data, strings.Repeat("a", 64), nil)
	dest := filepath.Join(t.TempDir(), "m.gguf")
	_, _, err := Download(context.Background(), newOpts(hub), dest)
	if err == nil || !strings.Contains(err.Error(), strings.Repeat("a", 64)) {
		t.Fatalf("expected a mismatch error, got %v", err)
	}
	if exists(dest) || exists(dest+".part") {
		t.Fatal("files should not exist")
	}
}

func TestDownloadXLinkedETagOnFinalResponse(t *testing.T) {
	data := payload(5_000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Linked-ETag", `"`+strings.Repeat("b", 64)+`"`)
		serveFile(data).ServeHTTP(w, r)
	}))
	defer srv.Close()
	if _, _, err := Download(context.Background(), newOpts(srv), filepath.Join(t.TempDir(), "m.gguf")); err == nil {
		t.Fatal("expected a mismatch error")
	}
}

func TestDownloadIgnoresMalformedETag(t *testing.T) {
	data := payload(5_000)
	for _, etag := range []string{`"abc"`, `"` + strings.ToUpper(sumHex(data)) + `"`, "W/\"xyz\""} {
		hub := cdnPair(t, data, etag, nil)
		if _, _, err := Download(context.Background(), newOpts(hub), filepath.Join(t.TempDir(), "m.gguf")); err != nil {
			t.Fatalf("etag %q: %v", etag, err)
		}
	}
}

func TestDownloadExplicitHashWinsOverETag(t *testing.T) {
	data := payload(5_000)
	hub := cdnPair(t, data, strings.Repeat("c", 64), nil)
	opts := newOpts(hub)
	opts.ExpectedSHA256 = sumHex(data)
	if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadHTTPErrors(t *testing.T) {
	cases := []struct {
		status   int
		token    string
		contains []string
		absent   []string
	}{
		{401, "", []string{"license", "/" + testRepo, "HF_TOKEN"}, nil},
		{403, "", []string{"license", "/" + testRepo, "HF_TOKEN"}, nil},
		{403, testToken, []string{"license", "/" + testRepo, "token"}, []string{"HF_TOKEN", testToken}},
		{404, "", []string{"file or repository not found"}, nil},
		{500, "", []string{"500"}, nil},
		{503, "", []string{"503"}, nil},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", c.status)
		}))
		opts := newOpts(srv)
		opts.Token = c.token
		dest := filepath.Join(t.TempDir(), "m.gguf")
		_, _, err := Download(context.Background(), opts, dest)
		srv.Close()
		if err == nil {
			t.Fatalf("status %d: expected an error", c.status)
		}
		for _, s := range c.contains {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("status %d: error %q should contain %q", c.status, err, s)
			}
		}
		for _, s := range c.absent {
			if strings.Contains(err.Error(), s) {
				t.Errorf("status %d: error %q should not contain %q", c.status, err, s)
			}
		}
		if exists(dest) || exists(dest+".part") {
			t.Errorf("status %d: no files should be created", c.status)
		}
	}
}

func TestDownloadErrorKeepsExistingPart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", 500)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, []byte("partial"))
	if _, _, err := Download(context.Background(), newOpts(srv), dest); err == nil {
		t.Fatal("expected an error")
	}
	if !exists(dest + ".part") {
		t.Fatal("a server error must not delete a resumable .part")
	}
}

func assertNoTokenInDir(t *testing.T, dir string) {
	t.Helper()
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(p, testToken) {
			t.Errorf("token in file name %s", p)
		}
		if info.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(testToken)) {
			t.Errorf("token found in file %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTokenNeverLeaks(t *testing.T) {
	handlers := map[string]http.HandlerFunc{
		"401": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad token "+r.Header.Get("Authorization"), 401)
		},
		"403": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "forbidden", 403) },
		"404": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) },
		"500": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) },
		"abort": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte("partial body"))
			panic(http.ErrAbortHandler)
		},
		"mismatch": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("data")) },
	}
	dir := t.TempDir()
	for name, h := range handlers {
		srv := httptest.NewServer(h)
		opts := newOpts(srv)
		opts.Token = testToken
		if name == "mismatch" {
			opts.ExpectedSHA256 = strings.Repeat("1", 64)
		}
		dest := filepath.Join(dir, name, "m.gguf")
		_, _, err := Download(context.Background(), opts, dest)
		if err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		if strings.Contains(err.Error(), testToken) {
			t.Errorf("%s: token leaked in error: %v", name, err)
		}
		lerr := FetchLicense(context.Background(), opts, filepath.Join(dir, name, "LICENSE"))
		if lerr != nil && strings.Contains(lerr.Error(), testToken) {
			t.Errorf("%s: token leaked in license error: %v", name, lerr)
		}
		srv.Close()
	}

	// Connection refused: the error includes the URL but never the token.
	dead := httptest.NewServer(http.NotFoundHandler())
	opts := newOpts(dead)
	opts.Token = testToken
	dead.Close()
	_, _, err := Download(context.Background(), opts, filepath.Join(dir, "dead", "m.gguf"))
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("connection error should exist and not leak: %v", err)
	}

	// A cancelled context.
	srv := httptest.NewServer(serveFile([]byte("x")))
	defer srv.Close()
	opts = newOpts(srv)
	opts.Token = testToken
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = Download(ctx, opts, filepath.Join(dir, "cancelled", "m.gguf"))
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("cancel error should exist and not leak: %v", err)
	}

	assertNoTokenInDir(t, dir)
}

func TestRedactErrRemovesToken(t *testing.T) {
	o := Options{Token: testToken}
	base := errors.New("failure at https://x/?t=" + testToken)
	got := o.redactErr(base)
	if strings.Contains(got.Error(), testToken) {
		t.Fatalf("not redacted: %v", got)
	}
	if !errors.Is(got, base) {
		t.Fatal("error chain should be kept")
	}
}

func TestTokenNotForwardedOnRedirect(t *testing.T) {
	data := payload(10_000)
	var hubAuth, cdnAuth string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnAuth = r.Header.Get("Authorization")
		serveFile(data).ServeHTTP(w, r)
	}))
	defer cdn.Close()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubAuth = r.Header.Get("Authorization")
		http.Redirect(w, r, cdn.URL+"/blob/abc", http.StatusFound)
	}))
	defer hub.Close()

	opts := newOpts(hub)
	opts.Token = testToken
	if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err != nil {
		t.Fatal(err)
	}
	if hubAuth != "Bearer "+testToken {
		t.Fatalf("hub should receive the token, got %q", hubAuth)
	}
	if cdnAuth != "" {
		t.Fatalf("the redirect target must never see the token, got %q", cdnAuth)
	}
}

func TestTokenKeptOnSameHostRedirect(t *testing.T) {
	data := payload(1_000)
	var finalAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("/acme/tiny-gguf/resolve/main/model.gguf", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/blob/abc", http.StatusFound)
	})
	mux.HandleFunc("/blob/abc", func(w http.ResponseWriter, r *http.Request) {
		finalAuth = r.Header.Get("Authorization")
		serveFile(data).ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	opts := newOpts(srv)
	opts.Token = testToken
	if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err != nil {
		t.Fatal(err)
	}
	if finalAuth != "Bearer "+testToken {
		t.Fatalf("same-host redirect should keep the token, got %q", finalAuth)
	}
}

func TestDownloadResumeThroughRedirect(t *testing.T) {
	data := payload(60_000)
	hub := cdnPair(t, data, sumHex(data), nil)
	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, data[:25_000])
	sum, _, err := Download(context.Background(), newOpts(hub), dest)
	if err != nil || sum != sumHex(data) {
		t.Fatalf("sum=%s err=%v", sum, err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("content mismatch")
	}
}

func TestDownloadCancelKeepsPart(t *testing.T) {
	const sent = 4096
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = w.Write(payload(sent))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	defer close(release)

	dest := filepath.Join(t.TempDir(), "m.gguf")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := newOpts(srv)
	opts.Progress = func(done, total int64) {
		if done >= sent {
			cancel()
		}
	}
	_, _, err := Download(ctx, opts, dest)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	info, statErr := os.Stat(dest + ".part")
	if statErr != nil || info.Size() < sent {
		t.Fatalf(".part should be kept with data: %v", statErr)
	}
	if exists(dest) {
		t.Fatal("dest must not exist after a cancel")
	}
}

func TestDownloadInterruptedThenResumed(t *testing.T) {
	data := payload(100_000)
	var failFirst int32 = 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.CompareAndSwapInt32(&failFirst, 1, 0) {
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write(data[:30_000])
			panic(http.ErrAbortHandler)
		}
		serveFile(data).ServeHTTP(w, r)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "m.gguf")
	opts := newOpts(srv)
	opts.ExpectedSHA256 = sumHex(data)
	if _, _, err := Download(context.Background(), opts, dest); err == nil {
		t.Fatal("first attempt should fail")
	}
	info, err := os.Stat(dest + ".part")
	if err != nil || info.Size() == 0 || info.Size() >= int64(len(data)) {
		t.Fatalf("expected a partial .part, got %v %v", info, err)
	}
	sum, size, err := Download(context.Background(), opts, dest)
	if err != nil || sum != sumHex(data) || size != int64(len(data)) {
		t.Fatalf("resume failed: %s %d %v", sum, size, err)
	}
}

func TestFetchLicenseFound(t *testing.T) {
	var tried []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tried = append(tried, r.URL.Path)
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/LICENSE.md") {
			_, _ = w.Write([]byte("MIT License text"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "licenses", "acme.txt")
	opts := newOpts(srv)
	opts.File = "" // ignored by FetchLicense
	if err := FetchLicense(context.Background(), opts, dest); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if string(got) != "MIT License text" {
		t.Fatalf("content %q", got)
	}
	if len(tried) != 2 || !strings.HasSuffix(tried[0], "/resolve/main/LICENSE") || !strings.HasSuffix(tried[1], "/resolve/main/LICENSE.md") {
		t.Fatalf("tried %v", tried)
	}
	if exists(dest + ".part") {
		t.Fatal("temp file left behind")
	}
}

func TestFetchLicenseFirstChoice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "plain license")
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "L.txt")
	if err := FetchLicense(context.Background(), newOpts(srv), dest); err != nil {
		t.Fatal(err)
	}
}

func TestFetchLicenseNotFound(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "L.txt")
	err := FetchLicense(context.Background(), newOpts(srv), dest)
	if !errors.Is(err, ErrNoLicense) {
		t.Fatalf("expected ErrNoLicense, got %v", err)
	}
	if exists(dest) {
		t.Fatal("no file should be written")
	}
}

func TestFetchLicenseAccessDeniedIsNotNoLicense(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gated", 401)
	}))
	defer srv.Close()
	err := FetchLicense(context.Background(), newOpts(srv), filepath.Join(t.TempDir(), "L.txt"))
	if err == nil || errors.Is(err, ErrNoLicense) || !strings.Contains(err.Error(), "HF_TOKEN") {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestFetchLicenseTooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxLicenseSize+10))
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "L.txt")
	if err := FetchLicense(context.Background(), newOpts(srv), dest); err == nil || exists(dest) {
		t.Fatalf("expected an error and no file, got %v", err)
	}
}

func TestPathValidation(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		serveFile([]byte("x")).ServeHTTP(w, r)
	}))
	defer srv.Close()

	badRepos := []string{
		"", "noslash", "a/b/c", "/a", "a/", "../x", "a/..", "a/b..", "-a/b", "a/-b", "a b/c", "a/b c", "a\\b/c", "a/b?x=1", "a/b#f", "a%2fb/c", ".a/b", "a/.b",
	}
	for _, r := range badRepos {
		opts := newOpts(srv)
		opts.Repo = r
		if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err == nil {
			t.Errorf("repo %q should be rejected", r)
		}
		if err := FetchLicense(context.Background(), opts, filepath.Join(t.TempDir(), "L")); err == nil {
			t.Errorf("license repo %q should be rejected", r)
		}
	}
	badFiles := []string{
		"", "/abs.gguf", "../x.gguf", "a/../b.gguf", "a/..", "..", "a\\b.gguf", "a//b.gguf", "a/./b.gguf", "dir/", "a\x00b.gguf", "a\nb.gguf",
	}
	for _, f := range badFiles {
		opts := newOpts(srv)
		opts.File = f
		if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err == nil {
			t.Errorf("file %q should be rejected", f)
		}
	}
	for _, rev := range []string{"..", "a/../b", "-x", "a b", "a//b", "x/"} {
		opts := newOpts(srv)
		opts.Revision = rev
		if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err == nil {
			t.Errorf("revision %q should be rejected", rev)
		}
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("invalid input must not reach the network, got %d requests", n)
	}
}

func TestPathValidationAcceptsGoodInput(t *testing.T) {
	srv := httptest.NewServer(serveFile([]byte("ok")))
	defer srv.Close()
	opts := newOpts(srv)
	opts.Repo = "Some-User_1/Model.v2-GGUF"
	opts.File = "nested/dir/Model-Q4_K_M.gguf"
	opts.Revision = "refs/pr/1"
	if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err != nil {
		t.Fatal(err)
	}
}

func TestBadBaseURL(t *testing.T) {
	for _, b := range []string{"ftp://x", "huggingface.co", "http://"} {
		opts := Options{BaseURL: b, Repo: testRepo, File: "m.gguf"}
		if _, _, err := Download(context.Background(), opts, filepath.Join(t.TempDir(), "m.gguf")); err == nil {
			t.Errorf("base URL %q should be rejected", b)
		}
	}
}

func TestDefaults(t *testing.T) {
	o, err := Options{Repo: testRepo, File: "m.gguf"}.normalized(true)
	if err != nil {
		t.Fatal(err)
	}
	if o.BaseURL != "https://huggingface.co" || o.Revision != "main" {
		t.Fatalf("defaults %q %q", o.BaseURL, o.Revision)
	}
	if got := o.fileURL("m.gguf"); got != "https://huggingface.co/acme/tiny-gguf/resolve/main/m.gguf" {
		t.Fatalf("url %q", got)
	}
}

func TestTokenFromEnv(t *testing.T) {
	t.Setenv("HF_TOKEN", "abc")
	if TokenFromEnv() != "abc" {
		t.Fatal("token not read")
	}
	t.Setenv("HF_TOKEN", "")
	if TokenFromEnv() != "" {
		t.Fatal("expected empty token")
	}
}

func TestParseContentRange(t *testing.T) {
	cases := []struct {
		in         string
		start, tot int64
		ok         bool
	}{
		{"bytes 100-199/200", 100, 200, true},
		{"bytes */200", -1, 200, true},
		{"bytes 5-9/*", 5, -1, true},
		{"garbage", 0, -1, false},
		{"", 0, -1, false},
	}
	for _, c := range cases {
		start, _, tot, ok := parseContentRange(c.in)
		if ok != c.ok || (ok && (start != c.start || tot != c.tot)) {
			t.Errorf("%q: got start=%d total=%d ok=%v", c.in, start, tot, ok)
		}
	}
}

// chunked answers without a Content-Length, like a server that streams.
func chunked(data []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl := w.(http.Flusher)
		for off := 0; off < len(data); off += 8192 {
			end := min(off+8192, len(data))
			_, _ = w.Write(data[off:end])
			fl.Flush()
		}
	})
}

func TestDownloadExpectedSizeAccepted(t *testing.T) {
	data := payload(50_000)
	srv := httptest.NewServer(chunked(data))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	opts := newOpts(srv)
	opts.ExpectedSize = int64(len(data))
	if _, size, err := Download(context.Background(), opts, dest); err != nil || size != int64(len(data)) {
		t.Fatalf("size %d, err %v", size, err)
	}
}

func TestDownloadStopsAtExpectedSize(t *testing.T) {
	data := payload(300_000)
	cases := map[string]http.Handler{
		"streamed without a length": chunked(data),
		"announced length":          serveFile(data),
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			dest := filepath.Join(t.TempDir(), "m.gguf")
			opts := newOpts(srv)
			opts.ExpectedSize = 100_000
			var maxDone int64
			opts.Progress = func(done, _ int64) { maxDone = max(maxDone, done) }
			_, _, err := Download(context.Background(), opts, dest)
			if err == nil || !strings.Contains(err.Error(), "announced") {
				t.Fatalf("want an error about the announced size, got %v", err)
			}
			if maxDone > opts.ExpectedSize {
				t.Fatalf("wrote %d bytes, more than the %d announced", maxDone, opts.ExpectedSize)
			}
			if exists(dest) || exists(dest+".part") {
				t.Fatal("neither the file nor the .part may be left behind")
			}
		})
	}
}

func TestDownloadRejectsWrongFinalSizeWithoutHash(t *testing.T) {
	data := payload(50_000)
	srv := httptest.NewServer(serveFile(data))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	opts := newOpts(srv)
	opts.ExpectedSize = int64(len(data)) + 10
	_, _, err := Download(context.Background(), opts, dest)
	if err == nil || !strings.Contains(err.Error(), "announced") {
		t.Fatalf("want a size mismatch error, got %v", err)
	}
	if exists(dest) || exists(dest+".part") {
		t.Fatal("a file of the wrong size must not be kept")
	}
}

func TestDownloadShortStreamKeepsPartForResume(t *testing.T) {
	data := payload(50_000)
	srv := httptest.NewServer(chunked(data[:20_000]))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	opts := newOpts(srv)
	opts.ExpectedSize = int64(len(data))
	_, _, err := Download(context.Background(), opts, dest)
	if err == nil || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("want an interrupted error, got %v", err)
	}
	if exists(dest) || !exists(dest+".part") {
		t.Fatal("the short download must stay as a .part and not be published")
	}
}

func TestDownloadDropsPartLargerThanExpected(t *testing.T) {
	data := payload(50_000)
	srv := httptest.NewServer(serveFile(data))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	writePart(t, dest, payload(80_000))
	opts := newOpts(srv)
	opts.ExpectedSize = int64(len(data))
	sum, size, err := Download(context.Background(), opts, dest)
	if err != nil || sum != sumHex(data) || size != int64(len(data)) {
		t.Fatalf("got %s %d %v", sum, size, err)
	}
}
