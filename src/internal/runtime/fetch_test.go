package runtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func noLeftovers(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("folder %s holds %v, want %v", dir, got, want)
	}
}

func TestFetchArchiveOK(t *testing.T) {
	body := "zip bytes here"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer srv.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "sub", "llama.zip") // parent is created
	if err := FetchArchive(context.Background(), srv.URL+"/llama.zip", dest, strings.ToUpper(sum(body))); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if string(got) != body {
		t.Fatalf("content = %q", got)
	}
	noLeftovers(t, filepath.Dir(dest), "llama.zip")
}

func TestFetchArchiveWithoutHashAndOverwrite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("new")) }))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "a.zip")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := FetchArchive(context.Background(), srv.URL, dest, ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "new" {
		t.Fatalf("content = %q", b)
	}
}

func TestFetchArchiveHashMismatchKeepsNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("tampered")) }))
	defer srv.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "a.zip")
	err := FetchArchive(context.Background(), srv.URL, dest, sum("original"))
	mustFail(t, err, "SHA-256 mismatch")
	noLeftovers(t, dir)

	// A pre-existing file survives a failed download.
	if err := os.WriteFile(dest, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := FetchArchive(context.Background(), srv.URL, dest, sum("original")); err == nil {
		t.Fatal("expected mismatch")
	}
	if b, _ := os.ReadFile(dest); string(b) != "keep" {
		t.Fatalf("existing file was damaged: %q", b)
	}
	noLeftovers(t, dir, "a.zip")
}

func TestFetchArchiveNon200AndNoSecretInError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope SECRETBODY", http.StatusNotFound)
	}))
	defer srv.Close()
	dir := t.TempDir()
	err := FetchArchive(context.Background(), srv.URL+"/x.zip?token=SECRETTOKEN", filepath.Join(dir, "a.zip"), "")
	mustFail(t, err, "404")
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks a secret: %v", err)
	}
	noLeftovers(t, dir)
}

func TestFetchArchiveConnectionErrorHidesQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	addr := srv.URL
	srv.Close() // nothing listens any more
	err := FetchArchive(context.Background(), addr+"/a.zip?token=SECRETTOKEN", filepath.Join(t.TempDir(), "a.zip"), "")
	mustFail(t, err, "downloading")
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks a secret: %v", err)
	}
}

func TestFetchArchiveBadInput(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "a.zip")
	for _, u := range []string{"", "ftp://example.com/a.zip", "file:///etc/passwd", "http://", "not a url", "//example.com/a.zip"} {
		if err := FetchArchive(context.Background(), u, dest, ""); err == nil {
			t.Fatalf("url %q should be rejected", u)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	mustFail(t, FetchArchive(context.Background(), srv.URL, "", ""), "destination")
	mustFail(t, FetchArchive(context.Background(), srv.URL, dest, "xyz"), "SHA-256")
}

func TestFetchArchiveSizeCap(t *testing.T) {
	old := MaxDownloadBytes
	MaxDownloadBytes = 10
	defer func() { MaxDownloadBytes = old }()

	// With Content-Length.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", 100)))
	}))
	defer srv.Close()
	dir := t.TempDir()
	mustFail(t, FetchArchive(context.Background(), srv.URL, filepath.Join(dir, "a.zip"), ""), "limit")
	noLeftovers(t, dir)

	// Chunked, no Content-Length.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 10; i++ {
			w.Write([]byte("xxxxxxxxxx"))
			w.(http.Flusher).Flush()
		}
	}))
	defer srv2.Close()
	mustFail(t, FetchArchive(context.Background(), srv2.URL, filepath.Join(dir, "a.zip"), ""), "limit")
	noLeftovers(t, dir)
}

func TestFetchArchiveContextCancelled(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	dir := t.TempDir()
	if err := FetchArchive(ctx, srv.URL, filepath.Join(dir, "a.zip"), ""); err == nil {
		t.Fatal("expected a cancellation error")
	}
	noLeftovers(t, dir)
}

func TestFetchArchiveFollowsSameSchemeRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			w.Write([]byte("final"))
			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "a.zip")
	if err := FetchArchive(context.Background(), srv.URL+"/start", dest, sum("final")); err != nil {
		t.Fatal(err)
	}
}

func TestFetchArchiveFeedsAdd(t *testing.T) {
	e := newEnv(t)
	z := zipBytes(t, ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(z) }))
	defer srv.Close()
	dest := filepath.Join(e.base, "zips", "dl.zip")
	if err := FetchArchive(context.Background(), srv.URL, dest, sum(string(z))); err != nil {
		t.Fatal(err)
	}
	opts := e.opts(dest)
	opts.ExpectedSHA256 = sum(string(z))
	if _, err := Add(opts); err != nil {
		t.Fatal(err)
	}
}
