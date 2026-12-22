// Package wizard drives the real llm-wizard program end to end. It builds
// llm-wizard and llm-run, starts the wizard with its three test-only flags
// pointing at a fake GitHub, a fake license host and a fake Hugging Face on
// loopback, and uses the wizard's HTTP API the way the page does: it chooses a
// folder, a release, runtimes and a model, builds the pack, and checks the
// folder that results. No real network, model or llama.cpp is involved.
package wizard

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testTag   = "b100"
	modelFile = "tiny-q4.gguf"
	modelRepo = "acme/tiny-gguf"
	// fakeLinuxLauncher is the content of the llm-run "built" for Linux in the
	// sibling folder of the wizard, as scripts/build.ps1 lays dist/ out.
	fakeLinuxLauncher = "fake llm-run for linux-amd64\n"
)

// Programs built once for the whole package; see TestMain.
var (
	wizardExe string // llm-wizard
	runExe    string // llm-run, in the same folder
	packExe   string // llm-pack, in the same folder
)

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func repoRoot() (string, error) { return filepath.Abs(filepath.Join("..", "..")) }

func buildProgram(root, out, pkg string) error {
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s: %v\n%s", pkg, err, b)
	}
	return nil
}

func TestMain(m *testing.M) { os.Exit(testMain(m)) }

func testMain(m *testing.M) int {
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dist, err := os.MkdirTemp("", "llm-wizard-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dist) // only the folder created above
	// The layout of dist/: one folder per system, named like scripts/build.ps1
	// does, holding llm-wizard and llm-run side by side.
	exeDir := filepath.Join(dist, runtime.GOOS+"-"+runtime.GOARCH)
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	wizardExe = filepath.Join(exeDir, exeName("llm-wizard"))
	runExe = filepath.Join(exeDir, exeName("llm-run"))
	packExe = filepath.Join(exeDir, exeName("llm-pack"))
	for _, b := range []struct{ out, pkg string }{
		{wizardExe, "./src/cmd/llm-wizard"},
		{runExe, "./src/cmd/llm-run"},
		{packExe, "./src/cmd/llm-pack"},
	} {
		if err := buildProgram(root, b.out, b.pkg); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	// A launcher for another system, found through the sibling folder.
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		sibling := filepath.Join(dist, "linux-amd64")
		if err := os.MkdirAll(sibling, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := os.WriteFile(filepath.Join(sibling, "llm-run"), []byte(fakeLinuxLauncher), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return m.Run()
}

// hostName returns the operating system name used in pack.json for this machine.
func hostName(t *testing.T) string {
	t.Helper()
	name := map[string]string{"windows": "windows", "linux": "linux", "darwin": "macos"}[runtime.GOOS]
	if name == "" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Skipf("unsupported host %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return name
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

// world is one httptest server that stands in for the GitHub API, the host of
// the raw llama.cpp license and Hugging Face. They share a server; the paths
// tell them apart.
type world struct {
	srv       *httptest.Server
	assets    map[string][]byte // archive name -> bytes; every asset publishes its digest
	model     []byte
	rawLicens string

	mu      sync.Mutex
	rawHits int
	ranges  []string // Range headers of model downloads

	// stall makes a model download send half of its bytes and then wait until
	// the client goes away.
	stall   atomic.Bool
	started chan struct{} // closed when a stalled download has sent its first half
	once    sync.Once
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		model:     payload(600_000),
		rawLicens: "llama.cpp license text served by the fake raw host\n",
		started:   make(chan struct{}),
	}
	w.assets = map[string][]byte{
		// The Windows archive has no license file, so the wizard must fetch it.
		"llama-" + testTag + "-bin-win-cpu-x64.zip": zipBytes(t,
			zent{"llama-server.exe", "MZ fake llama server"}, zent{"ggml.dll", "dll"}),
		"llama-" + testTag + "-bin-ubuntu-x64.tar.gz": tarGzBytes(t,
			tent{name: "llama-" + testTag + "/llama-server", data: "ELF fake server", mode: 0o755},
			tent{name: "llama-" + testTag + "/libggml.so", data: "lib"},
			tent{name: "llama-" + testTag + "/libggml.so.1", link: "libggml.so"},
			tent{name: "llama-" + testTag + "/LICENSE", data: "linux tar license\n"}),
	}
	w.srv = httptest.NewServer(w)
	t.Cleanup(w.srv.Close)
	return w
}

func (w *world) rawHitCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rawHits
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
		Digest string `json:"digest"`
	}
	var assets []asset
	for name, data := range w.assets {
		assets = append(assets, asset{Name: name, Size: len(data), URL: w.srv.URL + "/dl/" + name, Digest: "sha256:" + sha(data)})
	}
	b, _ := json.Marshal([]map[string]any{
		{"tag_name": testTag, "draft": false, "prerelease": true, "published_at": "2025-01-01T10:00:00Z", "assets": assets},
	})
	return b
}

func (w *world) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/repos/ggml-org/llama.cpp/releases":
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(w.releaseJSON())
	case strings.HasPrefix(p, "/dl/"):
		data, ok := w.assets[strings.TrimPrefix(p, "/dl/")]
		if !ok {
			http.NotFound(rw, r)
			return
		}
		http.ServeContent(rw, r, "archive", time.Time{}, bytes.NewReader(data))
	case strings.HasPrefix(p, "/raw/"):
		if p != "/raw/"+testTag+"/LICENSE" {
			http.NotFound(rw, r)
			return
		}
		w.mu.Lock()
		w.rawHits++
		w.mu.Unlock()
		_, _ = rw.Write([]byte(w.rawLicens))
	case strings.HasPrefix(p, "/api/models/"):
		w.serveAPI(rw, r, strings.Split(strings.TrimPrefix(p, "/api/models/"), "/"))
	default:
		w.serveResolve(rw, r, strings.Split(strings.Trim(p, "/"), "/"))
	}
}

// serveAPI answers the two metadata calls of hf.Inspect for the fake repository.
func (w *world) serveAPI(rw http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) < 2 || parts[0]+"/"+parts[1] != modelRepo {
		http.NotFound(rw, r)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	switch {
	case len(parts) == 2:
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"id": modelRepo, "private": false, "gated": false, "cardData": map[string]any{"license": "apache-2.0"},
		})
	case len(parts) == 4 && parts[2] == "tree":
		_ = json.NewEncoder(rw).Encode([]map[string]any{
			{"type": "file", "path": "README.md", "size": 10},
			{"type": "file", "path": modelFile, "size": len(w.model),
				"lfs": map[string]any{"oid": sha(w.model), "size": len(w.model)}},
		})
	default:
		http.NotFound(rw, r)
	}
}

