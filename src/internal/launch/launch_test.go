package launch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

var (
	exeOnce  sync.Once
	exeBytes []byte
	exeErr   error
)

// fakeExe returns the bytes of the running test binary.
func fakeExe(t *testing.T) []byte {
	t.Helper()
	exeOnce.Do(func() {
		var p string
		if p, exeErr = os.Executable(); exeErr == nil {
			exeBytes, exeErr = os.ReadFile(p)
		}
	})
	if exeErr != nil {
		t.Fatalf("cannot read the test binary: %v", exeErr)
	}
	return exeBytes
}

func exeName() string {
	if runtime.GOOS == "windows" {
		return "llama-server.exe"
	}
	return "llama-server"
}

const modelID = "tiny"

// makePack builds a synthetic pack in a temp dir with one model and one
// runtime per backend, each runtime holding a copy of the test binary.
func makePack(t *testing.T, backends ...string) (root string, modelData []byte) {
	t.Helper()
	if len(backends) == 0 {
		backends = []string{"cpu"}
	}
	root = t.TempDir()
	modelData = bytes.Repeat([]byte("GGUF-fake-model-"), 256)
	if err := os.MkdirAll(filepath.Join(root, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "models", "tiny.gguf"), modelData, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(modelData)

	m := manifest.New()
	m.Models = append(m.Models, manifest.Model{
		ID: modelID, Path: "models/tiny.gguf", Size: int64(len(modelData)), SHA256: hex.EncodeToString(sum[:]),
	})
	for _, b := range backends {
		rel := "bin/" + hostOS() + "/" + b
		dir := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, exeName()), fakeExe(t), 0o755); err != nil {
			t.Fatal(err)
		}
		m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: hostOS(), Arch: runtime.GOARCH, Backend: b, Path: rel})
	}
	if err := manifest.Save(root, m); err != nil {
		t.Fatal(err)
	}
	return root, modelData
}

func baseOpts(root string, extraEnv ...string) Options {
	return Options{
		PackRoot:      root,
		ModelID:       modelID,
		HealthTimeout: 20 * time.Second,
		ExtraEnv:      append([]string{"PLLM_FAKE_SERVER=1"}, extraEnv...),
	}
}

func startServer(t *testing.T, o Options) *Server {
	t.Helper()
	s, err := Start(context.Background(), o)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	return s
}

func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("decoding %s: %v", url, err)
	}
}

