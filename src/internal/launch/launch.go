package launch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/sysarch"
)

const (
	defaultHost          = "127.0.0.1"
	defaultHealthTimeout = 120 * time.Second
	healthPollInterval   = 200 * time.Millisecond
	healthConfirmDelay   = 250 * time.Millisecond
	logTailLines         = 20
	logTailMaxBytes      = 64 * 1024
	logFileName          = "llama-server.log"
)

// DefaultCtxSize is the context size (in tokens) used when Options.CtxSize is 0.
// A real run of a 0.4 GB model needed 5.1 GB of memory with llama-server's own
// default and 1.6 GB with 8192 tokens and a single slot.
const DefaultCtxSize = 8192

// PreferredPort is the port llm-run asks for when the user did not choose one.
// The chat page keeps its conversations in the browser per address (host and
// port), so a port that stays the same between runs keeps the chat list. It is
// in the range that operating systems do not hand out to outgoing connections.
const PreferredPort = 18420

// stopGrace is how long Stop waits after a polite termination request (not
// used on Windows, where the process is killed at once) before killing.
var stopGrace = 5 * time.Second

// killWait is how long Stop waits for a killed process to be reaped. A process
// stuck in uninterruptible I/O on a pulled stick may not go away even after
// SIGKILL, and llm-run must not hang on it.
var killWait = 10 * time.Second

// terminateKills is true where the polite termination request is already a
// kill (Windows has no SIGTERM for console programs), so Stop has no grace
// period to wait for.
var terminateKills = runtime.GOOS == "windows"

// missingLibRe matches the message of the Linux dynamic loader and captures the
// name of the library it could not load.
var missingLibRe = regexp.MustCompile(`error while loading shared libraries: ([^:\s]+):`)

// exitLoaderFailed is the exit status of a program whose libraries cannot be loaded.
const exitLoaderFailed = 127

// exitDllNotFound is the exit status of a Windows program that cannot start
// because a DLL it needs is missing (STATUS_DLL_NOT_FOUND, 0xc0000135).
const exitDllNotFound = 0xc0000135

var hostRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

// Options says which model and runtime to start and how.
type Options struct {
	// PackRoot is the pack folder (the one holding pack.json).
	PackRoot string
	// ModelID is the id of the model in pack.json. It may be empty only when
	// the pack holds a single model.
	ModelID string
	// Backend is "cpu", "cuda" or "vulkan"; empty means "cpu".
	Backend string
	// OS and Arch select the runtime. They default to the running system
	// (runtime.GOOS with darwin mapped to "macos", and the real processor from sysarch.Native).
	OS, Arch string
	// Host is the address llama-server listens on; default 127.0.0.1.
	Host string
	// Port is the TCP port; 0 picks a free one.
	Port int
	// PreferredPort is tried when Port is 0: if nothing listens on it, the
	// server uses it; otherwise a free port is used and Server.PortFallback is
	// set. Zero means no preference.
	PreferredPort int
	// GPULayers is passed as --n-gpu-layers (use -1 for "all") when the backend
	// is not cpu and the value is not 0.
	GPULayers int
	// GPULayersSet makes a GPU backend pass --n-gpu-layers even when GPULayers
	// is 0, so an explicit 0 means "no layers on the GPU". The cpu backend
	// never gets the flag.
	GPULayersSet bool
	// Threads is passed as --threads (CPU threads for generation). Zero leaves
	// llama-server's own default.
	Threads int
	// CtxSize is passed as -c. Zero means DefaultCtxSize: without a limit
	// llama-server sizes the context from the model, which can take several
	// gigabytes of memory for a small model and far more for a big one.
	CtxSize int
	// ExtraArgs are appended to the command line after the standard ones.
	ExtraArgs []string
	// WorkDir is the working directory of llama-server. Empty keeps the
	// default, the folder of the runtime. It matters for tools that resolve
	// relative paths (llm-run --skills sets it to the pack).
	WorkDir string
	// ExtraEnv holds "KEY=VALUE" entries appended last to the environment.
	ExtraEnv []string
	// VerifyHash also checks the SHA-256 of the model file (slow for big
	// models). The file size is always checked.
	VerifyHash bool
	// HealthTimeout is how long to wait for /health; default 120s.
	HealthTimeout time.Duration
	// Stdout and Stderr, when set, receive a copy of the server output in
	// addition to the log file.
	Stdout, Stderr io.Writer
}