// serveResolve serves <repo>/resolve/<revision>/<file>: the model, with Range
// support, and a small LICENSE.
func (w *world) serveResolve(rw http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) < 5 || parts[0]+"/"+parts[1] != modelRepo || parts[2] != "resolve" {
		http.NotFound(rw, r)
		return
	}
	switch strings.Join(parts[4:], "/") {
	case "LICENSE":
		_, _ = rw.Write([]byte("model license of " + modelRepo + "\n"))
	case modelFile:
		w.mu.Lock()
		w.ranges = append(w.ranges, r.Header.Get("Range"))
		w.mu.Unlock()
		if w.stall.Load() && r.Header.Get("Range") == "" {
			rw.Header().Set("Content-Length", strconv.Itoa(len(w.model)))
			rw.WriteHeader(http.StatusOK)
			_, _ = rw.Write(w.model[:len(w.model)/2])
			if fl, ok := rw.(http.Flusher); ok {
				fl.Flush()
			}
			w.once.Do(func() { close(w.started) })
			<-r.Context().Done()
			return
		}
		http.ServeContent(rw, r, modelFile, time.Time{}, bytes.NewReader(w.model))
	default:
		http.NotFound(rw, r)
	}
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

// wizardProc is a running llm-wizard program and the client for its API.
type wizardProc struct {
	t      *testing.T
	base   string // http://127.0.0.1:<port>
	token  string
	stdout *syncBuffer
	stderr *syncBuffer
	client *http.Client
}

