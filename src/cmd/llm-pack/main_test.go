package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

func runCmd(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func mustRun(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	code, out, errs := runCmd(t, args...)
	if code != 0 {
		t.Fatalf("llm-pack %v exited %d\nstdout: %s\nstderr: %s", args, code, out, errs)
	}
	return out, errs
}

func sumHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func writeFile(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// fakeModel returns a small fake .gguf payload.
func fakeModel() []byte {
	return append([]byte("GGUF"), bytes.Repeat([]byte("weights-"), 4096)...)
}

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func loadManifest(t *testing.T, dir string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func newPack(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pack")
	mustRun(t, "init", dir)
	return dir
}

func TestHappyPath(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "pack")
	payload := fakeModel()
	model := writeFile(t, filepath.Join(base, "My Tiny Model.Q4.gguf"), payload)
	license := writeFile(t, filepath.Join(base, "MODEL-LICENSE.txt"), []byte("Apache-2.0 license text"))
	zipPath := writeFile(t, filepath.Join(base, "llama.zip"), makeZip(t, map[string]string{
		"llama-server.exe": "not a real server",
		"LICENSE":          "MIT license text",
	}))

	mustRun(t, "init", dir)
	for _, sub := range []string{"models", "licenses", "bin", "pack.json"} {
		if _, err := os.Stat(filepath.Join(dir, sub)); err != nil {
			t.Fatalf("init did not create %s: %v", sub, err)
		}
	}
	mustRun(t, "init", dir) // idempotent

	out, errs := mustRun(t, "add-model", dir, "--file", model, "--license", license)
	if !strings.Contains(out, "my-tiny-model.q4") {
		t.Errorf("add-model output does not name the derived id: %q", out)
	}
	if strings.Contains(errs, "warning") {
		t.Errorf("unexpected warning with a license given: %q", errs)
	}
	m := loadManifest(t, dir)
	if len(m.Models) != 1 || m.Models[0].SHA256 != sumHex(payload) || m.Models[0].Size != int64(len(payload)) {
		t.Fatalf("unexpected manifest models: %+v", m.Models)
	}

	out, _ = mustRun(t, "add-runtime", dir, "--archive", zipPath, "--backend", "cpu", "--version", "b1234")
	if !strings.Contains(out, "windows/amd64/cpu") {
		t.Errorf("add-runtime should default to windows/amd64: %q", out)
	}

	out, _ = mustRun(t, "list", dir)
	for _, want := range []string{"my-tiny-model.q4", shortHash(sumHex(payload)), "windows/amd64/cpu", "b1234"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "warning") {
		t.Errorf("list warned although the model has a license:\n%s", out)
	}

	out, _ = mustRun(t, "verify", dir)
	if !strings.HasPrefix(out, "OK:") {
		t.Errorf("verify output: %q", out)
	}
}

func TestListWarnsAboutMissingLicense(t *testing.T) {
	dir := newPack(t)
	model := writeFile(t, filepath.Join(t.TempDir(), "a.gguf"), fakeModel())
	_, errs := mustRun(t, "add-model", dir, "--file", model, "--id", "alpha")
	if !strings.Contains(errs, "warning") || !strings.Contains(errs, "alpha") {
		t.Errorf("add-model should warn about the missing license: %q", errs)
	}
	out, _ := mustRun(t, "list", dir)
	if !strings.Contains(out, `warning: model "alpha" has no license file`) {
		t.Errorf("list should warn about the missing license:\n%s", out)
	}
	if code, _, errs := runCmd(t, "verify", dir); code != 0 {
		t.Errorf("a missing license is a warning, not a verify failure (exit %d): %s", code, errs)
	}
}

func TestVerifyDetectsProblems(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "pack")
	model := writeFile(t, filepath.Join(base, "m.gguf"), fakeModel())
	license := writeFile(t, filepath.Join(base, "L.txt"), []byte("license"))
	zipPath := writeFile(t, filepath.Join(base, "r.zip"), makeZip(t, map[string]string{
		"llama-server.exe": "x", "LICENSE": "license",
	}))
	mustRun(t, "init", dir)
	mustRun(t, "add-model", dir, "--file", model, "--id", "m1", "--license", license)
	mustRun(t, "add-runtime", dir, "--zip", zipPath, "--backend", "cpu")
	mustRun(t, "verify", dir)

	mf := loadManifest(t, dir)
	modelPath := filepath.Join(dir, filepath.FromSlash(mf.Models[0].Path))
	orig, err := os.ReadFile(modelPath)
	if err != nil {
		t.Fatal(err)
	}

	// Same size, one flipped byte: only the hash can tell.
	bad := append([]byte(nil), orig...)
	bad[100] ^= 0xFF
	writeFile(t, modelPath, bad)
	code, _, errs := runCmd(t, "verify", dir)
	if code != 1 || !strings.Contains(errs, "corrupted") || !strings.Contains(errs, "m1") {
		t.Fatalf("corrupted model: exit %d, stderr %q", code, errs)
	}

	// Truncated.
	writeFile(t, modelPath, orig[:len(orig)-10])
	code, _, errs = runCmd(t, "verify", dir)
	if code != 1 || !strings.Contains(errs, "truncated") {
		t.Fatalf("truncated model: exit %d, stderr %q", code, errs)
	}

	// Restore, then break the license and the runtime folder.
	writeFile(t, modelPath, orig)
	mustRun(t, "verify", dir)
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(mf.Models[0].LicenseFile))); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(mf.Runtimes[0].Path))); err != nil {
		t.Fatal(err)
	}
	code, _, errs = runCmd(t, "verify", dir)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	for _, want := range []string{"2 problem(s)", "license file", "runtime windows/amd64/cpu"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errs)
		}
	}

	// Model file gone.
	if err := os.Remove(modelPath); err != nil {
		t.Fatal(err)
	}
	if code, _, errs = runCmd(t, "verify", dir); code != 1 || !strings.Contains(errs, "missing") {
		t.Errorf("missing model: exit %d, stderr %q", code, errs)
	}
}

