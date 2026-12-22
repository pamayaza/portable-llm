// Package e2e drives the real llm-pack and llm-run programs against a fake
// llama-server: build a pack, launch it through the selector page, and call
// the API of the server that was started.
package e2e

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// repoRoot is the module root, two levels above this test directory.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// hostNames returns the OS and architecture names used in pack.json for this machine.
func hostNames(t *testing.T) (string, string) {
	t.Helper()
	osName := map[string]string{"windows": "windows", "linux": "linux", "darwin": "macos"}[runtime.GOOS]
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64"}[runtime.GOARCH]
	if osName == "" || arch == "" {
		t.Skipf("unsupported host %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	return osName, arch
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// build compiles one program of the module into dir and returns its path.
func build(t *testing.T, root, dir, pkg, name string) string {
	t.Helper()
	out := filepath.Join(dir, exeName(name))
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, b)
	}
	return out
}

// run executes a program and returns its stdout; it fails the test on a non-zero exit.
func run(t *testing.T, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\nstdout:\n%s\nstderr:\n%s", filepath.Base(bin), strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

// writeRuntimeZip builds a synthetic llama.cpp release: the fake server renamed
// to llama-server plus a license file, as the real release zips carry one.
func writeRuntimeZip(t *testing.T, zipPath, fakeServer string) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	body, err := os.ReadFile(fakeServer)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		exeName("llama-server"): body,
		"LICENSE.txt":           []byte("MIT License (synthetic test license)\n"),
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

// isInside reports whether child is parent or lies below it. Both paths are
// resolved first, so Windows short names (RUNNER~1) and long names match.
func isInside(parent, child string) bool {
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		return filepath.Clean(p)
	}
	rel, err := filepath.Rel(resolve(parent), resolve(child))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", url, resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("GET %s: bad JSON %q: %v", url, body, err)
	}
}