var addrRe = regexp.MustCompile(`http://127\.0\.0\.1:(\d+)/#k=([A-Za-z0-9_-]+)`)

// startWizard starts llm-wizard against the fake world, waits for the address it
// prints and arranges for the process to be killed, by its PID, at the end of the test.
func startWizard(t *testing.T, w *world) *wizardProc {
	t.Helper()
	cmd := exec.Command(wizardExe, "--no-browser", "--port", "0",
		"--github-api", w.srv.URL, "--hf-base", w.srv.URL, "--raw-base", w.srv.URL+"/raw/")
	// A token of the person running the tests must never reach the program.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "HF_TOKEN=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	p := &wizardProc{t: t, stdout: &syncBuffer{}, stderr: &syncBuffer{}, client: &http.Client{Timeout: 30 * time.Second}}
	cmd.Stdout, cmd.Stderr = p.stdout, p.stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Kill()
		}
		_ = cmd.Wait()
	})

	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if m := addrRe.FindStringSubmatch(p.stdout.String()); m != nil {
			// The address carries a one-time launch key; trade it for the
			// session key the way the page does.
			p.base = "http://127.0.0.1:" + m[1]
			req, err := http.NewRequest(http.MethodPost, p.base+"/api/session", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Wizard-Launch", m[2])
			resp, err := p.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Token string `json:"token"`
			}
			err = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK || body.Token == "" {
				t.Fatalf("POST /api/session = %d (%v)", resp.StatusCode, err)
			}
			if body.Token == m[2] || strings.Contains(p.stdout.String(), body.Token) {
				t.Fatal("the session key is in the console output, or equals the launch key")
			}
			p.token = body.Token
			return p
		}
	}
	t.Fatalf("llm-wizard never printed its address; stdout:\n%s\nstderr:\n%s", p.stdout.String(), p.stderr.String())
	return nil
}

// reqSpec is one request; zero values mean "like the page would send it".
type reqSpec struct {
	method, path string
	body         any
	token        *string // nil means the right key
	host, origin string  // empty means the right value (the origin only on POST)
}

