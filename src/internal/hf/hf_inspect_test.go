package hf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// Real (trimmed) answers of the Hugging Face API live in testdata.
const (
	fixtureRepo = "unsloth/Qwen3-0.6B-GGUF"

	q4Sha   = "ac2d97712095a558e31573f62f466a3f9d93990898b0ec79d7c974c1780d524a"
	q8Sha   = "e150ed544dfe6016930c026a93913a5e3184181ebfe6ab2223ae01dd0491784c"
	udSha   = "ed2dd561f8aa5651cfb198be583269779e26ca6e28c40dba94fc2da4432bde2a"
	part1   = "e74fcd9b5191694ce6c81683f6d07fd2ce666a808364ad0440fe0d226c218aff"
	part2   = "0193919217a0a46d6f88cb89b320058e758e964afca7aa051e0c0c7d60bd2d11"
	okSha64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// hub is a fake Hugging Face API that records what it was asked.
type hub struct {
	srv   *httptest.Server
	model []byte
	tree  []byte

	mu    sync.Mutex
	paths []string // escaped path plus query of every request
	auths []string // Authorization header of every request
}

func newHub(t *testing.T, model, tree []byte) *hub {
	t.Helper()
	h := &hub{model: model, tree: tree}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.paths = append(h.paths, r.URL.RequestURI())
		h.auths = append(h.auths, r.Header.Get("Authorization"))
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/tree/") {
			_, _ = w.Write(h.tree)
			return
		}
		_, _ = w.Write(h.model)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hub) opts(repo string) Options { return Options{BaseURL: h.srv.URL, Repo: repo} }

// modelJSON builds a minimal model answer.
func modelJSON(fields string) []byte {
	return []byte(`{"id":"` + fixtureRepo + `"` + fields + `}`)
}

// treeJSON joins tree entries into a JSON array.
func treeJSON(entries ...string) []byte {
	return []byte("[" + strings.Join(entries, ",") + "]")
}

func fileEntry(path string, size int64, lfsOID string, lfsSize int64) string {
	if lfsOID == "" {
		return fmt.Sprintf(`{"type":"file","path":%q,"size":%d}`, path, size)
	}
	return fmt.Sprintf(`{"type":"file","path":%q,"size":%d,"lfs":{"oid":%q,"size":%d}}`, path, size, lfsOID, lfsSize)
}

func TestInspectFixtureHappyPath(t *testing.T) {
	h := newHub(t, fixture(t, "model_open.json"), fixture(t, "tree_open.json"))
	repo, err := Inspect(context.Background(), h.opts(fixtureRepo))
	if err != nil {
		t.Fatal(err)
	}
	want := Repo{
		ID:      fixtureRepo,
		License: "apache-2.0",
		Files: []RepoFile{
			{Path: "Qwen3-0.6B-Q4_K_M.gguf", Size: 396705472, SHA256: q4Sha},
			{Path: "Qwen3-0.6B-Q8_0.gguf", Size: 639447744, SHA256: q8Sha},
			{Path: "Qwen3-0.6B-UD-Q4_K_XL.gguf", Size: 405372608, SHA256: udSha},
		},
	}
	if !reflect.DeepEqual(repo, want) {
		t.Fatalf("got %+v\nwant %+v", repo, want)
	}
	wantPaths := []string{
		"/api/models/unsloth/Qwen3-0.6B-GGUF",
		"/api/models/unsloth/Qwen3-0.6B-GGUF/tree/main?recursive=true",
	}
	if !reflect.DeepEqual(h.paths, wantPaths) {
		t.Fatalf("requests %q, want %q", h.paths, wantPaths)
	}
	for _, a := range h.auths {
		if a != "" {
			t.Fatalf("no token was given but an Authorization header was sent: %q", a)
		}
	}
}

func TestInspectGatedFixture(t *testing.T) {
	h := newHub(t, fixture(t, "model_gated.json"), fixture(t, "tree_open.json"))
	repo, err := Inspect(context.Background(), h.opts("meta-llama/Llama-3.2-1B"))
	if err != nil {
		t.Fatal(err)
	}
	if !repo.Gated || repo.Private || repo.License != "llama3.2" || repo.ID != "meta-llama/Llama-3.2-1B" {
		t.Fatalf("got %+v", repo)
	}
}

