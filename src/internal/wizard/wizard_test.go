package wizard

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/drives"
)

const (
	testToken = "test-key-0123456789abcdef"
	testNow   = "2026-11-30T12:00:00Z"
	testTag   = "b100"
	// 4 GiB and a bit: the size a fake model claims to have in the FAT32 tests.
	bigModelSize = int64(5) << 30
)

// fakeHFToken is a recognisable fake access token, built by concatenation so
// that no token-shaped text sits in this file.
var fakeHFToken = "hf_" + "FAKETOKEN0123456789ABCDEF"

func init() {
	// Make progress updates quick enough for the tests to see them.
	progressEvery = 20 * time.Millisecond
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// payload returns n bytes of deterministic data.
func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*7 + i/251) % 256)
	}
	return b
}

type zent struct{ name, data string }

func zipBytes(t *testing.T, ents ...zent) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range ents {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type tent struct {
	name, data, link string
	mode             int64
}

func tarGzBytes(t *testing.T, ents ...tent) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range ents {
		h := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: tar.TypeReg, Size: int64(len(e.data))}
		if e.mode == 0 {
			h.Mode = 0o644
		}
		if e.link != "" {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, e.link, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeAsset is one file of the fake llama.cpp release.
type fakeAsset struct {
	data   []byte
	digest bool // whether the release publishes a SHA-256 for it
	// badDigest publishes a digest that does not match the data.
	badDigest bool
}

// fakeRepoFile is one file of a fake Hugging Face repository.
type fakeRepoFile struct {
	data []byte
	size int64 // when not zero, the size announced instead of len(data)
	sha  string
}

type fakeRepo struct {
	license string
	gated   string // "" for not gated
	files   map[string]fakeRepoFile
	noLic   bool // no LICENSE file in the repository
}

// world is one httptest server that stands in for the GitHub API, the
// raw.githubusercontent host and Hugging Face.
type world struct {
	t      *testing.T
	srv    *httptest.Server
	assets map[string]fakeAsset
	repos  map[string]*fakeRepo
	// licenseText is what /raw/<tag>/LICENSE serves.
	licenseText string

	mu         sync.Mutex
	downloads  map[string]int // archive name -> requests
	licenseGET int
	hfAuth     []string
	ranges     []string // Range headers of model downloads
	releaseGET int
	failModel  bool // answer 500 to model downloads

	stall   atomic.Bool
	started chan struct{}
	once    sync.Once
}

const modelFile = "tiny-q4.gguf"

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, downloads: map[string]int{}, licenseText: "llama.cpp license text\n"}
	win := zipBytes(t, zent{"llama-server.exe", "MZ fake llama server"}, zent{"ggml.dll", "dll"})
	vulkan := zipBytes(t, zent{"llama-server.exe", "MZ fake vulkan llama server"}, zent{"ggml.dll", "dll"})
	cuda := zipBytes(t, zent{"llama-server.exe", "MZ fake cuda llama server"}, zent{"LICENSE", "cuda zip license\n"})
	cudart := zipBytes(t, zent{"cudart64_12.dll", "cudart"})
	linux := tarGzBytes(t,
		tent{name: "llama-" + testTag + "/llama-server", data: "ELF fake server", mode: 0o755},
		tent{name: "llama-" + testTag + "/libggml.so", data: "lib"},
		tent{name: "llama-" + testTag + "/libggml.so.1", link: "libggml.so"},
		tent{name: "llama-" + testTag + "/LICENSE", data: "linux tar license\n"},
	)
	mac := tarGzBytes(t,
		tent{name: "llama-" + testTag + "/llama-server", data: "Mach-O fake server", mode: 0o755},
		tent{name: "llama-" + testTag + "/LICENSE", data: "mac tar license\n"},
	)
	w.assets = map[string]fakeAsset{
		"llama-" + testTag + "-bin-win-cpu-x64.zip":            {data: win, digest: true},
		"llama-" + testTag + "-bin-win-vulkan-x64.zip":         {data: vulkan}, // no digest published
		"llama-" + testTag + "-bin-win-cuda-12.4-x64.zip":      {data: cuda, digest: true},
		"cudart-llama-bin-win-cuda-12.4-x64.zip":               {data: cudart, digest: true},
		"llama-" + testTag + "-bin-ubuntu-x64.tar.gz":          {data: linux, digest: true},
		"llama-" + testTag + "-bin-macos-arm64.tar.gz":         {data: mac, digest: true},
		"llama-" + testTag + "-bin-macos-x64.tar.gz":           {data: mac, digest: true},
		"llama-" + testTag + "-bin-win-cuda-13.1-x64.zip":      {data: cuda, digest: true},
		"cudart-llama-bin-win-cuda-13.1-x64.zip":               {data: cudart, digest: true},
		"llama-" + testTag + "-bin-win-cpu-arm64.zip":          {data: win, digest: true},
		"llama-" + testTag + "-bin-win-vulkan-arm64.zip":       {data: win, digest: true},
		"llama-" + testTag + "-bin-ubuntu-arm64.tar.gz":        {data: linux, digest: true},
		"llama-" + testTag + "-bin-ubuntu-vulkan-arm64.tar.gz": {data: linux, digest: true},
	}
	model := payload(600_000)
	w.repos = map[string]*fakeRepo{
		"acme/tiny-gguf": {license: "apache-2.0", files: map[string]fakeRepoFile{
			modelFile:                   {data: model, sha: sha(model)},
			"sub/other-q8.gguf":         {data: payload(1000), sha: sha(payload(1000))},
			"split-00001-of-00002.gguf": {data: payload(10), sha: sha(payload(10))},
		}},
		"acme/gated-gguf": {license: "llama3.2", gated: "manual", files: map[string]fakeRepoFile{
			"g-q4.gguf": {data: payload(2000), sha: sha(payload(2000))},
		}},
		"acme/nolicense-gguf": {license: "", noLic: true, files: map[string]fakeRepoFile{
			"n-q4.gguf": {data: payload(3000), sha: sha(payload(3000))},
		}},
		"acme/big-gguf": {license: "mit", files: map[string]fakeRepoFile{
			"big-q8.gguf": {size: bigModelSize, sha: strings.Repeat("ab", 32)},
		}},
		"acme/edge-gguf": {license: "mit", files: map[string]fakeRepoFile{
			"e4.gguf": {size: int64(4) << 30, sha: strings.Repeat("cd", 32)},
			"e3.gguf": {size: int64(4)<<30 - 1, sha: strings.Repeat("ef", 32)},
		}},
		"acme/empty-gguf": {license: "mit", files: map[string]fakeRepoFile{}},
	}
	w.started = make(chan struct{})
	w.srv = httptest.NewServer(w)
	t.Cleanup(w.srv.Close)
	return w
}

