package selector

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/hw"
	"github.com/pamayaza/portable-llm/src/internal/launch"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/webfont"
)

//go:embed index.html app.js style.css
var assets embed.FS

const (
	listenHost = "127.0.0.1"
	// minPort is the lowest port the user may ask llama-server to use; lower
	// ports are reserved for system services.
	minPort = 1024
	maxPort = 65535
	// maxThreads only catches typos; llama-server copes with larger values.
	maxThreads = 1024
	// maxBody caps the size of the JSON body of POST /api/start.
	maxBody = 4 << 10
	// healthTimeout is how long launch.Start waits for the model to load.
	healthTimeout = 5 * time.Minute
)

// Options configures Run.
type Options struct {
	// PackRoot is the pack folder (the one holding pack.json).
	PackRoot string
	// Port is the port the selector page listens on (always on 127.0.0.1);
	// 0 picks a free one. It is not the port of llama-server, which the user
	// chooses in the page.
	Port int
	// Probes are used to detect the hardware. A zero value (no GOOS and no
	// GOARCH) means hw.DefaultProbes().
	Probes hw.Probes
	// Start launches llama-server; nil means launch.Start.
	Start func(ctx context.Context, o launch.Options) (*launch.Server, error)
	// OpenBrowser opens the selector page; nil means DefaultOpenBrowser. An
	// error is reported on Log but does not stop Run.
	OpenBrowser func(url string) error
	// Log receives short progress messages; nil discards them.
	Log io.Writer
	// CtxSize is the context size passed to every server started from the
	// page; 0 means launch.DefaultCtxSize.
	CtxSize int
	// PreferredPort is the port tried for a server started from the page when
	// the user leaves the port empty (launch.Options.PreferredPort); 0 means
	// any free port.
	PreferredPort int
	// ExtraArgs are added to the llama-server command line of every server
	// started from the page.
	ExtraArgs []string
	// FileToolsArgs are the llama-server arguments that let the model read
	// files. When not empty, the page offers a box for them (off by default);
	// they are added only when the user ticks it, and the server then starts in
	// the pack folder. Empty means the page does not offer the box.
	FileToolsArgs []string
	// WatchInterval is how often the pack is checked; 0 means
	// launch.DefaultWatchInterval. Tests set it to something short.
	WatchInterval time.Duration
	// WatchRead does one check of the pack folder; nil means launch.ReadPack.
	WatchRead func(packRoot string) error
}

// portFallbackNotice is shown when the usual port was busy. A browser keeps
// the chat list per address, so conversations saved on the usual port do not
// show up on another one.
const portFallbackNotice = "The usual port was busy, so another one is used. Conversations saved in earlier runs belong to the usual port and are not listed here."

// handle is what the page handlers need from a started server. It exists so
// tests can inject servers without a real process.
type handle interface {
	URL() string
	Stop() error
	Wait() error
}

type startFunc func(ctx context.Context, o launch.Options) (handle, error)

type launched struct{ s *launch.Server }

func (l launched) URL() string { return l.s.URL }
func (l launched) Stop() error { return l.s.Stop() }
func (l launched) Wait() error { return l.s.Wait() }

// PortFallback reports that the preferred port was busy and another one was used.
func (l launched) PortFallback() bool { return l.s.PortFallback }
func adapt(f func(context.Context, launch.Options) (*launch.Server, error)) startFunc {
	if f == nil {
		f = launch.Start
	}
	return func(ctx context.Context, o launch.Options) (handle, error) {
		s, err := f(ctx, o)
		if err != nil {
			return nil, err
		}
		if s == nil {
			return nil, errors.New("the launcher returned no server")
		}
		return launched{s}, nil
	}
}