func TestInspectModelFlags(t *testing.T) {
	cases := []struct {
		name        string
		fields      string
		gated       bool
		private     bool
		license     string
		wantLicense string
	}{
		{name: "plain", fields: ``},
		{name: "gated false", fields: `,"gated":false`},
		{name: "gated null", fields: `,"gated":null`},
		{name: "gated auto", fields: `,"gated":"auto"`, gated: true},
		{name: "gated manual", fields: `,"gated":"manual"`, gated: true},
		{name: "gated true", fields: `,"gated":true`, gated: true},
		{name: "private", fields: `,"private":true`, private: true},
		{name: "card license", fields: `,"cardData":{"license":"mit"}`, wantLicense: "mit"},
		{name: "card wins over tag", fields: `,"cardData":{"license":"mit"},"tags":["license:apache-2.0"]`, wantLicense: "mit"},
		{name: "tag only", fields: `,"tags":["gguf","license:apache-2.0"]`, wantLicense: "apache-2.0"},
		{name: "card without license uses tag", fields: `,"cardData":{"language":["en"]},"tags":["license:llama3"]`, wantLicense: "llama3"},
		{name: "card license list", fields: `,"cardData":{"license":["gemma","other"]}`, wantLicense: "gemma"},
		{name: "empty card license uses tag", fields: `,"cardData":{"license":""},"tags":["license:mit"]`, wantLicense: "mit"},
		{name: "no license anywhere", fields: `,"tags":["gguf"],"cardData":{}`},
	}
	tree := treeJSON(fileEntry("m.gguf", 10, "", 0))
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHub(t, modelJSON(c.fields), tree)
			repo, err := Inspect(context.Background(), h.opts(fixtureRepo))
			if err != nil {
				t.Fatal(err)
			}
			if repo.Gated != c.gated || repo.Private != c.private || repo.License != c.wantLicense {
				t.Fatalf("got gated=%v private=%v license=%q", repo.Gated, repo.Private, repo.License)
			}
		})
	}
}

func TestInspectRepoIDFallsBackToTheRequestedOne(t *testing.T) {
	h := newHub(t, []byte(`{"id":"../not a repo"}`), treeJSON(fileEntry("m.gguf", 1, "", 0)))
	repo, err := Inspect(context.Background(), h.opts(fixtureRepo))
	if err != nil {
		t.Fatal(err)
	}
	if repo.ID != fixtureRepo {
		t.Fatalf("ID %q", repo.ID)
	}
}

func TestInspectSplitFixture(t *testing.T) {
	h := newHub(t, modelJSON(``), fixture(t, "tree_split.json"))
	repo, err := Inspect(context.Background(), h.opts(fixtureRepo))
	if err != nil {
		t.Fatal(err)
	}
	want := []RepoFile{
		{Path: "Q2_K_L/Qwen3-235B-A22B-Q2_K_L-00001-of-00002.gguf", Size: 49706580928, SHA256: part1, Split: true},
		{Path: "Q2_K_L/Qwen3-235B-A22B-Q2_K_L-00002-of-00002.gguf", Size: 36130279712, SHA256: part2, Split: true},
	}
	if !reflect.DeepEqual(repo.Files, want) {
		t.Fatalf("got %+v", repo.Files)
	}
}

