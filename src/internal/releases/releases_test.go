package releases

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// serve starts a server that answers every request with status and body, and
// records the last request.
func serve(t *testing.T, status int, body string, hdr map[string]string) (*httptest.Server, *http.Request) {
	t.Helper()
	last := new(http.Request)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*last = *r.Clone(context.Background())
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, last
}

func TestListFixture(t *testing.T) {
	srv, req := serve(t, 200, string(fixtureJSON(t)), nil)

	rs, err := List(context.Background(), Options{BaseURL: srv.URL + "/"})
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.Path != "/repos/ggml-org/llama.cpp/releases" || req.URL.Query().Get("per_page") != "30" {
		t.Errorf("request was %s", req.URL)
	}
	if req.Method != http.MethodGet {
		t.Errorf("method %s", req.Method)
	}
	if req.Header.Get("User-Agent") == "" || !strings.Contains(req.Header.Get("Accept"), "json") {
		t.Errorf("missing User-Agent or Accept: %v", req.Header)
	}

	// The draft b12850 is skipped and the rest is newest first even though the
	// fixture lists the oldest one first.
	if len(rs) != 2 || rs[0].Tag != "b12842" || rs[1].Tag != "b12830" {
		var tags []string
		for _, r := range rs {
			tags = append(tags, r.Tag)
		}
		t.Fatalf("releases %v", tags)
	}
	r := rs[0]
	if !r.Prerelease {
		t.Error("b12842 is a pre-release on GitHub")
	}
	if want := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC); !r.Published.Equal(want) {
		t.Errorf("published %v", r.Published)
	}
	if len(r.Assets) != 38 {
		t.Errorf("assets: %d", len(r.Assets))
	}
	if len(Targets(r)) != 15 {
		t.Errorf("targets from the listed release: %d", len(Targets(r)))
	}
	var cpu Asset
	for _, a := range r.Assets {
		if a.Name == "llama-b12842-bin-win-cpu-x64.zip" {
			cpu = a
		}
	}
	if !digestPattern.MatchString(cpu.SHA256) || cpu.Size <= 0 || !strings.HasPrefix(cpu.URL, "https://") {
		t.Errorf("asset not parsed: %+v", cpu)
	}
}

func TestListSendsNoAuthorization(t *testing.T) {
	// Even with a token in the environment, no credentials go to GitHub.
	t.Setenv("HF_TOKEN", "hf_"+"NOTARealTokenJustATest0123")
	t.Setenv("GITHUB_TOKEN", "ghp_"+"NOTARealTokenJustATest0123")
	srv, req := serve(t, 200, "[]", nil)
	if _, err := List(context.Background(), Options{BaseURL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	if v := req.Header.Get("Authorization"); v != "" {
		t.Errorf("an Authorization header was sent: %q", v)
	}
	if v := req.Header.Get("Cookie"); v != "" {
		t.Errorf("a Cookie header was sent: %q", v)
	}
}

func TestListCountAndRepo(t *testing.T) {
	cases := []struct {
		count int
		want  string
	}{{0, "30"}, {-3, "30"}, {1, "1"}, {5, "5"}, {30, "30"}, {31, "30"}, {1000, "30"}}
	for _, c := range cases {
		srv, req := serve(t, 200, "[]", nil)
		rs, err := List(context.Background(), Options{BaseURL: srv.URL, Count: c.count, Repo: "acme/Tiny.cpp-2"})
		if err != nil {
			t.Fatal(err)
		}
		if rs == nil || len(rs) != 0 {
			t.Errorf("an empty list should give an empty slice, got %#v", rs)
		}
		if got := req.URL.Query().Get("per_page"); got != c.want {
			t.Errorf("count %d: per_page=%s want %s", c.count, got, c.want)
		}
		if req.URL.Path != "/repos/acme/Tiny.cpp-2/releases" {
			t.Errorf("path %s", req.URL.Path)
		}
	}
}

func TestListRejectsBadOptions(t *testing.T) {
	for _, repo := range []string{"nope", "a/b/c", "../x", "a/..", "a b/c", "/x", "x/", "a/b?x=1", "a/b#c", "-a/b"} {
		if _, err := List(context.Background(), Options{Repo: repo}); err == nil || !strings.Contains(err.Error(), "owner/name") {
			t.Errorf("repo %q: error %v", repo, err)
		}
	}
	for _, base := range []string{"ftp://x", "api.github.com", "http://", "://bad"} {
		if _, err := List(context.Background(), Options{BaseURL: base}); err == nil || !strings.Contains(err.Error(), "invalid GitHub address") {
			t.Errorf("base %q: error %v", base, err)
		}
	}
}

func TestListRateLimit(t *testing.T) {
	fixed := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	old := now
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = old })

	reset := func(d time.Duration) map[string]string {
		return map[string]string{"X-RateLimit-Reset": strconv.FormatInt(fixed.Add(d).Unix(), 10), "X-RateLimit-Remaining": "0"}
	}
	cases := []struct {
		name   string
		status int
		hdr    map[string]string
		want   string
	}{
		{"403 with reset", 403, reset(12*time.Minute + 5*time.Second), "in about 13 minutes"},
		{"429 with reset", 429, reset(time.Minute), "in about 1 minute"},
		{"reset in the past", 403, reset(-time.Hour), "in about 1 minute"},
		{"hours", 403, reset(90 * time.Minute), "in about 2 hours"},
		{"429 with retry-after", 429, map[string]string{"Retry-After": "120"}, "in about 2 minutes"},
		{"403 without headers", 403, nil, "in a few minutes"},
		{"garbage headers", 403, map[string]string{"X-RateLimit-Reset": "soon", "Retry-After": "-5"}, "in a few minutes"},
	}
	for _, c := range cases {
		srv, _ := serve(t, c.status, `{"message":"API rate limit exceeded"}`, c.hdr)
		_, err := List(context.Background(), Options{BaseURL: srv.URL})
		if err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		msg := err.Error()
		if !strings.Contains(msg, "temporary") || !strings.Contains(msg, "GitHub") || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q does not contain %q", c.name, msg, c.want)
		}
		if strings.Contains(msg, "API rate limit exceeded") {
			t.Errorf("%s: the raw server body leaked into the message: %q", c.name, msg)
		}
	}
}