// arm makes the next model download stall after half of its bytes.
func (w *world) arm() {
	w.mu.Lock()
	w.started = make(chan struct{})
	w.once = sync.Once{}
	w.mu.Unlock()
	w.stall.Store(true)
}

func (w *world) startedCh() chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.started
}

func (w *world) downloadCount(name string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.downloads[name]
}

func (w *world) rangeHeaders() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.ranges...)
}

func (w *world) releaseJSON() []byte {
	type asset struct {
		Name   string `json:"name"`
		Size   int    `json:"size"`
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest,omitempty"`
	}
	var assets []asset
	for name, a := range w.assets {
		d := ""
		switch {
		case a.badDigest:
			d = "sha256:" + strings.Repeat("0", 64)
		case a.digest:
			d = "sha256:" + sha(a.data)
		}
		assets = append(assets, asset{Name: name, Size: len(a.data), URL: w.srv.URL + "/dl/" + name, Digest: d})
	}
	rel := []map[string]any{
		{"tag_name": testTag, "draft": false, "prerelease": true, "published_at": "2026-11-27T10:00:00Z", "assets": assets},
		{"tag_name": "b101", "draft": false, "prerelease": true, "published_at": "2026-11-29T10:00:00Z", "assets": []asset{}},
	}
	b, _ := json.Marshal(rel)
	return b
}

func (w *world) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/repos/ggml-org/llama.cpp/releases":
		w.mu.Lock()
		w.releaseGET++
		w.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(w.releaseJSON())
	case strings.HasPrefix(p, "/dl/"):
		name := strings.TrimPrefix(p, "/dl/")
		a, ok := w.assets[name]
		if !ok {
			http.NotFound(rw, r)
			return
		}
		w.mu.Lock()
		w.downloads[name]++
		w.mu.Unlock()
		http.ServeContent(rw, r, name, time.Time{}, bytes.NewReader(a.data))
	case strings.HasPrefix(p, "/raw/"):
		w.mu.Lock()
		w.licenseGET++
		w.mu.Unlock()
		if p != "/raw/"+testTag+"/LICENSE" {
			http.NotFound(rw, r)
			return
		}
		_, _ = rw.Write([]byte(w.licenseText))
	case strings.HasPrefix(p, "/api/models/"):
		w.serveAPI(rw, r, strings.TrimPrefix(p, "/api/models/"))
	default:
		w.serveResolve(rw, r, strings.Trim(p, "/"))
	}
}

func (w *world) serveAPI(rw http.ResponseWriter, r *http.Request, rest string) {
	w.mu.Lock()
	w.hfAuth = append(w.hfAuth, r.Header.Get("Authorization"))
	w.mu.Unlock()
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		http.NotFound(rw, r)
		return
	}
	repo, ok := w.repos[parts[0]+"/"+parts[1]]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	if len(parts) == 2 {
		card := map[string]any{"license": repo.license}
		if repo.license == "" {
			card = map[string]any{}
		}
		meta := map[string]any{"id": parts[0] + "/" + parts[1], "private": false, "cardData": card}
		if repo.gated != "" {
			meta["gated"] = repo.gated
		} else {
			meta["gated"] = false
		}
		_ = json.NewEncoder(rw).Encode(meta)
		return
	}
	if len(parts) == 4 && parts[2] == "tree" {
		entries := []map[string]any{{"type": "file", "path": "README.md", "size": 10}}
		for name, f := range repo.files {
			size := int64(len(f.data))
			if f.size != 0 {
				size = f.size
			}
			entries = append(entries, map[string]any{"type": "file", "path": name, "size": size,
				"lfs": map[string]any{"oid": f.sha, "size": size}})
		}
		_ = json.NewEncoder(rw).Encode(entries)
		return
	}
	http.NotFound(rw, r)
}

func (w *world) serveResolve(rw http.ResponseWriter, r *http.Request, p string) {
	parts := strings.Split(p, "/")
	if len(parts) < 5 || parts[2] != "resolve" {
		http.NotFound(rw, r)
		return
	}
	repo, ok := w.repos[parts[0]+"/"+parts[1]]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	w.mu.Lock()
	w.hfAuth = append(w.hfAuth, r.Header.Get("Authorization"))
	w.mu.Unlock()
	file := strings.Join(parts[4:], "/")
	if file == "LICENSE" {
		if repo.noLic {
			http.NotFound(rw, r)
			return
		}
		_, _ = rw.Write([]byte("model license of " + parts[0] + "/" + parts[1] + "\n"))
		return
	}
	f, ok := repo.files[file]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	w.mu.Lock()
	fail := w.failModel
	w.ranges = append(w.ranges, r.Header.Get("Range"))
	w.mu.Unlock()
	if fail {
		http.Error(rw, "boom", http.StatusInternalServerError)
		return
	}
	if w.stall.Load() && r.Header.Get("Range") == "" {
		rw.Header().Set("Content-Length", strconv.Itoa(len(f.data)))
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write(f.data[:len(f.data)/2])
		if fl, ok := rw.(http.Flusher); ok {
			fl.Flush()
		}
		w.mu.Lock()
		ch := w.started
		w.mu.Unlock()
		w.once.Do(func() { close(ch) })
		<-r.Context().Done()
		return
	}
	http.ServeContent(rw, r, file, time.Time{}, bytes.NewReader(f.data))
}

// syncBuffer is a bytes.Buffer that is safe to use from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// harness runs the wizard handler on a real loopback listener, against a world.
type harness struct {
	t     *testing.T
	w     *world
	ts    *httptest.Server
	app   *app
	port  int
	base  string // a temporary folder holding everything the test makes
	stick string // the destination folder
	exe   string // the program folder of the fake wizard
	log   *syncBuffer
	// fsName and free are what the fake Describe reports.
	fsName string
	free   uint64
}

func newHarness(t *testing.T, mutate func(*Options)) *harness {
	t.Helper()
	return newHarnessWorld(t, newWorld(t), mutate)
}