func TestInspectFileSelectionAndNormalisation(t *testing.T) {
	tree := treeJSON(
		fileEntry("z-last.gguf", 5, "", 0),
		fileEntry("Upper.GGUF", 6, okSha64, 6),
		fileEntry("a-first.gguf", 100, okSha64, 4096),   // lfs.size wins over size
		fileEntry("plain-pointer.gguf", 777, "", 0),     // no lfs: size is used, no hash
		fileEntry("bad-oid-short.gguf", 1, "abcdef", 1), // malformed digest is dropped
		fileEntry("bad-oid-upper.gguf", 1, strings.ToUpper(okSha64), 1),
		fileEntry("sub/dir/nested.gguf", 9, okSha64, 9),
		fileEntry("model-1-of-3.gguf", 1, "", 0),     // not the NNNNN-of-NNNNN pattern
		fileEntry("m-00001-of-00003.GGUF", 1, "", 0), // split, any case
		fileEntry("README.md", 10, "", 0),
		fileEntry("model.gguf.txt", 10, "", 0),
		fileEntry("../escape.gguf", 10, "", 0), // never trust a path that climbs out
		fileEntry("/abs.gguf", 10, "", 0),
		`{"type":"directory","path":"looks-like-a-file.gguf","size":0}`,
		`{"type":"file","path":"negative.gguf","size":-5}`,
	)
	h := newHub(t, modelJSON(``), tree)
	repo, err := Inspect(context.Background(), h.opts(fixtureRepo))
	if err != nil {
		t.Fatal(err)
	}
	want := []RepoFile{
		{Path: "Upper.GGUF", Size: 6, SHA256: okSha64},
		{Path: "a-first.gguf", Size: 4096, SHA256: okSha64},
		{Path: "bad-oid-short.gguf", Size: 1},
		{Path: "bad-oid-upper.gguf", Size: 1},
		{Path: "m-00001-of-00003.GGUF", Size: 1, Split: true},
		{Path: "model-1-of-3.gguf", Size: 1},
		{Path: "negative.gguf", Size: 0},
		{Path: "plain-pointer.gguf", Size: 777},
		{Path: "sub/dir/nested.gguf", Size: 9, SHA256: okSha64},
		{Path: "z-last.gguf", Size: 5},
	}
	if !reflect.DeepEqual(repo.Files, want) {
		t.Fatalf("got\n%+v\nwant\n%+v", repo.Files, want)
	}
}

func TestInspectNoGGUF(t *testing.T) {
	h := newHub(t, modelJSON(``), treeJSON(
		fileEntry("README.md", 10, "", 0),
		fileEntry("model.safetensors", 1000, okSha64, 1000),
		`{"type":"directory","path":"folder.gguf","size":0}`,
	))
	_, err := Inspect(context.Background(), h.opts(fixtureRepo))
	if !errors.Is(err, ErrNoGGUF) {
		t.Fatalf("got %v", err)
	}
	if want := "this repository has no GGUF files; this tool only packs GGUF models"; !strings.Contains(err.Error(), want) {
		t.Fatalf("message %q lacks %q", err, want)
	}

	h = newHub(t, modelJSON(``), []byte(`[]`))
	if _, err := Inspect(context.Background(), h.opts(fixtureRepo)); !errors.Is(err, ErrNoGGUF) {
		t.Fatalf("empty tree: got %v", err)
	}
}

func TestInspectRevisionInURL(t *testing.T) {
	cases := []struct{ revision, wantTree string }{
		{"", "/api/models/unsloth/Qwen3-0.6B-GGUF/tree/main?recursive=true"},
		{"v1.0", "/api/models/unsloth/Qwen3-0.6B-GGUF/tree/v1.0?recursive=true"},
		{"refs/pr/1", "/api/models/unsloth/Qwen3-0.6B-GGUF/tree/refs%2Fpr%2F1?recursive=true"},
	}
	for _, c := range cases {
		h := newHub(t, modelJSON(``), treeJSON(fileEntry("m.gguf", 1, "", 0)))
		opts := h.opts(fixtureRepo)
		opts.Revision = c.revision
		if _, err := Inspect(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
		if len(h.paths) != 2 || h.paths[1] != c.wantTree {
			t.Fatalf("revision %q: requests %q, want tree %q", c.revision, h.paths, c.wantTree)
		}
	}
}

func TestInspectPagination(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !strings.Contains(r.URL.Path, "/tree/"):
			_, _ = w.Write(modelJSON(``))
		case r.URL.Query().Get("cursor") == "":
			w.Header().Set("Link", `<`+srv.URL+`/api/models/`+fixtureRepo+`/tree/main?recursive=true&cursor=p2>; rel="next"`)
			_, _ = w.Write(treeJSON(fileEntry("b.gguf", 2, "", 0)))
		case r.URL.Query().Get("cursor") == "p2":
			// A relative link is resolved against the current page.
			w.Header().Set("Link", `</api/models/`+fixtureRepo+`/tree/main?recursive=true&cursor=p3>; rel="next"`)
			_, _ = w.Write(treeJSON(fileEntry("a.gguf", 1, "", 0)))
		default:
			_, _ = w.Write(treeJSON(fileEntry("c.gguf", 3, "", 0)))
		}
	}))
	defer srv.Close()
	repo, err := Inspect(context.Background(), Options{BaseURL: srv.URL, Repo: fixtureRepo})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range repo.Files {
		names = append(names, f.Path)
	}
	if !reflect.DeepEqual(names, []string{"a.gguf", "b.gguf", "c.gguf"}) {
		t.Fatalf("got %q", names)
	}
}