func TestListOtherStatuses(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{404, "repository name"},
		{500, "500 Internal Server Error"},
		{502, "502 Bad Gateway"},
		{503, "try again"},
		{301, "instead of 200 OK"},
		{204, "instead of 200 OK"},
	}
	for _, c := range cases {
		srv, _ := serve(t, c.status, "<html>nope</html>", nil)
		// A redirect without a Location header is returned as it is.
		_, err := List(context.Background(), Options{BaseURL: srv.URL})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("status %d: error %v, want %q", c.status, err, c.want)
		}
	}
}

func TestListMalformedJSON(t *testing.T) {
	for _, body := range []string{"", "not json", `{"message":"an object, not a list"}`, `[{"tag_name": 5}]`, `[{"tag_name":"b1"`} {
		srv, _ := serve(t, 200, body, nil)
		_, err := List(context.Background(), Options{BaseURL: srv.URL})
		if err == nil || !strings.Contains(err.Error(), "not a list of releases") {
			t.Errorf("body %q: error %v", body, err)
		}
	}
}

func TestListBodyTooLarge(t *testing.T) {
	old := maxBodyBytes
	maxBodyBytes = 1024
	t.Cleanup(func() { maxBodyBytes = old })

	big := "[" + strings.Repeat(" ", 2000) + "]"
	srv, _ := serve(t, 200, big, nil)
	_, err := List(context.Background(), Options{BaseURL: srv.URL})
	if err == nil || !strings.Contains(err.Error(), "more than 1024 bytes") {
		t.Fatalf("error %v", err)
	}

	exact := "[" + strings.Repeat(" ", 1022) + "]" // exactly the limit
	srv, _ = serve(t, 200, exact, nil)
	if _, err := List(context.Background(), Options{BaseURL: srv.URL}); err != nil {
		t.Fatalf("a body of exactly the limit must be accepted: %v", err)
	}
}

func TestListToleratesOddData(t *testing.T) {
	body := `[
	  {"tag_name":"b5","draft":false,"prerelease":true,"published_at":"not a date","assets":[
	    {"name":"ok.zip","size":-4,"browser_download_url":"https://example.org/ok.zip","digest":"sha256:` + strings.Repeat("0", 64) + `"},
	    {"name":"","size":1,"browser_download_url":"https://example.org/noname"},
	    {"name":"nourl.zip","size":1,"browser_download_url":""},
	    {"name":"ftp.zip","size":1,"browser_download_url":"ftp://example.org/ftp.zip"},
	    {"name":"js.zip","size":1,"browser_download_url":"javascript:alert(1)"},
	    {"name":"weird.zip","size":2,"browser_download_url":"https://example.org/w.zip","digest":12345}
	  ]},
	  {"tag_name":"","draft":false,"assets":[]},
	  {"tag_name":"b4","draft":false,"published_at":null}
	]`
	srv, _ := serve(t, 200, body, nil)
	rs, err := List(context.Background(), Options{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 {
		t.Fatalf("expected b5 and b4 (the tagless release is dropped), got %d", len(rs))
	}
	var b5 Release
	for _, r := range rs {
		if r.Tag == "b5" {
			b5 = r
		}
	}
	if !b5.Published.IsZero() {
		t.Error("an unreadable date should become the zero time")
	}
	if len(b5.Assets) != 2 || b5.Assets[0].Name != "ok.zip" || b5.Assets[1].Name != "weird.zip" {
		t.Fatalf("assets kept: %+v", b5.Assets)
	}
	if b5.Assets[0].Size != 0 || b5.Assets[0].SHA256 != strings.Repeat("0", 64) || b5.Assets[1].SHA256 != "" {
		t.Errorf("size or digest handling: %+v", b5.Assets)
	}
}

func TestListContextCanceled(t *testing.T) {
	srv, _ := serve(t, 200, "[]", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := List(ctx, Options{BaseURL: srv.URL})
	if err == nil || !strings.Contains(err.Error(), "internet connection") {
		t.Fatalf("error %v", err)
	}
}

func TestListUsesGivenClient(t *testing.T) {
	srv, _ := serve(t, 200, "[]", nil)
	used := false
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used = true
		return http.DefaultTransport.RoundTrip(r)
	})}
	if _, err := List(context.Background(), Options{BaseURL: srv.URL, Client: client}); err != nil {
		t.Fatal(err)
	}
	if !used {
		t.Error("the client in Options was not used")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestListUnreachableHost(t *testing.T) {
	srv, _ := serve(t, 200, "[]", nil)
	addr := srv.URL
	srv.Close() // now nothing listens there
	_, err := List(context.Background(), Options{BaseURL: addr})
	if err == nil || !strings.Contains(err.Error(), "internet connection") {
		t.Fatalf("error %v", err)
	}
	if strings.Contains(err.Error(), "Get ") {
		// The URL error wrapper is stripped so the message stays short.
		t.Errorf("message keeps the request wrapper: %v", err)
	}
}