// Run serves the selector page on 127.0.0.1 and blocks until ctx is
// cancelled, the started llama-server stops by itself, or the page server
// fails. A server started from the page is stopped before Run returns.
func Run(ctx context.Context, o Options) error {
	if o.PackRoot == "" {
		return errors.New("selector: PackRoot is empty")
	}
	if o.Port < 0 || o.Port > maxPort {
		return fmt.Errorf("selector port %d is out of range (0-%d; 0 picks a free port)", o.Port, maxPort)
	}
	m, err := manifest.Load(o.PackRoot)
	if err != nil {
		return fmt.Errorf("cannot load the pack at %q: %w", o.PackRoot, err)
	}
	probes := o.Probes
	if probes.GOOS == "" && probes.GOARCH == "" {
		probes = hw.DefaultProbes()
	}
	info := hw.Detect(probes)

	if len(m.Models) == 0 {
		return errors.New("this pack has no models; add one with the pack tool")
	}
	if len(Backends(m, info.OS, info.Arch)) == 0 {
		return fmt.Errorf("this pack has no runtime for %s/%s; add one with the pack tool", info.OS, info.Arch)
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(listenHost, strconv.Itoa(o.Port)))
	if err != nil {
		return fmt.Errorf("cannot listen on %s:%d for the selector page: %w", listenHost, o.Port, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	exited := make(chan error, 1)
	a := newApp(runCtx, o.PackRoot, m, info, port, adapt(o.Start))
	a.log = o.Log
	a.ctxSize = o.CtxSize
	a.preferredPort = o.PreferredPort
	a.extraArgs = o.ExtraArgs
	a.fileToolsArgs = o.FileToolsArgs
	a.onStarted = func(h handle) {
		go func() { exited <- h.Wait() }()
	}

	srv := &http.Server{
		Handler:           a.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	url := fmt.Sprintf("http://%s:%d/", listenHost, port)
	a.logf("Selector page: %s (press Ctrl+C or use Stop on the page to quit)\n", url)
	open := o.OpenBrowser
	if open == nil {
		open = DefaultOpenBrowser
	}
	if err := open(url); err != nil {
		a.logf("Could not open a browser (%v). Open %s yourself.\n", err, url)
	}

	// The watcher runs from here on, so it also covers a model that is still
	// loading; losing the pack then cancels runCtx below and aborts the start.
	lost := make(chan struct{})
	watchOpts := launch.WatchOptions{Interval: o.WatchInterval, Read: o.WatchRead}
	stopWatch := launch.Watch(runCtx, o.PackRoot, watchOpts, func() { close(lost) })
	defer stopWatch()
	isLost := func() bool {
		select {
		case <-lost:
			return true
		default:
			return false
		}
	}
	lostErr := errors.New(launch.LostMessage)

	var result error
	select {
	case <-lost:
		// The caller prints the error once; the server is stopped below.
		result = lostErr
	case <-ctx.Done():
	case <-a.quit:
		// Stop was pressed on the page; the server is already stopped.
	case err := <-serveErr:
		result = fmt.Errorf("the selector page server failed: %w", err)
	case err := <-exited:
		if a.stopRequested() {
			break
		}
		// A pulled stick can kill llama-server (bus error) before the watcher
		// has seen two failed checks: report that, not a crash.
		if isLost() || launch.PackUnreadable(o.PackRoot, watchOpts) {
			result = lostErr
			break
		}
		if err != nil {
			result = fmt.Errorf("llama-server stopped unexpectedly: %w", err)
		} else {
			result = errors.New("llama-server stopped unexpectedly")
		}
	}

	// Abort a start that is still in progress, stop serving, then stop the server.
	cancel()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		_ = srv.Close()
	}
	if err := a.stopServer(); err != nil {
		if result == lostErr {
			// Keep the lost message alone; report this failure separately.
			a.logf("Could not stop llama-server: %v\n", err)
		} else {
			result = errors.Join(result, err)
		}
	}
	return result
}

// Backends returns the backends the pack has for the given OS and
// architecture, fastest first (cuda, vulkan, cpu).
func Backends(m *manifest.Manifest, osName, arch string) []string {
	arch = m.ArchFor(osName, arch)
	var found []string
	for _, rt := range m.Runtimes {
		if rt.OS == osName && rt.Arch == arch {
			found = append(found, rt.Backend)
		}
	}
	return hw.Fallbacks("cuda", found)
}

type app struct {
	ctx      context.Context // governs start-ups; cancelled when Run ends
	root     string
	m        *manifest.Manifest
	info     hw.Info
	backends []string
	port     int // the port the page itself listens on
	start    startFunc
	log      io.Writer
	ctxSize  int // context size for started servers; 0 = launch default

	preferredPort int      // port tried when the page leaves the port empty
	extraArgs     []string // extra llama-server arguments for started servers
	fileToolsArgs []string // added when the user ticks the file-tools box

	// onStarted, when set, is called once with each successfully started server.
	onStarted func(handle)

	// quit is closed when the page asks llm-run to stop (POST /api/stop).
	quit     chan struct{}
	quitOnce sync.Once

	mu        sync.Mutex
	starting  bool
	srv       handle
	notice    string // shown with the running panel, for example after a port fallback
	stopAsked bool   // set by POST /api/stop, so a server exit is not an error
}

func newApp(ctx context.Context, root string, m *manifest.Manifest, info hw.Info, port int, start startFunc) *app {
	return &app{
		ctx: ctx, root: root, m: m, info: info, port: port, start: start,
		backends: Backends(m, info.OS, info.Arch),
		quit:     make(chan struct{}),
	}
}

func (a *app) logf(format string, args ...any) {
	if a.log != nil {
		fmt.Fprintf(a.log, format, args...)
	}
}

// stopServer stops the server started from the page, if any.
func (a *app) stopServer() error {
	a.mu.Lock()
	h := a.srv
	a.mu.Unlock()
	if h == nil {
		return nil
	}
	return h.Stop()
}

func (a *app) stopRequested() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopAsked
}

func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.static("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /app.js", a.static("app.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /style.css", a.static("style.css", "text/css; charset=utf-8"))
	for _, p := range webfont.Paths {
		mux.HandleFunc("GET "+p, webfont.Handler(p))
	}
	mux.HandleFunc("GET /api/options", a.handleOptions)
	mux.HandleFunc("GET /api/ping", a.handlePing)
	mux.HandleFunc("POST /api/start", a.handleStart)
	mux.HandleFunc("POST /api/stop", a.handleStop)
	return a.guard(mux)
}

// guard rejects requests that could come from another web page: the Host
// header must name this very listener (a DNS-rebinding page would carry its
// own domain), and an Origin header, when present, must be this page.
func (a *app) guard(next http.Handler) http.Handler {
	port := strconv.Itoa(a.port)
	hostOK := func(h string) bool {
		return strings.EqualFold(h, listenHost+":"+port) || strings.EqualFold(h, "localhost:"+port)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; connect-src 'self'; "+
			"form-action 'none'; base-uri 'none'; frame-ancestors 'none'")

		if !hostOK(r.Host) {
			writeError(w, http.StatusForbidden, "unexpected Host header: use http://"+listenHost+":"+port+"/")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			if !hostOK(strings.TrimPrefix(origin, "http://")) || !strings.HasPrefix(origin, "http://") {
				writeError(w, http.StatusForbidden, "requests from other origins are not allowed")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handlePing is what the page polls to learn that llm-run is still alive.
func (a *app) handlePing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *app) static(name, contentType string) http.HandlerFunc {
	body, err := assets.ReadFile(name)
	if err != nil {
		panic(err) // the file is embedded at build time
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(body)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

type recommendation struct {
	Backend string `json:"backend"`
	Reason  string `json:"reason"`
}

type modelInfo struct {
	ID          string         `json:"id"`
	Size        int64          `json:"size"`
	Recommended recommendation `json:"recommended"`
}

type gpuInfo struct {
	Name      string `json:"name"`
	Vendor    string `json:"vendor"`
	VRAMBytes uint64 `json:"vram_bytes"`
}

type hardwareInfo struct {
	OS        string    `json:"os"`
	Arch      string    `json:"arch"`
	RAMBytes  uint64    `json:"ram_bytes"`
	GPUs      []gpuInfo `json:"gpus"`
	NvidiaSMI bool      `json:"nvidia_smi"`
	Vulkan    bool      `json:"vulkan"`
}

type optionsResponse struct {
	Models   []modelInfo `json:"models"`
	Backends []string    `json:"backends"`
	// Recommended is the recommendation for the first model; every model also
	// carries its own because the choice depends on the model size.
	Recommended recommendation `json:"recommended"`
	Hardware    hardwareInfo   `json:"hardware"`
	// FileTools is true when the page may offer the box that lets the model
	// read files on this computer.
	FileTools bool `json:"file_tools"`
	// Running is true once a model has been started from the page; URL is then
	// its chat address. The page uses it to show the panel again after a reload.
	Running bool   `json:"running"`
	URL     string `json:"url,omitempty"`
	// Notice is a short remark about the running model, or empty.
	Notice string `json:"notice,omitempty"`
}

func (a *app) recommend(size int64) recommendation {
	c := hw.Choose(a.info, a.backends, size)
	return recommendation{Backend: c.Backend, Reason: c.Reason}
}

func (a *app) options() optionsResponse {
	resp := optionsResponse{
		Models:    []modelInfo{},
		Backends:  append([]string{}, a.backends...),
		FileTools: len(a.fileToolsArgs) > 0,
		Hardware: hardwareInfo{
			OS: a.info.OS, Arch: a.info.Arch, RAMBytes: a.info.RAMBytes,
			NvidiaSMI: a.info.NvidiaSMI, Vulkan: a.info.Vulkan, GPUs: []gpuInfo{},
		},
	}
	for _, g := range a.info.GPUs {
		resp.Hardware.GPUs = append(resp.Hardware.GPUs, gpuInfo{Name: g.Name, Vendor: g.Vendor, VRAMBytes: g.VRAMBytes})
	}
	for _, md := range a.m.Models {
		resp.Models = append(resp.Models, modelInfo{ID: md.ID, Size: md.Size, Recommended: a.recommend(md.Size)})
	}
	if len(resp.Models) > 0 {
		resp.Recommended = resp.Models[0].Recommended
	}
	a.mu.Lock()
	if a.srv != nil {
		resp.Running = true
		resp.URL = strings.TrimRight(a.srv.URL(), "/") + "/"
		resp.Notice = a.notice
	}
	a.mu.Unlock()
	return resp
}

func (a *app) handleOptions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.options())
}

type startRequest struct {
	Model   string `json:"model"`
	Backend string `json:"backend"`
	Port    int    `json:"port"`
	// Threads is the number of CPU threads for generation; 0 leaves the choice
	// to llama-server.
	Threads int `json:"threads"`
	// FileTools asks to let the model read files on this computer.
	FileTools bool `json:"file_tools"`
}

// parseStart decodes the request body strictly.
func parseStart(w http.ResponseWriter, r *http.Request) (startRequest, error) {
	var req startRequest
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return req, errors.New("the Content-Type must be application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return req, errors.New("the request body is too large")
		}
		return req, fmt.Errorf("invalid request body: %w", err)
	}
	if dec.More() {
		return req, errors.New("invalid request body: unexpected data after the JSON object")
	}
	return req, nil
}

func quoteList(items []string) string {
	if len(items) == 0 {
		return "(none)"
	}
	sorted := append([]string(nil), items...)
	sort.Strings(sorted)
	return strings.Join(sorted, ", ")
}

// validate checks the request against the manifest and the system and
// returns the launch options.
func (a *app) validate(req startRequest) (launch.Options, error) {
	if req.Model == "" {
		return launch.Options{}, errors.New("model is required")
	}
	md, ok := a.m.FindModel(req.Model)
	if !ok {
		ids := make([]string, 0, len(a.m.Models))
		for _, m := range a.m.Models {
			ids = append(ids, m.ID)
		}
		return launch.Options{}, fmt.Errorf("model %q is not in this pack; available models: %s", req.Model, quoteList(ids))
	}
	if req.Backend == "" {
		return launch.Options{}, errors.New("backend is required")
	}
	found := false
	for _, b := range a.backends {
		if b == req.Backend {
			found = true
		}
	}
	if !found {
		return launch.Options{}, fmt.Errorf("backend %q is not in this pack for %s/%s; available backends: %s",
			req.Backend, a.info.OS, a.info.Arch, quoteList(a.backends))
	}
	if req.Port != 0 && (req.Port < minPort || req.Port > maxPort) {
		return launch.Options{}, fmt.Errorf("port %d is out of range: use 0 for a free port or a number from %d to %d", req.Port, minPort, maxPort)
	}
	if req.Port == a.port {
		return launch.Options{}, fmt.Errorf("port %d is used by this page; choose another one", req.Port)
	}
	if req.Threads < 0 || req.Threads > maxThreads {
		return launch.Options{}, fmt.Errorf("threads %d is out of range: use 0 to let llama-server choose, or a number from 1 to %d", req.Threads, maxThreads)
	}
	if req.FileTools && len(a.fileToolsArgs) == 0 {
		return launch.Options{}, errors.New("file tools are not available in this launcher")
	}
	opts := launch.Options{
		PackRoot:      a.root,
		ModelID:       md.ID,
		Backend:       req.Backend,
		OS:            a.info.OS,
		Arch:          a.info.Arch,
		Port:          req.Port,
		Threads:       req.Threads,
		PreferredPort: a.preferredPort,
		ExtraArgs:     append([]string(nil), a.extraArgs...),
		GPULayers:     hw.Choose(a.info, []string{req.Backend}, md.Size).GPULayers,
		CtxSize:       a.ctxSize,
		HealthTimeout: healthTimeout,
	}
	if req.FileTools {
		// Relative paths in the model's requests then start in the pack folder.
		opts.ExtraArgs = append(opts.ExtraArgs, a.fileToolsArgs...)
		opts.WorkDir = a.root
		a.logf("File tools are ON for this model: it can read any file this user can read on this PC.\n")
	}
	return opts, nil
}

func (a *app) handleStart(w http.ResponseWriter, r *http.Request) {
	req, err := parseStart(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	opts, err := a.validate(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	a.mu.Lock()
	if a.starting || a.srv != nil {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, "a model is already running or starting; stop llm-run and start it again to change it")
		return
	}
	a.starting = true
	a.mu.Unlock()

	a.logf("Starting %s with %s...\n", opts.ModelID, opts.Backend)
	h, err := a.start(a.ctx, opts)

	a.mu.Lock()
	a.starting = false
	if err == nil && a.ctx.Err() != nil {
		a.mu.Unlock()
		_ = h.Stop()
		writeError(w, http.StatusServiceUnavailable, "llm-run is shutting down")
		return
	}
	if err == nil {
		a.srv = h
		if f, ok := h.(interface{ PortFallback() bool }); ok && f.PortFallback() {
			a.notice = portFallbackNotice
		}
	}
	notice := a.notice
	a.mu.Unlock()

	if err != nil {
		a.logf("Start failed: %v\n", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if a.onStarted != nil {
		a.onStarted(h)
	}
	url := strings.TrimRight(h.URL(), "/") + "/"
	a.logf("Ready: %s\n", url)
	if notice != "" {
		a.logf("%s\n", notice)
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url, "notice": notice})
}

// handleStop stops the server started from the page, if any, and then asks Run
// to return, so nothing from llm-run keeps the USB stick busy. It does not
// eject the stick. It sits behind the same guard as every other route.
func (a *app) handleStop(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.stopAsked = true
	a.mu.Unlock()

	a.logf("Stopping on request from the page...\n")
	err := a.stopServer()
	if err != nil {
		a.logf("Stop failed: %v\n", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	} else {
		writeJSON(w, http.StatusOK, map[string]bool{"stopped": true})
	}
	// Run shuts the page server down gracefully, so this response is still sent.
	a.quitOnce.Do(func() { close(a.quit) })
}