func TestVerifyNotAPack(t *testing.T) {
	code, _, errs := runCmd(t, "verify", t.TempDir())
	if code != 1 || !strings.Contains(errs, "not a pack folder") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
}

// hfServer fakes the Hugging Face host for user/repo.
type hfServer struct {
	*httptest.Server
	mu    sync.Mutex
	auths []string
}

func newHFServer(t *testing.T, model []byte, license string) *hfServer {
	t.Helper()
	s := &hfServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auths = append(s.auths, r.Header.Get("Authorization"))
		s.mu.Unlock()
		switch r.URL.Path {
		case "/user/repo/resolve/main/sub/model.gguf":
			http.ServeContent(w, r, "model.gguf", time.Time{}, bytes.NewReader(model))
		case "/user/repo/resolve/main/LICENSE":
			if license == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(license))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	old := hfBaseURL
	hfBaseURL = s.URL
	t.Cleanup(func() { hfBaseURL = old })
	return s
}

func TestAddHF(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	payload := fakeModel()
	srv := newHFServer(t, payload, "Apache License 2.0")
	dir := newPack(t)

	out, _ := mustRun(t, "add-hf", dir, "--repo", "user/repo", "--file", "sub/model.gguf", "--sha256", sumHex(payload))
	if !strings.Contains(out, `added model "model"`) {
		t.Errorf("output: %q", out)
	}
	m := loadManifest(t, dir)
	if len(m.Models) != 1 {
		t.Fatalf("models: %+v", m.Models)
	}
	md := m.Models[0]
	if md.SHA256 != sumHex(payload) || md.Source != "hf:user/repo/sub/model.gguf" {
		t.Errorf("model entry: %+v", md)
	}
	lic, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(md.LicenseFile)))
	if err != nil || string(lic) != "Apache License 2.0" {
		t.Errorf("license file: %q, %v", lic, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		entries, _ := os.ReadDir(filepath.Join(dir, "data"))
		t.Errorf("temporary download left behind in data/: %v", entries)
	}
	mustRun(t, "verify", dir)
	for _, a := range srv.auths {
		if a != "" {
			t.Errorf("an Authorization header was sent without HF_TOKEN: %q", a)
		}
	}
}