// Server is a running llama-server process.
type Server struct {
	// URL is the base URL of the server, for example "http://127.0.0.1:8080".
	URL string
	// Port is the TCP port the server listens on.
	Port int
	// PortFallback is true when Options.PreferredPort was busy and another
	// port was used instead.
	PortFallback bool
	// LogPath is the log file (inside the pack) that receives stdout and stderr.
	LogPath string

	cmd      *exec.Cmd
	done     chan struct{} // closed once the process has exited
	waitErr  error         // valid after done is closed
	stopping atomic.Bool
	stopOnce sync.Once
	stopErr  error
}

// hostOS returns the manifest name of the running operating system.
func hostOS() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func (o *Options) applyDefaults() error {
	if o.PackRoot == "" {
		return errors.New("PackRoot is empty: say which pack folder to start")
	}
	abs, err := filepath.Abs(o.PackRoot)
	if err != nil {
		return fmt.Errorf("cannot resolve pack folder %q: %w", o.PackRoot, err)
	}
	o.PackRoot = abs
	if o.Backend == "" {
		o.Backend = "cpu"
	}
	if o.OS == "" {
		o.OS = hostOS()
	}
	if o.Arch == "" {
		o.Arch = sysarch.Native()
	}
	if o.Host == "" {
		o.Host = defaultHost
	}
	if net.ParseIP(o.Host) == nil && !hostRe.MatchString(o.Host) {
		return fmt.Errorf("host %q is not a valid IP address or host name", o.Host)
	}
	if o.Port < 0 || o.Port > 65535 {
		return fmt.Errorf("port %d is out of range (0-65535; 0 picks a free port)", o.Port)
	}
	if o.PreferredPort < 0 || o.PreferredPort > 65535 {
		return fmt.Errorf("preferred port %d is out of range (0-65535)", o.PreferredPort)
	}
	if o.CtxSize < 0 {
		return fmt.Errorf("context size %d must not be negative", o.CtxSize)
	}
	if o.Threads < 0 {
		return fmt.Errorf("thread count %d must not be negative", o.Threads)
	}
	if o.HealthTimeout <= 0 {
		o.HealthTimeout = defaultHealthTimeout
	}
	return nil
}

// Start launches llama-server from the pack and waits until its /health
// endpoint answers 200. Every cache, temp file and log stays inside
// <PackRoot>/data. ctx only governs the start-up: cancelling it while waiting
// kills the process and returns an error, but once Start has returned the
// server lives until Stop is called or the process exits.
//
// Hugging Face token variables (HF_TOKEN, HUGGING_FACE_HUB_TOKEN) are removed
// from the inherited environment: the server never needs them. They can still
// be passed on purpose through ExtraEnv.
func Start(ctx context.Context, opts Options) (*Server, error) {
	if err := opts.applyDefaults(); err != nil {
		return nil, err
	}
	m, err := manifest.Load(opts.PackRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s was not found in %q: this is not a pack folder, or the path is wrong",
				manifest.FileName, opts.PackRoot)
		}
		return nil, fmt.Errorf("cannot load the pack at %q: %w", opts.PackRoot, err)
	}
	md, err := pickModel(m, opts.ModelID)
	if err != nil {
		return nil, err
	}
	rt, err := pickRuntime(m, opts.OS, opts.Arch, opts.Backend)
	if err != nil {
		return nil, err
	}
	modelPath, err := checkModelFile(ctx, opts.PackRoot, md, opts.VerifyHash)
	if err != nil {
		return nil, err
	}
	runtimeDir, exe, err := checkRuntimeDir(opts.PackRoot, rt)
	if err != nil {
		return nil, err
	}

	dataDir, err := prepareDataDir(opts.PackRoot)
	if err != nil {
		return nil, err
	}

	port := opts.Port
	fallback := false
	if port == 0 && opts.PreferredPort > 0 {
		if checkPortFree(opts.Host, opts.PreferredPort) == nil {
			port = opts.PreferredPort
		} else {
			fallback = true
		}
	}
	if port == 0 {
		if port, err = freePort(opts.Host); err != nil {
			return nil, err
		}
	} else if opts.Port != 0 {
		if err := checkPortFree(opts.Host, port); err != nil {
			return nil, err
		}
	}

	logPath := filepath.Join(dataDir, "logs", logFileName)
	sink, logOffset, err := openLog(logPath, opts)
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(exe, buildArgs(opts, modelPath, md.ID, port)...)
	cmd.Dir = runtimeDir
	if opts.WorkDir != "" {
		cmd.Dir = opts.WorkDir
	}
	base := withoutVars(os.Environ(), "HF_TOKEN", "HUGGING_FACE_HUB_TOKEN")
	cmd.Env = append(IsolatedEnv(base, dataDir), opts.ExtraEnv...)
	cmd.Stdout = sink.writer(opts.Stdout)
	cmd.Stderr = sink.writer(opts.Stderr)
	cmd.WaitDelay = 2 * time.Second
	// If this program is killed, the server must not outlive it: an orphan
	// would keep the stick busy and block its safe removal.
	waited, err := startBound(cmd)
	if err != nil {
		sink.close()
		return nil, fmt.Errorf("cannot start %s: %w", exe, err)
	}

	probeHost := opts.Host
	switch probeHost {
	case "0.0.0.0":
		probeHost = "127.0.0.1"
	case "::":
		probeHost = "::1"
	}
	hostPort := net.JoinHostPort(probeHost, strconv.Itoa(port))
	s := &Server{
		URL:          "http://" + hostPort,
		Port:         port,
		PortFallback: fallback,
		LogPath:      logPath,
		cmd:          cmd,
		done:         make(chan struct{}),
	}
	go func() {
		s.waitErr = <-waited
		sink.close()
		close(s.done)
	}()

	if err := s.waitHealthy(ctx, opts.HealthTimeout, logOffset); err != nil {
		return nil, err
	}
	return s, nil
}

