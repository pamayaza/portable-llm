package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// makeTarGz builds a .tar.gz in memory. Every file is stored with mode 0755.
func makeTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func fileExistsAt(t *testing.T, dir, rel string) bool {
	t.Helper()
	fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil && fi.Mode().IsRegular()
}

func TestAddRuntimeFromTarGz(t *testing.T) {
	base := t.TempDir()
	dir := newPack(t)
	// The name says nothing about the format: it is detected from the content.
	archive := writeFile(t, filepath.Join(base, "llama-bin-ubuntu-x64.bin"), makeTarGz(t, map[string]string{
		"llama-b1234/llama-server": "not a real server",
		"llama-b1234/LICENSE":      "MIT license text",
	}))
	out, _ := mustRun(t, "add-runtime", dir, "--archive", archive, "--backend", "cpu", "--os", "linux", "--arch", "amd64", "--version", "b1234", "--sha256", fileSum(t, archive))
	if !strings.Contains(out, "linux/amd64/cpu") || !strings.Contains(out, "b1234") {
		t.Errorf("output: %q", out)
	}
	rt, ok := loadManifest(t, dir).FindRuntime("linux", "amd64", "cpu")
	if !ok {
		t.Fatal("the linux/amd64/cpu runtime is not registered")
	}
	if !fileExistsAt(t, dir, rt.Path+"/llama-server") {
		t.Errorf("llama-server was not extracted into %s", rt.Path)
	}
	if lic, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rt.LicenseFile))); err != nil || string(lic) != "MIT license text" {
		t.Errorf("license: %q, %v", lic, err)
	}
	mustRun(t, "verify", dir)

	// A tar.gz as an extra archive, next to a zip as the main archive.
	dir2 := newPack(t)
	mainZip := writeFile(t, filepath.Join(base, "main.zip"), makeZip(t, map[string]string{"llama-server.exe": "x", "LICENSE": "MIT"}))
	extra := writeFile(t, filepath.Join(base, "extra.tar.gz"), makeTarGz(t, map[string]string{"cudart64_12.dll": "dll"}))
	mustRun(t, "add-runtime", dir2, "--archive", mainZip, "--extra-archive", extra, "--backend", "cuda")
	rt2, _ := loadManifest(t, dir2).FindRuntime("windows", "amd64", "cuda")
	if !fileExistsAt(t, dir2, rt2.Path+"/cudart64_12.dll") {
		t.Errorf("the extra tar.gz was not extracted into %s", rt2.Path)
	}
}

func TestAddRuntimeOldFlagNamesStillWork(t *testing.T) {
	base := t.TempDir()
	mainZip := writeFile(t, filepath.Join(base, "main.zip"), makeZip(t, map[string]string{"llama-server.exe": "x", "LICENSE": "MIT"}))
	cudart := writeFile(t, filepath.Join(base, "cudart.zip"), makeZip(t, map[string]string{"cudart64_12.dll": "dll"}))
	cublas := writeFile(t, filepath.Join(base, "cublas.zip"), makeZip(t, map[string]string{"cublas64_12.dll": "dll"}))

	// --zip and --extra-zip, given twice.
	dir := newPack(t)
	mustRun(t, "add-runtime", dir, "--zip", mainZip, "--extra-zip", cudart, "--extra-zip", cublas, "--backend", "cuda", "--version", "b9")
	rt, ok := loadManifest(t, dir).FindRuntime("windows", "amd64", "cuda")
	if !ok || rt.Version != "b9" {
		t.Fatalf("runtime: %+v, %v", rt, ok)
	}
	for _, f := range []string{"llama-server.exe", "cudart64_12.dll", "cublas64_12.dll"} {
		if !fileExistsAt(t, dir, rt.Path+"/"+f) {
			t.Errorf("%s was not extracted", f)
		}
	}
	mustRun(t, "verify", dir)

	// The old and the new names can be mixed, and the same path may be given twice.
	dir2 := newPack(t)
	mustRun(t, "add-runtime", dir2, "--archive", mainZip, "--zip", mainZip, "--extra-archive", cudart, "--extra-zip", cublas, "--backend", "cuda")
	rt2, _ := loadManifest(t, dir2).FindRuntime("windows", "amd64", "cuda")
	for _, f := range []string{"cudart64_12.dll", "cublas64_12.dll"} {
		if !fileExistsAt(t, dir2, rt2.Path+"/"+f) {
			t.Errorf("%s was not extracted", f)
		}
	}
}

// licenseServer fakes the two GitHub hosts: the release downloads and the raw
// files. It counts the requests for a LICENSE.
type licenseServer struct {
	*httptest.Server
	licenseHits atomic.Int32
}