func TestEndToEnd(t *testing.T) {
	osName, arch := hostNames(t)
	root := repoRoot(t)
	work := t.TempDir()
	bins := filepath.Join(work, "bins")
	if err := os.MkdirAll(bins, 0o755); err != nil {
		t.Fatal(err)
	}

	pack := build(t, root, bins, "./src/cmd/llm-pack", "llm-pack")
	runner := build(t, root, bins, "./src/cmd/llm-run", "llm-run")
	fake := build(t, root, bins, "./tests/e2e/fakeserver", "fakeserver")

	// Inputs: a tiny fake model, its license, and a synthetic runtime zip.
	model := filepath.Join(work, "tiny.gguf")
	if err := os.WriteFile(model, append([]byte("GGUF"), bytes.Repeat([]byte{7}, 64*1024)...), 0o644); err != nil {
		t.Fatal(err)
	}
	modelLicense := filepath.Join(work, "model-license.txt")
	if err := os.WriteFile(modelLicense, []byte("synthetic model license\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(work, "llama-release.zip")
	writeRuntimeZip(t, zipPath, fake)

	// 1. Build the pack with the real packager.
	packDir := filepath.Join(work, "stick", "pack")
	run(t, pack, "init", packDir)
	run(t, pack, "add-model", packDir, "--file", model, "--id", "fake-model", "--license", modelLicense)
	run(t, pack, "add-runtime", packDir, "--zip", zipPath, "--backend", "cpu", "--os", osName, "--arch", arch, "--version", "b0")
	run(t, pack, "verify", packDir) // exits non-zero when anything is wrong
	list := run(t, pack, "list", packDir)
	if !strings.Contains(list, "fake-model") {
		t.Fatalf("list does not show the model:\n%s", list)
	}
	for _, rel := range []string{"pack.json", "licenses"} {
		if _, err := os.Stat(filepath.Join(packDir, rel)); err != nil {
			t.Fatalf("pack is missing %s: %v", rel, err)
		}
	}

	// 2. Put the launcher next to the manifest, as it would sit on a stick.
	launcher := filepath.Join(packDir, filepath.Base(runner))
	copyFile(t, runner, launcher)

	pidFile := filepath.Join(work, "fakeserver.pid")
	cmd := exec.Command(launcher, "--no-browser")
	cmd.Env = append(os.Environ(), "FAKESERVER_PIDFILE="+pidFile)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		// The launcher was killed abruptly, so stop the fake server it started.
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	// 3. Read the selector page address from the launcher's output.
	urlRe := regexp.MustCompile(`http://127\.0\.0\.1:\d+/`)
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if m := urlRe.FindString(sc.Text()); m != "" {
				found <- m
				break
			}
		}
		_, _ = io.Copy(io.Discard, stdout)
	}()
	var selectorURL string
	select {
	case selectorURL = <-found:
	case <-time.After(30 * time.Second):
		t.Fatalf("the launcher never printed the selector address; stderr:\n%s", stderr.String())
	}

	// 4. The selector offers the model and the cpu backend.
	var opts struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
		Backends []string `json:"backends"`
	}
	getJSON(t, selectorURL+"api/options", &opts)
	if len(opts.Models) != 1 || opts.Models[0].ID != "fake-model" {
		t.Fatalf("unexpected models: %+v", opts.Models)
	}
	if len(opts.Backends) != 1 || opts.Backends[0] != "cpu" {
		t.Fatalf("unexpected backends: %v", opts.Backends)
	}

	// 5. Choose the model from the page's API and start it.
	reqBody, _ := json.Marshal(map[string]any{"model": "fake-model", "backend": "cpu", "port": freePort(t)})
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Post(selectorURL+"api/start", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/start: status %d: %s\nlauncher stderr:\n%s", resp.StatusCode, body, stderr.String())
	}
	var started struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &started); err != nil || started.URL == "" {
		t.Fatalf("bad /api/start response %q: %v", body, err)
	}
	apiBase := strings.TrimRight(started.URL, "/") + "/"

	// 6. Call the API of the server that was started.
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	getJSON(t, apiBase+"v1/models", &models)
	if len(models.Data) != 1 || models.Data[0].ID != "fake-model" {
		t.Fatalf("unexpected /v1/models answer: %+v", models)
	}

	// 7. The server got the arguments and the isolated environment the launcher promises.
	var seen struct {
		Args []string `json:"args"`
		Temp string   `json:"temp"`
		Home string   `json:"home"`
	}
	getJSON(t, apiBase+"args", &seen)
	joined := strings.Join(seen.Args, " ")
	if !strings.Contains(joined, "--jinja") || !strings.Contains(joined, "-m ") {
		t.Fatalf("server arguments look wrong: %q", joined)
	}
	if !strings.Contains(joined, "--alias fake-model") {
		t.Fatalf("the model must be served under its pack id so the API shows no file path: %q", joined)
	}
	if !strings.Contains(joined, "-c 8192") || !strings.Contains(joined, "-np 1") {
		t.Fatalf("the default context size and slot count are missing: %q", joined)
	}
	if strings.Contains(joined, "--n-gpu-layers") {
		t.Fatalf("a cpu run must not pass --n-gpu-layers: %q", joined)
	}
	dataDir := filepath.Join(packDir, "data")
	for name, got := range map[string]string{"TEMP": seen.Temp, "HOME": seen.Home} {
		if !isInside(dataDir, got) {
			t.Errorf("%s=%q points outside the pack's data folder %q", name, got, dataDir)
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "logs", "llama-server.log")); err != nil {
		t.Errorf("no server log inside the pack: %v", err)
	}

	// 8. On Windows and Linux, killing the launcher abruptly must not leave the server
	// behind: an orphan would keep the stick busy and block its safe removal.
	if runtime.GOOS == "windows" || runtime.GOOS == "linux" {
		_ = cmd.Process.Kill()
		probe := &http.Client{Timeout: time.Second}
		gone := false
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if _, err := probe.Get(apiBase + "health"); err != nil {
				gone = true
				break
			}
		}
		if !gone {
			t.Error("the server kept running after the launcher was killed")
		}
	}
}