// buildArgs assembles the llama-server command line. The model is served under
// its pack id (alias), so the API never shows the path of the file. Context
// size and slot count get safe defaults unless ExtraArgs sets them.
func buildArgs(o Options, modelPath, alias string, port int) []string {
	args := []string{"-m", modelPath, "--alias", alias, "--host", o.Host, "--port", strconv.Itoa(port)}
	if o.Backend != "cpu" && (o.GPULayers != 0 || o.GPULayersSet) {
		args = append(args, "--n-gpu-layers", strconv.Itoa(o.GPULayers))
	}
	if o.Threads > 0 && !hasFlag(o.ExtraArgs, "-t", "--threads") {
		args = append(args, "--threads", strconv.Itoa(o.Threads))
	}
	if !hasFlag(o.ExtraArgs, "-c", "--ctx-size") {
		ctx := o.CtxSize
		if ctx == 0 {
			ctx = DefaultCtxSize
		}
		args = append(args, "-c", strconv.Itoa(ctx))
	}
	if !hasFlag(o.ExtraArgs, "-np", "--parallel") {
		args = append(args, "-np", "1") // one user: no memory spent on idle slots
	}
	args = append(args, "--jinja")
	return append(args, o.ExtraArgs...)
}

// hasFlag reports whether args contains any of the given flag names.
func hasFlag(args []string, names ...string) bool {
	for _, a := range args {
		for _, n := range names {
			if a == n {
				return true
			}
		}
	}
	return false
}

// prepareDataDir creates <root>/data and its sub-folders and returns the data path.
func prepareDataDir(root string) (string, error) {
	dataDir := filepath.Join(root, "data")
	if info, err := os.Lstat(dataDir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symbolic link; refusing to use it because the pack must keep its data inside itself", dataDir)
	}
	dirs := []string{filepath.Join(dataDir, "logs")}
	for _, d := range isolatedVars(dataDir) {
		dirs = append(dirs, d)
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", fmt.Errorf("cannot create folder %s (is the pack on a read-only or full drive?): %w", d, err)
		}
	}
	return dataDir, nil
}

// BrowserProfileDir creates <root>/data/browser and returns its path. It is
// the folder where the browser keeps what the chat page stores (the chat list)
// when llm-run opens the browser with a profile of its own. Like the rest of
// data/, it must stay inside the pack, so a data folder that is a symbolic
// link is refused.
func BrowserProfileDir(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("cannot resolve pack folder %q: %w", root, err)
	}
	dataDir, err := prepareDataDir(abs)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(dataDir, "browser")
	if info, err := os.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symbolic link; refusing to use it because the pack must keep its data inside itself", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("cannot create folder %s (is the pack on a read-only or full drive?): %w", dir, err)
	}
	return dir, nil
}