func TestInspectPaginationNeverLeavesTheHost(t *testing.T) {
	var otherHits int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits++
		_, _ = w.Write([]byte(`[]`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/tree/") {
			_, _ = w.Write(modelJSON(``))
			return
		}
		w.Header().Set("Link", `<`+other.URL+`/steal>; rel="next"`)
		_, _ = w.Write(treeJSON(fileEntry("a.gguf", 1, "", 0)))
	}))
	defer srv.Close()
	opts := Options{BaseURL: srv.URL, Repo: fixtureRepo, Token: testToken}
	_, err := Inspect(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatal("token leaked")
	}
	if otherHits != 0 {
		t.Fatalf("the other host received %d requests", otherHits)
	}
}

func TestInspectPaginationLoopIsBounded(t *testing.T) {
	var tree int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/tree/") {
			_, _ = w.Write(modelJSON(``))
			return
		}
		tree++
		w.Header().Set("Link", `<`+srv.URL+r.URL.RequestURI()+`>; rel="next"`)
		_, _ = w.Write(treeJSON(fileEntry("a.gguf", 1, "", 0)))
	}))
	defer srv.Close()
	_, err := Inspect(context.Background(), Options{BaseURL: srv.URL, Repo: fixtureRepo})
	if err == nil || !strings.Contains(err.Error(), "pages") {
		t.Fatalf("got %v", err)
	}
	if tree != maxTreePages {
		t.Fatalf("%d tree requests, want %d", tree, maxTreePages)
	}
}

func TestInspectHTTPErrors(t *testing.T) {
	cases := []struct {
		status    int
		onTree    bool
		token     string
		wantParts []string
		notParts  []string
	}{
		{status: 401, wantParts: []string{"access denied (HTTP 401)", "accept its license", "HF_TOKEN", "repository name is wrong", "/" + fixtureRepo}},
		{status: 403, wantParts: []string{"access denied (HTTP 403)", "accept its license", "HF_TOKEN"}},
		{status: 403, token: testToken, wantParts: []string{"access denied (HTTP 403)", "A token was sent"}, notParts: []string{"set the HF_TOKEN"}},
		{status: 404, wantParts: []string{"repository not found (HTTP 404)", fixtureRepo}},
		{status: 404, onTree: true, wantParts: []string{`revision "main" not found`, "(HTTP 404)"}},
		{status: 401, onTree: true, wantParts: []string{"access denied (HTTP 401)"}},
		{status: 500, wantParts: []string{"unexpected response from the server", "500"}},
		{status: 503, onTree: true, wantParts: []string{"503"}},
	}
	for _, c := range cases {
		name := fmt.Sprintf("%d tree=%v token=%v", c.status, c.onTree, c.token != "")
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/tree/") == c.onTree {
					http.Error(w, "echo "+r.Header.Get("Authorization"), c.status)
					return
				}
				_, _ = w.Write(modelJSON(``))
			}))
			defer srv.Close()
			_, err := Inspect(context.Background(), Options{BaseURL: srv.URL, Repo: fixtureRepo, Token: c.token})
			if err == nil {
				t.Fatal("expected an error")
			}
			msg := err.Error()
			for _, p := range c.wantParts {
				if !strings.Contains(msg, p) {
					t.Errorf("message %q lacks %q", msg, p)
				}
			}
			for _, p := range c.notParts {
				if strings.Contains(msg, p) {
					t.Errorf("message %q should not contain %q", msg, p)
				}
			}
			if c.token != "" && strings.Contains(msg, c.token) {
				t.Errorf("token leaked: %q", msg)
			}
			if strings.Contains(msg, "echo") {
				t.Errorf("the server body must not be echoed: %q", msg)
			}
		})
	}
}

