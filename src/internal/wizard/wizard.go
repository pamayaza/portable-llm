// Package wizard serves the llm-wizard page: a local web page on 127.0.0.1
// where a person creates a portable-llm USB stick step by step. The package
// holds the HTTP API behind the page (drives, releases, models, plan, build)
// and the build job that downloads and assembles the pack.
//
// The security design is the one of the selector package: the server listens
// on 127.0.0.1 only; every request must carry the right Host header and, when
// it has one, the right Origin; every API call must also carry a random key
// (the X-Wizard-Token header). The page address carries only a one-time launch
// key in its fragment, which the page trades once for that session key, so the
// session key is never in the console or in the arguments of the program that
// opens the browser, and the address is useless after the page has loaded it;
// request bodies are
// strict JSON with a size cap; the page is served from embedded files under a
// strict Content-Security-Policy.
package wizard

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/pamayaza/portable-llm/src/internal/drives"
	"github.com/pamayaza/portable-llm/src/internal/hf"
	"github.com/pamayaza/portable-llm/src/internal/releases"
	"github.com/pamayaza/portable-llm/src/internal/selector"
	"github.com/pamayaza/portable-llm/src/internal/webfont"
)

const (
	listenHost = "127.0.0.1"
	maxPort    = 65535
	// maxBody caps the size of the JSON body of every POST request.
	maxBody = 64 << 10
	// tokenHeader carries the key printed in the start-up address.
	tokenHeader = "X-Wizard-Token"
	// launchHeader carries the one-time key of the start-up address.
	launchHeader = "X-Wizard-Launch"
	// networkTimeout bounds one call to GitHub or Hugging Face made for a request.
	networkTimeout = 60 * time.Second
	// shutdownWait is how long Run waits for a cancelled build to clean up.
	shutdownWait = 30 * time.Second
	// DefaultLicenseBase is where the LICENSE of a llama.cpp release is read from
	// when its archive has none: <base><tag>/LICENSE.
	DefaultLicenseBase = "https://raw.githubusercontent.com/ggml-org/llama.cpp/"
)