// newLicenseServer points llamaReleasesBase and llamaRawBase at a local
// server. archives maps a path below /dl/ to the archive served there, and
// license is the answer for LICENSE requests (served with status licenseStatus).
func newLicenseServer(t *testing.T, archives map[string][]byte, licenseStatus int, license []byte) *licenseServer {
	t.Helper()
	s := &licenseServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/raw/") && strings.HasSuffix(r.URL.Path, "/LICENSE"):
			s.licenseHits.Add(1)
			if r.URL.Path != "/raw/b1234/LICENSE" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(licenseStatus)
			_, _ = w.Write(license)
		default:
			if data, ok := archives[r.URL.Path]; ok {
				_, _ = w.Write(data)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	oldRel, oldRaw := llamaReleasesBase, llamaRawBase
	llamaReleasesBase = s.URL + "/dl/"
	llamaRawBase = s.URL + "/raw/"
	t.Cleanup(func() { llamaReleasesBase, llamaRawBase = oldRel, oldRaw })
	return s
}

func noLicenseZip(t *testing.T) []byte {
	t.Helper()
	return makeZip(t, map[string]string{"llama-server.exe": "x"})
}

func TestAddRuntimeFetchesTheLicenseOfAGitHubRelease(t *testing.T) {
	archive := noLicenseZip(t)
	srv := newLicenseServer(t, map[string][]byte{"/dl/b1234/llama-bin-win-cpu-x64.zip": archive}, http.StatusOK, []byte("MIT License\n\nCopyright (c) The ggml authors\n"))
	dir := newPack(t)

	_, errs := mustRun(t, "add-runtime", dir, "--url", srv.URL+"/dl/b1234/llama-bin-win-cpu-x64.zip?canary=abc", "--backend", "cpu", "--version", "b1234", "--sha256", sumHex(archive))
	if got := srv.licenseHits.Load(); got != 1 {
		t.Errorf("the license was requested %d times, want 1", got)
	}
	if !strings.Contains(errs, "b1234") || !strings.Contains(errs, srv.URL+"/raw/b1234/LICENSE") {
		t.Errorf("the user is not told which license was used and from where: %q", errs)
	}
	if strings.Contains(errs, "canary=abc") {
		t.Errorf("the query string of the URL must not be printed: %q", errs)
	}
	rt, ok := loadManifest(t, dir).FindRuntime("windows", "amd64", "cpu")
	if !ok {
		t.Fatal("runtime not registered")
	}
	lic, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rt.LicenseFile)))
	if err != nil || !strings.HasPrefix(string(lic), "MIT License") {
		t.Errorf("license in the pack: %q, %v", lic, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Errorf("data/ was left behind: %v", dataEntries(t, dir))
	}
	mustRun(t, "verify", dir)
}

func TestAddRuntimeDoesNotFetchTheLicenseWhenTheArchiveHasOne(t *testing.T) {
	archive := makeZip(t, map[string]string{"llama-server.exe": "x", "LICENSE": "license inside the archive"})
	srv := newLicenseServer(t, map[string][]byte{"/dl/b1234/llama.zip": archive}, http.StatusOK, []byte("license from the server"))
	dir := newPack(t)
	mustRun(t, "add-runtime", dir, "--url", srv.URL+"/dl/b1234/llama.zip", "--backend", "cpu")
	if srv.licenseHits.Load() != 0 {
		t.Error("the license was fetched although the archive has one")
	}
	rt, _ := loadManifest(t, dir).FindRuntime("windows", "amd64", "cpu")
	if lic, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rt.LicenseFile))); string(lic) != "license inside the archive" {
		t.Errorf("license in the pack: %q", lic)
	}
}

func TestAddRuntimeDoesNotFetchTheLicenseWhenTheUserGaveOne(t *testing.T) {
	archive := noLicenseZip(t)
	srv := newLicenseServer(t, map[string][]byte{"/dl/b1234/llama.zip": archive}, http.StatusOK, []byte("license from the server"))
	dir := newPack(t)
	mine := writeFile(t, filepath.Join(t.TempDir(), "my-license.txt"), []byte("my license"))
	mustRun(t, "add-runtime", dir, "--url", srv.URL+"/dl/b1234/llama.zip", "--backend", "cpu", "--license", mine)
	if srv.licenseHits.Load() != 0 {
		t.Error("the license was fetched although --license was given")
	}
}