func newHarnessWorld(t *testing.T, w *world, mutate func(*Options)) *harness {
	t.Helper()
	base := t.TempDir()
	h := &harness{t: t, w: w, base: base, log: &syncBuffer{}, fsName: "exFAT", free: 64 << 30}
	h.stick = filepath.Join(base, "stick")
	h.exe = filepath.Join(base, "dist", hostSystem().dir())
	for _, d := range []string{h.stick, h.exe, filepath.Join(base, "sysroot")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	o := Options{
		Token:       testToken,
		Log:         h.log,
		OpenBrowser: func(string) error { return nil },
		ExeDir:      h.exe,
		SystemRoot:  filepath.Join(base, "sysroot"),
		Drives:      func() ([]drives.Drive, error) { return nil, nil },
		Describe: func(p string) (drives.Info, error) {
			return drives.Info{Path: p, FileSystem: h.fsName, SizeBytes: 128 << 30, FreeBytes: h.free, Exists: true}, nil
		},
		LicenseBase:   w.srv.URL + "/raw/",
		VCRuntimeFrom: h.makeVCDir(),
	}
	o.Releases.BaseURL = w.srv.URL
	o.HF.BaseURL = w.srv.URL
	o.Now = func() time.Time {
		tm, _ := time.Parse(time.RFC3339, testNow)
		return tm
	}
	if mutate != nil {
		mutate(&o)
	}
	o, err := o.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	h.ts = httptest.NewUnstartedServer(nil)
	h.port = h.ts.Listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithCancel(context.Background())
	h.app = newApp(ctx, o, h.port)
	h.ts.Config.Handler = h.app.handler()
	h.ts.Start()
	t.Cleanup(func() {
		cancel()
		h.app.waitJobs(10 * time.Second)
		h.ts.Close()
	})
	return h
}

// fakePEDLL returns fake DLL content with a minimal real PE header of the
// given machine type (0x8664 amd64, 0xAA64 arm64).
func fakePEDLL(machine uint16) []byte {
	h := make([]byte, 0x58)
	copy(h, "MZ")
	h[0x3C] = 0x40
	copy(h[0x40:], "PE\x00\x00")
	h[0x44], h[0x45] = byte(machine), byte(machine>>8)
	return append(h, bytes.Repeat([]byte{1}, 12<<10)...)
}

// makeVCDir creates a folder with the three fake Visual C++ DLLs built for amd64.
func (h *harness) makeVCDir() string { return h.makeVCDirFor("vcdlls", 0x8664) }

// makeVCDirFor creates a folder with the three fake Visual C++ DLLs built for
// the given machine type.
func (h *harness) makeVCDirFor(name string, machine uint16) string {
	dir := filepath.Join(h.base, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	for _, name := range []string{"vcruntime140.dll", "vcruntime140_1.dll", "msvcp140.dll"} {
		data := fakePEDLL(machine)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
	return dir
}

// putLauncher creates a fake llm-run program for a system.
func (h *harness) putLauncher(s system) string {
	dir := filepath.Join(h.base, "dist", s.dir())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	p := filepath.Join(dir, s.exeName())
	if err := os.WriteFile(p, []byte("launcher for "+s.dir()), 0o755); err != nil {
		h.t.Fatal(err)
	}
	return p
}

type reqSpec struct {
	method, path, body, contentType, host, origin string
	token                                         *string // nil means the right token
	header                                        map[string]string
}

func (h *harness) do(s reqSpec) (int, string, http.Header) {
	h.t.Helper()
	if s.method == "" {
		s.method = http.MethodGet
	}
	var body io.Reader
	if s.body != "" {
		body = strings.NewReader(s.body)
	}
	req, err := http.NewRequest(s.method, h.ts.URL+s.path, body)
	if err != nil {
		h.t.Fatal(err)
	}
	if s.contentType != "" {
		req.Header.Set("Content-Type", s.contentType)
	}
	if s.host != "" {
		req.Host = s.host
	}
	if s.origin != "" {
		req.Header.Set("Origin", s.origin)
	}
	switch {
	case s.token == nil:
		req.Header.Set(tokenHeader, testToken)
	case *s.token != "":
		req.Header.Set(tokenHeader, *s.token)
	}
	for k, v := range s.header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", s.method, s.path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func (h *harness) get(path string, v any) int {
	h.t.Helper()
	code, body, _ := h.do(reqSpec{path: path})
	if v != nil && code == http.StatusOK {
		if err := json.Unmarshal([]byte(body), v); err != nil {
			h.t.Fatalf("GET %s: bad JSON %q: %v", path, body, err)
		}
	}
	return code
}

// post sends a JSON body and decodes the answer into v on success, or returns
// the error message on failure.
func (h *harness) post(path string, in any, v any) (int, string) {
	h.t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		h.t.Fatal(err)
	}
	code, body, _ := h.do(reqSpec{method: http.MethodPost, path: path, body: string(b), contentType: "application/json"})
	if code == http.StatusOK {
		if v != nil {
			if err := json.Unmarshal([]byte(body), v); err != nil {
				h.t.Fatalf("POST %s: bad JSON %q: %v", path, body, err)
			}
		}
		return code, ""
	}
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil || e.Error == "" {
		h.t.Fatalf("POST %s: status %d without an error message: %q", path, code, body)
	}
	return code, e.Error
}

// loadReleases makes the wizard list the releases, like the page does.
func (h *harness) loadReleases() {
	h.t.Helper()
	var out struct {
		Releases    []releaseJSON `json:"releases"`
		Recommended string        `json:"recommended"`
	}
	if code := h.get("/api/releases", &out); code != http.StatusOK {
		h.t.Fatalf("GET /api/releases: %d", code)
	}
}

// request is a valid plan request for the fake world.
func (h *harness) request() planRequest {
	return planRequest{
		Dest:    h.stick,
		Tag:     testTag,
		Targets: []string{"windows-amd64-cpu"},
		Models:  []modelRequest{{Kind: "hf", Repo: "acme/tiny-gguf", File: modelFile}},
	}
}

func (h *harness) plan(req planRequest) planResponse {
	h.t.Helper()
	var out planResponse
	if code, msg := h.post("/api/plan", req, &out); code != http.StatusOK {
		h.t.Fatalf("POST /api/plan: %d %s", code, msg)
	}
	return out
}

func joinErrors(p planResponse) string { return strings.Join(p.Errors, " | ") }

func containsAny(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestTokenRequired(t *testing.T) {
	h := newHarness(t, nil)
	empty, wrong := "", "not-the-key-at-all-0000"
	for _, path := range []string{"/api/info", "/api/drives", "/api/releases", "/api/targets?tag=b100", "/api/job?id=x", "/api/nothing"} {
		for name, tok := range map[string]*string{"missing": &empty, "wrong": &wrong} {
			code, body, _ := h.do(reqSpec{path: path, token: tok})
			if code != http.StatusForbidden {
				t.Errorf("GET %s with a %s key: status %d, want 403", path, name, code)
			}
			var e struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal([]byte(body), &e); err != nil || e.Error == "" {
				t.Errorf("GET %s with a %s key: body %q is not an error object", path, name, body)
			}
		}
	}
	for _, path := range []string{"/api/folder", "/api/model/inspect", "/api/plan", "/api/build", "/api/cancel"} {
		code, _, _ := h.do(reqSpec{method: http.MethodPost, path: path, body: "{}", contentType: "application/json", token: &empty})
		if code != http.StatusForbidden {
			t.Errorf("POST %s without a key: status %d, want 403", path, code)
		}
	}
	if code, _, _ := h.do(reqSpec{path: "/api/info"}); code != http.StatusOK {
		t.Errorf("GET /api/info with the right key: status %d", code)
	}
	// The page and its files do not need the key: the key is in the address fragment.
	for _, path := range []string{"/", "/app.js", "/style.css"} {
		if code, _, _ := h.do(reqSpec{path: path, token: &empty}); code != http.StatusOK {
			t.Errorf("GET %s without a key: status %d, want 200", path, code)
		}
	}
	// A wrong key never builds anything.
	if h.app.running != nil || len(h.app.jobs) != 0 {
		t.Error("a request with a wrong key started a build")
	}
}

func TestGuardHostAndOrigin(t *testing.T) {
	h := newHarness(t, nil)
	port := strconv.Itoa(h.port)
	cases := []struct {
		name         string
		host, origin string
		want         int
	}{
		{"own address", "", "", 200},
		{"localhost", "localhost:" + port, "", 200},
		{"other host", "evil.example:" + port, "", 403},
		{"rebinding host without port", "127.0.0.1", "", 403},
		{"own origin", "", "http://127.0.0.1:" + port, 200},
		{"localhost origin", "", "http://localhost:" + port, 200},
		{"other origin", "", "http://evil.example", 403},
		{"other port origin", "", "http://127.0.0.1:1", 403},
		{"https origin", "", "https://127.0.0.1:" + port, 403},
		{"null origin", "", "null", 403},
	}
	for _, c := range cases {
		for _, path := range []string{"/api/info", "/"} {
			code, body, _ := h.do(reqSpec{path: path, host: c.host, origin: c.origin})
			if code != c.want {
				t.Errorf("%s, GET %s: status %d, want %d (%s)", c.name, path, code, c.want, body)
			}
		}
	}
	// A cross-site form post must not reach a handler, even with the key.
	code, _, _ := h.do(reqSpec{method: http.MethodPost, path: "/api/cancel", body: `{"job":"x"}`, contentType: "application/json", origin: "http://evil.example"})
	if code != http.StatusForbidden {
		t.Errorf("POST from another origin: status %d, want 403", code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := newHarness(t, nil)
	empty := ""
	for _, spec := range []reqSpec{
		{path: "/"}, {path: "/app.js"}, {path: "/style.css"}, {path: "/api/info"},
		{path: "/api/info", token: &empty}, // an error answer carries them too
		{path: "/api/info", host: "evil.example:1"},
	} {
		_, _, hdr := h.do(spec)
		csp := hdr.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "font-src 'self'", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%+v: CSP %q lacks %q", spec, csp, want)
			}
		}
		if strings.Contains(csp, "unsafe") || strings.Contains(csp, "http") {
			t.Errorf("CSP %q is too permissive", csp)
		}
		for k, v := range map[string]string{
			"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
		} {
			if hdr.Get(k) != v {
				t.Errorf("%+v: %s = %q, want %q", spec, k, hdr.Get(k), v)
			}
		}
	}
}

func TestStaticFilesAreServedFromTheEmbeddedCopy(t *testing.T) {
	h := newHarness(t, nil)
	for path, ct := range map[string]string{"/": "text/html", "/app.js": "text/javascript", "/style.css": "text/css"} {
		name := strings.TrimPrefix(path, "/")
		if name == "" {
			name = "index.html"
		}
		want, err := assets.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		code, body, hdr := h.do(reqSpec{path: path})
		if code != 200 || body != string(want) {
			t.Errorf("GET %s: status %d, body differs from the embedded file", path, code)
		}
		if !strings.HasPrefix(hdr.Get("Content-Type"), ct) {
			t.Errorf("GET %s: Content-Type %q, want %s", path, hdr.Get("Content-Type"), ct)
		}
	}
	// Nothing outside the three files is served.
	for _, path := range []string{"/embed.go", "/../wizard.go", "/index.html", "/plan.go"} {
		if code, _, _ := h.do(reqSpec{path: path}); code == 200 {
			t.Errorf("GET %s answered 200", path)
		}
	}
}

func TestFontsAreServedFromThePage(t *testing.T) {
	h := newHarness(t, nil)
	_, css, _ := h.do(reqSpec{path: "/style.css"})
	for _, p := range []string{"/fonts/manrope-latin.woff2", "/fonts/manrope-latin-ext.woff2"} {
		code, body, hdr := h.do(reqSpec{path: p})
		if code != 200 || !strings.HasPrefix(body, "wOF2") || hdr.Get("Content-Type") != "font/woff2" {
			t.Errorf("GET %s: status %d, type %q, magic %q", p, code, hdr.Get("Content-Type"), body[:min(4, len(body))])
		}
		if !strings.Contains(css, `url("`+p+`")`) {
			t.Errorf("style.css does not load %s", p)
		}
		if code, _, _ := h.do(reqSpec{path: p, host: "evil.example:1"}); code != http.StatusForbidden {
			t.Errorf("GET %s with a foreign Host: status %d, want 403", p, code)
		}
	}
	if code, _, _ := h.do(reqSpec{path: "/fonts/other.woff2"}); code == 200 {
		t.Error("an unknown font path answered 200")
	}
}

func TestRequestBodyRules(t *testing.T) {
	h := newHarness(t, nil)
	post := func(body, ct string) (int, string) {
		code, out, _ := h.do(reqSpec{method: http.MethodPost, path: "/api/folder", body: body, contentType: ct})
		return code, out
	}
	if code, _ := post(`{"path":"x"}`, "text/plain"); code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: status %d, want 415", code)
	}
	if code, _ := post(`{"path":"x"}`, ""); code != http.StatusUnsupportedMediaType {
		t.Errorf("no Content-Type: status %d, want 415", code)
	}
	if code, body := post(`{"path":"x","extra":1}`, "application/json"); code != http.StatusBadRequest || !strings.Contains(body, "extra") {
		t.Errorf("unknown field: status %d body %s, want 400 naming the field", code, body)
	}
	if code, _ := post(`{"path":"x"} {"path":"y"}`, "application/json"); code != http.StatusBadRequest {
		t.Errorf("trailing data: status %d, want 400", code)
	}
	if code, _ := post(`not json`, "application/json"); code != http.StatusBadRequest {
		t.Errorf("bad JSON: status %d, want 400", code)
	}
	if code, _ := post(`{"path":"x"}`, "application/json; charset=utf-8"); code == http.StatusUnsupportedMediaType {
		t.Errorf("a charset parameter must be accepted: status %d", code)
	}
	big := `{"path":"` + strings.Repeat("a", 70<<10) + `"}`
	if code, body := post(big, "application/json"); code != http.StatusRequestEntityTooLarge || !strings.Contains(body, "64 KiB") {
		t.Errorf("a 70 KiB body: status %d body %.80s, want 413 naming the limit", code, body)
	}
	// Every POST endpoint applies the same rules.
	for _, path := range []string{"/api/model/inspect", "/api/plan", "/api/build", "/api/cancel"} {
		code, _, _ := h.do(reqSpec{method: http.MethodPost, path: path, body: `{"nope":1}`, contentType: "application/json"})
		if code != http.StatusBadRequest {
			t.Errorf("POST %s with an unknown field: status %d, want 400", path, code)
		}
		code, _, _ = h.do(reqSpec{method: http.MethodPost, path: path, body: big, contentType: "application/json"})
		if code != http.StatusRequestEntityTooLarge {
			t.Errorf("POST %s with a huge body: status %d, want 413", path, code)
		}
	}
	// A wrong method is refused.
	if code, _, _ := h.do(reqSpec{method: http.MethodPost, path: "/api/info", body: "{}", contentType: "application/json"}); code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/info: status %d, want 405", code)
	}
}

func TestInfo(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	h := newHarness(t, nil)
	h.putLauncher(system{"windows", "amd64"})
	h.putLauncher(system{"windows", "arm64"})
	h.putLauncher(system{"linux", "arm64"})
	h.putLauncher(system{"macos", "arm64"})
	var info infoResponse
	if code := h.get("/api/info", &info); code != 200 {
		t.Fatalf("status %d", code)
	}
	if info.OS != hostSystem().os || info.Arch != hostSystem().arch || info.HFToken {
		t.Errorf("info = %+v", info)
	}
	want := map[string]bool{"windows/amd64": true, "windows/arm64": true, "linux/amd64": false, "linux/arm64": true, "macos/amd64": false, "macos/arm64": true}
	if len(info.Launchers) != len(want) {
		t.Fatalf("launchers = %+v", info.Launchers)
	}
	for _, l := range info.Launchers {
		// The host launcher exists only when the host is the system we created it for.
		key := l.OS + "/" + l.Arch
		if w, ok := want[key]; !ok || w != l.Found {
			t.Errorf("launcher %s: found %v, want %v", key, l.Found, w)
		}
	}

	t.Setenv("HF_TOKEN", fakeHFToken)
	code, body, _ := h.do(reqSpec{path: "/api/info"})
	if code != 200 || !strings.Contains(body, `"hfToken":true`) {
		t.Errorf("with HF_TOKEN set: %d %s", code, body)
	}
	if strings.Contains(body, fakeHFToken) {
		t.Error("/api/info echoed the access token")
	}
}

func TestFindLauncherLayouts(t *testing.T) {
	h := newHarness(t, nil)
	host := hostSystem()
	// Next to the wizard.
	if _, ok := h.app.findLauncher(host); ok {
		t.Fatal("found a launcher before any was created")
	}
	if err := os.WriteFile(filepath.Join(h.exe, host.exeName()), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, ok := h.app.findLauncher(host); !ok || filepath.Base(p) != host.exeName() {
		t.Errorf("host launcher next to the wizard: %q %v", p, ok)
	}
	// A folder is not a launcher.
	other := system{"linux", "amd64"}
	if host == other {
		other = system{"linux", "arm64"}
	}
	if err := os.MkdirAll(filepath.Join(h.base, "dist", other.dir(), other.exeName()), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.app.findLauncher(other); ok {
		t.Error("a folder named like the launcher was accepted")
	}
	// With no ExeDir nothing is found.
	h.app.o.ExeDir = ""
	if _, ok := h.app.findLauncher(host); ok {
		t.Error("found a launcher without a program folder")
	}
}

func TestDrives(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Drives = func() ([]drives.Drive, error) {
			return []drives.Drive{
				{Path: "E:\\", Label: "USB", FileSystem: "exFAT", SizeBytes: 64 << 30, FreeBytes: 60 << 30, Removable: true},
				{Path: "F:\\", Label: "OLD", FileSystem: "FAT32", SizeBytes: 8 << 30, FreeBytes: 100 << 20, Removable: true},
				{Path: "D:\\", FileSystem: "NTFS", SizeBytes: 500 << 30, FreeBytes: 300 << 30},
				{Path: "C:\\", FileSystem: "NTFS", SizeBytes: 500 << 30, FreeBytes: 300 << 30, System: true},
				{Path: "G:\\", FileSystem: "weirdfs", SizeBytes: 1 << 40, FreeBytes: 1 << 39, Removable: true},
			}, nil
		}
	})
	var out struct {
		Drives []driveJSON `json:"drives"`
	}
	if code := h.get("/api/drives", &out); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(out.Drives) != 5 {
		t.Fatalf("drives = %+v", out.Drives)
	}
	byPath := map[string]driveJSON{}
	for _, d := range out.Drives {
		if d.Warnings == nil {
			t.Errorf("%s: warnings must be a list, not null", d.Path)
		}
		byPath[d.Path] = d
	}
	usb := byPath["E:\\"]
	if usb.Label != "USB" || usb.FileSystem != "exFAT" || usb.Size != 64<<30 || usb.Free != 60<<30 || !usb.Removable || usb.System || len(usb.Warnings) != 0 {
		t.Errorf("USB drive = %+v", usb)
	}
	if w := byPath["F:\\"].Warnings; !containsAny(w, "FAT32") || !containsAny(w, "Less than 1 GiB") {
		t.Errorf("FAT32 drive warnings = %v", w)
	}
	if w := byPath["D:\\"].Warnings; !containsAny(w, "fixed disk") {
		t.Errorf("fixed drive warnings = %v", w)
	}
	if w := byPath["C:\\"].Warnings; !containsAny(w, "operating system") || !byPath["C:\\"].System {
		t.Errorf("system drive warnings = %v", w)
	}
	if w := byPath["G:\\"].Warnings; !containsAny(w, "does not recognise") || !containsAny(w, "weirdfs") {
		t.Errorf("unknown file system warnings = %v", w)
	}

	// An error from the system is an error answer a beginner can act on.
	h2 := newHarness(t, func(o *Options) {
		o.Drives = func() ([]drives.Drive, error) { return nil, fmt.Errorf("powershell is not available") }
	})
	code, body, _ := h2.do(reqSpec{path: "/api/drives"})
	if code != http.StatusInternalServerError || !strings.Contains(body, "Type the folder") {
		t.Errorf("drive listing error: %d %s", code, body)
	}
}

func TestFolder(t *testing.T) {
	h := newHarness(t, nil)
	h.fsName = "FAT32"
	h.free = 50 << 20
	var out folderResponse
	if code, msg := h.post("/api/folder", folderRequest{Path: h.stick}, &out); code != 200 {
		t.Fatalf("%d %s", code, msg)
	}
	if !out.Exists || out.Path != h.stick || out.FileSystem != "FAT32" || out.Size != 128<<30 || out.Free != 50<<20 {
		t.Errorf("folder = %+v", out)
	}
	if !containsAny(out.Warnings, "FAT32") || !containsAny(out.Warnings, "Less than 1 GiB") {
		t.Errorf("warnings = %v", out.Warnings)
	}

	// A folder that does not exist yet is described, not refused.
	missing := filepath.Join(h.base, "nothing-here")
	out = folderResponse{}
	if code, msg := h.post("/api/folder", folderRequest{Path: missing}, &out); code != 200 {
		t.Fatalf("%d %s", code, msg)
	}
	if out.Exists || len(out.Warnings) == 0 || out.Warnings == nil {
		t.Errorf("missing folder = %+v", out)
	}

	// Things that must be refused.
	file := filepath.Join(h.base, "a-file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	sep := string(os.PathSeparator)
	if err := os.MkdirAll(filepath.Join(h.exe, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"empty":          "",
		"relative":       "some" + sep + "folder",
		"dot":            ".",
		"dotdot":         h.stick + sep + ".." + sep + "stick",
		"dotdot slashes": h.stick + "/../stick",
		"a file":         file,
		"unc":            `\\server\share\folder`,
		"unc slashes":    "//server/share/folder",
		"device":         `\\?\C:\x`,
		"control":        h.stick + "\x00evil",
		"system root":    h.app.o.SystemRoot,
		"program folder": h.exe,
		"in the program": filepath.Join(h.exe, "sub"),
	} {
		code, msg := h.post("/api/folder", folderRequest{Path: p}, nil)
		if code != http.StatusBadRequest || msg == "" {
			t.Errorf("%s: status %d (%q), want 400 with a message", name, code, msg)
		}
	}
}

func TestReleasesAndTargets(t *testing.T) {
	h := newHarness(t, nil)
	// Targets need a release the page listed first.
	if code, _, _ := h.do(reqSpec{path: "/api/targets?tag=" + testTag}); code != http.StatusBadRequest {
		t.Errorf("targets before releases: status %d, want 400", code)
	}
	var rel struct {
		Releases    []releaseJSON `json:"releases"`
		Recommended string        `json:"recommended"`
		Aged        bool          `json:"recommendedAged"`
	}
	if code := h.get("/api/releases", &rel); code != 200 {
		t.Fatalf("status %d", code)
	}
	// b101 has no assets, so it is not offered.
	if len(rel.Releases) != 1 || rel.Releases[0].Tag != testTag || !rel.Releases[0].Prerelease || rel.Releases[0].Published != "2026-11-27T10:00:00Z" {
		t.Fatalf("releases = %+v", rel.Releases)
	}
	if rel.Recommended != testTag {
		t.Errorf("recommended = %q", rel.Recommended)
	}
	if !rel.Aged {
		t.Errorf("recommendedAged = false for a release three days old")
	}

	var tg struct {
		Targets []targetJSON `json:"targets"`
	}
	if code := h.get("/api/targets?tag="+testTag, &tg); code != 200 {
		t.Fatalf("status %d", code)
	}
	byID := map[string]targetJSON{}
	for _, x := range tg.Targets {
		byID[x.ID] = x
		if x.Extra == nil || x.Label == "" || x.Note == "" {
			t.Errorf("target %s is incomplete: %+v", x.ID, x)
		}
	}
	cpu := byID["windows-amd64-cpu"]
	win := h.w.assets["llama-"+testTag+"-bin-win-cpu-x64.zip"]
	if cpu.OS != "windows" || cpu.Arch != "amd64" || cpu.Backend != "cpu" || cpu.Archive != "llama-"+testTag+"-bin-win-cpu-x64.zip" || cpu.Size != int64(len(win.data)) || !cpu.Verified {
		t.Errorf("windows cpu = %+v", cpu)
	}
	if v := byID["windows-amd64-vulkan"]; v.Verified {
		t.Errorf("a target without a published digest is reported as verified: %+v", v)
	}
	cuda := byID["windows-amd64-cuda-12.4"]
	cudart := h.w.assets["cudart-llama-bin-win-cuda-12.4-x64.zip"]
	cudaMain := h.w.assets["llama-"+testTag+"-bin-win-cuda-12.4-x64.zip"]
	if len(cuda.Extra) != 1 || cuda.Size != int64(len(cudart.data)+len(cudaMain.data)) {
		t.Errorf("cuda target = %+v", cuda)
	}
	if byID["macos-arm64-cpu"].OS != "macos" || byID["linux-amd64-cpu"].Backend != "cpu" {
		t.Errorf("targets = %+v", tg.Targets)
	}

	// Bad tags.
	for _, tag := range []string{"", "b999", "../x", "b100%00"} {
		if code, _, _ := h.do(reqSpec{path: "/api/targets?tag=" + tag}); code != http.StatusBadRequest {
			t.Errorf("tag %q: status %d, want 400", tag, code)
		}
	}
}

func TestReleasesFailure(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Reset", "1")
			http.Error(w, "limited", http.StatusForbidden)
		}))
		t.Cleanup(down.Close)
		o.Releases.BaseURL = down.URL
	})
	code, body, _ := h.do(reqSpec{path: "/api/releases"})
	if code != http.StatusBadGateway || !strings.Contains(body, "limiting") {
		t.Errorf("rate limit: %d %s", code, body)
	}
}