func TestAddHFWithoutLicenseWarns(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	newHFServer(t, fakeModel(), "")
	dir := newPack(t)
	_, errs := mustRun(t, "add-hf", dir, "--repo", "user/repo", "--file", "sub/model.gguf", "--id", "hfm")
	if !strings.Contains(errs, "warning") || !strings.Contains(errs, "WITHOUT a license") {
		t.Errorf("expected a visible license warning, got %q", errs)
	}
	md := loadManifest(t, dir).Models[0]
	if md.ID != "hfm" || md.LicenseFile != "" {
		t.Errorf("model entry: %+v", md)
	}
	if out, _ := mustRun(t, "list", dir); !strings.Contains(out, "has no license file") {
		t.Errorf("list should warn too:\n%s", out)
	}
}

func TestAddHFUsesTokenFromEnvOnly(t *testing.T) {
	const canary = "hf_SECRET_TOKEN_VALUE"
	t.Setenv("HF_TOKEN", canary)
	srv := newHFServer(t, fakeModel(), "license")
	dir := newPack(t)
	out, errs := mustRun(t, "add-hf", dir, "--repo", "user/repo", "--file", "sub/model.gguf")
	if strings.Contains(out, canary) || strings.Contains(errs, canary) {
		t.Fatal("the token was printed")
	}
	sawToken := false
	for _, a := range srv.auths {
		if a == "Bearer "+canary {
			sawToken = true
		}
	}
	if !sawToken {
		t.Errorf("the token from HF_TOKEN was not sent: %v", srv.auths)
	}
	data, err := os.ReadFile(filepath.Join(dir, "pack.json"))
	if err != nil || strings.Contains(string(data), canary) {
		t.Errorf("the token must never reach pack.json (%v)", err)
	}
}

func TestAddHFRejectsTokenFlag(t *testing.T) {
	const canary = "hf_FLAG_SECRET"
	t.Setenv("HF_TOKEN", "")
	srv := newHFServer(t, fakeModel(), "license")
	dir := newPack(t)
	for _, flagName := range []string{"--token", "-token", "--hf-token", "--hf_token"} {
		code, out, errs := runCmd(t, "add-hf", dir, "--repo", "user/repo", "--file", "sub/model.gguf", flagName, canary)
		if code != 2 {
			t.Errorf("%s: exit %d, want 2", flagName, code)
		}
		if strings.Contains(out+errs, canary) {
			t.Errorf("%s: the canary was echoed back", flagName)
		}
		if !strings.Contains(errs, "HF_TOKEN") {
			t.Errorf("%s: the error should point to HF_TOKEN: %q", flagName, errs)
		}
	}
	if len(srv.auths) != 0 {
		t.Errorf("the network was used despite the usage error")
	}
}