func lookupEnv(env map[string]string, name string) (string, bool) {
	for k, v := range env {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

func reachable(url string) bool {
	c := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := c.Get(url)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

func TestStartHealthStop(t *testing.T) {
	root, _ := makePack(t)
	s := startServer(t, baseOpts(root))

	if s.Port == 0 || s.URL != "http://127.0.0.1:"+strconv.Itoa(s.Port) {
		t.Fatalf("unexpected URL %q / port %d", s.URL, s.Port)
	}
	var got map[string]string
	getJSON(t, s.URL+"/v1/models", &got)
	if got["path"] != "/v1/models" {
		t.Fatalf("unexpected body %v", got)
	}
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := s.Wait(); err != nil {
		t.Fatalf("Wait after Stop should be nil, got %v", err)
	}
	if reachable(s.URL + "/health") {
		t.Fatal("server still answers after Stop")
	}
}

func TestChildEnvStaysInsideData(t *testing.T) {
	t.Setenv("HF_TOKEN", "hf_secret_value_for_test")
	t.Setenv("HUGGING_FACE_HUB_TOKEN", "hf_secret_value_for_test")
	root, _ := makePack(t)
	s := startServer(t, baseOpts(root))

	var env map[string]string
	getJSON(t, s.URL+"/env", &env)
	data := filepath.Join(root, "data")
	for name := range isolatedVars(data) {
		v, ok := lookupEnv(env, name)
		if !ok {
			t.Errorf("%s is not set in the child", name)
			continue
		}
		if !strings.HasPrefix(v, data+string(filepath.Separator)) {
			t.Errorf("%s=%q points outside %s", name, v, data)
		}
		if st, err := os.Stat(v); err != nil || !st.IsDir() {
			t.Errorf("%s=%q was not created as a folder", name, v)
		}
	}
	for _, name := range []string{"HF_TOKEN", "HUGGING_FACE_HUB_TOKEN"} {
		if v, ok := lookupEnv(env, name); ok {
			t.Errorf("%s leaked into the child environment (%q)", name, v)
		}
	}
	if os.Getenv("PATH") != "" {
		if v, _ := lookupEnv(env, "PATH"); v == "" {
			t.Error("PATH was not preserved")
		}
	}
}

func TestIsolatedEnv(t *testing.T) {
	data := filepath.Join("pack", "data")
	in := func(sub string) string { return filepath.Join(data, sub) }

	t.Run("replaces without duplicating and keeps the rest", func(t *testing.T) {
		base := []string{"PATH=/bin", "TEMP=D:\\old\\Temp", "HOME=/home/x", "SystemRoot=C:\\Windows", "=C:=C:\\dir", "EMPTY="}
		got := IsolatedEnv(base, data)
		counts := map[string]int{}
		vals := map[string]string{}
		for _, kv := range got {
			n := strings.ToUpper(envName(kv))
			counts[n]++
			vals[n] = kv[len(envName(kv))+1:]
		}
		for n, c := range counts {
			if c != 1 {
				t.Errorf("%s appears %d times", n, c)
			}
		}
		if vals["TEMP"] != in("tmp") || vals["HOME"] != in("home") {
			t.Errorf("TEMP/HOME not replaced: %q %q", vals["TEMP"], vals["HOME"])
		}
		for _, keep := range []string{"PATH=/bin", "SystemRoot=C:\\Windows", "=C:=C:\\dir", "EMPTY="} {
			found := false
			for _, kv := range got {
				found = found || kv == keep
			}
			if !found {
				t.Errorf("%q was not preserved", keep)
			}
		}
		if len(got) != 4+len(isolatedVars(data)) {
			t.Errorf("unexpected number of entries: %d", len(got))
		}
	})

	t.Run("case-insensitive", func(t *testing.T) {
		got := IsolatedEnv([]string{"temp=old", "Tmp=old", "LocalAppData=old", "hf_home=old"}, data)
		for _, kv := range got {
			if strings.HasSuffix(kv, "=old") {
				t.Errorf("old value survived: %s", kv)
			}
		}
		if len(got) != len(isolatedVars(data)) {
			t.Errorf("got %d entries, want %d", len(got), len(isolatedVars(data)))
		}
	})

	t.Run("every value is inside dataDir", func(t *testing.T) {
		for name, v := range isolatedVars(data) {
			if !strings.HasPrefix(v, data+string(filepath.Separator)) {
				t.Errorf("%s=%q is outside %q", name, v, data)
			}
		}
		for _, name := range []string{"TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
			"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "LLAMA_CACHE", "HF_HOME", "HF_HUB_CACHE"} {
			if _, ok := isolatedVars(data)[name]; !ok {
				t.Errorf("%s is not isolated", name)
			}
		}
	})

	t.Run("deterministic and sorted", func(t *testing.T) {
		base := []string{"Z=1", "A=2", "TEMP=x"}
		a, b := IsolatedEnv(base, data), IsolatedEnv(base, data)
		if !reflect.DeepEqual(a, b) {
			t.Fatal("output differs between calls")
		}
		for i := 1; i < len(a); i++ {
			if a[i-1] > a[i] {
				t.Fatalf("not sorted: %q before %q", a[i-1], a[i])
			}
		}
	})

	t.Run("does not modify base", func(t *testing.T) {
		base := []string{"TEMP=x", "PATH=y"}
		_ = IsolatedEnv(base, data)
		if base[0] != "TEMP=x" || base[1] != "PATH=y" || len(base) != 2 {
			t.Fatalf("base was modified: %v", base)
		}
	})
}

func TestArgs(t *testing.T) {
	root, _ := makePack(t, "cpu", "cuda")
	type argsResp struct {
		Args []string `json:"args"`
		Cwd  string   `json:"cwd"`
	}
	run := func(o Options) argsResp {
		s := startServer(t, o)
		var r argsResp
		getJSON(t, s.URL+"/args", &r)
		if err := s.Stop(); err != nil {
			t.Fatal(err)
		}
		return r
	}
	has := func(args []string, want ...string) bool {
		for i := 0; i+len(want) <= len(args); i++ {
			if reflect.DeepEqual(args[i:i+len(want)], want) {
				return true
			}
		}
		return false
	}
	contains := func(args []string, s string) bool {
		for _, a := range args {
			if a == s {
				return true
			}
		}
		return false
	}

	t.Run("cpu never gets n-gpu-layers", func(t *testing.T) {
		o := baseOpts(root)
		o.GPULayers = 99
		r := run(o)
		if !contains(r.Args, "--jinja") {
			t.Errorf("--jinja missing: %v", r.Args)
		}
		if contains(r.Args, "--n-gpu-layers") {
			t.Errorf("--n-gpu-layers passed on cpu: %v", r.Args)
		}
		if !has(r.Args, "-c", strconv.Itoa(DefaultCtxSize)) {
			t.Errorf("-c %d (the default) missing when CtxSize is 0: %v", DefaultCtxSize, r.Args)
		}
		if !has(r.Args, "-np", "1") {
			t.Errorf("-np 1 missing: %v", r.Args)
		}
		if !contains(r.Args, "--alias") {
			t.Errorf("--alias missing: the API would show the model's file path: %v", r.Args)
		}
		if !has(r.Args, "--host", "127.0.0.1") || !contains(r.Args, "--port") {
			t.Errorf("host/port missing: %v", r.Args)
		}
		want := filepath.Join(root, "models", "tiny.gguf")
		if !has(r.Args, "-m", want) {
			t.Errorf("model argument missing or wrong: %v (want %s)", r.Args, want)
		}
		wantDir, _ := filepath.EvalSymlinks(filepath.Join(root, "bin", hostOS(), "cpu"))
		gotDir, _ := filepath.EvalSymlinks(r.Cwd)
		if gotDir != wantDir {
			t.Errorf("working directory is %q, want the runtime folder %q", gotDir, wantDir)
		}
	})

	t.Run("gpu backend gets n-gpu-layers, ctx and extra args", func(t *testing.T) {
		o := baseOpts(root)
		o.Backend = "cuda"
		o.GPULayers = -1
		o.CtxSize = 4096
		o.ExtraArgs = []string{"--threads", "3"}
		r := run(o)
		if !has(r.Args, "--n-gpu-layers", "-1") {
			t.Errorf("--n-gpu-layers -1 missing: %v", r.Args)
		}
		if !has(r.Args, "-c", "4096") {
			t.Errorf("-c 4096 missing: %v", r.Args)
		}
		if !contains(r.Args, "--jinja") {
			t.Errorf("--jinja missing: %v", r.Args)
		}
		if n := len(r.Args); n < 2 || r.Args[n-2] != "--threads" || r.Args[n-1] != "3" {
			t.Errorf("extra args must come last: %v", r.Args)
		}
	})

	t.Run("extra args may set the context and the slot count", func(t *testing.T) {
		o := baseOpts(root)
		o.ExtraArgs = []string{"--ctx-size", "1024", "--parallel", "2"}
		r := run(o)
		if contains(r.Args, "-c") || contains(r.Args, "-np") {
			t.Errorf("defaults were added although ExtraArgs sets the values: %v", r.Args)
		}
		if !has(r.Args, "--ctx-size", "1024") || !has(r.Args, "--parallel", "2") {
			t.Errorf("the ExtraArgs values are missing: %v", r.Args)
		}
	})

	t.Run("gpu backend with zero layers", func(t *testing.T) {
		o := baseOpts(root)
		o.Backend = "cuda"
		r := run(o)
		if contains(r.Args, "--n-gpu-layers") {
			t.Errorf("--n-gpu-layers passed with GPULayers=0: %v", r.Args)
		}
	})
}

func TestBuildArgsThreadsAndGPULayers(t *testing.T) {
	has := func(args []string, name string) (string, bool) {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1], true
			}
		}
		return "", false
	}
	base := Options{Host: "127.0.0.1", Backend: "cuda"}

	plain := buildArgs(base, "m.gguf", "a", 9000)
	if _, ok := has(plain, "--threads"); ok {
		t.Errorf("--threads passed without Threads: %v", plain)
	}
	if _, ok := has(plain, "--n-gpu-layers"); ok {
		t.Errorf("--n-gpu-layers passed without layers: %v", plain)
	}

	o := base
	o.Threads = 6
	if v, ok := has(buildArgs(o, "m.gguf", "a", 9000), "--threads"); !ok || v != "6" {
		t.Errorf("--threads 6 missing")
	}
	o.ExtraArgs = []string{"-t", "2"}
	if _, ok := has(buildArgs(o, "m.gguf", "a", 9000), "--threads"); ok {
		t.Errorf("--threads duplicated an explicit -t in ExtraArgs")
	}

	o = base
	o.GPULayersSet = true
	if v, ok := has(buildArgs(o, "m.gguf", "a", 9000), "--n-gpu-layers"); !ok || v != "0" {
		t.Errorf("explicit 0 layers not passed on a GPU backend")
	}
	o.GPULayers = 12
	if v, _ := has(buildArgs(o, "m.gguf", "a", 9000), "--n-gpu-layers"); v != "12" {
		t.Errorf("--n-gpu-layers 12 missing")
	}
	o.Backend = "cpu"
	if _, ok := has(buildArgs(o, "m.gguf", "a", 9000), "--n-gpu-layers"); ok {
		t.Errorf("cpu backend got --n-gpu-layers")
	}
}