func TestInspect(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	h := newHarness(t, nil)
	var out inspectResponse
	if code, msg := h.post("/api/model/inspect", inspectRequest{Ref: "https://huggingface.co/acme/tiny-gguf"}, &out); code != 200 {
		t.Fatalf("%d %s", code, msg)
	}
	if out.Repo != "acme/tiny-gguf" || out.License != "apache-2.0" || out.Gated || out.SelectedFile != "" {
		t.Errorf("inspect = %+v", out)
	}
	files := map[string]repoFileJSON{}
	for _, f := range out.Files {
		files[f.Path] = f
	}
	model := h.w.repos["acme/tiny-gguf"].files[modelFile]
	if f := files[modelFile]; f.Size != int64(len(model.data)) || f.SHA256 != model.sha || f.Split {
		t.Errorf("model file = %+v", f)
	}
	if !files["split-00001-of-00002.gguf"].Split || len(files) != 3 {
		t.Errorf("files = %+v", files)
	}

	// A link that names one file selects it; a short form works too.
	out = inspectResponse{}
	h.post("/api/model/inspect", inspectRequest{Ref: "https://huggingface.co/acme/tiny-gguf/blob/main/" + modelFile}, &out)
	if out.SelectedFile != modelFile {
		t.Errorf("selectedFile = %q", out.SelectedFile)
	}
	out = inspectResponse{}
	h.post("/api/model/inspect", inspectRequest{Ref: "acme/gated-gguf"}, &out)
	if !out.Gated || out.License != "llama3.2" {
		t.Errorf("gated repo = %+v", out)
	}

	for name, c := range map[string]struct {
		ref    string
		status int
	}{
		"empty":      {"", 400},
		"not hf":     {"https://example.com/acme/tiny-gguf", 400},
		"one word":   {"tiny", 400},
		"traversal":  {"acme/../x", 400},
		"no gguf":    {"acme/empty-gguf", 422},
		"not found":  {"acme/missing-repo", 502},
		"backslash":  {`acme\tiny`, 400},
		"query link": {"https://huggingface.co/acme/tiny-gguf?x=1", 200},
	} {
		code, msg := h.post("/api/model/inspect", inspectRequest{Ref: c.ref}, nil)
		if code != c.status {
			t.Errorf("%s: status %d (%s), want %d", name, code, msg, c.status)
		}
		if code != 200 && (msg == "" || strings.HasPrefix(msg, "hf:")) {
			t.Errorf("%s: unhelpful message %q", name, msg)
		}
	}
}