func (p *wizardProc) do(s reqSpec) (int, []byte, http.Header) {
	p.t.Helper()
	if s.method == "" {
		s.method = http.MethodGet
	}
	var body io.Reader
	if s.body != nil {
		b, err := json.Marshal(s.body)
		if err != nil {
			p.t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(s.method, p.base+s.path, body)
	if err != nil {
		p.t.Fatal(err)
	}
	if s.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.method == http.MethodPost {
		req.Header.Set("Origin", p.base) // browsers send it on a POST
	}
	if s.origin != "" {
		req.Header.Set("Origin", s.origin)
	}
	if s.host != "" {
		req.Host = s.host
	}
	switch {
	case s.token == nil:
		req.Header.Set("X-Wizard-Token", p.token)
	case *s.token != "":
		req.Header.Set("X-Wizard-Token", *s.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		p.t.Fatalf("%s %s: %v\nwizard stderr:\n%s", s.method, s.path, err, p.stderr.String())
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out, resp.Header
}

// getJSON expects 200 and decodes the answer into v.
func (p *wizardProc) getJSON(path string, v any) {
	p.t.Helper()
	code, body, _ := p.do(reqSpec{path: path})
	if code != http.StatusOK {
		p.t.Fatalf("GET %s: status %d: %s", path, code, body)
	}
	if err := json.Unmarshal(body, v); err != nil {
		p.t.Fatalf("GET %s: bad JSON %q: %v", path, body, err)
	}
}

// postJSON expects 200 and decodes the answer into v (when not nil).
func (p *wizardProc) postJSON(path string, in, v any) {
	p.t.Helper()
	code, body, _ := p.do(reqSpec{method: http.MethodPost, path: path, body: in})
	if code != http.StatusOK {
		p.t.Fatalf("POST %s: status %d: %s", path, code, body)
	}
	if v != nil {
		if err := json.Unmarshal(body, v); err != nil {
			p.t.Fatalf("POST %s: bad JSON %q: %v", path, body, err)
		}
	}
}

type jobView struct {
	State string `json:"state"`
	Steps []struct {
		Title  string `json:"title"`
		State  string `json:"state"`
		Done   int64  `json:"done"`
		Total  int64  `json:"total"`
		Detail string `json:"detail"`
	} `json:"steps"`
	Log    []string `json:"log"`
	Result *struct {
		PackPath string   `json:"packPath"`
		Summary  []string `json:"summary"`
		Warnings []string `json:"warnings"`
	} `json:"result"`
	Error string `json:"error"`
}

// waitJob polls the job until done returns true.
func (p *wizardProc) waitJob(id string, done func(jobView) bool) jobView {
	p.t.Helper()
	var v jobView
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		v = jobView{}
		p.getJSON("/api/job?id="+id, &v)
		if done(v) {
			return v
		}
	}
	p.t.Fatalf("the job did not reach the expected state in time; last state %q, error %q, log:\n%s\nwizard stderr:\n%s",
		v.State, v.Error, strings.Join(v.Log, "\n"), p.stderr.String())
	return v
}

func (p *wizardProc) waitEnd(id string) jobView {
	p.t.Helper()
	return p.waitJob(id, func(v jobView) bool { return v.State != "running" })
}

// loadReleases lists the releases the way the page does at its release step;
// the wizard only accepts a tag it has listed.
func (p *wizardProc) loadReleases() (recommended string) {
	p.t.Helper()
	var out struct {
		Releases []struct {
			Tag string `json:"tag"`
		} `json:"releases"`
		Recommended string `json:"recommended"`
	}
	p.getJSON("/api/releases", &out)
	if len(out.Releases) != 1 || out.Releases[0].Tag != testTag {
		p.t.Fatalf("unexpected releases: %+v", out.Releases)
	}
	return out.Recommended
}

// request is the plan and build request for the fake world: both runtimes and
// the fake model.
func request(dest string) map[string]any {
	return map[string]any{
		"dest":    dest,
		"tag":     testTag,
		"targets": []string{"windows-amd64-cpu", "linux-amd64-cpu"},
		"models":  []map[string]any{{"kind": "hf", "repo": modelRepo, "file": modelFile}},
	}
}

// newStick returns an existing, empty destination folder.
func newStick(t *testing.T) string {
	t.Helper()
	stick := filepath.Join(t.TempDir(), "stick")
	if err := os.MkdirAll(stick, 0o755); err != nil {
		t.Fatal(err)
	}
	return stick
}

// find returns the paths below root whose base name matches the pattern.
func find(t *testing.T, root, pattern string) []string {
	t.Helper()
	var found []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ok, _ := filepath.Match(pattern, d.Name()); ok && p != root {
			found = append(found, p)
		}
		return nil
	})
	return found
}

// packJSON is the part of pack.json the tests look at. The tests cannot import
// the manifest package (it is internal), so the file is read with its own types
// and checked by llm-pack verify.
type packJSON struct {
	FormatVersion int `json:"format_version"`
	Models        []struct {
		ID          string `json:"id"`
		Path        string `json:"path"`
		Size        int64  `json:"size"`
		SHA256      string `json:"sha256"`
		LicenseFile string `json:"license_file"`
		Source      string `json:"source"`
	} `json:"models"`
	Runtimes []struct {
		OS          string `json:"os"`
		Arch        string `json:"arch"`
		Backend     string `json:"backend"`
		Path        string `json:"path"`
		Version     string `json:"version"`
		LicenseFile string `json:"license_file"`
	} `json:"runtimes"`
}

func loadPack(t *testing.T, dir string) *packJSON {
	t.Helper()
	var m packJSON
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "pack.json"))), &m); err != nil {
		t.Fatalf("pack.json is not valid JSON: %v", err)
	}
	if m.FormatVersion != 1 {
		t.Fatalf("pack.json has format_version %d, want 1", m.FormatVersion)
	}
	return &m
}