func TestModelFileChecks(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		root, _ := makePack(t)
		if err := os.Remove(filepath.Join(root, "models", "tiny.gguf")); err != nil {
			t.Fatal(err)
		}
		_, err := Start(context.Background(), baseOpts(root))
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("want a 'missing' error, got %v", err)
		}
	})
	t.Run("size mismatch", func(t *testing.T) {
		root, data := makePack(t)
		if err := os.WriteFile(filepath.Join(root, "models", "tiny.gguf"), data[:len(data)-1], 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Start(context.Background(), baseOpts(root))
		if err == nil || !strings.Contains(err.Error(), "bytes") {
			t.Fatalf("want a size error, got %v", err)
		}
	})
	t.Run("hash mismatch is caught only with VerifyHash", func(t *testing.T) {
		root, data := makePack(t)
		corrupt := append([]byte(nil), data...)
		corrupt[10] ^= 0xFF // same size, different content
		if err := os.WriteFile(filepath.Join(root, "models", "tiny.gguf"), corrupt, 0o644); err != nil {
			t.Fatal(err)
		}
		o := baseOpts(root)
		o.VerifyHash = true
		_, err := Start(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("want a SHA-256 error, got %v", err)
		}
		o.VerifyHash = false
		startServer(t, o) // size matches, so it starts
	})
	t.Run("hash ok", func(t *testing.T) {
		root, _ := makePack(t)
		o := baseOpts(root)
		o.VerifyHash = true
		startServer(t, o)
	})
	t.Run("missing llama-server", func(t *testing.T) {
		root, _ := makePack(t)
		if err := os.Remove(filepath.Join(root, "bin", hostOS(), "cpu", exeName())); err != nil {
			t.Fatal(err)
		}
		_, err := Start(context.Background(), baseOpts(root))
		if err == nil || !strings.Contains(err.Error(), "llama-server") {
			t.Fatalf("want a llama-server error, got %v", err)
		}
	})
	t.Run("no pack.json", func(t *testing.T) {
		_, err := Start(context.Background(), baseOpts(t.TempDir()))
		if err == nil || !strings.Contains(err.Error(), manifest.FileName) {
			t.Fatalf("want an error naming pack.json, got %v", err)
		}
	})
}