func TestInspectSendsBearerTokenToBothCalls(t *testing.T) {
	h := newHub(t, modelJSON(``), treeJSON(fileEntry("m.gguf", 1, "", 0)))
	opts := h.opts(fixtureRepo)
	opts.Token = testToken
	if _, err := Inspect(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(h.auths) != 2 {
		t.Fatalf("%d requests", len(h.auths))
	}
	for _, a := range h.auths {
		if a != "Bearer "+testToken {
			t.Fatalf("auth header %q", a)
		}
	}
}

func TestInspectTokenNeverLeaks(t *testing.T) {
	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	defer log.SetOutput(oldOut)
	defer log.SetFlags(oldFlags)

	handlers := map[string]http.HandlerFunc{
		"401": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad token "+r.Header.Get("Authorization"), 401)
		},
		"403": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "forbidden", 403) },
		"404": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) },
		"500": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) },
		"html": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("<html>" + r.Header.Get("Authorization")))
		},
		"json": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"id": ` + r.Header.Get("Authorization")))
		},
		"abort": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"id":`))
			panic(http.ErrAbortHandler)
		},
		"empty tree": func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/tree/") {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write(modelJSON(``))
		},
	}
	for name, hnd := range handlers {
		srv := httptest.NewServer(hnd)
		_, err := Inspect(context.Background(), Options{BaseURL: srv.URL, Repo: fixtureRepo, Token: testToken})
		srv.Close()
		if err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		if strings.Contains(err.Error(), testToken) {
			t.Errorf("%s: token leaked in error: %v", name, err)
		}
	}

	// Connection refused: the error names the URL but never the token.
	dead := httptest.NewServer(http.NotFoundHandler())
	opts := Options{BaseURL: dead.URL, Repo: fixtureRepo, Token: testToken}
	dead.Close()
	if _, err := Inspect(context.Background(), opts); err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("connection error should exist and not leak: %v", err)
	}

	// A cancelled context.
	h := newHub(t, modelJSON(``), treeJSON(fileEntry("m.gguf", 1, "", 0)))
	opts = h.opts(fixtureRepo)
	opts.Token = testToken
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Inspect(ctx, opts); err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("cancel error should exist and not leak: %v", err)
	}

	if strings.Contains(logs.String(), testToken) {
		t.Error("token leaked in the log output")
	}
}