// runProgram runs a program of the module and fails the test on a non-zero exit.
func runProgram(t *testing.T, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\nstdout:\n%s\nstderr:\n%s", filepath.Base(bin), strings.Join(args, " "), err, so.String(), se.String())
	}
	return so.String()
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWizardBuildsAPack(t *testing.T) {
	hostOS := hostName(t)
	w := newWorld(t)
	p := startWizard(t, w)
	stick := newStick(t)

	out := p.stdout.String()
	if !strings.HasPrefix(out, "llm-wizard:") || !strings.Contains(out, "Press Ctrl+C to stop.") {
		t.Errorf("the first lines of llm-wizard are not what a beginner needs:\n%s", out)
	}

	// The page itself needs no key; it is how the key arrives in the browser.
	if code, body, hdr := p.do(reqSpec{path: "/"}); code != http.StatusOK || !strings.Contains(string(body), "<html") {
		t.Errorf("GET /: status %d", code)
	} else if !strings.Contains(hdr.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("the page has no strict Content-Security-Policy: %q", hdr.Get("Content-Security-Policy"))
	}

	// info: the wizard sees the llm-run next to itself and the one in the sibling folder.
	var info struct {
		OS        string `json:"os"`
		Arch      string `json:"arch"`
		HFToken   bool   `json:"hfToken"`
		Launchers []struct {
			OS    string `json:"os"`
			Arch  string `json:"arch"`
			Found bool   `json:"found"`
		} `json:"launchers"`
	}
	p.getJSON("/api/info", &info)
	if info.OS != hostOS || info.Arch != runtime.GOARCH {
		t.Errorf("info reports %s/%s, want %s/%s", info.OS, info.Arch, hostOS, runtime.GOARCH)
	}
	if info.HFToken {
		t.Error("info reports a Hugging Face token although the wizard was started without one")
	}
	for _, l := range info.Launchers {
		isHost := l.OS == hostOS && l.Arch == runtime.GOARCH
		isLinux := l.OS == "linux" && l.Arch == "amd64"
		if (isHost || isLinux) != l.Found {
			t.Errorf("launcher %s/%s: found=%v, want %v", l.OS, l.Arch, l.Found, isHost || isLinux)
		}
	}

	// folder: an existing folder is accepted, a missing one is described, not created.
	var folder struct {
		Path   string `json:"path"`
		Exists bool   `json:"exists"`
	}
	p.postJSON("/api/folder", map[string]string{"path": stick}, &folder)
	if !folder.Exists || folder.Path != stick {
		t.Errorf("folder answer %+v, want %s to exist", folder, stick)
	}
	missing := filepath.Join(stick, "not-there")
	p.postJSON("/api/folder", map[string]string{"path": missing}, &folder)
	if folder.Exists {
		t.Errorf("folder says %s exists", missing)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatalf("checking a folder created it: %s", missing)
	}

	// releases and targets.
	if rec := p.loadReleases(); rec != testTag {
		t.Errorf("recommended release %q, want %q", rec, testTag)
	}
	var targets struct {
		Targets []struct {
			ID       string `json:"id"`
			Verified bool   `json:"verified"`
		} `json:"targets"`
	}
	p.getJSON("/api/targets?tag="+testTag, &targets)
	ids := map[string]bool{}
	for _, tg := range targets.Targets {
		ids[tg.ID] = true
		if !tg.Verified {
			t.Errorf("target %s is not verified although every asset publishes its digest", tg.ID)
		}
	}
	if len(ids) != 2 || !ids["windows-amd64-cpu"] || !ids["linux-amd64-cpu"] {
		t.Fatalf("unexpected targets: %v", ids)
	}

	// model/inspect.
	var insp struct {
		Repo    string `json:"repo"`
		License string `json:"license"`
		Gated   bool   `json:"gated"`
		Files   []struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
		SelectedFile string `json:"selectedFile"`
	}
	p.postJSON("/api/model/inspect", map[string]string{"ref": modelRepo}, &insp)
	if insp.Repo != modelRepo || insp.License != "apache-2.0" || insp.Gated ||
		len(insp.Files) != 1 || insp.Files[0].Path != modelFile || insp.Files[0].SHA256 != sha(w.model) {
		t.Fatalf("unexpected inspection: %+v", insp)
	}

	// plan: nothing is written.
	var plan struct {
		PackPath      string   `json:"packPath"`
		Steps         []any    `json:"steps"`
		DownloadBytes int64    `json:"downloadBytes"`
		Fits          bool     `json:"fits"`
		Warnings      []string `json:"warnings"`
		Errors        []string `json:"errors"`
	}
	p.postJSON("/api/plan", request(stick), &plan)
	if len(plan.Errors) != 0 || !plan.Fits {
		t.Fatalf("the plan has problems: %v (fits %v)", plan.Errors, plan.Fits)
	}
	packDir := filepath.Join(stick, "pack")
	if plan.PackPath != packDir {
		t.Errorf("plan pack path %q, want %q", plan.PackPath, packDir)
	}
	// create the pack folder, both runtimes, the model, the launchers and the check
	if len(plan.Steps) != 6 {
		t.Errorf("the plan has %d steps, want 6", len(plan.Steps))
	}
	var wantDownload int64 = int64(len(w.model))
	for _, data := range w.assets {
		wantDownload += int64(len(data))
	}
	if plan.DownloadBytes != wantDownload {
		t.Errorf("plan download size %d, want %d", plan.DownloadBytes, wantDownload)
	}
	if _, err := os.Stat(packDir); err == nil {
		t.Fatal("planning created the pack folder")
	}

	// build, then poll like the page does.
	var started struct {
		Job string `json:"job"`
	}
	p.postJSON("/api/build", request(stick), &started)
	if started.Job == "" {
		t.Fatal("the build did not return a job id")
	}
	job := p.waitEnd(started.Job)
	if job.State != "done" {
		t.Fatalf("the build ended %q: %s\nlog:\n%s", job.State, job.Error, strings.Join(job.Log, "\n"))
	}
	if job.Result == nil || job.Result.PackPath != packDir || len(job.Result.Summary) == 0 || len(job.Result.Warnings) == 0 {
		t.Fatalf("unexpected job result: %+v", job.Result)
	}
	for i, s := range job.Steps {
		if s.State != "done" {
			t.Errorf("step %d %q ended %q", i+1, s.Title, s.State)
		}
	}

	// the pack on disk.
	// llm-pack verify loads pack.json with the same code llm-run uses, checks it,
	// hashes every model again and looks for every runtime and license file.
	runProgram(t, packExe, "verify", packDir)
	m := loadPack(t, packDir)
	if len(m.Models) != 1 || m.Models[0].ID != "tiny-q4" || m.Models[0].SHA256 != sha(w.model) ||
		m.Models[0].Size != int64(len(w.model)) || m.Models[0].Source != "hf:"+modelRepo+"/"+modelFile {
		t.Fatalf("unexpected models in pack.json: %+v", m.Models)
	}
	if got := readFile(t, filepath.Join(packDir, filepath.FromSlash(m.Models[0].Path))); got != string(w.model) {
		t.Error("the model file in the pack differs from the served one")
	}
	if m.Models[0].LicenseFile == "" {
		t.Error("the model has no license file registered")
	} else if lic := readFile(t, filepath.Join(packDir, filepath.FromSlash(m.Models[0].LicenseFile))); !strings.Contains(lic, "model license of "+modelRepo) {
		t.Errorf("unexpected model license text %q", lic)
	}
	if len(m.Runtimes) != 2 {
		t.Fatalf("pack.json lists %d runtimes, want 2: %+v", len(m.Runtimes), m.Runtimes)
	}
	for _, rt := range m.Runtimes {
		if rt.Backend != "cpu" || rt.Arch != "amd64" || rt.Version != testTag || (rt.OS != "windows" && rt.OS != "linux") {
			t.Errorf("unexpected runtime %+v", rt)
		}
		server := "llama-server"
		if rt.OS == "windows" {
			server += ".exe"
		}
		if _, err := os.Stat(filepath.Join(packDir, filepath.FromSlash(rt.Path), server)); err != nil {
			t.Errorf("runtime %s has no %s: %v", rt.OS, server, err)
		}
		if rt.LicenseFile == "" || strings.TrimSpace(readFile(t, filepath.Join(packDir, filepath.FromSlash(rt.LicenseFile)))) == "" {
			t.Errorf("runtime %s has no license text", rt.OS)
		}
	}
	if n := w.rawHitCount(); n != 1 {
		t.Errorf("the llama.cpp license was fetched %d times, want once (only the Windows archive lacks it)", n)
	}

	// the launchers: the real llm-run for this system, the fake one for Linux.
	realRun, err := os.ReadFile(runExe)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct{ os, file string }{{"windows", "llm-run.exe"}, {"linux", "llm-run"}} {
		got, gerr := os.ReadFile(filepath.Join(packDir, l.file))
		var want []byte
		switch {
		case l.os == hostOS && runtime.GOARCH == "amd64":
			want = realRun
		case l.os == "linux":
			want = []byte(fakeLinuxLauncher)
		default: // no llm-run for this system exists on this computer
			if gerr == nil {
				t.Errorf("the pack holds %s although no such program was available", l.file)
			}
			continue
		}
		if gerr != nil {
			t.Errorf("the pack has no %s: %v", l.file, gerr)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s in the pack is not the expected llm-run program", l.file)
		}
	}

	// nothing temporary is left, and nothing was written beside the pack.
	if _, err := os.Stat(filepath.Join(packDir, "data", "tmp")); err == nil {
		t.Error("data/tmp is still in the finished pack")
	}
	if parts := find(t, packDir, "*.part"); len(parts) != 0 {
		t.Errorf("partial files are left in the pack: %v", parts)
	}
	if entries, _ := os.ReadDir(stick); len(entries) != 1 || entries[0].Name() != "pack" {
		t.Errorf("the destination folder holds more than the pack folder: %v", entries)
	}

	// llm-run reads the pack: through --pack and through the copy in the pack.
	// Both chosen runtimes are amd64, so the pack has a runtime for this
	// computer, and a copy of llm-run that it can run, only on Windows and Linux there.
	hostRuns := runtime.GOARCH == "amd64" && (hostOS == "windows" || hostOS == "linux")
	cmds := map[string]*exec.Cmd{"--pack": exec.Command(runExe, "--pack", packDir, "--list")}
	if hostRuns {
		cmds["copy"] = exec.Command(filepath.Join(packDir, exeName("llm-run")), "--list")
	}
	for name, cmd := range cmds {
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		if err := cmd.Run(); err != nil {
			t.Fatalf("llm-run (%s) --list failed: %v\nstdout:\n%s\nstderr:\n%s", name, err, so.String(), se.String())
		}
		if !strings.Contains(so.String(), "tiny-q4") {
			t.Errorf("llm-run (%s) --list does not show the model:\n%s", name, so.String())
		}
		if hostRuns && !strings.Contains(so.String(), "cpu") {
			t.Errorf("llm-run (%s) --list shows no cpu backend:\n%s", name, so.String())
		}
	}
}