func TestUnknownModelAndBackend(t *testing.T) {
	root, _ := makePack(t, "cpu", "vulkan")

	o := baseOpts(root)
	o.ModelID = "nope"
	_, err := Start(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), `"nope"`) || !strings.Contains(err.Error(), modelID) {
		t.Fatalf("unknown model error should name the id and list %q: %v", modelID, err)
	}

	o = baseOpts(root)
	o.Backend = "cuda"
	_, err = Start(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), `"cuda"`) ||
		!strings.Contains(err.Error(), "cpu, vulkan") {
		t.Fatalf("unknown backend error should list 'cpu, vulkan': %v", err)
	}

	o = baseOpts(root)
	o.OS, o.Arch = "linux", "arm64"
	if hostOS() == "linux" && runtime.GOARCH == "arm64" {
		o.OS = "macos"
	}
	_, err = Start(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "no runtime") || !strings.Contains(err.Error(), hostOS()+"/"+runtime.GOARCH+"/cpu") {
		t.Fatalf("unknown os/arch error should list the available runtimes: %v", err)
	}
}

func TestEmptyModelIDWithSingleModel(t *testing.T) {
	root, _ := makePack(t)
	o := baseOpts(root)
	o.ModelID = ""
	startServer(t, o)
}

func TestInvalidOptions(t *testing.T) {
	root, _ := makePack(t)
	cases := map[string]func(*Options){
		"empty root":       func(o *Options) { o.PackRoot = "" },
		"bad port":         func(o *Options) { o.Port = 70000 },
		"negative port":    func(o *Options) { o.Port = -1 },
		"bad host":         func(o *Options) { o.Host = "-evil --flag" },
		"negative ctx":     func(o *Options) { o.CtxSize = -5 },
		"negative threads": func(o *Options) { o.Threads = -1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			o := baseOpts(root)
			mutate(&o)
			if _, err := Start(context.Background(), o); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestModelPathOutsidePackIsRefused(t *testing.T) {
	root, _ := makePack(t)
	for _, rel := range []string{"../outside.gguf", "models/../../x", "/abs/x", "C:/x"} {
		if _, err := packPath(root, rel); err == nil {
			t.Errorf("packPath accepted %q", rel)
		}
	}
	// A hand-edited pack.json with '..' is rejected when it is loaded.
	m, err := manifest.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	m.Models[0].Path = "../outside.gguf"
	raw, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(root, manifest.FileName), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(context.Background(), baseOpts(root)); err == nil {
		t.Fatal("a model path with '..' must be refused")
	}
}

func TestExitsImmediately(t *testing.T) {
	root, _ := makePack(t)
	_, err := Start(context.Background(), baseOpts(root, "PLLM_FAKE_EXIT=3"))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"stopped before it became ready", "exit status 3", "simulated crash while loading the model", "not enough memory"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should contain %q:\n%v", want, err)
		}
	}
}

// init extends the fake server of TestMain: with PLLM_FAKE_LOADER set it prints
// that text and exits with status 127, as when a system library is missing.
func init() {
	if msg, ok := os.LookupEnv("PLLM_FAKE_LOADER"); ok && os.Getenv("PLLM_FAKE_SERVER") == "1" {
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(127)
	}
}

func TestMissingSystemLibrary(t *testing.T) {
	loader := func(lib string) string {
		return "llama-server: error while loading shared libraries: " + lib +
			": cannot open shared object file: No such file or directory"
	}
	cases := []struct {
		name, output string
		want, not    []string
	}{
		{"libgomp", loader("libgomp.so.1"),
			[]string{"system library", "missing on this computer: libgomp.so.1", "package libgomp1", "Debian and Ubuntu"}, nil},
		{"other library", loader("libvulkan.so.1"),
			[]string{"missing on this computer: libvulkan.so.1"}, []string{"libgomp1"}},
		{"not named", "something else went wrong",
			[]string{"most likely a system library", "does not name a missing one", "llama-server.log"}, []string{"libgomp1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, _ := makePack(t)
			_, err := Start(context.Background(), baseOpts(root, "PLLM_FAKE_LOADER="+c.output))
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, want := range append(c.want, "exit status 127") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error should contain %q:\n%v", want, err)
				}
			}
			for _, not := range append(c.not, "memory", "wrong backend") {
				if strings.Contains(err.Error(), not) {
					t.Errorf("error should not contain %q:\n%v", not, err)
				}
			}
		})
	}
}