func TestTokenOnlyFromEnvironmentAndNeverEchoed(t *testing.T) {
	// A token placed in the options is ignored.
	t.Setenv("HF_TOKEN", "")
	h := newHarness(t, func(o *Options) { o.HF.Token = "hf_" + "FROMOPTIONS000000000000" })
	h.post("/api/model/inspect", inspectRequest{Ref: "acme/tiny-gguf"}, nil)
	for _, a := range h.w.hfAuth {
		if a != "" {
			t.Errorf("a token from the options was sent: %q", a)
		}
	}

	// The token in the environment is sent, and only there.
	t.Setenv("HF_TOKEN", fakeHFToken)
	h.post("/api/model/inspect", inspectRequest{Ref: "acme/tiny-gguf"}, nil)
	if last := h.w.hfAuth[len(h.w.hfAuth)-1]; last != "Bearer "+fakeHFToken {
		t.Errorf("Authorization = %q", last)
	}

	// Whatever an error says, the token is removed.
	msg := h.app.say(fmt.Errorf("hf: request to https://x/?t=%s failed", fakeHFToken))
	if strings.Contains(msg, fakeHFToken) || !strings.Contains(msg, "[redacted]") || strings.HasPrefix(msg, "hf:") {
		t.Errorf("say() = %q", msg)
	}
}