func TestAddHFWrongHashLeavesPackClean(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	newHFServer(t, fakeModel(), "license")
	dir := newPack(t)
	code, _, errs := runCmd(t, "add-hf", dir, "--repo", "user/repo", "--file", "sub/model.gguf", "--sha256", strings.Repeat("0", 64))
	if code != 1 || errs == "" {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	if m := loadManifest(t, dir); len(m.Models) != 0 {
		t.Errorf("a model was registered after a failed download: %+v", m.Models)
	}
	for _, sub := range []string{"models", "licenses"} {
		entries, _ := os.ReadDir(filepath.Join(dir, sub))
		if len(entries) != 0 {
			t.Errorf("%s/ is not empty after a failed download: %v", sub, entries)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Errorf("data/ was left behind")
	}
}

func TestAddRuntimeOptions(t *testing.T) {
	base := t.TempDir()
	dir := newPack(t)
	mainZip := writeFile(t, filepath.Join(base, "main.zip"), makeZip(t, map[string]string{
		"build/bin/llama-server.exe": "x", "build/LICENSE": "MIT",
	}))
	cudart := writeFile(t, filepath.Join(base, "cudart.zip"), makeZip(t, map[string]string{
		"cudart64_12.dll": "dll",
	}))
	cublas := writeFile(t, filepath.Join(base, "cublas.zip"), makeZip(t, map[string]string{
		"cublas64_12.dll": "dll",
	}))
	mustRun(t, "add-runtime", dir, "--archive", mainZip, "--backend", "cuda", "--version", "b9",
		"--extra-archive", cudart, "--extra-archive", cublas, "--sha256", fileSum(t, mainZip))
	rt := loadManifest(t, dir).Runtimes[0]
	if rt.OS != "windows" || rt.Arch != "amd64" || rt.Backend != "cuda" || rt.Version != "b9" {
		t.Errorf("runtime: %+v", rt)
	}
	for _, f := range []string{"llama-server.exe", "cudart64_12.dll", "cublas64_12.dll"} {
		found := false
		_ = filepath.WalkDir(filepath.Join(dir, "bin"), func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Name() == f {
				found = true
			}
			return nil
		})
		if !found {
			t.Errorf("%s was not extracted", f)
		}
	}

	// Linux/arm64 pack with the zip's own license missing: --license supplies it.
	linux := writeFile(t, filepath.Join(base, "linux.zip"), makeZip(t, map[string]string{"llama-server": "x"}))
	lic := writeFile(t, filepath.Join(base, "lic.txt"), []byte("MIT"))
	mustRun(t, "add-runtime", dir, "--archive", linux, "--backend", "cpu", "--os", "linux", "--arch", "arm64", "--license", lic)
	if _, ok := loadManifest(t, dir).FindRuntime("linux", "arm64", "cpu"); !ok {
		t.Error("linux/arm64/cpu runtime not registered")
	}
	mustRun(t, "verify", dir)
}

func fileSum(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sumHex(b)
}

func TestAddRuntimeFromURL(t *testing.T) {
	zipData := makeZip(t, map[string]string{"llama-server.exe": "x", "LICENSE": "MIT"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/llama.zip" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(zipData)
	}))
	defer srv.Close()

	dir := newPack(t)
	_, errs := mustRun(t, "add-runtime", dir, "--url", srv.URL+"/llama.zip?canary=abc", "--backend", "vulkan", "--sha256", sumHex(zipData))
	if strings.Contains(errs, "canary=abc") {
		t.Errorf("the query string of the URL must not be printed: %q", errs)
	}
	if _, ok := loadManifest(t, dir).FindRuntime("windows", "amd64", "vulkan"); !ok {
		t.Error("runtime not registered")
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Error("data/ was left behind")
	}
	mustRun(t, "verify", dir)

	// Wrong hash: nothing changes.
	dir2 := newPack(t)
	code, _, errs := runCmd(t, "add-runtime", dir2, "--url", srv.URL+"/llama.zip", "--backend", "cpu", "--sha256", strings.Repeat("a", 64))
	if code != 1 || !strings.Contains(errs, "SHA-256 mismatch") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
	if rts := loadManifest(t, dir2).Runtimes; len(rts) != 0 {
		t.Errorf("runtime registered after a failed download: %+v", rts)
	}
}