func TestInspectTokenNotForwardedOnRedirect(t *testing.T) {
	var mu sync.Mutex
	var cdnAuths []string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cdnAuths = append(cdnAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		if strings.Contains(r.URL.Path, "/tree/") {
			_, _ = w.Write(treeJSON(fileEntry("m.gguf", 1, "", 0)))
			return
		}
		_, _ = w.Write(modelJSON(``))
	}))
	defer cdn.Close()
	var hubAuths []string
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hubAuths = append(hubAuths, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Redirect(w, r, cdn.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer hubSrv.Close()

	opts := Options{BaseURL: hubSrv.URL, Repo: fixtureRepo, Token: testToken}
	if _, err := Inspect(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(hubAuths) != 2 || len(cdnAuths) != 2 {
		t.Fatalf("hub saw %d requests and cdn %d, want 2 each", len(hubAuths), len(cdnAuths))
	}
	for _, a := range hubAuths {
		if a != "Bearer "+testToken {
			t.Fatalf("hub should receive the token, got %q", a)
		}
	}
	for _, a := range cdnAuths {
		if a != "" {
			t.Fatalf("the redirect target must never see the token, got %q", a)
		}
	}
}

func TestInspectOversizeBody(t *testing.T) {
	big := bytes.Repeat([]byte(" "), maxInspectBody+16)
	for name, h := range map[string]*hub{
		"model": newHub(t, big, treeJSON(fileEntry("m.gguf", 1, "", 0))),
		"tree":  newHub(t, modelJSON(``), big),
	} {
		_, err := Inspect(context.Background(), h.opts(fixtureRepo))
		if err == nil || !strings.Contains(err.Error(), "larger than 8 MiB") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestInspectBodyJustUnderTheCapIsAccepted(t *testing.T) {
	tree := append(treeJSON(fileEntry("m.gguf", 1, "", 0)), bytes.Repeat([]byte(" "), maxInspectBody-100)...)
	h := newHub(t, modelJSON(``), tree)
	if _, err := Inspect(context.Background(), h.opts(fixtureRepo)); err != nil {
		t.Fatal(err)
	}
}

func TestInspectMalformedJSON(t *testing.T) {
	cases := map[string]*hub{
		"model is not json":   newHub(t, []byte("<html>nope</html>"), treeJSON()),
		"tree is not json":    newHub(t, modelJSON(``), []byte("<html>nope</html>")),
		"tree is an object":   newHub(t, modelJSON(``), []byte(`{"error":"x"}`)),
		"model is an array":   newHub(t, []byte(`[]`), treeJSON()),
		"tree is empty body":  newHub(t, modelJSON(``), nil),
		"model is empty body": newHub(t, nil, treeJSON()),
	}
	for name, h := range cases {
		_, err := Inspect(context.Background(), h.opts(fixtureRepo))
		if err == nil || !strings.Contains(err.Error(), "not the expected JSON") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestInspectValidatesOptions(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	cases := []Options{
		{BaseURL: srv.URL, Repo: ""},
		{BaseURL: srv.URL, Repo: "norepo"},
		{BaseURL: srv.URL, Repo: "a/../b"},
		{BaseURL: srv.URL, Repo: fixtureRepo, Revision: "../x"},
		{BaseURL: "ftp://example.com", Repo: fixtureRepo},
	}
	for _, o := range cases {
		if _, err := Inspect(context.Background(), o); err == nil {
			t.Errorf("%+v: expected an error", o)
		}
	}
	if hits != 0 {
		t.Fatalf("invalid options must not reach the network, got %d requests", hits)
	}
}

// countingTransport proves Inspect uses the caller's client.
type countingTransport struct {
	mu sync.Mutex
	n  int
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

func TestInspectUsesTheCallersClient(t *testing.T) {
	h := newHub(t, modelJSON(``), treeJSON(fileEntry("m.gguf", 1, "", 0)))
	tr := &countingTransport{}
	client := &http.Client{Transport: tr}
	opts := h.opts(fixtureRepo)
	opts.Client = client
	if _, err := Inspect(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if tr.n != 2 {
		t.Fatalf("the caller's transport saw %d requests, want 2", tr.n)
	}
	if client.CheckRedirect != nil {
		t.Fatal("the caller's client must not be modified")
	}
}

func TestInspectIgnoresFileOption(t *testing.T) {
	h := newHub(t, modelJSON(``), treeJSON(fileEntry("m.gguf", 1, "", 0)))
	opts := h.opts(fixtureRepo)
	opts.File = "../not-validated-here"
	if _, err := Inspect(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
}

func TestInspectDoesNotDownloadModelData(t *testing.T) {
	h := newHub(t, fixture(t, "model_open.json"), fixture(t, "tree_open.json"))
	if _, err := Inspect(context.Background(), h.opts(fixtureRepo)); err != nil {
		t.Fatal(err)
	}
	for _, p := range h.paths {
		if strings.Contains(p, "/resolve/") {
			t.Fatalf("Inspect must only call the metadata API, it requested %s", p)
		}
	}
}

func TestParseRefAccepted(t *testing.T) {
	cases := []struct {
		in, repo, file string
	}{
		{"unsloth/Qwen3-0.6B-GGUF", "unsloth/Qwen3-0.6B-GGUF", ""},
		{"  unsloth/Qwen3-0.6B-GGUF \n", "unsloth/Qwen3-0.6B-GGUF", ""},
		{"unsloth/Qwen3-0.6B-GGUF/", "unsloth/Qwen3-0.6B-GGUF", ""},
		{"a/b", "a/b", ""},
		{"TheBloke/Llama-2_7B.v2-GGUF", "TheBloke/Llama-2_7B.v2-GGUF", ""},
		{"https://huggingface.co/unsloth/Qwen3-0.6B-GGUF", "unsloth/Qwen3-0.6B-GGUF", ""},
		{"https://huggingface.co/unsloth/Qwen3-0.6B-GGUF/", "unsloth/Qwen3-0.6B-GGUF", ""},
		{" https://huggingface.co/unsloth/Qwen3-0.6B-GGUF ", "unsloth/Qwen3-0.6B-GGUF", ""},
		{"https://www.huggingface.co/a/b", "a/b", ""},
		{"https://HuggingFace.co/a/b", "a/b", ""},
		{"https://huggingface.co/a/b?library=gguf", "a/b", ""},
		{"https://huggingface.co/a/b#usage", "a/b", ""},
		{"https://huggingface.co/a/b/tree/main", "a/b", ""},
		{"https://huggingface.co/a/b/tree/main/", "a/b", ""},
		{"https://huggingface.co/a/b/tree/v1.0", "a/b", ""},
		{"https://huggingface.co/a/b/blob/main/model.gguf", "a/b", "model.gguf"},
		{"https://huggingface.co/a/b/blob/main/model.gguf?download=true", "a/b", "model.gguf"},
		{"https://huggingface.co/a/b/blob/main/model.gguf/", "a/b", "model.gguf"},
		{"https://huggingface.co/a/b/blob/main/Q4_K_M/model-00001-of-00002.gguf", "a/b", "Q4_K_M/model-00001-of-00002.gguf"},
		{"https://huggingface.co/a/b/resolve/main/model.gguf", "a/b", "model.gguf"},
		{"https://huggingface.co/a/b/resolve/0123456789abcdef0123456789abcdef01234567/sub/dir/m.gguf", "a/b", "sub/dir/m.gguf"},
		{"https://huggingface.co/a/b/resolve/main/my%20model.gguf", "a/b", "my model.gguf"},
	}
	for _, c := range cases {
		repo, file, err := ParseRef(c.in)
		if err != nil {
			t.Errorf("%q: unexpected error %v", c.in, err)
			continue
		}
		if repo != c.repo || file != c.file {
			t.Errorf("%q: got (%q, %q), want (%q, %q)", c.in, repo, file, c.repo, c.file)
		}
	}
}

func TestParseRefRejected(t *testing.T) {
	cases := []struct {
		in   string
		hint string // a word the message must contain, "" for any
	}{
		{"", "empty"},
		{"   ", "empty"},
		{"justonename", "user/repo"},
		{"/a/b", "empty part"},
		{"a//b", "empty part"},
		{"a/b/c", "exactly user/repo"},
		{"a/b/blob/main/m.gguf", "exactly user/repo"},
		{"huggingface.co/a/b", ""},
		{"../b", "'..'"},
		{"a/..", "'..'"},
		{"a/.", "'.'"},
		{".hidden/b", ""},
		{"a/b c", ""},
		{"a/b?x=1", ""},
		{"a\\b", "backslash"},
		{"a/b\\c", "backslash"},
		{"a/b\x00", "control"},
		{"a/b\x1b[0m", "control"},
		{"http://huggingface.co/a/b", "https://huggingface.co"},
		{"ftp://huggingface.co/a/b", "https://huggingface.co"},
		{"https://example.com/a/b", "https://huggingface.co"},
		{"https://github.com/a/b", "https://huggingface.co"},
		{"https://huggingface.co.evil.example/a/b", "https://huggingface.co"},
		{"https://evil.example/huggingface.co/a/b", "https://huggingface.co"},
		{"https://hf.co/a/b", "https://huggingface.co"},
		{"https://user" + "@huggingface.co/a/b", "https://huggingface.co"},
		{"https://user:pw" + "@huggingface.co/a/b", "https://huggingface.co"},
		{"https://huggingface.co:8443/a/b", "https://huggingface.co"},
		{"https://huggingface.co./a/b", "https://huggingface.co"},
		{"https://", ""},
		{"https://huggingface.co", "does not name a model"},
		{"https://huggingface.co/", "does not name a model"},
		{"https://huggingface.co/a", "user/repo"},
		{"https://huggingface.co//a/b", "empty part"},
		{"https://huggingface.co/a//b", "empty part"},
		{"https://huggingface.co/../b", "'..'"},
		{"https://huggingface.co/a/b/blob/main/../x.gguf", "'..'"},
		{"https://huggingface.co/a/b/blob/main/sub/../x.gguf", "'..'"},
		{"https://huggingface.co/a/b/blob/main/%2e%2e/x.gguf", "'..'"},
		{"https://huggingface.co/a/b/resolve/main/%2E%2E%2Fx.gguf", ""},
		{"https://huggingface.co/a/b/resolve/../main/x.gguf", "'..'"},
		{"https://huggingface.co/a/b/blob/main/x%5Cy.gguf", "backslash"},
		{"https://huggingface.co/a/b/blob/main/x%00.gguf", "control"},
		{"https://huggingface.co/a/b/blob/main/x%0A.gguf", "control"},
		{"https://huggingface.co/a/b/blob/main", "file link"},
		{"https://huggingface.co/a/b/blob/main/", "file link"},
		{"https://huggingface.co/a/b/blob", "file link"},
		{"https://huggingface.co/a/b/blob//x.gguf", "empty part"},
		{"https://huggingface.co/a/b/blob/-bad/x.gguf", "file link"},
		{"https://huggingface.co/a/b/tree", "/tree/"},
		{"https://huggingface.co/a/b/tree/main/sub", "/tree/"},
		{"https://huggingface.co/a/b/tree/..", "'..'"},
		{"https://huggingface.co/a/b/discussions", "not supported"},
		{"https://huggingface.co/a/b/commits/main", "not supported"},
		{"https://huggingface.co/datasets/a/b", "not a model"},
		{"https://huggingface.co/spaces/a/b", "not a model"},
		{"https://huggingface.co/datasets/a", "not a model"},
		{"https://huggingface.co/Datasets/a", "not a model"},
		{"https://huggingface.co/spaces/a", "not a model"},
		{"https://huggingface.co/docs/hub", "not a model"},
		{"https://huggingface.co/blog/x", "not a model"},
		{"https://huggingface.co/papers/2401", "not a model"},
		{"https://huggingface.co/collections/a", "not a model"},
		{"https://huggingface.co/datasets/a/resolve/main/x.gguf", "not a model"},
		{"datasets/a", "not a model"},
		{"https://huggingface.co/a%2Fb/c", ""},
		{"https://huggingface.co/%zz/b", ""},
	}
	for _, c := range cases {
		repo, file, err := ParseRef(c.in)
		if err == nil {
			t.Errorf("%q: expected an error, got (%q, %q)", c.in, repo, file)
			continue
		}
		if repo != "" || file != "" {
			t.Errorf("%q: values must be empty on error, got (%q, %q)", c.in, repo, file)
		}
		if !strings.HasPrefix(err.Error(), "hf: ") {
			t.Errorf("%q: message %q lacks the package prefix", c.in, err)
		}
		if c.hint != "" && !strings.Contains(err.Error(), c.hint) {
			t.Errorf("%q: message %q lacks %q", c.in, err, c.hint)
		}
	}
}

func TestParseRefResultsPassOptionsValidation(t *testing.T) {
	// Whatever ParseRef accepts must be usable as Options without further checks.
	repo, file, err := ParseRef("https://huggingface.co/a/b/blob/main/sub dir/my model.gguf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (Options{Repo: repo, File: file}).normalized(true); err != nil {
		t.Fatal(err)
	}
}

func TestInspectTruncatedAnswer(t *testing.T) {
	// A body that ends before its announced length is an error, not a panic.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "{")
	}))
	defer srv.Close()
	if _, err := Inspect(context.Background(), Options{BaseURL: srv.URL, Repo: fixtureRepo}); err == nil {
		t.Fatal("expected an error")
	}
}