// startRun starts Run on a loopback listener and returns what the tests need.
type runningWizard struct {
	url    string // the start-up address, with its fragment
	base   string // the address without the fragment
	launch string // the one-time key of the address
	token  string // the session key, got in exchange for launch
	cancel context.CancelFunc
	done   chan error
	log    *syncBuffer
}

func startRun(t *testing.T, mutate func(*Options)) *runningWizard {
	t.Helper()
	rw := &runningWizard{done: make(chan error, 1), log: &syncBuffer{}}
	opened := make(chan string, 1)
	o := Options{
		Log:         rw.log,
		OpenBrowser: func(u string) error { opened <- u; return nil },
		ExeDir:      t.TempDir(),
		Drives:      func() ([]drives.Drive, error) { return nil, nil },
	}
	if mutate != nil {
		mutate(&o)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rw.cancel = cancel
	t.Cleanup(cancel)
	go func() { rw.done <- Run(ctx, o) }()
	select {
	case rw.url = <-opened:
	case err := <-rw.done:
		t.Fatalf("Run returned early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not open the browser")
	}
	base, frag, ok := strings.Cut(rw.url, "#k=")
	if !ok {
		t.Fatalf("the start-up address %q has no #k= fragment", rw.url)
	}
	rw.base, rw.launch = base, frag
	rw.token = rw.exchange(t, frag)
	return rw
}

// exchange does what the page does: it trades the launch key of the address
// for the session key.
func (rw *runningWizard) exchange(t *testing.T, launch string) string {
	t.Helper()
	code, token := rw.session(launch)
	if code != http.StatusOK {
		t.Fatalf("POST /api/session = %d", code)
	}
	return token
}

// session calls POST /api/session with a launch key and returns the status and
// the token of the answer, "" when there is none.
func (rw *runningWizard) session(launch string) (int, string) {
	req, _ := http.NewRequest("POST", rw.base+"api/session", nil)
	req.Header.Set(launchHeader, launch)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	var body struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.Token
}

func (rw *runningWizard) stop(t *testing.T) error {
	t.Helper()
	rw.cancel()
	select {
	case err := <-rw.done:
		return err
	case <-time.After(40 * time.Second):
		t.Fatal("Run did not stop")
		return nil
	}
}

func TestRunServesAndStops(t *testing.T) {
	rw := startRun(t, nil)
	if !strings.HasPrefix(rw.url, "http://127.0.0.1:") || len(rw.token) != 32 || len(rw.launch) != 32 {
		t.Errorf("start-up address = %q", rw.url)
	}
	// The address (console, browser arguments) never carries the session key.
	if rw.launch == rw.token || strings.Contains(rw.url, rw.token) || strings.Contains(rw.log.String(), rw.token) {
		t.Errorf("the session key %q is in the start-up address or the log: %q / %q", rw.token, rw.url, rw.log.String())
	}
	if !strings.Contains(rw.log.String(), rw.url) {
		t.Errorf("the log %q does not show the address", rw.log.String())
	}
	req, _ := http.NewRequest("GET", rw.base+"api/info", nil)
	req.Header.Set(tokenHeader, rw.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status %d with the key from the address", resp.StatusCode)
	}
	// The key is not accepted in the query string or without the header.
	resp, err = http.Get(rw.base + "api/info?k=" + rw.token)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a key in the query string gave status %d", resp.StatusCode)
	}
	if err := rw.stop(t); err != nil {
		t.Errorf("Run = %v", err)
	}
	if _, err := http.Get(rw.base); err == nil {
		t.Error("the server still answers after Run returned")
	}
}

