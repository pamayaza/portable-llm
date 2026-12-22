package selector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/hw"
	"github.com/pamayaza/portable-llm/src/internal/launch"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

const (
	gib       = int64(1) << 30
	vulkanLib = "/usr/lib/x86_64-linux-gnu/libvulkan.so.1"
)

// testManifest has two models and runtimes for linux/amd64 (cpu, vulkan, and
// optionally cuda) plus a windows runtime that must never be offered on Linux.
func testManifest(withCuda bool) *manifest.Manifest {
	m := manifest.New()
	sum := strings.Repeat("a", 64)
	m.Models = []manifest.Model{
		{ID: "small-q4", Path: "models/small.gguf", Size: gib, SHA256: sum},
		{ID: "big-q8", Path: "models/big.gguf", Size: 40 * gib, SHA256: sum},
	}
	m.Runtimes = []manifest.Runtime{
		{OS: "linux", Arch: "amd64", Backend: "cpu", Path: "bin/linux/cpu"},
		{OS: "linux", Arch: "amd64", Backend: "vulkan", Path: "bin/linux/vulkan"},
		{OS: "windows", Arch: "amd64", Backend: "cuda", Path: "bin/windows/cuda"},
	}
	if withCuda {
		m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "linux", Arch: "amd64", Backend: "cuda", Path: "bin/linux/cuda"})
	}
	return m
}

func linuxInfo(nvidia bool) hw.Info {
	info := hw.Info{OS: "linux", Arch: "amd64", RAMBytes: 32 * uint64(gib), Vulkan: true}
	if nvidia {
		info.NvidiaSMI = true
		info.GPUs = []hw.GPU{{Name: "NVIDIA GeForce RTX 3060", Vendor: hw.VendorNVIDIA, VRAMBytes: 12 * uint64(gib)}}
	}
	return info
}

type fakeHandle struct {
	url     string
	stopped chan struct{}
	once    sync.Once
}

func newFakeHandle(url string) *fakeHandle {
	return &fakeHandle{url: url, stopped: make(chan struct{})}
}
func (f *fakeHandle) URL() string { return f.url }
func (f *fakeHandle) Stop() error { f.once.Do(func() { close(f.stopped) }); return nil }
func (f *fakeHandle) Wait() error { <-f.stopped; return nil }

// harness runs the page handler on a real loopback listener.
type harness struct {
	ts     *httptest.Server
	app    *app
	port   int
	mu     sync.Mutex
	calls  []launch.Options
	result func() (handle, error)
}

func newHarness(t *testing.T, info hw.Info, withCuda bool) *harness {
	t.Helper()
	h := &harness{}
	h.result = func() (handle, error) { return newFakeHandle("http://127.0.0.1:9999"), nil }
	h.ts = httptest.NewUnstartedServer(nil)
	h.port = h.ts.Listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.app = newApp(ctx, "packdir", testManifest(withCuda), info, h.port, func(_ context.Context, o launch.Options) (handle, error) {
		h.mu.Lock()
		h.calls = append(h.calls, o)
		h.mu.Unlock()
		return h.result()
	})
	h.ts.Config.Handler = h.app.handler()
	h.ts.Start()
	t.Cleanup(h.ts.Close)
	return h
}

func (h *harness) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

type reqSpec struct {
	method, path, body, contentType, host, origin string
}