func TestAddRuntimeDoesNotFetchTheLicenseForOtherArchives(t *testing.T) {
	archive := noLicenseZip(t)
	srv := newLicenseServer(t, map[string][]byte{
		"/dl/b1234/llama.zip":     archive,
		"/elsewhere/b1234/ll.zip": archive,
		"/dl/b1234/a/b.zip":       archive,
	}, http.StatusOK, []byte("license from the server"))
	local := writeFile(t, filepath.Join(t.TempDir(), "llama.zip"), archive)

	cases := []struct {
		name string
		args []string
	}{
		{"local archive", []string{"--archive", local}},
		{"foreign URL", []string{"--url", srv.URL + "/elsewhere/b1234/ll.zip"}},
		{"URL with an extra path segment", []string{"--url", srv.URL + "/dl/b1234/a/b.zip"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := newPack(t)
			args := append([]string{"add-runtime", dir, "--backend", "cpu"}, tc.args...)
			code, _, errs := runCmd(t, args...)
			if code != 1 || !strings.Contains(errs, "contains no LICENSE file") || !strings.Contains(errs, "--license") {
				t.Fatalf("exit %d, stderr %q", code, errs)
			}
			if strings.Contains(errs, "LicenseFile") {
				t.Errorf("the message must talk about the command-line flag: %q", errs)
			}
			if srv.licenseHits.Load() != 0 {
				t.Error("a license was fetched")
			}
			if rts := loadManifest(t, dir).Runtimes; len(rts) != 0 {
				t.Errorf("runtime registered: %+v", rts)
			}
			if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
				t.Errorf("data/ was left behind: %v", dataEntries(t, dir))
			}
		})
	}
}

func TestAddRuntimeRefusesABadAutomaticLicense(t *testing.T) {
	archive := noLicenseZip(t)
	cases := []struct {
		name    string
		status  int
		license []byte
		want    string
	}{
		{"not found", http.StatusNotFound, []byte("nope"), "404"},
		{"empty", http.StatusOK, nil, "empty"},
		{"binary", http.StatusOK, []byte("MIT\x00\x01\x02 License"), "not a text file"},
		{"too big", http.StatusOK, bytes.Repeat([]byte("a"), maxLlamaLicenseBytes+1), "larger than"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newLicenseServer(t, map[string][]byte{"/dl/b1234/llama.zip": archive}, tc.status, tc.license)
			dir := newPack(t)
			code, _, errs := runCmd(t, "add-runtime", dir, "--url", srv.URL+"/dl/b1234/llama.zip", "--backend", "cpu")
			if code != 1 || !strings.Contains(errs, tc.want) || !strings.Contains(errs, "--license") {
				t.Fatalf("exit %d, stderr %q", code, errs)
			}
			if rts := loadManifest(t, dir).Runtimes; len(rts) != 0 {
				t.Errorf("runtime registered: %+v", rts)
			}
			if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
				t.Errorf("data/ was left behind: %v", dataEntries(t, dir))
			}
		})
	}

	// A license of exactly the limit is accepted.
	srv := newLicenseServer(t, map[string][]byte{"/dl/b1234/llama.zip": archive}, http.StatusOK, bytes.Repeat([]byte("a"), maxLlamaLicenseBytes))
	mustRun(t, "add-runtime", newPack(t), "--url", srv.URL+"/dl/b1234/llama.zip", "--backend", "cpu")
}

func TestLlamaReleaseTag(t *testing.T) {
	old := llamaReleasesBase
	llamaReleasesBase = "https://github.com/ggml-org/llama.cpp/releases/download/"
	defer func() { llamaReleasesBase = old }()

	good := map[string]string{
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234/llama-b1234-bin-win-cpu-x64.zip":       "b1234",
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234/llama.tar.gz?download=1":               "b1234",
		"https://github.com/ggml-org/llama.cpp/releases/download/v1.2.3-rc_1/x.zip":                           "v1.2.3-rc_1",
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234/llama%20bin.zip":                       "b1234",
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234/llama.zip#fragment":                    "b1234",
		"https://github.com/ggml-org/llama.cpp/releases/download/B0/a":                                        "B0",
		"https://github.com/ggml-org/llama.cpp/releases/download/9/a.zip":                                     "9",
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234/llama-b1234-bin-ubuntu-x64.tar.gz?x=1": "b1234",
	}
	for raw, want := range good {
		if got, ok := llamaReleaseTag(raw); !ok || got != want {
			t.Errorf("llamaReleaseTag(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	bad := []string{
		"",
		"llama.zip",
		"http://github.com/ggml-org/llama.cpp/releases/download/b1234/llama.zip",
		"https://github.com.evil.example/ggml-org/llama.cpp/releases/download/b1234/llama.zip",
		"https://user" + "@github.com/ggml-org/llama.cpp/releases/download/b1234/llama.zip",
		"https://github.com/other/llama.cpp/releases/download/b1234/llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/latest/download/llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234",
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234/",
		"https://github.com/ggml-org/llama.cpp/releases/download//llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/download/b1234/sub/llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/download/-b1234/llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/download/b%201234/llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/download/b12%2F34/llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/download/..%2F..%2Fx/llama.zip",
		"https://github.com/ggml-org/llama.cpp/releases/download/../llama.zip",
	}
	for _, raw := range bad {
		if got, ok := llamaReleaseTag(raw); ok {
			t.Errorf("llamaReleaseTag(%q) = %q, want no match", raw, got)
		}
	}
}