// TestLaunchKeyWorksOnce covers the exposure of the start-up address: its key is
// only good for one exchange, a wrong key gets nothing, and the call is the one
// API call that needs no session key.
func TestLaunchKeyWorksOnce(t *testing.T) {
	rw := startRun(t, nil) // startRun has already used the key once
	if code, tok := rw.session(rw.launch); code != http.StatusForbidden || tok != "" {
		t.Errorf("the launch key worked a second time: %d %q", code, tok)
	}
	for _, bad := range []string{"", "wrong", rw.token} {
		if code, tok := rw.session(bad); code != http.StatusForbidden || tok != "" {
			t.Errorf("launch key %q: %d %q", bad, code, tok)
		}
	}
	// The session key still works after the failed attempts.
	req, _ := http.NewRequest("GET", rw.base+"api/info", nil)
	req.Header.Set(tokenHeader, rw.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("status %d with the session key", resp.StatusCode)
	}
	// GET is not allowed on /api/session.
	req, _ = http.NewRequest("GET", rw.base+"api/session", nil)
	req.Header.Set(launchHeader, rw.launch)
	if resp, err = http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == 200 {
		t.Error("GET /api/session was answered")
	}
	rw.stop(t)

	// A failed guess does not use the key up: the right one still works.
	fresh := &runningWizard{done: make(chan error, 1), log: &syncBuffer{}}
	opened := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		fresh.done <- Run(ctx, Options{Log: fresh.log, ExeDir: t.TempDir(), OpenBrowser: func(u string) error { opened <- u; return nil }})
	}()
	u := <-opened
	base, key, _ := strings.Cut(u, "#k=")
	fresh.base = base
	if code, _ := fresh.session("nope"); code != http.StatusForbidden {
		t.Errorf("a wrong key gave %d", code)
	}
	if code, tok := fresh.session(key); code != http.StatusOK || len(tok) != 32 {
		t.Errorf("the right key after a wrong one: %d %q", code, tok)
	}
	cancel()
	<-fresh.done
}