func (h *harness) do(t *testing.T, s reqSpec) (int, string, http.Header) {
	t.Helper()
	if s.method == "" {
		s.method = http.MethodGet
	}
	var body io.Reader
	if s.body != "" {
		body = strings.NewReader(s.body)
	}
	req, err := http.NewRequest(s.method, h.ts.URL+s.path, body)
	if err != nil {
		t.Fatal(err)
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
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", s.method, s.path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func (h *harness) postStart(t *testing.T, body string) (int, string) {
	code, out, _ := h.do(t, reqSpec{method: http.MethodPost, path: "/api/start", body: body, contentType: "application/json"})
	return code, out
}

func TestOptionsListing(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	code, body, hdr := h.do(t, reqSpec{path: "/api/options"})
	if code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	var got optionsResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 2 || got.Models[0].ID != "small-q4" || got.Models[0].Size != gib || got.Models[1].ID != "big-q8" {
		t.Errorf("models = %+v", got.Models)
	}
	// The windows runtime is not offered on linux; order is cuda, vulkan, cpu.
	if want := []string{"cuda", "vulkan", "cpu"}; strings.Join(got.Backends, ",") != strings.Join(want, ",") {
		t.Errorf("backends = %v, want %v", got.Backends, want)
	}
	// No NVIDIA GPU but Vulkan present: vulkan is recommended, with a reason.
	if got.Recommended.Backend != "vulkan" || got.Recommended.Reason == "" {
		t.Errorf("recommended = %+v", got.Recommended)
	}
	for _, m := range got.Models {
		if m.Recommended.Backend == "" || m.Recommended.Reason == "" {
			t.Errorf("model %s has no recommendation: %+v", m.ID, m.Recommended)
		}
	}
	if got.Hardware.OS != "linux" || got.Hardware.Arch != "amd64" || got.Hardware.RAMBytes != 32*uint64(gib) || !got.Hardware.Vulkan {
		t.Errorf("hardware = %+v", got.Hardware)
	}
	if !strings.Contains(body, `"gpus":[]`) {
		t.Errorf("gpus should be an empty list, got: %s", body)
	}
}

func TestOptionsRecommendCUDAAndPackWithoutIt(t *testing.T) {
	h := newHarness(t, linuxInfo(true), true)
	_, body, _ := h.do(t, reqSpec{path: "/api/options"})
	var got optionsResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Recommended.Backend != "cuda" {
		t.Errorf("recommended = %+v, want cuda", got.Recommended)
	}
	if len(got.Hardware.GPUs) != 1 || got.Hardware.GPUs[0].Name != "NVIDIA GeForce RTX 3060" || !got.Hardware.NvidiaSMI {
		t.Errorf("hardware = %+v", got.Hardware)
	}

	// The same machine, but the pack has no cuda runtime for linux: never offer it.
	h2 := newHarness(t, linuxInfo(true), false)
	_, body, _ = h2.do(t, reqSpec{path: "/api/options"})
	got = optionsResponse{}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	for _, b := range got.Backends {
		if b == "cuda" {
			t.Errorf("cuda offered although the pack has none for linux: %v", got.Backends)
		}
	}
	if got.Recommended.Backend == "cuda" {
		t.Errorf("recommended cuda without a runtime: %+v", got.Recommended)
	}
}

func TestStartRejectsInvalidRequests(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	p := strconv.Itoa(h.port)
	good := `{"model":"small-q4","backend":"cpu","port":0}`

	tests := []struct {
		name string
		spec reqSpec
		code int
		msg  string
	}{
		{"unknown model", post(`{"model":"nope","backend":"cpu"}`), 400, "is not in this pack; available models: big-q8, small-q4"},
		{"empty model", post(`{"model":"","backend":"cpu"}`), 400, "model is required"},
		{"path as model", post(`{"model":"../models/small.gguf","backend":"cpu"}`), 400, "is not in this pack"},
		{"unknown backend", post(`{"model":"small-q4","backend":"rocm"}`), 400, "is not in this pack for linux/amd64; available backends: cpu, cuda, vulkan"},
		{"empty backend", post(`{"model":"small-q4","backend":""}`), 400, "backend is required"},
		{"port too low", post(`{"model":"small-q4","backend":"cpu","port":80}`), 400, "out of range"},
		{"port negative", post(`{"model":"small-q4","backend":"cpu","port":-1}`), 400, "out of range"},
		{"port too high", post(`{"model":"small-q4","backend":"cpu","port":70000}`), 400, "out of range"},
		{"port of the page", post(`{"model":"small-q4","backend":"cpu","port":` + p + `}`), 400, "used by this page"},
		{"port as string", post(`{"model":"small-q4","backend":"cpu","port":"8080"}`), 400, "invalid request body"},
		{"port fraction", post(`{"model":"small-q4","backend":"cpu","port":8080.5}`), 400, "invalid request body"},
		{"unknown field", post(`{"model":"small-q4","backend":"cpu","extra_args":["--evil"]}`), 400, "unknown field"},
		{"malformed JSON", post(`{"model":`), 400, "invalid request body"},
		{"empty body", post(``), 400, "invalid request body"},
		{"trailing data", post(good + `{}`), 400, "unexpected data"},
		{"body too large", post(`{"model":"` + strings.Repeat("a", maxBody) + `"}`), 400, "too large"},
		{"no content type", reqSpec{method: "POST", path: "/api/start", body: good}, 400, "application/json"},
		{"form content type", reqSpec{method: "POST", path: "/api/start", body: good, contentType: "application/x-www-form-urlencoded"}, 400, "application/json"},
		{"text/plain content type", reqSpec{method: "POST", path: "/api/start", body: good, contentType: "text/plain"}, 400, "application/json"},
		{"bad Host", withHost(post(good), "evil.example:"+p), 403, "Host"},
		{"Host without port", withHost(post(good), "127.0.0.1"), 403, "Host"},
		{"Host with other port", withHost(post(good), "127.0.0.1:1"), 403, "Host"},
		{"Host localhost.evil", withHost(post(good), "localhost.evil.example:"+p), 403, "Host"},
		{"foreign Origin", withOrigin(post(good), "http://evil.example"), 403, "origins"},
		{"null Origin", withOrigin(post(good), "null"), 403, "origins"},
		{"https Origin", withOrigin(post(good), "https://127.0.0.1:"+p), 403, "origins"},
		{"GET on /api/start", reqSpec{method: "GET", path: "/api/start"}, 405, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := h.do(t, tc.spec)
			if code != tc.code {
				t.Fatalf("status = %d, want %d (body: %s)", code, tc.code, body)
			}
			if tc.msg != "" && !strings.Contains(body, tc.msg) {
				t.Errorf("body %q does not contain %q", body, tc.msg)
			}
		})
	}
	if n := h.callCount(); n != 0 {
		t.Fatalf("Start was called %d times for rejected requests", n)
	}

	// The same request with valid headers does start.
	if code, body := h.postStart(t, good); code != 200 {
		t.Fatalf("valid request got %d: %s", code, body)
	}
}