func TestUsageErrors(t *testing.T) {
	dir := newPack(t)
	model := writeFile(t, filepath.Join(t.TempDir(), "m.gguf"), fakeModel())
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no arguments", nil, "Usage:"},
		{"unknown command", []string{"frobnicate"}, "unknown command"},
		{"init without folder", []string{"init"}, "needs the pack folder"},
		{"init with two folders", []string{"init", "a", "b"}, "one pack folder"},
		{"add-model without folder", []string{"add-model", "--file", model}, "needs the pack folder"},
		{"add-model without --file", []string{"add-model", dir}, "--file"},
		{"add-model unknown flag", []string{"add-model", dir, "--file", model, "--bogus"}, "bogus"},
		{"add-model flag without value", []string{"add-model", dir, "--file"}, "file"},
		{"add-hf without --repo", []string{"add-hf", dir, "--file", "x.gguf"}, "--repo"},
		{"add-hf without --file", []string{"add-hf", dir, "--repo", "u/r"}, "--file"},
		{"add-runtime without source", []string{"add-runtime", dir, "--backend", "cpu"}, "--archive"},
		{"add-runtime both sources", []string{"add-runtime", dir, "--zip", "a", "--url", "https://x/y", "--backend", "cpu"}, "not both"},
		{"add-runtime archive and url", []string{"add-runtime", dir, "--archive", "a", "--url", "https://x/y", "--backend", "cpu"}, "not both"},
		{"add-runtime archive and a different zip", []string{"add-runtime", dir, "--archive", "a.zip", "--zip", "b.zip", "--backend", "cpu"}, "not both"},
		{"add-vcruntime without folder", []string{"add-vcruntime"}, "needs the pack folder"},
		{"add-vcruntime two folders", []string{"add-vcruntime", "a", "b"}, "one pack folder"},
		{"add-vcruntime bad backend", []string{"add-vcruntime", dir, "--backend", "metal"}, "metal"},
		{"add-vcruntime bad arch", []string{"add-vcruntime", dir, "--arch", "mips"}, "mips"},
		{"add-vcruntime unknown flag", []string{"add-vcruntime", dir, "--os", "linux"}, "os"},
		{"add-vcruntime flag without value", []string{"add-vcruntime", dir, "--from"}, "from"},
		{"add-runtime without backend", []string{"add-runtime", dir, "--zip", "a.zip"}, "--backend"},
		{"add-runtime bad backend", []string{"add-runtime", dir, "--zip", "a.zip", "--backend", "metal"}, "metal"},
		{"add-runtime bad os", []string{"add-runtime", dir, "--zip", "a.zip", "--backend", "cpu", "--os", "plan9"}, "plan9"},
		{"add-runtime bad arch", []string{"add-runtime", dir, "--zip", "a.zip", "--backend", "cpu", "--arch", "mips"}, "mips"},
		{"list without folder", []string{"list"}, "needs the pack folder"},
		{"verify without folder", []string{"verify"}, "needs the pack folder"},
		{"verify unknown flag", []string{"verify", dir, "--fast"}, "fast"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errs := runCmd(t, tc.args...)
			if code != 2 {
				t.Fatalf("exit %d, want 2 (stdout %q, stderr %q)", code, out, errs)
			}
			if !strings.Contains(errs, tc.want) {
				t.Errorf("stderr lacks %q: %q", tc.want, errs)
			}
			if !strings.Contains(errs, "Usage:") {
				t.Errorf("stderr should include the usage text: %q", errs)
			}
		})
	}
}

func TestHelp(t *testing.T) {
	for _, arg := range []string{"help", "--help", "-h"} {
		code, out, errs := runCmd(t, arg)
		if code != 0 || errs != "" || !strings.Contains(out, "llm-pack add-hf") || !strings.Contains(out, "HF_TOKEN") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", arg, code, out, errs)
		}
	}
	if code, out, _ := runCmd(t, "add-model", "--help"); code != 0 || !strings.Contains(out, "Usage:") {
		t.Errorf("add-model --help: exit %d, stdout %q", code, out)
	}
}

func TestFailuresExitOne(t *testing.T) {
	dir := newPack(t)
	code, _, errs := runCmd(t, "add-model", dir, "--file", filepath.Join(t.TempDir(), "missing.gguf"))
	if code != 1 || !strings.HasPrefix(errs, "error:") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
	code, _, errs = runCmd(t, "add-model", filepath.Join(t.TempDir(), "nopack"), "--file", "x.gguf")
	if code != 1 {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
}

func TestProgressIsRateLimited(t *testing.T) {
	var buf bytes.Buffer
	now := time.Unix(1000, 0)
	p := newProgress(&buf, "copying x")
	p.now = func() time.Time { return now }

	const total = 1000
	for done := int64(1); done <= total; done++ {
		p.update(done, total)
		if done%100 == 0 {
			now = now.Add(300 * time.Millisecond)
		}
	}
	lines := strings.Count(buf.String(), "\n")
	// 3 s of fake time at one line per 500 ms, plus the first and the final line.
	if lines < 2 || lines > 9 {
		t.Errorf("got %d progress lines:\n%s", lines, buf.String())
	}
	if !strings.HasSuffix(buf.String(), "(100%)\n") {
		t.Errorf("the final line must report 100%%:\n%s", buf.String())
	}
	before := buf.Len()
	p.update(total, total)
	if buf.Len() != before {
		t.Error("the final line must be printed only once")
	}
}

func TestHumanSize(t *testing.T) {
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 5 << 20: "5.0 MiB", 3 << 30: "3.0 GiB"} {
		if got := humanSize(in); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", in, got, want)
		}
	}
}

// cancelAfterCtx reports no error from Err for the first n calls and
// context.Canceled afterwards, so tests can interrupt a copy deterministically.
type cancelAfterCtx struct {
	context.Context
	left atomic.Int64
}