func TestVCRuntimeMessage(t *testing.T) {
	msg := vcRuntimeMessage()
	for _, want := range []string{"3221225781", "0xc0000135", "Windows system library", "Visual C++ runtime", "llm-pack add-vcruntime"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message should contain %q:\n%s", want, msg)
		}
	}
	for _, not := range []string{"memory", "wrong backend"} {
		if strings.Contains(msg, not) {
			t.Errorf("message should not contain %q:\n%s", not, msg)
		}
	}
	if uint32(3221225781) != exitDllNotFound {
		t.Errorf("exitDllNotFound = %#x, want 0xc0000135", uint32(exitDllNotFound))
	}
}

func TestLogTailIsLimitedAndFromThisRun(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.log")
	var b strings.Builder
	b.WriteString("old run line\n")
	off := int64(b.Len())
	for i := 1; i <= 50; i++ {
		b.WriteString("line " + strconv.Itoa(i) + "\r\n")
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	tail := logTail(p, off, 20)
	lines := strings.Split(tail, "\n")
	if len(lines) != 20 || lines[0] != "line 31" || lines[19] != "line 50" {
		t.Fatalf("unexpected tail: %q", tail)
	}
	if strings.Contains(tail, "old run") {
		t.Fatal("tail contains output of a previous run")
	}
}

func TestHealthTimeout(t *testing.T) {
	root, _ := makePack(t)
	o := baseOpts(root, "PLLM_FAKE_DELAY_MS=60000")
	o.HealthTimeout = 1500 * time.Millisecond
	port := freeTestPort(t)
	o.Port = port
	begin := time.Now()
	_, err := Start(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	if time.Since(begin) > 10*time.Second {
		t.Fatalf("took too long: %v", time.Since(begin))
	}
	if reachable("http://127.0.0.1:" + strconv.Itoa(port) + "/health") {
		t.Fatal("process was not killed after the timeout")
	}
}

func TestContextCancelKillsProcess(t *testing.T) {
	root, _ := makePack(t)
	o := baseOpts(root, "PLLM_FAKE_DELAY_MS=60000")
	port := freeTestPort(t)
	o.Port = port
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, o)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("want a cancellation error, got %v", err)
	}
	if reachable("http://127.0.0.1:" + strconv.Itoa(port) + "/health") {
		t.Fatal("process was not killed after cancellation")
	}
}