// freePort asks the OS for an unused port on host. The port is released
// before llama-server binds it, so another program could in theory grab it in
// between; the window is tiny and the failure would show up as a clear start
// error.
func freePort(host string) (int, error) {
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return 0, fmt.Errorf("cannot find a free port on %s: %w", host, err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// checkPortFree fails when something already listens on host:port. Without
// this check an old server on that port would answer /health and be mistaken
// for the new one. Both a bind attempt and a connection attempt are made,
// because on some systems a listener on another interface does not block a bind.
func checkPortFree(host string, port int) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	inUse := fmt.Errorf("port %d on %s is already in use, probably by another llama-server or program. "+
		"Stop it, or choose a different port (or use port 0 to pick a free one)", port, host)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return inUse
	}
	_ = l.Close()
	probeHost := host
	switch probeHost {
	case "0.0.0.0":
		probeHost = "127.0.0.1"
	case "::":
		probeHost = "::1"
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(probeHost, strconv.Itoa(port)), 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return inUse
	}
	return nil
}

// logSink serialises all writes to the log file and to the optional extra writers.
type logSink struct {
	mu   sync.Mutex
	file *os.File
}

type sinkWriter struct {
	s     *logSink
	extra io.Writer
}

func (w sinkWriter) Write(p []byte) (int, error) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	if w.s.file != nil {
		_, _ = w.s.file.Write(p)
	}
	if w.extra != nil {
		_, _ = w.extra.Write(p) // a broken extra writer must not stall the server
	}
	return len(p), nil
}

func (s *logSink) writer(extra io.Writer) io.Writer { return sinkWriter{s, extra} }

func (s *logSink) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
}

// openLog opens the log file for appending, writes a separator line and
// returns the offset where this run's output starts.
func openLog(path string, o Options) (*logSink, int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, 0, fmt.Errorf("cannot open log file %s: %w", path, err)
	}
	fmt.Fprintf(f, "=== llama-server start %s (model %q, backend %s) ===\n",
		time.Now().Format(time.RFC3339), o.ModelID, o.Backend)
	var offset int64
	if info, err := f.Stat(); err == nil {
		offset = info.Size()
	}
	return &logSink{file: f}, offset, nil
}