func post(body string) reqSpec {
	return reqSpec{method: "POST", path: "/api/start", body: body, contentType: "application/json"}
}

func withHost(s reqSpec, host string) reqSpec { s.host = host; return s }

func withOrigin(s reqSpec, origin string) reqSpec { s.origin = origin; return s }

func TestFontsAreServedFromThePage(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	_, css, _ := h.do(t, reqSpec{path: "/style.css"})
	for _, p := range []string{"/fonts/manrope-latin.woff2", "/fonts/manrope-latin-ext.woff2"} {
		code, body, hdr := h.do(t, reqSpec{path: p})
		if code != 200 || !strings.HasPrefix(body, "wOF2") || hdr.Get("Content-Type") != "font/woff2" {
			t.Errorf("GET %s: status %d, type %q", p, code, hdr.Get("Content-Type"))
		}
		if !strings.Contains(css, `url("`+p+`")`) {
			t.Errorf("style.css does not load %s", p)
		}
		if code, _, _ := h.do(t, reqSpec{path: p, host: "evil.example:" + strconv.Itoa(h.port)}); code != 403 {
			t.Errorf("GET %s with a foreign Host: status %d, want 403", p, code)
		}
	}
}

func TestOtherRoutesRejectBadHost(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	for _, path := range []string{"/", "/api/options", "/app.js", "/style.css"} {
		code, _, _ := h.do(t, reqSpec{path: path, host: "evil.example:" + strconv.Itoa(h.port)})
		if code != 403 {
			t.Errorf("GET %s with a foreign Host: status %d, want 403", path, code)
		}
	}
	if code, _, _ := h.do(t, reqSpec{path: "/nothing-here"}); code != 404 {
		t.Errorf("unknown path: status %d, want 404", code)
	}
}

func TestStartSuccess(t *testing.T) {
	h := newHarness(t, linuxInfo(true), true)
	h.result = func() (handle, error) { return newFakeHandle("http://127.0.0.1:8123"), nil }
	started := make(chan handle, 1)
	h.app.onStarted = func(x handle) { started <- x }

	// localhost is an accepted Host too.
	code, body, _ := h.do(t, withHost(post(`{"model":"small-q4","backend":"cuda","port":8123}`), "localhost:"+strconv.Itoa(h.port)))
	if code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	var resp map[string]string
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["url"] != "http://127.0.0.1:8123/" {
		t.Errorf("url = %q", resp["url"])
	}
	select {
	case <-started:
	default:
		t.Error("onStarted was not called")
	}

	if h.callCount() != 1 {
		t.Fatalf("Start called %d times", h.callCount())
	}
	got := h.calls[0]
	if got.PackRoot != "packdir" || got.ModelID != "small-q4" || got.Backend != "cuda" || got.Port != 8123 ||
		got.OS != "linux" || got.Arch != "amd64" {
		t.Errorf("launch options = %+v", got)
	}
	if got.GPULayers != -1 {
		t.Errorf("GPULayers = %d, want -1 (a 1 GiB model fits in 12 GiB of VRAM)", got.GPULayers)
	}
	if got.Host != "" {
		t.Errorf("Host = %q: the default 127.0.0.1 must be used", got.Host)
	}

	// A second start while one is running is refused.
	code, body = h.postStart(t, `{"model":"small-q4","backend":"cpu"}`)
	if code != http.StatusConflict {
		t.Errorf("second start: status %d (%s), want 409", code, body)
	}
	if h.callCount() != 1 {
		t.Errorf("Start called again: %d calls", h.callCount())
	}
	if err := h.app.stopServer(); err != nil {
		t.Fatal(err)
	}
}

func TestStopEndpoint(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	fh := newFakeHandle("http://127.0.0.1:8123")
	h.result = func() (handle, error) { return fh, nil }
	if code, body := h.postStart(t, `{"model":"small-q4","backend":"cpu"}`); code != 200 {
		t.Fatalf("start: status %d: %s", code, body)
	}
	stop := reqSpec{method: "POST", path: "/api/stop"}

	// Wrong method, foreign Host and foreign Origin are refused and stop nothing.
	if code, _, _ := h.do(t, reqSpec{path: "/api/stop"}); code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/stop: status %d, want 405", code)
	}
	if code, _, _ := h.do(t, withHost(stop, "evil.example:"+strconv.Itoa(h.port))); code != 403 {
		t.Errorf("foreign Host: status %d, want 403", code)
	}
	if code, _, _ := h.do(t, withOrigin(stop, "http://evil.example")); code != 403 {
		t.Errorf("foreign Origin: status %d, want 403", code)
	}
	select {
	case <-fh.stopped:
		t.Fatal("a refused request stopped the server")
	case <-h.app.quit:
		t.Fatal("a refused request asked llm-run to quit")
	default:
	}

	code, body, _ := h.do(t, withOrigin(stop, "http://127.0.0.1:"+strconv.Itoa(h.port)))
	if code != 200 {
		t.Fatalf("stop: status %d: %s", code, body)
	}
	select {
	case <-fh.stopped:
	default:
		t.Error("the server was not stopped")
	}
	select {
	case <-h.app.quit:
	default:
		t.Error("llm-run was not asked to quit")
	}
	if !h.app.stopRequested() {
		t.Error("stopRequested is false")
	}
}