func TestHealthWaitsForDelayedServer(t *testing.T) {
	root, _ := makePack(t)
	begin := time.Now()
	startServer(t, baseOpts(root, "PLLM_FAKE_DELAY_MS=700"))
	if time.Since(begin) < 600*time.Millisecond {
		t.Fatalf("Start returned before /health was ready (%v)", time.Since(begin))
	}
}

func TestStopIdempotentAndConcurrent(t *testing.T) {
	root, _ := makePack(t)
	s := startServer(t, baseOpts(root))
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.Stop()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Stop returned %v", err)
		}
	}
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop after Stop: %v", err)
	}
	if err := s.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

func TestWaitReportsUnexpectedExit(t *testing.T) {
	root, _ := makePack(t)
	s := startServer(t, baseOpts(root))
	var v map[string]string
	getJSON(t, s.URL+"/quit", &v)
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "exit status 7") {
			t.Fatalf("Wait should report exit status 7, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Wait did not return after the process exited")
	}
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop after the process exited: %v", err)
	}
}

func TestChosenPortIsHonoured(t *testing.T) {
	root, _ := makePack(t)
	port := freeTestPort(t)
	o := baseOpts(root)
	o.Port = port
	s := startServer(t, o)
	if s.Port != port || !strings.HasSuffix(s.URL, ":"+strconv.Itoa(port)) {
		t.Fatalf("port %d not honoured: %d %s", port, s.Port, s.URL)
	}
	var v map[string]string
	getJSON(t, "http://127.0.0.1:"+strconv.Itoa(port)+"/x", &v)
}