// logTail returns the last n lines written to the log since offset.
func logTail(path string, offset int64, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= offset {
		return ""
	}
	start := offset
	if info.Size()-start > logTailMaxBytes {
		start = info.Size() - logTailMaxBytes
	}
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(bytes.ReplaceAll(buf, []byte("\r\n"), []byte("\n"))), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// missingLibMessage explains an exit with status 127, using the output of the
// server to name the library that is missing.
func missingLibMessage(output string) string {
	const head = "llama-server stopped before it became ready (exit status 127): "
	m := missingLibRe.FindStringSubmatch(output)
	if m == nil {
		return head + "most likely a system library is missing or does not match on this computer, but the log does not name a missing one. Check the log for details"
	}
	msg := head + "a system library it needs is missing on this computer: " + m[1]
	if m[1] == "libgomp.so.1" {
		msg += " (on Debian and Ubuntu it is in the package libgomp1)"
	}
	return msg
}

// vcRuntimeMessage explains an exit with status 0xc0000135 on Windows.
func vcRuntimeMessage() string {
	return "llama-server stopped before it became ready (exit status 3221225781, 0xc0000135): " +
		"a Windows system library it needs is missing on this computer, most likely the Visual C++ runtime. " +
		"Add it to the pack with: llm-pack add-vcruntime <pack folder>"
}

// waitHealthy polls /health until it answers 200. On any failure the process
// is killed and an error is returned.
func (s *Server) waitHealthy(ctx context.Context, timeout time.Duration, logOffset int64) error {
	client := &http.Client{
		Timeout:   2 * time.Second,
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
	defer client.CloseIdleConnections()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTimer(0)
	defer tick.Stop()

	fail := func(format string, args ...any) error {
		gone := s.kill()
		msg := fmt.Sprintf(format, args...)
		if !gone {
			msg += fmt.Sprintf("\nllama-server (process %d) is still running %s after it was killed; the USB stick may stay busy until it exits", s.cmd.Process.Pid, killWait)
		}
		if tail := logTail(s.LogPath, logOffset, logTailLines); tail != "" {
			msg += "\nLast lines of " + s.LogPath + ":\n" + tail
		} else {
			msg += "\nThe log file is " + s.LogPath
		}
		return errors.New(msg)
	}

	exited := func() error {
		var exitErr *exec.ExitError
		if errors.As(s.waitErr, &exitErr) && exitErr.ExitCode() == exitLoaderFailed {
			return fail("%s", missingLibMessage(logTail(s.LogPath, logOffset, logTailLines)))
		}
		if errors.As(s.waitErr, &exitErr) && uint32(exitErr.ExitCode()) == exitDllNotFound {
			return fail("%s", vcRuntimeMessage())
		}
		status := "exit status 0"
		if s.waitErr != nil {
			status = s.waitErr.Error()
		}
		return fail("llama-server stopped before it became ready (%s). Common causes: not enough memory for this model, or a wrong backend for this computer", status)
	}
	isDone := func() bool {
		select {
		case <-s.done:
			return true
		default:
			return false
		}
	}

	for {
		select {
		case <-ctx.Done():
			return fail("start-up was cancelled before llama-server became ready: %v", ctx.Err())
		case <-s.done:
			return exited()
		case <-deadline.C:
			return fail("llama-server did not become ready within %s. A big model on a slow drive can need more time; try a longer timeout", timeout)
		case <-tick.C:
			if s.healthy(ctx, client) {
				// Another program (for example an old server) could be the one
				// answering. Make sure our own process is still alive, wait a
				// moment and ask again before declaring success.
				if isDone() {
					return exited()
				}
				confirm := time.NewTimer(healthConfirmDelay)
				select {
				case <-ctx.Done():
					confirm.Stop()
					return fail("start-up was cancelled before llama-server became ready: %v", ctx.Err())
				case <-s.done:
					confirm.Stop()
					return exited()
				case <-deadline.C:
					confirm.Stop()
					return fail("llama-server did not become ready within %s. A big model on a slow drive can need more time; try a longer timeout", timeout)
				case <-confirm.C:
				}
				if s.healthy(ctx, client) {
					if isDone() {
						return exited()
					}
					return nil
				}
			}
			tick.Reset(healthPollInterval)
		}
	}
}

func (s *Server) healthy(ctx context.Context, client *http.Client) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode == http.StatusOK
}

// kill stops the process immediately and waits for it to be gone, for at most
// killWait. It reports whether the process is gone.
func (s *Server) kill() bool {
	s.stopping.Store(true)
	_ = s.cmd.Process.Kill()
	return s.waitGone()
}

// waitGone waits until the process has been reaped. It gives up after killWait
// and reports whether the process is gone.
func (s *Server) waitGone() bool {
	t := time.NewTimer(killWait)
	defer t.Stop()
	select {
	case <-s.done:
		return true
	case <-t.C:
		return false
	}
}

// Stop shuts the server down: on Windows the process is killed; elsewhere it
// receives SIGTERM and is killed if it is still running 5 seconds later. It is
// idempotent and safe to call from several goroutines; every call returns
// after the process is gone, or with an error if it is still there 10 seconds
// after being killed.
func (s *Server) Stop() error {
	s.stopOnce.Do(func() {
		s.stopping.Store(true)
		select {
		case <-s.done:
			return
		default:
		}
		if err := terminateProcess(s.cmd.Process); err != nil && !errors.Is(err, os.ErrProcessDone) {
			if kerr := s.cmd.Process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
				s.stopErr = fmt.Errorf("cannot stop llama-server (process %d): %w", s.cmd.Process.Pid, kerr)
				return
			}
		}
		if terminateKills {
			if !s.waitGone() {
				s.stopErr = fmt.Errorf("llama-server (process %d) is still running %s after it was killed; the USB stick may stay busy until it exits", s.cmd.Process.Pid, killWait)
			}
			return
		}
		grace := time.NewTimer(stopGrace)
		defer grace.Stop()
		select {
		case <-s.done:
		case <-grace.C:
			_ = s.cmd.Process.Kill()
			if !s.waitGone() {
				s.stopErr = fmt.Errorf("llama-server (process %d) is still running %s after it was killed; the USB stick may stay busy until it exits", s.cmd.Process.Pid, killWait)
			}
		}
	})
	return s.stopErr
}

// Wait blocks until the process exits. It returns nil after a clean Stop and
// the process's exit error (for example "exit status 1") if it ended by itself.
func (s *Server) Wait() error {
	<-s.done
	if s.stopping.Load() {
		return nil
	}
	return s.waitErr
}
