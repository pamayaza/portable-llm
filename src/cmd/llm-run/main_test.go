package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/launch"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// TestMain lets the test binary act as a fake llama-server: when
// PLLM_FAKE_SERVER=1 the process serves HTTP instead of running tests.
func TestMain(m *testing.M) {
	if os.Getenv("PLLM_FAKE_SERVER") == "1" {
		runFakeServer()
		return
	}
	os.Exit(m.Run())
}

func runFakeServer() {
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		os.Exit(0)
	}()
	arg := func(name string) string {
		for i, a := range os.Args {
			if a == name && i+1 < len(os.Args) {
				return os.Args[i+1]
			}
		}
		return ""
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"status":"ok"}`) })
	mux.HandleFunc("/args", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(os.Args[1:])
	})
	mux.HandleFunc("/quit", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "bye")
		go func() {
			time.Sleep(50 * time.Millisecond)
			os.Exit(7)
		}()
	})
	if err := http.ListenAndServe(net.JoinHostPort(arg("--host"), arg("--port")), mux); err != nil {
		fmt.Fprintln(os.Stderr, "fake llama-server: listen failed:", err)
		os.Exit(2)
	}
}

func hostOSName() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

// makePack builds a synthetic pack with the given model ids and one cpu
// runtime for this system. When withExe is set the runtime holds a copy of the
// test binary, which acts as a fake llama-server.
func makePack(t *testing.T, withExe bool, ids ...string) string {
	t.Helper()
	root := t.TempDir()
	data := bytes.Repeat([]byte("GGUF-fake-model-"), 256)
	if err := os.MkdirAll(filepath.Join(root, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	m := manifest.New()
	for _, id := range ids {
		rel := "models/" + id + ".gguf"
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), data, 0o644); err != nil {
			t.Fatal(err)
		}
		m.Models = append(m.Models, manifest.Model{ID: id, Path: rel, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
	}
	rel := "bin/" + hostOSName() + "/cpu"
	dir := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if withExe {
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
		if err := os.WriteFile(filepath.Join(dir, name), exe, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m.Runtimes = []manifest.Runtime{{OS: hostOSName(), Arch: runtime.GOARCH, Backend: "cpu", Path: rel}}
	if err := manifest.Save(root, m); err != nil {
		t.Fatal(err)
	}
	return root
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

func runArgs(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb syncBuffer
	code = runContext(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestListShowsModelsAndBackends(t *testing.T) {
	root := makePack(t, false, "alpha-q4", "beta-q8")
	code, out, errOut := runArgs(t, "--pack", root, "--list")
	if code != 0 {
		t.Fatalf("exit code %d, stderr: %s", code, errOut)
	}
	for _, want := range []string{"alpha-q4", "beta-q8", "Models:", "Backends for " + hostOSName() + "/" + runtime.GOARCH, "  cpu", "KiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("--list output lacks %q:\n%s", want, out)
		}
	}
	if !regexp.MustCompile(`alpha-q4\s+4\.0 KiB\s+recommended backend: \w+`).MatchString(out) {
		t.Errorf("--list line for alpha-q4 is not as expected:\n%s", out)
	}
	if errOut != "" {
		t.Errorf("unexpected stderr: %s", errOut)
	}
}

func TestListEmptyPack(t *testing.T) {
	root := t.TempDir()
	if err := manifest.Save(root, manifest.New()); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runArgs(t, "--pack", root, "--list")
	if code != 0 || strings.Count(out, "(none)") != 2 {
		t.Errorf("code %d, output:\n%s", code, out)
	}
}

func TestUsageMentionsThreadsAndGPULayers(t *testing.T) {
	_, _, errOut := runArgs(t, "--help")
	for _, want := range []string{"--threads <n>", "--gpu-layers <n>"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("usage lacks %q:\n%s", want, errOut)
		}
	}
}

func TestParseThreadsAndGPULayers(t *testing.T) {
	parse := func(args ...string) config {
		t.Helper()
		c, err := parseArgs(args, &syncBuffer{})
		if err != nil {
			t.Fatalf("parseArgs(%v): %v", args, err)
		}
		return c
	}
	c := parse("--backend", "cpu")
	if c.threads != 0 || c.gpuLayersSet {
		t.Errorf("defaults changed: %+v", c)
	}
	c = parse("--backend", "cpu", "--threads", "4", "--gpu-layers", "0")
	if c.threads != 4 || !c.gpuLayersSet || c.gpuLayers != 0 {
		t.Errorf("got %+v", c)
	}
	if got := gpuLayersFor(c, 99); got != 0 {
		t.Errorf("explicit 0 must override the automatic choice, got %d", got)
	}
	if got := gpuLayersFor(parse("--backend", "cpu"), 99); got != 99 {
		t.Errorf("automatic choice lost, got %d", got)
	}
}

func TestHelp(t *testing.T) {
	code, _, errOut := runArgs(t, "--help")
	if code != 0 || !strings.Contains(errOut, "--model <id>") {
		t.Errorf("code %d, usage:\n%s", code, errOut)
	}
}

func TestBadUsage(t *testing.T) {
	root := makePack(t, false, "alpha")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"--bogus"}, "flag provided but not defined"},
		{"flag without value", []string{"--model"}, "needs an argument"},
		{"port not a number", []string{"--model", "alpha", "--port", "abc"}, "invalid value"},
		{"positional argument", []string{"--list", "extra"}, `unexpected argument "extra"`},
		{"port too low", []string{"--pack", root, "--model", "alpha", "--port", "80"}, "out of range"},
		{"port too high", []string{"--pack", root, "--model", "alpha", "--port", "70000"}, "out of range"},
		{"port negative", []string{"--pack", root, "--model", "alpha", "--port", "-5"}, "out of range"},
		{"port alone", []string{"--pack", root, "--port", "9000"}, "--port needs --model or --backend"},
		{"list with model", []string{"--pack", root, "--list", "--model", "alpha"}, "--list cannot be combined"},
		{"threads zero", []string{"--pack", root, "--model", "alpha", "--threads", "0"}, "--threads 0 is out of range"},
		{"threads negative", []string{"--pack", root, "--model", "alpha", "--threads", "-2"}, "--threads -2 is out of range"},
		{"threads too big", []string{"--pack", root, "--model", "alpha", "--threads", "100000"}, "out of range"},
		{"threads not a number", []string{"--pack", root, "--model", "alpha", "--threads", "x"}, "invalid value"},
		{"gpu layers negative", []string{"--pack", root, "--model", "alpha", "--gpu-layers", "-1"}, "--gpu-layers -1 is out of range"},
		{"gpu layers too big", []string{"--pack", root, "--model", "alpha", "--gpu-layers", "99999"}, "out of range"},
		{"threads alone", []string{"--pack", root, "--threads", "4"}, "need --model or --backend"},
		{"gpu layers alone", []string{"--pack", root, "--gpu-layers", "0"}, "need --model or --backend"},
		{"list with threads", []string{"--pack", root, "--list", "--threads", "4"}, "--list cannot be combined"},
		{"list with gpu layers zero", []string{"--pack", root, "--list", "--gpu-layers", "0"}, "--list cannot be combined"},
		{"list with port", []string{"--pack", root, "--list", "--port", "9000"}, "--list cannot be combined"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runArgs(t, tc.args...)
			if code != exitUsage {
				t.Fatalf("exit code %d, want %d (stderr: %s)", code, exitUsage, errOut)
			}
			if !strings.Contains(errOut, tc.want) {
				t.Errorf("stderr lacks %q:\n%s", tc.want, errOut)
			}
			if !strings.Contains(errOut, "--help") {
				t.Errorf("stderr does not point to --help:\n%s", errOut)
			}
			if out != "" {
				t.Errorf("unexpected stdout: %s", out)
			}
		})
	}
}

func TestPackProblems(t *testing.T) {
	empty := t.TempDir()
	code, _, errOut := runArgs(t, "--pack", empty, "--list")
	if code != exitError || !strings.Contains(errOut, "pack.json was not found") || !strings.Contains(errOut, "--pack") {
		t.Errorf("missing pack.json: code %d, stderr: %s", code, errOut)
	}

	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, manifest.FileName), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runArgs(t, "--pack", bad, "--list")
	if code != exitError || !strings.Contains(errOut, "cannot load the pack") {
		t.Errorf("broken pack.json: code %d, stderr: %s", code, errOut)
	}
}

func TestDirectModeRejectsUnknownChoices(t *testing.T) {
	root := makePack(t, false, "alpha", "beta")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown model", []string{"--model", "nope"}, `model "nope" is not in this pack; available models: alpha, beta`},
		{"model missing in a multi-model pack", []string{"--backend", "cpu"}, "choose a model with --model <id>"},
		{"unknown backend", []string{"--model", "alpha", "--backend", "rocm"}, `backend "rocm" is not in this pack`},
		{"backend not in pack", []string{"--model", "alpha", "--backend", "cuda"}, "available backends: cpu"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, _, errOut := runArgs(t, append([]string{"--pack", root, "--no-browser"}, tc.args...)...)
			if code != exitError || !strings.Contains(errOut, tc.want) {
				t.Errorf("code %d, stderr:\n%s\nwant %q", code, errOut, tc.want)
			}
		})
	}
}

var readyRe = regexp.MustCompile(`Ready: (http://127\.0\.0\.1:\d+/)`)

func startDirect(t *testing.T, args ...string) (chatURL string, cancel context.CancelFunc, done chan int, out *syncBuffer) {
	t.Helper()
	t.Setenv("PLLM_FAKE_SERVER", "1") // inherited by the llama-server child process
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out = &syncBuffer{}
	errb := &syncBuffer{}
	done = make(chan int, 1)
	go func() { done <- runContext(ctx, args, out, errb) }()

	deadline := time.Now().Add(60 * time.Second)
	for {
		if m := readyRe.FindStringSubmatch(out.String()); m != nil {
			return m[1], cancel, done, out
		}
		select {
		case code := <-done:
			t.Fatalf("exited early with %d\nstdout: %s\nstderr: %s", code, out.String(), errb.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not become ready\nstdout: %s\nstderr: %s", out.String(), errb.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func get(url string) (int, error) {
	resp, err := (&http.Client{Timeout: 500 * time.Millisecond}).Get(url)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func TestDirectModeStartsAndStopsOnInterrupt(t *testing.T) {
	root := makePack(t, true, "alpha")
	// The only model is picked automatically; the backend is explicit so the
	// test does not depend on this machine's GPUs.
	chat, cancel, done, out := startDirect(t, "--pack", root, "--backend", "cpu", "--no-browser")
	if code, err := get(chat + "health"); err != nil || code != 200 {
		t.Fatalf("health: %d %v", code, err)
	}
	if !strings.Contains(out.String(), "Starting alpha with cpu") {
		t.Errorf("stdout lacks the start message:\n%s", out.String())
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("exit code %d after interrupt", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("llm-run did not exit after the interrupt")
	}
	if !strings.Contains(out.String(), "Stopped.") {
		t.Errorf("stdout lacks the stop message:\n%s", out.String())
	}
	if _, err := get(chat + "health"); err == nil {
		t.Error("llama-server is still running after llm-run exited")
	}
}

// serverArgs runs a direct start and returns the arguments llama-server got.
func serverArgs(t *testing.T, extra ...string) []string {
	t.Helper()
	root := makePack(t, true, "alpha")
	args := append([]string{"--pack", root, "--backend", "cpu", "--no-browser"}, extra...)
	chat, cancel, done, _ := startDirect(t, args...)
	resp, err := http.Get(chat + "args")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	err = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("llm-run did not exit")
	}
	return got
}

func TestDirectModePassesThreads(t *testing.T) {
	got := strings.Join(serverArgs(t, "--threads", "3", "--gpu-layers", "5"), " ")
	if !strings.Contains(got, "--threads 3") {
		t.Errorf("--threads 3 missing: %s", got)
	}
	if strings.Contains(got, "--n-gpu-layers") {
		t.Errorf("cpu backend must not get --n-gpu-layers: %s", got)
	}
}

func TestDirectModeWithoutNewOptionsKeepsArguments(t *testing.T) {
	got := strings.Join(serverArgs(t), " ")
	for _, bad := range []string{"--threads", "--n-gpu-layers"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s present without the options: %s", bad, got)
		}
	}
	for _, want := range []string{"-c 8192", "-np 1", "--jinja"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing: %s", want, got)
		}
	}
}

func TestDirectModeReportsServerDeath(t *testing.T) {
	root := makePack(t, true, "alpha", "beta")
	chat, _, done, _ := startDirect(t, "--pack", root, "--model", "beta", "--backend", "cpu", "--no-browser")
	_, _ = get(chat + "quit")
	select {
	case code := <-done:
		if code != exitError {
			t.Fatalf("exit code %d, want %d", code, exitError)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("llm-run did not notice that the server died")
	}
}

func TestDirectModeUnreadablePackExitsWithMessage(t *testing.T) {
	watchInterval = 100 * time.Millisecond
	t.Cleanup(func() { watchInterval = 0 })
	root := makePack(t, true, "alpha")
	t.Setenv("PLLM_FAKE_SERVER", "1")
	out, errb := &syncBuffer{}, &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- runContext(context.Background(), []string{"--pack", root, "--backend", "cpu", "--no-browser"}, out, errb)
	}()
	deadline := time.Now().Add(60 * time.Second)
	var chat string
	for chat == "" {
		if m := readyRe.FindStringSubmatch(out.String()); m != nil {
			chat = m[1]
		} else if time.Now().After(deadline) {
			t.Fatalf("not ready\nstdout: %s\nstderr: %s", out.String(), errb.String())
		} else {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if err := os.Remove(filepath.Join(root, manifest.FileName)); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != exitError {
			t.Fatalf("exit code %d, want %d", code, exitError)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("llm-run did not notice the unreadable pack")
	}
	if want := "llm-run: " + launch.LostMessage + "\n"; errb.String() != want {
		t.Errorf("stderr: %q, want %q", errb.String(), want)
	}
	if _, err := get(chat + "health"); err == nil {
		t.Error("llama-server is still running")
	}
}

// The server dies (as with a bus error on a pulled stick) while the pack is
// unreadable: the clear message must win over "stopped unexpectedly".
func TestDirectModeServerDeathWithUnreadablePackReportsLoss(t *testing.T) {
	var gone atomic.Bool
	watchInterval = 200 * time.Millisecond
	watchRead = func(string) error {
		if gone.Load() {
			return errors.New("gone")
		}
		return nil
	}
	t.Cleanup(func() { watchInterval = 0; watchRead = nil })
	root := makePack(t, true, "alpha")
	t.Setenv("PLLM_FAKE_SERVER", "1")
	out, errb := &syncBuffer{}, &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- runContext(context.Background(), []string{"--pack", root, "--backend", "cpu", "--no-browser"}, out, errb)
	}()
	var chat string
	for deadline := time.Now().Add(60 * time.Second); chat == ""; time.Sleep(50 * time.Millisecond) {
		if m := readyRe.FindStringSubmatch(out.String()); m != nil {
			chat = m[1]
		} else if time.Now().After(deadline) {
			t.Fatalf("not ready\nstdout: %s\nstderr: %s", out.String(), errb.String())
		}
	}
	gone.Store(true)
	_, _ = get(chat + "quit")
	select {
	case code := <-done:
		if code != exitError {
			t.Fatalf("exit code %d, want %d", code, exitError)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("llm-run did not exit")
	}
	if want := "llm-run: " + launch.LostMessage + "\n"; errb.String() != want {
		t.Errorf("stderr: %q, want %q", errb.String(), want)
	}
}

func TestDirectModeStartFailureIsReported(t *testing.T) {
	root := makePack(t, false, "alpha") // the runtime folder has no llama-server
	code, _, errOut := runArgs(t, "--pack", root, "--model", "alpha", "--backend", "cpu", "--no-browser")
	if code != exitError || !strings.Contains(errOut, "llama-server") {
		t.Errorf("code %d, stderr: %s", code, errOut)
	}
}

func TestPackRootDefaultsToExecutableFolder(t *testing.T) {
	got, err := packRoot("")
	if err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	want := filepath.Dir(self)
	if real, err := filepath.EvalSymlinks(want); err == nil {
		want = real
	}
	if !strings.EqualFold(got, want) {
		t.Errorf("packRoot = %q, want %q", got, want)
	}
	rel, err := packRoot(".")
	if err != nil || !filepath.IsAbs(rel) {
		t.Errorf("--pack . should become absolute, got %q (%v)", rel, err)
	}
}

func TestHumanSize(t *testing.T) {
	tests := map[uint64]string{0: "unknown", 512: "512 B", 2048: "2.0 KiB", 3 << 30: "3.0 GiB", 1 << 40: "1.0 TiB"}
	for n, want := range tests {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestSkillsPassesOnlyTheReadTools(t *testing.T) {
	got := serverArgs(t, "--skills")
	// The value of --webui-config is prose (the behavior rules); the checks below
	// look at the flags, so it is left out.
	var flags []string
	for i := 0; i < len(got); i++ {
		if got[i] == "--webui-config" {
			i++
			continue
		}
		flags = append(flags, got[i])
	}
	joined := strings.Join(flags, " ")
	if !strings.Contains(joined, "--tools read_file,file_glob_search,grep_search") {
		t.Fatalf("--tools with the three read tools missing: %s", joined)
	}
	for _, bad := range []string{"exec_shell_command", "write_file", "edit_file", "get_info", "--agent", "--mcp", "--webui-mcp-proxy", "all"} {
		if strings.Contains(joined, bad) {
			t.Errorf("%q must never be passed: %s", bad, joined)
		}
	}
	count := 0
	for _, a := range got {
		if a == "--tools" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("--tools appears %d times: %s", count, joined)
	}
}

func TestWithoutSkillsNoToolsAreEnabled(t *testing.T) {
	joined := strings.Join(serverArgs(t), " ")
	for _, bad := range []string{"--tools", "--agent", "--mcp", "--webui-config"} {
		if strings.Contains(joined, bad) {
			t.Errorf("%q present without --skills: %s", bad, joined)
		}
	}
}

func TestServerExtraArgs(t *testing.T) {
	if got := serverExtraArgs(config{}); len(got) != 0 {
		t.Fatalf("no --skills must add nothing, got %q", got)
	}
	got := serverExtraArgs(config{skills: true})
	if len(got) != 4 || got[0] != "--tools" || got[1] != skillsTools || got[2] != "--webui-config" {
		t.Fatalf("got %q", got)
	}
	for _, name := range []string{"exec_shell_command", "write_file", "edit_file", "get_info"} {
		if strings.Contains(skillsTools, name) {
			t.Errorf("%s must not be in the skills tools", name)
		}
	}
}

// The behavior rules travel as the default system message of the chat window.
// The JSON must be valid and say what to do after a denial, and the page of the
// selector must offer exactly the same arguments as --skills.
func TestFileToolsArgsCarryTheBehaviorRules(t *testing.T) {
	got := fileToolsArgs()
	var cfg map[string]string
	if len(got) != 4 || got[2] != "--webui-config" || json.Unmarshal([]byte(got[3]), &cfg) != nil {
		t.Fatalf("got %q", got)
	}
	rules := cfg["systemMessage"]
	for _, want := range []string{"The tool execution was denied", "do not try that tool again", "do not guess why"} {
		if !strings.Contains(rules, want) {
			t.Errorf("the rules lack %q: %s", want, rules)
		}
	}
	if !reflect.DeepEqual(got, serverExtraArgs(config{skills: true})) {
		t.Error("the Files box and --skills must pass the same arguments")
	}
}

func TestSkillsErrorAlsoHintsAtTheRulesOption(t *testing.T) {
	cause := errors.New("llama-server exited: invalid argument: --webui-config")
	if err := skillsErrorIf(true, cause); err == cause || !strings.Contains(err.Error(), "newer llama.cpp") {
		t.Fatalf("got %v", err)
	}
}

func TestSkillsCannotBeCombinedWithList(t *testing.T) {
	root := makePack(t, true, "alpha")
	code, _, errOut := runArgs(t, "--pack", root, "--list", "--skills")
	if code != exitUsage || !strings.Contains(errOut, "--list cannot be combined") {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
}

func TestSkillsAnnouncement(t *testing.T) {
	root := t.TempDir()
	var out strings.Builder
	announceSkills(&out, root)
	got := out.String()
	for _, want := range []string{"read_file, file_glob_search, grep_search", "read files on this PC with your permissions", "no skills folder yet", filepath.Join(root, "skills")} {
		if !strings.Contains(got, want) {
			t.Errorf("announcement lacks %q:\n%s", want, got)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	announceSkills(&out, root)
	if strings.Contains(out.String(), "no skills folder yet") || !strings.Contains(out.String(), "Skills folder: ") {
		t.Errorf("announcement with a skills folder:\n%s", out.String())
	}
}

func TestSkillsErrorKeepsTheCause(t *testing.T) {
	cause := errors.New("llama-server exited: invalid argument: --tools")
	err := skillsError(cause)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "newer llama.cpp") {
		t.Fatalf("got %v", err)
	}
	if skillsError(nil) != nil || skillsErrorIf(false, cause) != cause {
		t.Fatal("no error or --skills off must not change the error")
	}
}

func TestSkillsErrorSkipsUnrelatedFailures(t *testing.T) {
	cause := errors.New("llama-server exited: error while loading shared libraries: libgomp.so.1")
	if got := skillsErrorIf(true, cause); got != cause {
		t.Fatalf("an unrelated failure got the --tools hint: %v", got)
	}
}

func TestDirectModeUsesThePreferredPort(t *testing.T) {
	if l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(launch.PreferredPort))); err != nil {
		t.Skipf("port %d is busy on this machine", launch.PreferredPort)
	} else {
		_ = l.Close()
	}
	root := makePack(t, true, "alpha")
	chat, cancel, done, out := startDirect(t, "--pack", root, "--backend", "cpu", "--no-browser")
	defer func() { cancel(); <-done }()
	if !strings.Contains(chat, ":"+strconv.Itoa(launch.PreferredPort)+"/") {
		t.Fatalf("want port %d in %s", launch.PreferredPort, chat)
	}
	if strings.Contains(out.String(), "was busy") {
		t.Errorf("unexpected fallback message:\n%s", out.String())
	}
}

func TestDirectModeSaysWhenThePreferredPortIsBusy(t *testing.T) {
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(launch.PreferredPort)))
	if err != nil {
		t.Skipf("port %d is busy on this machine", launch.PreferredPort)
	}
	defer l.Close()
	root := makePack(t, true, "alpha")
	chat, cancel, done, out := startDirect(t, "--pack", root, "--backend", "cpu", "--no-browser")
	defer func() { cancel(); <-done }()
	if strings.Contains(chat, ":"+strconv.Itoa(launch.PreferredPort)+"/") {
		t.Fatalf("the busy port must not be used: %s", chat)
	}
	if !strings.Contains(out.String(), "was busy") || !strings.Contains(out.String(), "not listed here") {
		t.Errorf("fallback message missing:\n%s", out.String())
	}
}

func TestExplicitPortIsStillHonoured(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	root := makePack(t, true, "alpha")
	chat, cancel, done, _ := startDirect(t, "--pack", root, "--backend", "cpu", "--no-browser", "--port", strconv.Itoa(port))
	defer func() { cancel(); <-done }()
	if !strings.Contains(chat, ":"+strconv.Itoa(port)+"/") {
		t.Fatalf("want port %d in %s", port, chat)
	}
}

func TestBrowserFlagsParse(t *testing.T) {
	c, err := parseArgs([]string{"--system-browser", "--skills"}, io.Discard)
	if err != nil || !c.systemBrowser || !c.skills || c.stickBrowser {
		t.Fatalf("got %+v, %v", c, err)
	}
	c, err = parseArgs([]string{"--stick-browser"}, io.Discard)
	if err != nil || !c.stickBrowser || c.systemBrowser {
		t.Fatalf("got %+v, %v", c, err)
	}
	c, err = parseArgs(nil, io.Discard)
	if err != nil || c.systemBrowser || c.stickBrowser || c.skills {
		t.Fatalf("defaults wrong: %+v, %v", c, err)
	}
	if _, err = parseArgs([]string{"--system-browser", "--stick-browser"}, io.Discard); err == nil {
		t.Fatal("the two browser options must not be combined")
	}
}

// By default nothing is written to the stick: the page opens in the default
// browser and no profile folder is made.
func TestDefaultBrowserLeavesNothingOnTheStick(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	browserOpener(config{}, root, &out)
	if _, err := os.Stat(filepath.Join(root, "data", "browser")); err == nil {
		t.Fatal("data/browser must not be created unless --stick-browser is given")
	}
}