func TestWizardRejectsWrongKeyHostAndOrigin(t *testing.T) {
	hostName(t)
	w := newWorld(t)
	p := startWizard(t, w)
	stick := newStick(t)
	p.loadReleases()

	wrong, none := "not-the-key-0123456789abcdef", ""
	for _, c := range []struct {
		name string
		spec reqSpec
	}{
		{"no key", reqSpec{path: "/api/info", token: &none}},
		{"wrong key", reqSpec{path: "/api/info", token: &wrong}},
		{"wrong key on releases", reqSpec{path: "/api/releases", token: &wrong}},
		{"wrong key on build", reqSpec{method: http.MethodPost, path: "/api/build", body: request(stick), token: &wrong}},
		{"no key on cancel", reqSpec{method: http.MethodPost, path: "/api/cancel", body: map[string]string{"job": "x"}, token: &none}},
		{"wrong host", reqSpec{path: "/api/info", host: "evil.example:80"}},
		{"page with a wrong host", reqSpec{path: "/", host: "evil.example"}},
		{"other origin", reqSpec{method: http.MethodPost, path: "/api/plan", body: request(stick), origin: "http://evil.example"}},
	} {
		code, body, _ := p.do(c.spec)
		if code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403 (%s)", c.name, code, body)
		}
	}
	// The refused build must not have created anything.
	if entries, _ := os.ReadDir(stick); len(entries) != 0 {
		t.Errorf("a refused request wrote to the destination: %v", entries)
	}
	// The right key still works.
	if code, _, _ := p.do(reqSpec{path: "/api/info"}); code != http.StatusOK {
		t.Errorf("the right key was refused: %d", code)
	}
}