func TestStopWithoutServerStillQuits(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	if code, body, _ := h.do(t, reqSpec{method: "POST", path: "/api/stop"}); code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	select {
	case <-h.app.quit:
	default:
		t.Error("llm-run was not asked to quit")
	}
}

func TestPageHasRunningPanel(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	_, page, _ := h.do(t, reqSpec{path: "/"})
	for _, want := range []string{`id="running"`, `id="open-chat"`, `id="stop"`, "Stop button"} {
		if !strings.Contains(page, want) {
			t.Errorf("page does not contain %q", want)
		}
	}
	if strings.Contains(page, "press Ctrl+C in the llm-run window") {
		t.Error("the page still asks for Ctrl+C in the llm-run window")
	}
	_, js, _ := h.do(t, reqSpec{path: "/app.js"})
	if strings.Contains(js, "location.assign") {
		t.Error("app.js still navigates away from the page after starting")
	}
	for _, want := range []string{`"/api/stop"`, `"noopener"`, "data.running", "showRunning(data.url, data.notice)"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
}

func TestPageNoticesThatLlmRunIsGone(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	_, page, _ := h.do(t, reqSpec{path: "/"})
	if !strings.Contains(page, `id="gone"`) {
		t.Error("page has no element for the llm-run-is-gone message")
	}
	_, js, _ := h.do(t, reqSpec{path: "/app.js"})
	for _, want := range []string{
		"llm-run is no longer running. Close this page; start llm-run again to use the pack.",
		`"/api/ping"`, "PING_MS = 2000", "setInterval(ping, PING_MS)", "pingFails >= 2",
		`startBtn.disabled = true`, `$("stop").disabled = true`, `$("open-chat").disabled = true`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	// Once gone, a late answer of a pending request must not change the page.
	for _, want := range []string{
		"var gone = false;", "gone = true;", "form.hidden = true;",
		"if (gone) { return; }", "if (gone || !body) { return; }",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	if i := strings.Index(js, "function showGone()"); i < 0 || !strings.Contains(js[i:], "form.hidden = true;") {
		t.Error("showGone does not hide the form")
	}
	if i := strings.Index(js, "function setBusy("); i < 0 || !strings.Contains(js[i:i+80], "if (gone) { return; }") {
		t.Error("setBusy does not check the gone flag first")
	}
	if i := strings.Index(js, ".catch(function (err) {"); i < 0 || !strings.Contains(js[i:i+80], "if (gone) { return; }") {
		t.Error("the catch of /api/start does not check the gone flag first")
	}
	if code, _, _ := h.do(t, reqSpec{path: "/api/ping"}); code != 200 {
		t.Errorf("GET /api/ping: status %d", code)
	}
}

func TestPageTextsFollowTheState(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	_, page, _ := h.do(t, reqSpec{path: "/"})
	for _, want := range []string{`id="page-title"`, `id="page-desc"`, `id="running-tag"`, `id="open-chat"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page does not contain %q", want)
		}
	}
	_, js, _ := h.do(t, reqSpec{path: "/app.js"})
	for _, want := range []string{
		`$("page-title").textContent = "Model running"`,
		`$("page-title").textContent = "Stopped"`,
		`$("running-tag").hidden = true`,
		`$("open-chat").setAttribute("aria-disabled", "true")`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	_, css, _ := h.do(t, reqSpec{path: "/style.css"})
	for _, want := range []string{`.btn[aria-disabled="true"]`, "cursor: not-allowed", `.btn--primary[aria-busy="true"]:disabled`, "cursor: progress"} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css does not contain %q", want)
		}
	}
	if strings.Contains(css, "pointer-events: none") {
		t.Error("style.css must not use pointer-events: none (it hides the not-allowed cursor)")
	}
	if strings.Index(css, `.btn--primary[aria-busy="true"]:disabled`) < strings.Index(css, `.btn:disabled, .btn[aria-disabled="true"]`) {
		t.Error("the busy style of Start must come after the generic disabled style")
	}
	for _, want := range []string{`startBtn.setAttribute("aria-busy", "true")`, `startBtn.removeAttribute("aria-busy")`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	// A clean Stop stops the ping before it shows "Stopped"; showGone hides the running texts.
	stopAt := strings.Index(js, `$("page-title").textContent = "Stopped"`)
	pingAt := strings.Index(js, "stopPing();")
	if pingAt < 0 || stopAt < 0 || pingAt > stopAt {
		t.Error("the Stop handler must call stopPing() before showing Stopped")
	}
	gone := js[strings.Index(js, "function showGone()"):]
	for _, want := range []string{`$("progress").hidden = true`, `$("running-text").hidden = true`, `$("running-tag").hidden = true`, `"Not running"`} {
		if !strings.Contains(gone, want) {
			t.Errorf("showGone does not contain %q", want)
		}
	}
}

func TestRunWhenPackIsLostStopsServerAndFails(t *testing.T) {
	root, _ := fakePack(t)
	var lost atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	urls := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			PackRoot:      root,
			Probes:        hw.Probes{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
			Start:         fakeStart,
			OpenBrowser:   func(u string) error { urls <- u; return nil },
			WatchInterval: 20 * time.Millisecond,
			WatchRead: func(string) error {
				if lost.Load() {
					return errors.New("gone")
				}
				return nil
			},
		})
	}()
	pageURL := <-urls
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Post(pageURL+"api/start", "application/json",
		strings.NewReader(`{"model":"tiny","backend":"cpu"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]string
	if err := json.Unmarshal(b, &out); err != nil || out["url"] == "" {
		t.Fatalf("start: status %d: %s", resp.StatusCode, b)
	}
	lost.Store(true)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), launch.LostMessage) {
			t.Fatalf("Run returned %v, want the lost message", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after the pack was lost")
	}
	if reachable(out["url"]) {
		t.Error("llama-server is still reachable after the pack was lost")
	}
}

func TestStartGPULayers(t *testing.T) {
	h := newHarness(t, linuxInfo(true), true)
	// A 40 GiB model does not fit in 12 GiB of VRAM: run on CPU (0 layers).
	if code, body := h.postStart(t, `{"model":"big-q8","backend":"cuda"}`); code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	if got := h.calls[0].GPULayers; got != 0 {
		t.Errorf("GPULayers = %d, want 0 for a model larger than VRAM", got)
	}
}

func TestStartFailureAllowsRetry(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	h.result = func() (handle, error) { return nil, errors.New("port 8123 on 127.0.0.1 is already in use") }
	code, body := h.postStart(t, `{"model":"small-q4","backend":"cpu","port":8123}`)
	if code != 500 || !strings.Contains(body, "already in use") {
		t.Fatalf("failed start: status %d, body %s", code, body)
	}
	h.result = func() (handle, error) { return newFakeHandle("http://127.0.0.1:8124"), nil }
	if code, body := h.postStart(t, `{"model":"small-q4","backend":"cpu","port":8124}`); code != 200 {
		t.Fatalf("retry: status %d, body %s", code, body)
	}
}

func TestPageServedWithoutExternalReferences(t *testing.T) {
	h := newHarness(t, linuxInfo(false), true)
	code, page, hdr := h.do(t, reqSpec{path: "/"})
	if code != 200 {
		t.Fatalf("GET /: status %d", code)
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	for _, want := range []string{"<html lang=\"en\"", "Start", "id=\"model-title\"", "id=\"backend-title\"", "role=\"radiogroup\"", "<label for=\"port\"", "/app.js", "/style.css"} {
		if !strings.Contains(page, want) {
			t.Errorf("page does not contain %q", want)
		}
	}
	csp := hdr.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "font-src 'self'") || strings.Contains(csp, "http") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
	if hdr.Get("Cache-Control") != "no-store" || hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing hardening headers: %v", hdr)
	}

	external := regexp.MustCompile(`(?i)https?://|wss?://|\b(src|href|action)\s*=\s*["']?//|url\(\s*["']?(https?:)?//|@import|\.\./`)
	for _, path := range []string{"/", "/app.js", "/style.css"} {
		code, body, _ := h.do(t, reqSpec{path: path})
		if code != 200 || body == "" {
			t.Fatalf("GET %s: status %d, %d bytes", path, code, len(body))
		}
		if m := external.FindString(body); m != "" {
			t.Errorf("%s contains an external reference: %q", path, m)
		}
		if strings.Contains(body, "innerHTML") {
			t.Errorf("%s uses innerHTML", path)
		}
	}
	// Every script, stylesheet and link in the page is a same-origin absolute path.
	for _, m := range regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		if !strings.HasPrefix(m[1], "/") || strings.HasPrefix(m[1], "//") {
			t.Errorf("page references %q, which is not a local path", m[1])
		}
	}
}

// ---- integration with the real launcher and a fake llama-server ----

func fakePack(t *testing.T) (root, goos string) {
	t.Helper()
	goos = runtime.GOOS
	if goos == "darwin" {
		goos = "macos"
	}
	root = t.TempDir()
	data := bytes.Repeat([]byte("GGUF-fake-model-"), 256)
	if err := os.MkdirAll(filepath.Join(root, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "models", "tiny.gguf"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	name := "llama-server"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	rel := "bin/" + goos + "/cpu"
	dir := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), exe, 0o755); err != nil {
		t.Fatal(err)
	}

	m := manifest.New()
	m.Models = []manifest.Model{{ID: "tiny", Path: "models/tiny.gguf", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}}
	m.Runtimes = []manifest.Runtime{{OS: goos, Arch: runtime.GOARCH, Backend: "cpu", Path: rel}}
	if err := manifest.Save(root, m); err != nil {
		t.Fatal(err)
	}
	return root, goos
}

// fakeStart runs the real launcher with the test binary as llama-server.
func fakeStart(ctx context.Context, o launch.Options) (*launch.Server, error) {
	o.ExtraEnv = append(o.ExtraEnv, "PLLM_FAKE_SERVER=1")
	o.HealthTimeout = 30 * time.Second
	return launch.Start(ctx, o)
}

func httpGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func reachable(url string) bool {
	code, _ := (func() (int, string) {
		resp, err := (&http.Client{Timeout: 500 * time.Millisecond}).Get(url)
		if err != nil {
			return 0, ""
		}
		resp.Body.Close()
		return resp.StatusCode, ""
	})()
	return code != 0
}

type runResult struct {
	err  error
	logs *syncBuffer
}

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

// startRun starts Run on a synthetic pack and returns the page URL.
func startRun(t *testing.T, root string) (pageURL string, cancel context.CancelFunc, done chan runResult) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	urls := make(chan string, 1)
	logs := &syncBuffer{}
	done = make(chan runResult, 1)
	go func() {
		err := Run(ctx, Options{
			PackRoot:    root,
			Probes:      hw.Probes{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
			Start:       fakeStart,
			OpenBrowser: func(u string) error { urls <- u; return nil },
			Log:         logs,
		})
		done <- runResult{err, logs}
	}()
	select {
	case pageURL = <-urls:
	case r := <-done:
		t.Fatalf("Run returned early: %v", r.err)
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not open the browser in time")
	}
	return pageURL, cancel, done
}

func waitDone(t *testing.T, done chan runResult) runResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return in time")
		return runResult{}
	}
}