// An old server already answers /health on the requested port: Start must
// refuse instead of returning a Server that points at the wrong process.
func TestOccupiedPortIsRefused(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer old.Close()
	port, err := strconv.Atoi(old.URL[strings.LastIndex(old.URL, ":")+1:])
	if err != nil {
		t.Fatal(err)
	}
	root, _ := makePack(t)
	o := baseOpts(root)
	o.Port = port
	s, err := Start(context.Background(), o)
	if err == nil {
		_ = s.Stop()
		t.Fatal("Start must fail when the port is already in use")
	}
	if !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reachable(old.URL + "/health") {
		t.Fatal("the other server was disturbed")
	}
}

// Something else answers /health with 200 but our child is already dead:
// waitHealthy must not report success.
func TestHealthyImpostorWithDeadChildFails(t *testing.T) {
	impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer impostor.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "PLLM_FAKE_SERVER=1", "PLLM_FAKE_EXIT=3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &Server{URL: impostor.URL, LogPath: filepath.Join(t.TempDir(), "none.log"), cmd: cmd, done: make(chan struct{})}
	go func() {
		s.waitErr = cmd.Wait()
		close(s.done)
	}()
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		t.Fatal("helper process did not exit")
	}
	err = s.waitHealthy(context.Background(), 5*time.Second, 0)
	if err == nil || !strings.Contains(err.Error(), "stopped before it became ready") {
		t.Fatalf("want a 'stopped before it became ready' error, got %v", err)
	}
}

func TestLogFileAndWriters(t *testing.T) {
	root, _ := makePack(t)
	var out, errOut bytes.Buffer
	o := baseOpts(root)
	o.Stdout, o.Stderr = &out, &errOut
	s := startServer(t, o)

	wantLog := filepath.Join(root, "data", "logs", "llama-server.log")
	if s.LogPath != wantLog {
		t.Fatalf("LogPath = %q, want %q", s.LogPath, wantLog)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(wantLog)
	if err != nil {
		t.Fatalf("log file was not created: %v", err)
	}
	log := string(raw)
	if !strings.Contains(log, "fake llama-server: listening") || !strings.Contains(log, "fake llama-server: stderr line") {
		t.Errorf("log lacks stdout/stderr output:\n%s", log)
	}
	if !strings.Contains(out.String(), "listening") {
		t.Errorf("opts.Stdout got %q", out.String())
	}
	if !strings.Contains(errOut.String(), "stderr line") {
		t.Errorf("opts.Stderr got %q", errOut.String())
	}

	// A second run appends instead of truncating.
	s2 := startServer(t, baseOpts(root))
	if err := s2.Stop(); err != nil {
		t.Fatal(err)
	}
	raw2, _ := os.ReadFile(wantLog)
	if len(raw2) <= len(raw) || !bytes.HasPrefix(raw2, raw) {
		t.Error("the log was not appended to")
	}
}

func TestSymlinkedDataDirIsRefused(t *testing.T) {
	root, _ := makePack(t)
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(root, "data")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	_, err := Start(context.Background(), baseOpts(root))
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("want a symlink error, got %v", err)
	}
}

func freeTestPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestPreferredPortIsUsedWhenFree(t *testing.T) {
	root, _ := makePack(t)
	port := freeTestPort(t)
	o := baseOpts(root)
	o.PreferredPort = port
	s := startServer(t, o)
	if s.Port != port || s.PortFallback {
		t.Fatalf("want the preferred port %d without fallback, got port %d fallback %v", port, s.Port, s.PortFallback)
	}
}

func TestBusyPreferredPortFallsBackToAFreeOne(t *testing.T) {
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer busy.Close()
	port, err := strconv.Atoi(busy.URL[strings.LastIndex(busy.URL, ":")+1:])
	if err != nil {
		t.Fatal(err)
	}
	root, _ := makePack(t)
	o := baseOpts(root)
	o.PreferredPort = port
	s := startServer(t, o)
	if s.Port == port || s.Port == 0 || !s.PortFallback {
		t.Fatalf("want a different port with PortFallback set, got port %d fallback %v", s.Port, s.PortFallback)
	}
}

func TestChosenPortBeatsPreferredPort(t *testing.T) {
	root, _ := makePack(t)
	chosen, other := freeTestPort(t), freeTestPort(t)
	o := baseOpts(root)
	o.Port = chosen
	o.PreferredPort = other
	s := startServer(t, o)
	if s.Port != chosen || s.PortFallback {
		t.Fatalf("want the chosen port %d, got %d fallback %v", chosen, s.Port, s.PortFallback)
	}
}

func TestPreferredPortOutOfRange(t *testing.T) {
	root, _ := makePack(t)
	o := baseOpts(root)
	o.PreferredPort = 70000
	if s, err := Start(context.Background(), o); err == nil {
		_ = s.Stop()
		t.Fatal("a preferred port above 65535 must be refused")
	}
}

func TestBrowserProfileDir(t *testing.T) {
	root, _ := makePack(t)
	dir, err := BrowserProfileDir(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "data", "browser")
	if dir != want {
		t.Fatalf("got %q, want %q", dir, want)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("the profile folder was not created: %v", err)
	}
	if _, err := BrowserProfileDir(root); err != nil {
		t.Fatalf("a second call must work: %v", err)
	}
}

func TestBrowserProfileDirRefusesLinks(t *testing.T) {
	root, _ := makePack(t)
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(root, "data")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	if _, err := BrowserProfileDir(root); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("want a symlink error for data, got %v", err)
	}
}

func TestWorkDirIsPassedToTheServer(t *testing.T) {
	root, _ := makePack(t)
	o := baseOpts(root)
	s := startServer(t, o)
	var def struct {
		Cwd string `json:"cwd"`
	}
	getJSON(t, s.URL+"/args", &def)
	if def.Cwd == "" || filepath.Clean(def.Cwd) == filepath.Clean(root) {
		t.Fatalf("by default the server must run in the runtime folder, got %q", def.Cwd)
	}
	_ = s.Stop()

	o = baseOpts(root)
	o.WorkDir = root
	s2 := startServer(t, o)
	var got struct {
		Cwd string `json:"cwd"`
	}
	getJSON(t, s2.URL+"/args", &got)
	a, _ := filepath.EvalSymlinks(got.Cwd)
	b, _ := filepath.EvalSymlinks(root)
	if a != b {
		t.Fatalf("WorkDir not used: cwd %q, want %q", got.Cwd, root)
	}
}