var (
	tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
	// tagRe is the shape of a release tag the wizard accepts, such as "b12842".
	tagRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// Options configures Run. Every field is optional.
type Options struct {
	// Port is the port the page listens on (always on 127.0.0.1); 0 picks a free one.
	Port int
	// Listen opens the listener for the address it is given ("127.0.0.1:port");
	// nil means net.Listen on tcp. The listener must be on a loopback address.
	Listen func(addr string) (net.Listener, error)
	// Log receives short progress messages and the start-up address; nil discards them.
	Log io.Writer
	// OpenBrowser opens the page; nil means selector.DefaultOpenBrowser. An error
	// is reported on Log but does not stop Run.
	OpenBrowser func(url string) error
	// Token is the key every API call must carry. Default: a random 128-bit
	// value in hex. A custom value must be 16 to 128 letters, digits, '_' or '-'.
	Token string
	// ExeDir is where the llm-run programs are looked for; the sibling folders
	// "<ExeDir>/../<os>-<arch>" are searched for the other systems. Default: the
	// folder of the running program.
	ExeDir string
	// Drives lists the drives of this computer; nil means drives.List with the real system.
	Drives func() ([]drives.Drive, error)
	// Describe reports the free space and file system of a folder; nil means drives.Describe.
	Describe func(path string) (drives.Info, error)
	// Releases says where the llama.cpp releases are listed from.
	Releases releases.Options
	// HF says where Hugging Face is. Only BaseURL, Revision and Client are used:
	// the access token always comes from hf.TokenFromEnv.
	HF hf.Options
	// LicenseBase is where the LICENSE of a llama.cpp release is fetched from
	// when the archive has none. Default DefaultLicenseBase.
	LicenseBase string
	// SystemRoot is the root of the drive that holds the operating system, which
	// the wizard refuses to write to. Default: %SystemDrive%\ on Windows, "/" elsewhere.
	SystemRoot string
	// VCRuntimeFrom is the folder the Visual C++ runtime DLLs are copied from;
	// empty means the Windows system folder (see vcruntime.Options).
	VCRuntimeFrom string
	// VCRuntimeSystemDir overrides how the Windows system folder is found.
	VCRuntimeSystemDir func() string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// HostOS is the operating system of this computer as runtime.GOOS names it;
	// empty means runtime.GOOS. Formatting a drive is offered on Windows only.
	HostOS string
	// Format erases a drive and creates a file system on it; nil means
	// diskformat.Run. The checks of diskformat.Check have already passed.
	Format formatFunc

	// launchKey is the one-time key in the start-up address (see handleSession).
	launchKey string
}

// withDefaults returns o with every default filled in and validated.
func (o Options) withDefaults() (Options, error) {
	if o.Port < 0 || o.Port > maxPort {
		return o, fmt.Errorf("wizard port %d is out of range (0-%d; 0 picks a free port)", o.Port, maxPort)
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.OpenBrowser == nil {
		o.OpenBrowser = selector.DefaultOpenBrowser
	}
	if o.Token == "" {
		var err error
		if o.Token, err = randomKey(); err != nil {
			return o, err
		}
	} else if !tokenRe.MatchString(o.Token) {
		return o, errors.New("wizard: Token must be 16 to 128 letters, digits, '_' or '-'")
	}
	if o.launchKey == "" {
		var err error
		if o.launchKey, err = randomKey(); err != nil {
			return o, err
		}
	}
	if o.HostOS == "" {
		o.HostOS = runtime.GOOS
	}
	if o.ExeDir == "" {
		if exe, err := os.Executable(); err == nil {
			o.ExeDir = filepath.Dir(exe)
		}
	}
	if o.Drives == nil {
		o.Drives = func() ([]drives.Drive, error) { return drives.List(drives.DefaultProbes()) }
	}
	if o.Describe == nil {
		o.Describe = drives.Describe
	}
	if o.LicenseBase == "" {
		o.LicenseBase = DefaultLicenseBase
	}
	if !strings.HasSuffix(o.LicenseBase, "/") {
		o.LicenseBase += "/"
	}
	if o.SystemRoot == "" {
		o.SystemRoot = defaultSystemRoot()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o, nil
}

// randomKey returns a random 128-bit value in hex.
func randomKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cannot create the random key for the wizard page: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// defaultSystemRoot returns the root of the drive that holds the operating system.
func defaultSystemRoot() string {
	if runtime.GOOS != "windows" {
		return "/"
	}
	d := os.Getenv("SystemDrive")
	if d == "" {
		d = "C:"
	}
	return strings.TrimRight(d, `\/`) + `\`
}

// Run serves the wizard page on 127.0.0.1 and blocks until ctx is cancelled or
// the server fails. A build that is still running is cancelled first and given
// time to remove its temporary files.
func Run(ctx context.Context, o Options) error {
	o, err := o.withDefaults()
	if err != nil {
		return err
	}
	listen := o.Listen
	if listen == nil {
		listen = func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }
	}
	ln, err := listen(net.JoinHostPort(listenHost, strconv.Itoa(o.Port)))
	if err != nil {
		return fmt.Errorf("cannot listen on %s:%d for the wizard page: %w; close the program that uses that port or let the wizard pick a free one", listenHost, o.Port, err)
	}
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		_ = ln.Close()
		return errors.New("the wizard page must listen on 127.0.0.1 only, but the listener is on another address")
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	a := newApp(runCtx, o, tcp.Port)

	srv := &http.Server{
		Handler:           a.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	// The address carries a one-time launch key, never the session key: the
	// address ends up in the console and in the arguments of the program that
	// opens the browser, which other users of this computer may be able to read.
	// The key is in the fragment, which browsers never send to the server; the
	// page trades it for the session key (see handleSession).
	pageURL := fmt.Sprintf("http://%s:%d/#k=%s", listenHost, tcp.Port, o.launchKey)
	a.logf("Wizard page: %s (press Ctrl+C to quit)\n", pageURL)
	if err := o.OpenBrowser(pageURL); err != nil {
		a.logf("Could not open a browser (%v). Open the address above yourself.\n", err)
	}

	var result error
	select {
	case <-ctx.Done():
	case err := <-serveErr:
		result = fmt.Errorf("the wizard page server failed: %w", err)
	}

	cancel() // cancels a running build
	if !a.waitJobs(0) {
		a.logf("Stopping the build and cleaning up. Keep the stick plugged in. Pressing Ctrl+C again quits at once and may leave partial files.\n")
	}
	if !a.waitJobs(shutdownWait) {
		result = errors.Join(result, errors.New("a build did not stop in time; files may be left in the pack. The next build removes data/.runtime-add-* folders and .part files in models/ and licenses/ that are over 10 minutes old, except a .runtime-add-* folder with an \"old\" folder inside, which may be the only copy of a previous runtime. It does not clear data/tmp: only a build with the same choices reuses what is there, and you can delete the rest. A bin/<os>/<backend> folder that pack.json does not list may also remain: delete it before adding that runtime again"))
	}
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		_ = srv.Close()
	}
	return result
}

// app is the state behind the HTTP handlers.
type app struct {
	ctx   context.Context // governs builds; cancelled when Run ends
	o     Options
	port  int
	token string
	// launch is the one-time key of the start-up address; launchUsed is set
	// (under mu) once it has been traded for the token.
	launch     string
	launchUsed bool

	mu    sync.Mutex
	rels  map[string]releases.Release // releases listed in this session, by tag
	owned map[string]bool             // packs whose pack.json this session created
	// installed remembers the runtimes this session added: "<pack>|<system>" to
	// "<target id>|<release tag>".
	installed map[string]string
	jobs      map[string]*job
	running   *job
	// formatting is true while a drive is being formatted; a build cannot
	// start then.
	formatting bool
	jobsDone   sync.WaitGroup
	// activeJobs counts the builds that have not finished. It lets waitJobs(0)
	// answer at once; a WaitGroup cannot be polled.
	activeJobs atomic.Int32
}

func newApp(ctx context.Context, o Options, port int) *app {
	return &app{
		ctx: ctx, o: o, port: port, token: o.Token, launch: o.launchKey,
		rels:      map[string]releases.Release{},
		owned:     map[string]bool{},
		installed: map[string]string{},
		jobs:      map[string]*job{},
	}
}

func (a *app) logf(format string, args ...any) {
	fmt.Fprintf(a.o.Log, format, args...)
}

// scrub removes the Hugging Face token from s, as a last line of defence.
func (a *app) scrub(s string) string {
	if t := hf.TokenFromEnv(); t != "" {
		s = strings.ReplaceAll(s, t, "[redacted]")
	}
	return s
}

// say turns an error into a sentence for the page: no token, no "hf: " prefix,
// first letter in capitals.
func (a *app) say(err error) string {
	s := strings.TrimPrefix(a.scrub(err.Error()), "hf: ")
	if s == "" {
		return "Something went wrong."
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// waitJobs waits until every build has finished, at most d, and reports whether
// they all did. With d <= 0 it only checks, without waiting.
func (a *app) waitJobs(d time.Duration) bool {
	// startJob counts a build under mu, so taking mu here means a build that is
	// being started is either counted already or sees the cancelled context and
	// is refused.
	a.mu.Lock()
	idle := a.activeJobs.Load() == 0
	a.mu.Unlock()
	if idle {
		return true
	}
	if d <= 0 {
		return false
	}
	done := make(chan struct{})
	go func() { a.jobsDone.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.static("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /app.js", a.static("app.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /style.css", a.static("style.css", "text/css; charset=utf-8"))
	for _, p := range webfont.Paths {
		mux.HandleFunc("GET "+p, webfont.Handler(p))
	}
	mux.HandleFunc("POST /api/session", a.handleSession)
	mux.HandleFunc("GET /api/info", a.handleInfo)
	mux.HandleFunc("GET /api/drives", a.handleDrives)
	mux.HandleFunc("POST /api/folder", a.handleFolder)
	mux.HandleFunc("POST /api/format", a.handleFormat)
	mux.HandleFunc("GET /api/releases", a.handleReleases)
	mux.HandleFunc("GET /api/targets", a.handleTargets)
	mux.HandleFunc("POST /api/model/inspect", a.handleInspect)
	mux.HandleFunc("POST /api/plan", a.handlePlan)
	mux.HandleFunc("POST /api/build", a.handleBuild)
	mux.HandleFunc("GET /api/job", a.handleJob)
	mux.HandleFunc("POST /api/cancel", a.handleCancel)
	return a.guard(mux)
}

// guard rejects requests that could come from another web page: the Host
// header must name this very listener (a DNS-rebinding page would carry its own
// domain), an Origin header, when present, must be this page, and every API call
// must carry the key of this session.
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
			writeError(w, http.StatusForbidden, "Unexpected Host header: open the wizard with the address printed in its window (http://"+listenHost+":"+port+"/).")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			if !strings.HasPrefix(origin, "http://") || !hostOK(strings.TrimPrefix(origin, "http://")) {
				writeError(w, http.StatusForbidden, "Requests from other web pages are not allowed.")
				return
			}
		}
		// /api/session is the one call without the session key: it checks the
		// one-time launch key itself.
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/session" {
			got := r.Header.Get(tokenHeader)
			if subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) != 1 {
				writeError(w, http.StatusForbidden, "This request does not carry the wizard key. Open the wizard with the full address printed in its window; it ends with #k= followed by the key.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handleSession trades the one-time launch key of the start-up address for the
// session key. The launch key works once: after the page has loaded it, the
// address left in the console and in the arguments of the browser program
// opens nothing.
func (a *app) handleSession(w http.ResponseWriter, r *http.Request) {
	got := r.Header.Get(launchHeader)
	a.mu.Lock()
	ok := !a.launchUsed && subtle.ConstantTimeCompare([]byte(got), []byte(a.launch)) == 1
	if ok {
		a.launchUsed = true
	}
	a.mu.Unlock()
	if !ok {
		writeError(w, http.StatusForbidden, "This address does not work (any more): the address printed by llm-wizard can be opened only once. Stop llm-wizard with Ctrl+C, start it again and open the new address.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": a.token})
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

// decodeBody decodes the strict JSON body of a POST request into v. It returns
// the HTTP status and the message to answer with when the body is not
// acceptable; msg is empty when it is.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) (status int, msg string) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return http.StatusUnsupportedMediaType, "The Content-Type of the request must be application/json."
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return http.StatusRequestEntityTooLarge, fmt.Sprintf("The request is too large (the limit is %d KiB).", maxBody>>10)
		}
		return http.StatusBadRequest, fmt.Sprintf("The request is not valid: %v.", err)
	}
	// Only the end of the body may follow (More would miss a stray "}" or "]").
	if _, err := dec.Token(); err != io.EOF {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return http.StatusRequestEntityTooLarge, fmt.Sprintf("The request is too large (the limit is %d KiB).", maxBody>>10)
		}
		return http.StatusBadRequest, "The request is not valid: unexpected data after the JSON object."
	}
	return 0, ""
}

// system is an operating system and processor a pack can be made for, in the
// names of pack.json (windows, linux, macos; amd64, arm64).
type system struct{ os, arch string }

// launcherSystems are the systems the wizard reports a launcher for, in order.
var launcherSystems = []system{
	{"windows", "amd64"}, {"windows", "arm64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"macos", "amd64"}, {"macos", "arm64"},
}

// hostSystem is the system the wizard itself runs on.
func hostSystem() system {
	name := runtime.GOOS
	if name == "darwin" {
		name = "macos"
	}
	return system{name, runtime.GOARCH}
}

// dir is the folder name scripts/build.ps1 gives the programs of this system.
func (s system) dir() string {
	name := s.os
	if name == "macos" {
		name = "darwin"
	}
	return name + "-" + s.arch
}

// exeName is the file name of the llm-run program of this system in the
// build folder (dist/<os>-<arch>/), where every system but Windows uses llm-run.
func (s system) exeName() string {
	if s.os == "windows" {
		return "llm-run.exe"
	}
	return "llm-run"
}

// packName is the file name the llm-run program of this system gets next to
// pack.json. macOS has its own name so that Linux and macOS programs can sit
// in the same pack.
func (s system) packName() string {
	if s.os == "macos" {
		return "llm-run-macos"
	}
	return s.exeName()
}

// findLauncher looks for the llm-run program of a system: next to the wizard
// for the system it runs on, and in the sibling folder "<os>-<arch>" of the
// wizard's folder (the layout of dist/) for any system.
func (a *app) findLauncher(s system) (string, bool) {
	if a.o.ExeDir == "" {
		return "", false
	}
	var candidates []string
	if s == hostSystem() {
		candidates = append(candidates, filepath.Join(a.o.ExeDir, s.exeName()))
	}
	candidates = append(candidates, filepath.Join(filepath.Dir(a.o.ExeDir), s.dir(), s.exeName()))
	for _, c := range candidates {
		if fi, err := os.Lstat(c); err == nil && fi.Mode().IsRegular() {
			return c, true
		}
	}
	return "", false
}

type launcherInfo struct {
	OS    string `json:"os"`
	Arch  string `json:"arch"`
	Found bool   `json:"found"`
}

type infoResponse struct {
	OS        string         `json:"os"`
	Arch      string         `json:"arch"`
	Launchers []launcherInfo `json:"launchers"`
	HFToken   bool           `json:"hfToken"`
}

func (a *app) handleInfo(w http.ResponseWriter, r *http.Request) {
	h := hostSystem()
	resp := infoResponse{OS: h.os, Arch: h.arch, Launchers: []launcherInfo{}, HFToken: hf.TokenFromEnv() != ""}
	for _, s := range launcherSystems {
		_, found := a.findLauncher(s)
		resp.Launchers = append(resp.Launchers, launcherInfo{OS: s.os, Arch: s.arch, Found: found})
	}
	writeJSON(w, http.StatusOK, resp)
}

type driveJSON struct {
	Path       string   `json:"path"`
	Label      string   `json:"label"`
	FileSystem string   `json:"filesystem"`
	Size       uint64   `json:"size"`
	Free       uint64   `json:"free"`
	Removable  bool     `json:"removable"`
	System     bool     `json:"system"`
	CanFormat  bool     `json:"canFormat"`
	Warnings   []string `json:"warnings"`
}

func (a *app) handleDrives(w http.ResponseWriter, r *http.Request) {
	list, err := a.o.Drives()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "The wizard could not list the drives of this computer ("+a.say(err)+"). Type the folder of your USB stick by hand instead.")
		return
	}
	out := make([]driveJSON, 0, len(list))
	for _, d := range list {
		warnings := volumeWarnings(d.FileSystem, d.FreeBytes)
		if d.System {
			warnings = append([]string{"This is the drive that holds your operating system. Choose your USB stick instead."}, warnings...)
		} else if !d.Removable {
			warnings = append([]string{"This does not look like a USB stick (it is a fixed disk). Make sure it is the drive you want."}, warnings...)
		}
		out = append(out, driveJSON{
			Path: d.Path, Label: d.Label, FileSystem: d.FileSystem, Size: d.SizeBytes, Free: d.FreeBytes,
			Removable: d.Removable, System: d.System, CanFormat: a.canFormat(d), Warnings: warnings,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"drives": out})
}

// lowSpace is the free space below which a drive gets a warning.
const lowSpace = 1 << 30

// volumeWarnings words what a beginner should know about a file system and the
// free space of a drive.
func volumeWarnings(fsName string, free uint64) []string {
	warnings := []string{}
	switch kind := classifyFS(fsName); kind {
	case fsFAT:
		warnings = append(warnings, "This drive is formatted as FAT32, which cannot hold a file of 4 GiB or more, so larger models will not fit. Format the stick as exFAT or NTFS (this erases it) to use them.")
	case fsUnknown:
		warnings = append(warnings, "The wizard does not recognise the file system of this drive"+quoteFS(fsName)+", so it cannot tell whether large models fit.")
	}
	if free < lowSpace {
		warnings = append(warnings, "Less than 1 GiB is free on this drive, which is not enough for most models.")
	}
	return warnings
}

func quoteFS(name string) string {
	if strings.TrimSpace(name) == "" {
		return ""
	}
	return " (" + name + ")"
}

type fsKind int

const (
	fsUnknown fsKind = iota
	fsFAT
	fsLarge // a file system without the 4 GiB limit that the wizard knows
)

// classifyFS tells the FAT family (4 GiB file limit) from the file systems the
// wizard knows to have no such limit, and from the ones it does not know.
func classifyFS(name string) fsKind {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "fat", "fat12", "fat16", "fat32", "vfat", "msdos":
		return fsFAT
	case "ntfs", "exfat", "refs", "ext2", "ext3", "ext4", "apfs", "hfs", "hfs+", "hfsplus", "btrfs", "xfs", "f2fs", "zfs":
		return fsLarge
	}
	return fsUnknown
}

type folderRequest struct {
	Path string `json:"path"`
}

type folderResponse struct {
	Path       string   `json:"path"`
	Exists     bool     `json:"exists"`
	FileSystem string   `json:"filesystem"`
	Size       uint64   `json:"size"`
	Free       uint64   `json:"free"`
	Warnings   []string `json:"warnings"`
}

func (a *app) handleFolder(w http.ResponseWriter, r *http.Request) {
	var req folderRequest
	if status, msg := decodeBody(w, r, &req); msg != "" {
		writeError(w, status, msg)
		return
	}
	dest, info, err := a.checkDest(req.Path)
	var de *destError
	switch {
	case errors.As(err, &de) && de.missing:
		writeJSON(w, http.StatusOK, folderResponse{
			Path: de.path, Exists: false,
			Warnings: []string{"This folder does not exist yet. Create it first (the wizard only adds a sub-folder named pack inside an existing folder)."},
		})
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, folderResponse{
		Path: dest, Exists: true, FileSystem: info.FileSystem, Size: info.SizeBytes, Free: info.FreeBytes,
		Warnings: volumeWarnings(info.FileSystem, info.FreeBytes),
	})
}

type releaseJSON struct {
	Tag        string `json:"tag"`
	Published  string `json:"published"`
	Prerelease bool   `json:"prerelease"`
}

func (a *app) handleReleases(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), networkTimeout)
	defer cancel()
	list, err := releases.List(ctx, a.o.Releases)
	if err != nil {
		writeError(w, http.StatusBadGateway, a.say(err)+".")
		return
	}
	out := []releaseJSON{}
	usable := make([]releases.Release, 0, len(list))
	a.mu.Lock()
	a.rels = map[string]releases.Release{}
	for _, rel := range list {
		// A release without any runtime for a known system is of no use here.
		if !tagRe.MatchString(rel.Tag) || len(releases.Targets(rel)) == 0 {
			continue
		}
		a.rels[rel.Tag] = rel
		usable = append(usable, rel)
		pub := ""
		if !rel.Published.IsZero() {
			pub = rel.Published.UTC().Format(time.RFC3339)
		}
		out = append(out, releaseJSON{Tag: rel.Tag, Published: pub, Prerelease: rel.Prerelease})
	}
	a.mu.Unlock()
	recommended := ""
	aged := false
	if rec, ok := releases.Recommend(usable, a.o.Now()); ok {
		recommended = rec.Tag
		aged = !rec.Published.IsZero() && a.o.Now().Sub(rec.Published) >= 24*time.Hour
	}
	writeJSON(w, http.StatusOK, map[string]any{"releases": out, "recommended": recommended, "recommendedAged": aged})
}

// release returns a release the page listed in this session.
func (a *app) release(tag string) (releases.Release, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rel, ok := a.rels[tag]
	return rel, ok
}

type targetJSON struct {
	ID       string   `json:"id"`
	OS       string   `json:"os"`
	Arch     string   `json:"arch"`
	Backend  string   `json:"backend"`
	Label    string   `json:"label"`
	Archive  string   `json:"archive"`
	Extra    []string `json:"extra"`
	Size     int64    `json:"size"`
	Verified bool     `json:"verified"`
	Note     string   `json:"note"`
}

func (a *app) handleTargets(w http.ResponseWriter, r *http.Request) {
	tag := r.URL.Query().Get("tag")
	rel, ok := a.release(tag)
	if !tagRe.MatchString(tag) || !ok {
		writeError(w, http.StatusBadRequest, "Release "+quoteTag(tag)+" is not in the list the wizard loaded. Go back to the release step and choose one from the list.")
		return
	}
	out := []targetJSON{}
	for _, t := range releases.Targets(rel) {
		size := t.Archive.Size
		extra := []string{}
		for _, e := range t.Extra {
			size += e.Size
			extra = append(extra, e.Name)
		}
		out = append(out, targetJSON{
			ID: t.ID, OS: t.OS, Arch: t.Arch, Backend: t.Backend, Label: t.Label, Archive: t.Archive.Name,
			Extra: extra, Size: size, Verified: t.Verified(), Note: t.Note,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}

func quoteTag(tag string) string {
	if len(tag) > 40 {
		tag = tag[:40]
	}
	return strconv.QuoteToASCII(tag)
}

type inspectRequest struct {
	Ref string `json:"ref"`
}

type repoFileJSON struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Split  bool   `json:"split"`
}

type inspectResponse struct {
	Repo         string         `json:"repo"`
	License      string         `json:"license"`
	Gated        bool           `json:"gated"`
	Files        []repoFileJSON `json:"files"`
	SelectedFile string         `json:"selectedFile"`
}

// hfOptions builds the options for one repository. The token comes only from
// the environment, whatever the Options say.
func (a *app) hfOptions(repo, file string) hf.Options {
	o := a.o.HF
	o.Repo, o.File = repo, file
	o.Token = hf.TokenFromEnv()
	o.ExpectedSHA256 = ""
	o.Progress = nil
	return o
}

// inspectRepo lists the GGUF files of a repository.
func (a *app) inspectRepo(ctx context.Context, repo string) (hf.Repo, error) {
	ctx, cancel := context.WithTimeout(ctx, networkTimeout)
	defer cancel()
	return hf.Inspect(ctx, a.hfOptions(repo, ""))
}

func (a *app) handleInspect(w http.ResponseWriter, r *http.Request) {
	var req inspectRequest
	if status, msg := decodeBody(w, r, &req); msg != "" {
		writeError(w, status, msg)
		return
	}
	repo, file, err := hf.ParseRef(req.Ref)
	if err != nil {
		writeError(w, http.StatusBadRequest, a.say(err)+".")
		return
	}
	info, err := a.inspectRepo(r.Context(), repo)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, hf.ErrNoGGUF) {
			status = http.StatusUnprocessableEntity
		}
		writeError(w, status, a.say(err)+".")
		return
	}
	resp := inspectResponse{Repo: info.ID, License: info.License, Gated: info.Gated, Files: []repoFileJSON{}}
	for _, f := range info.Files {
		resp.Files = append(resp.Files, repoFileJSON{Path: f.Path, Size: f.Size, SHA256: f.SHA256, Split: f.Split})
		if file != "" && f.Path == file {
			resp.SelectedFile = f.Path
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *app) handlePlan(w http.ResponseWriter, r *http.Request) {
	var req planRequest
	if status, msg := decodeBody(w, r, &req); msg != "" {
		writeError(w, status, msg)
		return
	}
	p := a.makePlan(r.Context(), req)
	writeJSON(w, http.StatusOK, p.resp)
}

func (a *app) handleBuild(w http.ResponseWriter, r *http.Request) {
	var req planRequest
	if status, msg := decodeBody(w, r, &req); msg != "" {
		writeError(w, status, msg)
		return
	}
	p := a.makePlan(r.Context(), req)
	if !p.ok() {
		msg := "The build cannot start: " + p.resp.Errors[0]
		if n := len(p.resp.Errors) - 1; n > 0 {
			msg += " (and " + strconv.Itoa(n) + " more; check the plan again to see them all)"
		}
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	j, err := a.startJob(p)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"job": j.id})
}

func (a *app) handleJob(w http.ResponseWriter, r *http.Request) {
	j := a.job(r.URL.Query().Get("id"))
	if j == nil {
		writeError(w, http.StatusNotFound, "There is no build with this id. Start the build again.")
		return
	}
	writeJSON(w, http.StatusOK, j.snapshot())
}

type cancelRequest struct {
	Job string `json:"job"`
}

func (a *app) handleCancel(w http.ResponseWriter, r *http.Request) {
	var req cancelRequest
	if status, msg := decodeBody(w, r, &req); msg != "" {
		writeError(w, status, msg)
		return
	}
	j := a.job(req.Job)
	if j == nil {
		writeError(w, http.StatusNotFound, "There is no build with this id.")
		return
	}
	j.cancel()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