func TestRunStartsAndStopsServer(t *testing.T) {
	root, _ := fakePack(t)
	pageURL, cancel, done := startRun(t, root)

	if !strings.HasPrefix(pageURL, "http://127.0.0.1:") {
		t.Fatalf("page URL %q is not on 127.0.0.1", pageURL)
	}
	if code, body := httpGet(t, pageURL); code != 200 || !strings.Contains(body, "<title>") {
		t.Fatalf("page: status %d", code)
	}

	resp, err := (&http.Client{Timeout: 60 * time.Second}).Post(pageURL+"api/start", "application/json",
		strings.NewReader(`{"model":"tiny","backend":"cpu","port":0}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("start: status %d: %s", resp.StatusCode, b)
	}
	var out map[string]string
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	chat := out["url"]
	if !strings.HasPrefix(chat, "http://127.0.0.1:") {
		t.Fatalf("chat URL = %q", chat)
	}
	if code, body := httpGet(t, chat); code != 200 || !strings.Contains(body, "fake chat") {
		t.Fatalf("chat: status %d body %q", code, body)
	}

	cancel()
	r := waitDone(t, done)
	if r.err != nil {
		t.Fatalf("Run returned %v after cancel", r.err)
	}
	if reachable(chat) {
		t.Error("llama-server is still reachable after Run returned")
	}
	if reachable(pageURL) {
		t.Error("the selector page is still reachable after Run returned")
	}
	if !strings.Contains(r.logs.String(), "Selector page: "+pageURL) {
		t.Errorf("log does not mention the page URL: %q", r.logs.String())
	}
}

func TestRunStopsFromThePage(t *testing.T) {
	root, _ := fakePack(t)
	pageURL, _, done := startRun(t, root)
	c := &http.Client{Timeout: 60 * time.Second}
	resp, err := c.Post(pageURL+"api/start", "application/json", strings.NewReader(`{"model":"tiny","backend":"cpu"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]string
	if err := json.Unmarshal(b, &out); err != nil || out["url"] == "" {
		t.Fatalf("start: status %d: %s", resp.StatusCode, b)
	}
	resp, err = c.Post(pageURL+"api/stop", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("stop: status %d", resp.StatusCode)
	}
	if r := waitDone(t, done); r.err != nil {
		t.Fatalf("Run returned %v after Stop", r.err)
	}
	if reachable(out["url"]) {
		t.Error("llama-server is still reachable after Stop")
	}
	if reachable(pageURL) {
		t.Error("the selector page is still reachable after Stop")
	}
}

func TestRunReturnsErrorWhenServerDies(t *testing.T) {
	root, _ := fakePack(t)
	pageURL, _, done := startRun(t, root)

	resp, err := (&http.Client{Timeout: 60 * time.Second}).Post(pageURL+"api/start", "application/json",
		strings.NewReader(`{"model":"tiny","backend":"cpu"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]string
	if err := json.Unmarshal(b, &out); err != nil || out["url"] == "" {
		t.Fatalf("start: status %d: %s", resp.StatusCode, b)
	}
	httpGet(t, out["url"]+"quit")

	r := waitDone(t, done)
	if r.err == nil || !strings.Contains(r.err.Error(), "stopped unexpectedly") {
		t.Fatalf("Run returned %v, want a 'stopped unexpectedly' error", r.err)
	}
}

func TestRunErrors(t *testing.T) {
	ctx := context.Background()
	probes := hw.Probes{GOOS: "linux", GOARCH: "amd64"}

	if err := Run(ctx, Options{Probes: probes}); err == nil {
		t.Error("empty PackRoot: want an error")
	}
	if err := Run(ctx, Options{PackRoot: t.TempDir(), Probes: probes}); err == nil || !strings.Contains(err.Error(), "pack.json") {
		t.Errorf("folder without pack.json: err = %v", err)
	}

	dir := t.TempDir()
	m := manifest.New()
	if err := manifest.Save(dir, m); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, Options{PackRoot: dir, Probes: probes}); err == nil || !strings.Contains(err.Error(), "no models") {
		t.Errorf("pack without models: err = %v", err)
	}

	m = testManifest(false)
	m.Runtimes = []manifest.Runtime{{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu"}}
	if err := manifest.Save(dir, m); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, Options{PackRoot: dir, Probes: probes}); err == nil || !strings.Contains(err.Error(), "no runtime for linux/amd64") {
		t.Errorf("pack without a runtime for this system: err = %v", err)
	}

	if err := Run(ctx, Options{PackRoot: dir, Probes: probes, Port: 70000}); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("bad selector port: err = %v", err)
	}

	// A busy selector port is reported clearly.
	m.Runtimes = testManifest(false).Runtimes
	if err := manifest.Save(dir, m); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	busy := l.Addr().(*net.TCPAddr).Port
	if err := Run(ctx, Options{PackRoot: dir, Probes: probes, Port: busy, OpenBrowser: func(string) error { return nil }}); err == nil ||
		!strings.Contains(err.Error(), "cannot listen") {
		t.Errorf("busy port: err = %v", err)
	}
}

func TestRunSurvivesBrowserFailure(t *testing.T) {
	dir := t.TempDir()
	if err := manifest.Save(dir, testManifest(false)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	logs := &syncBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			PackRoot:    dir,
			Probes:      hw.Probes{GOOS: "linux", GOARCH: "amd64"},
			OpenBrowser: func(string) error { return errors.New("no browser here") },
			Log:         logs,
		})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "Could not open a browser") {
		if time.Now().After(deadline) {
			t.Fatalf("no browser warning in the log: %q", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestBackendsHelper(t *testing.T) {
	m := testManifest(true)
	if got := strings.Join(Backends(m, "linux", "amd64"), ","); got != "cuda,vulkan,cpu" {
		t.Errorf("linux/amd64 = %s", got)
	}
	if got := Backends(m, "windows", "amd64"); len(got) != 1 || got[0] != "cuda" {
		t.Errorf("windows/amd64 = %v", got)
	}
	if got := Backends(m, "macos", "arm64"); len(got) != 0 {
		t.Errorf("macos/arm64 = %v", got)
	}
}

func TestOptionsReportRunningState(t *testing.T) {
	h := newHarness(t, linuxInfo(true), true)
	h.result = func() (handle, error) { return newFakeHandle("http://127.0.0.1:8123"), nil }
	read := func() optionsResponse {
		code, body, _ := h.do(t, reqSpec{path: "/api/options"})
		if code != 200 {
			t.Fatalf("options: status %d: %s", code, body)
		}
		var o optionsResponse
		if err := json.Unmarshal([]byte(body), &o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	if o := read(); o.Running || o.URL != "" {
		t.Errorf("before start: running=%v url=%q", o.Running, o.URL)
	}
	if code, body := h.postStart(t, `{"model":"small-q4","backend":"cuda","port":8123}`); code != 200 {
		t.Fatalf("start: status %d: %s", code, body)
	}
	if o := read(); !o.Running || o.URL != "http://127.0.0.1:8123/" {
		t.Errorf("after start: running=%v url=%q", o.Running, o.URL)
	}
	if code, _ := h.postStart(t, `{"model":"small-q4","backend":"cuda"}`); code != http.StatusConflict {
		t.Errorf("second start: status %d, want 409", code)
	}
}

// fallbackHandle is a started server whose usual port was busy.
type fallbackHandle struct{ *fakeHandle }

func (fallbackHandle) PortFallback() bool { return true }

func TestStartPassesPreferredPortAndExtraArgs(t *testing.T) {
	h := newHarness(t, linuxInfo(false), false)
	h.app.preferredPort = 18420
	h.app.extraArgs = []string{"--tools", "read_file"}
	code, out := h.postStart(t, `{"model":"small-q4","backend":"cpu","port":0}`)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, out)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.calls) != 1 {
		t.Fatalf("calls %d", len(h.calls))
	}
	o := h.calls[0]
	if o.Port != 0 || o.PreferredPort != 18420 || strings.Join(o.ExtraArgs, " ") != "--tools read_file" {
		t.Fatalf("options %+v", o)
	}
	if strings.Contains(out, "usual port was busy") {
		t.Fatalf("no notice expected: %s", out)
	}
}

func TestFileToolsOnlyWhenTheBoxIsTicked(t *testing.T) {
	h := newHarness(t, linuxInfo(false), false)
	h.app.fileToolsArgs = []string{"--tools", "read_file"}
	if !h.app.options().FileTools {
		t.Fatal("the page should be told to offer the box")
	}
	if code, out := h.postStart(t, `{"model":"small-q4","backend":"cpu","file_tools":false}`); code != http.StatusOK {
		t.Fatalf("status %d: %s", code, out)
	}
	h.mu.Lock()
	o := h.calls[0]
	h.mu.Unlock()
	if len(o.ExtraArgs) != 0 || o.WorkDir != "" {
		t.Fatalf("box off must add nothing: %+v", o)
	}

	h2 := newHarness(t, linuxInfo(false), false)
	h2.app.fileToolsArgs = []string{"--tools", "read_file"}
	if code, out := h2.postStart(t, `{"model":"small-q4","backend":"cpu","file_tools":true}`); code != http.StatusOK {
		t.Fatalf("status %d: %s", code, out)
	}
	h2.mu.Lock()
	o = h2.calls[0]
	h2.mu.Unlock()
	if strings.Join(o.ExtraArgs, " ") != "--tools read_file" || o.WorkDir != h2.app.root {
		t.Fatalf("box on must add the tools and start in the pack: %+v", o)
	}
}

func TestStartPassesTheThreadsOfThePage(t *testing.T) {
	h := newHarness(t, linuxInfo(false), false)
	if code, out := h.postStart(t, `{"model":"small-q4","backend":"cpu","threads":8}`); code != http.StatusOK {
		t.Fatalf("status %d: %s", code, out)
	}
	h.mu.Lock()
	got := h.calls[0].Threads
	h.mu.Unlock()
	if got != 8 {
		t.Fatalf("threads %d, want 8", got)
	}
}

func TestStartRejectsAThreadCountOutOfRange(t *testing.T) {
	for _, body := range []string{
		`{"model":"small-q4","backend":"cpu","threads":-1}`,
		`{"model":"small-q4","backend":"cpu","threads":1025}`,
	} {
		h := newHarness(t, linuxInfo(false), false)
		if code, _ := h.postStart(t, body); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, code)
		}
		h.mu.Lock()
		n := len(h.calls)
		h.mu.Unlock()
		if n != 0 {
			t.Errorf("%s: a server was started", body)
		}
	}
}

func TestFileToolsRefusedWhenNotOffered(t *testing.T) {
	h := newHarness(t, linuxInfo(false), false)
	if h.app.options().FileTools {
		t.Fatal("no box expected without FileToolsArgs")
	}
	if code, _ := h.postStart(t, `{"model":"small-q4","backend":"cpu","file_tools":true}`); code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", code)
	}
}

func TestStartReportsPortFallback(t *testing.T) {
	h := newHarness(t, linuxInfo(false), false)
	h.result = func() (handle, error) { return fallbackHandle{newFakeHandle("http://127.0.0.1:9999")}, nil }
	code, out := h.postStart(t, `{"model":"small-q4","backend":"cpu","port":0}`)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, out)
	}
	var body struct {
		URL    string `json:"url"`
		Notice string `json:"notice"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.Notice, "usual port was busy") {
		t.Fatalf("notice %q", body.Notice)
	}
	// A reload of the page gets the same notice.
	code, out, _ = h.do(t, reqSpec{path: "/api/options"})
	if code != http.StatusOK || !strings.Contains(out, "usual port was busy") {
		t.Fatalf("options %d: %s", code, out)
	}
}

// A pack with a Windows runtime for each processor type offers each PC the
// backends of its own processor; an ARM PC whose pack has no ARM runtime is
// offered the x64 ones (they run under emulation).
func TestBackendsWithBothWindowsProcessors(t *testing.T) {
	x64 := manifest.Runtime{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu"}
	vulkanARM := manifest.Runtime{OS: "windows", Arch: "arm64", Backend: "vulkan", Path: "bin/windows-arm64/vulkan"}
	cpuARM := manifest.Runtime{OS: "windows", Arch: "arm64", Backend: "cpu", Path: "bin/windows-arm64/cpu"}

	both := manifest.New()
	both.Runtimes = []manifest.Runtime{x64, vulkanARM, cpuARM}
	if got := strings.Join(Backends(both, "windows", "amd64"), ","); got != "cpu" {
		t.Errorf("x64 PC = %s", got)
	}
	if got := strings.Join(Backends(both, "windows", "arm64"), ","); got != "vulkan,cpu" {
		t.Errorf("ARM PC = %s", got)
	}

	x64Only := manifest.New()
	x64Only.Runtimes = []manifest.Runtime{x64}
	if got := strings.Join(Backends(x64Only, "windows", "arm64"), ","); got != "cpu" {
		t.Errorf("ARM PC with an x64-only pack = %s, want the emulated x64 one", got)
	}
	// Linux does not emulate x64 on ARM: no fallback there.
	linux := manifest.New()
	linux.Runtimes = []manifest.Runtime{{OS: "linux", Arch: "amd64", Backend: "cpu", Path: "bin/linux/cpu"}}
	if got := Backends(linux, "linux", "arm64"); len(got) != 0 {
		t.Errorf("linux arm64 with an x64 pack = %v", got)
	}
}