func TestRunTokenAndPort(t *testing.T) {
	a := startRun(t, nil)
	b := startRun(t, nil)
	if a.token == b.token {
		t.Error("two runs share one key")
	}
	a.stop(t)
	b.stop(t)

	custom := "my-own-key-0123456789"
	c := startRun(t, func(o *Options) { o.Token = custom })
	if c.token != custom {
		t.Errorf("key = %q", c.token)
	}
	c.stop(t)

	for _, bad := range []string{"short", "has space in it 0123456789", "bad#fragment-0123456789", strings.Repeat("a", 200)} {
		if err := Run(context.Background(), Options{Token: bad}); err == nil || !strings.Contains(err.Error(), "Token") {
			t.Errorf("token %q: err = %v", bad, err)
		}
	}
	for _, p := range []int{-1, 65536} {
		if err := Run(context.Background(), Options{Port: p}); err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Errorf("port %d: err = %v", p, err)
		}
	}
}

// wildcardListener reports an address on every interface without opening a socket.
type wildcardListener struct{}

func (wildcardListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (wildcardListener) Close() error              { return nil }
func (wildcardListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4zero, Port: 1} }

func TestRunListensOnLoopbackOnly(t *testing.T) {
	var asked string
	rw := startRun(t, func(o *Options) {
		o.Listen = func(addr string) (net.Listener, error) {
			asked = addr
			return net.Listen("tcp", addr)
		}
	})
	rw.stop(t)
	if !strings.HasPrefix(asked, "127.0.0.1:") {
		t.Errorf("Run asked to listen on %q", asked)
	}

	// A listener on another address is refused, whatever Listen says.
	// The listener is fake: binding a real wildcard socket makes the Windows
	// firewall ask the person running the tests whether to allow the test binary.
	ln := wildcardListener{}
	err := Run(context.Background(), Options{Listen: func(string) (net.Listener, error) { return ln, nil }})
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("a wildcard listener was accepted: %v", err)
	}

	err = Run(context.Background(), Options{Listen: func(string) (net.Listener, error) { return nil, fmt.Errorf("port busy") }})
	if err == nil || !strings.Contains(err.Error(), "port busy") {
		t.Errorf("a listen failure: %v", err)
	}
}

func TestRunReportsBrowserFailure(t *testing.T) {
	rw := &runningWizard{done: make(chan error, 1), log: &syncBuffer{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		rw.done <- Run(ctx, Options{Log: rw.log, ExeDir: t.TempDir(), OpenBrowser: func(string) error { return fmt.Errorf("no browser") }})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(rw.log.String(), "Could not open a browser") {
		if time.Now().After(deadline) {
			t.Fatalf("the failure was not reported: %q", rw.log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(rw.log.String(), "#k=") {
		t.Error("the address was not printed")
	}
	cancel()
	if err := <-rw.done; err != nil {
		t.Errorf("Run = %v", err)
	}
}