func newCancelAfter(n int64) *cancelAfterCtx {
	c := &cancelAfterCtx{Context: context.Background()}
	c.left.Store(n)
	return c
}

func (c *cancelAfterCtx) Err() error {
	if c.left.Add(-1) >= 0 {
		return nil
	}
	return context.Canceled
}

func TestAddModelCancelLeavesPackClean(t *testing.T) {
	dir := newPack(t)
	big := writeFile(t, filepath.Join(t.TempDir(), "big.gguf"), append([]byte("GGUF"), bytes.Repeat([]byte("x"), 5<<20)...))
	var out, errb bytes.Buffer
	code := runContext(newCancelAfter(3), []string{"add-model", dir, "--file", big}, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "cancelled") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if m := loadManifest(t, dir); len(m.Models) != 0 {
		t.Errorf("a model was registered after a cancelled copy: %+v", m.Models)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "models"))
	if len(entries) != 0 {
		t.Errorf("models/ is not empty after a cancelled copy: %v", entries)
	}
	// The same command works afterwards.
	mustRun(t, "add-model", dir, "--file", big)
}

func TestVerifyCancelled(t *testing.T) {
	dir := newPack(t)
	mustRun(t, "add-model", dir, "--file", writeFile(t, filepath.Join(t.TempDir(), "m.gguf"), fakeModel()))
	var out, errb bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := runContext(ctx, []string{"verify", dir}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "cancelled") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
	// Cancelled while hashing a large model: no "corrupted" report either.
	big := writeFile(t, filepath.Join(t.TempDir(), "big.gguf"), append([]byte("GGUF"), bytes.Repeat([]byte("y"), 3<<20)...))
	mustRun(t, "add-model", dir, "--file", big)
	errb.Reset()
	if code := runContext(newCancelAfter(4), []string{"verify", dir}, &out, &errb); code != 1 || strings.Contains(errb.String(), "FAILED") || !strings.Contains(errb.String(), "cancelled") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

func dataEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(dir, "data"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// dataFiles returns the paths of the files under data/ whose name ends with suffix.
func dataFiles(t *testing.T, dir, suffix string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(filepath.Join(dir, "data"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), suffix) {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// TestAddHFResumesAfterInterruption: the connection drops half way; the
// partial download must survive in data/ and the next run must continue it
// with a Range request instead of starting from byte zero.
func TestAddHFResumesAfterInterruption(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	payload := fakeModel()
	var mu sync.Mutex
	var ranges []string
	dropNext := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/repo/resolve/main/model.gguf":
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			drop := dropNext
			dropNext = false
			mu.Unlock()
			if drop {
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				_, _ = w.Write(payload[:len(payload)/2])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			http.ServeContent(w, r, "model.gguf", time.Time{}, bytes.NewReader(payload))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := hfBaseURL
	hfBaseURL = srv.URL
	defer func() { hfBaseURL = old }()

	dir := newPack(t)
	args := []string{"add-hf", dir, "--repo", "user/repo", "--file", "model.gguf", "--sha256", sumHex(payload)}
	code, _, errs := runCmd(t, args...)
	if code != 1 || !strings.Contains(errs, "resume") {
		t.Fatalf("first run: exit %d, stderr %q", code, errs)
	}
	// The partial download lies in a stable folder, data/tmp/hf-<name>.
	parts := dataFiles(t, dir, ".part")
	if len(parts) != 1 || !strings.Contains(filepath.ToSlash(parts[0]), "data/tmp/hf-user-repo-model.gguf-") {
		t.Fatalf("the partial download was not kept in a stable folder: %v", parts)
	}
	if !strings.Contains(errs, "kept in") {
		t.Errorf("the user is not told where the partial download is: %q", errs)
	}

	mustRun(t, args...)
	mu.Lock()
	defer mu.Unlock()
	if len(ranges) != 2 || ranges[0] != "" || !strings.HasPrefix(ranges[1], "bytes=") {
		t.Errorf("second run did not resume with a Range request: %q", ranges)
	}
	if m := loadManifest(t, dir); len(m.Models) != 1 || m.Models[0].SHA256 != sumHex(payload) {
		t.Errorf("models after resume: %+v", m.Models)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Errorf("data/ left behind after a successful resume: %v", dataEntries(t, dir))
	}
	mustRun(t, "verify", dir)
}