func TestWizardOneBuildAtATimeCancelAndResume(t *testing.T) {
	hostName(t)
	w := newWorld(t)
	w.stall.Store(true)
	p := startWizard(t, w)
	stick := newStick(t)
	packDir := filepath.Join(stick, "pack")
	p.loadReleases()

	var started struct {
		Job string `json:"job"`
	}
	p.postJSON("/api/build", request(stick), &started)
	select {
	case <-w.started:
	case <-time.After(30 * time.Second):
		t.Fatalf("the model download never started; wizard stderr:\n%s", p.stderr.String())
	}
	var running jobView
	p.getJSON("/api/job?id="+started.Job, &running)
	if running.State != "running" {
		t.Fatalf("the build is %q while the model download is stalled", running.State)
	}

	// A second build is refused while the first one runs.
	code, body, _ := p.do(reqSpec{method: http.MethodPost, path: "/api/build", body: request(stick)})
	if code != http.StatusConflict || !strings.Contains(string(body), "already running") {
		t.Errorf("a second build: status %d, body %s; want 409 saying a build is already running", code, body)
	}

	// Cancel it.
	p.postJSON("/api/cancel", map[string]string{"job": started.Job}, nil)
	job := p.waitEnd(started.Job)
	if job.State != "cancelled" || !strings.Contains(job.Error, "cancelled") {
		t.Fatalf("after cancel the job is %q (%s)", job.State, job.Error)
	}
	m := loadPack(t, packDir)
	if len(m.Models) != 0 || len(m.Runtimes) != 2 {
		t.Errorf("after cancel pack.json holds %d models and %d runtimes, want 0 and 2", len(m.Models), len(m.Runtimes))
	}
	if gguf := append(find(t, filepath.Join(packDir, "models"), "*"), find(t, packDir, "*.gguf")...); len(gguf) != 0 {
		t.Errorf("a cancelled build left model files in the pack: %v", gguf)
	}
	// Only the resumable partial download may remain, inside data/tmp.
	parts := find(t, packDir, "*.part")
	if len(parts) != 1 || !strings.Contains(filepath.ToSlash(parts[0]), "/data/tmp/") {
		t.Errorf("expected exactly one resumable .part file in data/tmp, got %v", parts)
	}

	// Build again: the partial download resumes with a Range request.
	w.stall.Store(false)
	p.loadReleases()
	p.postJSON("/api/build", request(stick), &started)
	job = p.waitEnd(started.Job)
	if job.State != "done" {
		t.Fatalf("the second build ended %q: %s\nlog:\n%s", job.State, job.Error, strings.Join(job.Log, "\n"))
	}
	resumed := false
	for _, r := range w.rangeHeaders() {
		if strings.HasPrefix(r, "bytes=") && r != "bytes=0-" {
			resumed = true
		}
	}
	if !resumed {
		t.Errorf("the second build did not resume the partial download; Range headers: %q", w.rangeHeaders())
	}
	runProgram(t, packExe, "verify", packDir)
	m = loadPack(t, packDir)
	if len(m.Models) != 1 || m.Models[0].SHA256 != sha(w.model) {
		t.Fatalf("the resumed pack is wrong: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(packDir, "data", "tmp")); err == nil {
		t.Error("data/tmp is still in the finished pack")
	}
	if parts := find(t, packDir, "*.part"); len(parts) != 0 {
		t.Errorf("partial files are left in the pack: %v", parts)
	}
}
