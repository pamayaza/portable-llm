package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/pack"
)

// bigModel is larger than the 1 MiB copy buffer of pack.AddModel, so a real
// copy would print at least one "copying" progress line.
func bigModel() []byte {
	return append([]byte("GGUF"), bytes.Repeat([]byte("weights-"), 3<<17)...)
}

// rangeServer serves user/repo/model.gguf and records the Range header of
// every request for it.
type rangeServer struct {
	*httptest.Server
	mu     sync.Mutex
	ranges []string
}

func newRangeServer(t *testing.T, payload []byte) *rangeServer {
	t.Helper()
	s := &rangeServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/repo/resolve/main/model.gguf" {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		s.ranges = append(s.ranges, r.Header.Get("Range"))
		s.mu.Unlock()
		http.ServeContent(w, r, "model.gguf", time.Time{}, bytes.NewReader(payload))
	}))
	t.Cleanup(s.Close)
	old := hfBaseURL
	hfBaseURL = s.URL
	t.Cleanup(func() { hfBaseURL = old })
	return s
}

func TestAddHFMovesTheDownloadIntoTheModelsFolder(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	payload := bigModel()
	newRangeServer(t, payload)
	dir := newPack(t)

	out, errs := mustRun(t, "add-hf", dir, "--repo", "user/repo", "--file", "model.gguf")
	if !strings.Contains(out, `added model "model"`) {
		t.Errorf("output: %q", out)
	}
	if !strings.Contains(errs, "downloading model.gguf") {
		t.Errorf("no download progress on stderr: %q", errs)
	}
	if strings.Contains(errs, "copying") {
		t.Errorf("the file was copied instead of moved: %q", errs)
	}

	md := loadManifest(t, dir).Models[0]
	if md.SHA256 != sumHex(payload) || md.Size != int64(len(payload)) || md.Source != "hf:user/repo/model.gguf" {
		t.Errorf("model entry: %+v", md)
	}
	stored, err := os.ReadFile(filepath.Join(dir, "models", "model.gguf"))
	if err != nil || !bytes.Equal(stored, payload) {
		t.Errorf("the model in models/ is not the downloaded file (%v)", err)
	}
	if entries := dataEntries(t, dir); entries != nil {
		t.Errorf("leftovers in data/: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Error("data/ was created by the command and must be removed again")
	}
	mustRun(t, "verify", dir)
}

func TestAddHFKeepsAnExistingDataFolder(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	newRangeServer(t, fakeModel())
	dir := newPack(t)
	mine := writeFile(t, filepath.Join(dir, "data", "keep.txt"), []byte("user data"))

	mustRun(t, "add-hf", dir, "--repo", "user/repo", "--file", "model.gguf")
	if b, err := os.ReadFile(mine); err != nil || string(b) != "user data" {
		t.Errorf("a file of the user in data/ was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "tmp")); err == nil {
		t.Error("data/tmp was left behind")
	}

	// An empty data/ that existed before the command is not removed either.
	dir2 := newPack(t)
	if err := os.Mkdir(filepath.Join(dir2, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "add-hf", dir2, "--repo", "user/repo", "--file", "model.gguf")
	if fi, err := os.Stat(filepath.Join(dir2, "data")); err != nil || !fi.IsDir() {
		t.Errorf("the data/ folder that existed before was removed: %v", err)
	}
	if entries := dataEntries(t, dir2); entries != nil {
		t.Errorf("leftovers in data/: %v", entries)
	}
}

// TestAddHFKeepsAFinishedDownloadThatCannotBeAdded: the model id is taken, so
// the pack refuses the file after the download. The download is not thrown
// away: the next run finishes with a hash check and no second download.
func TestAddHFKeepsAFinishedDownloadThatCannotBeAdded(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	payload := bigModel()
	srv := newRangeServer(t, payload)
	dir := newPack(t)
	mustRun(t, "add-model", dir, "--file", writeFile(t, filepath.Join(t.TempDir(), "other.gguf"), fakeModel()), "--id", "taken")

	args := []string{"add-hf", dir, "--repo", "user/repo", "--file", "model.gguf", "--sha256", sumHex(payload)}
	code, _, errs := runCmd(t, append(args, "--id", "taken")...)
	if code != 1 || !strings.Contains(errs, "already has a model") {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	parts := dataFiles(t, dir, ".part")
	if len(parts) != 1 {
		t.Fatalf("the finished download was not kept: %v", parts)
	}
	if fi, err := os.Stat(parts[0]); err != nil || fi.Size() != int64(len(payload)) {
		t.Errorf("the kept file is not the whole download: %v", err)
	}
	if len(loadManifest(t, dir).Models) != 1 {
		t.Error("a model was registered although the add failed")
	}

	mustRun(t, append(args, "--id", "second")...)
	srv.mu.Lock()
	ranges := append([]string(nil), srv.ranges...)
	srv.mu.Unlock()
	if len(ranges) != 2 || ranges[0] != "" || !strings.HasPrefix(ranges[1], "bytes=") {
		t.Errorf("the second run should only ask for the bytes after the end of the file: %q", ranges)
	}
	m := loadManifest(t, dir)
	if len(m.Models) != 2 || m.Models[1].ID != "second" || m.Models[1].SHA256 != sumHex(payload) {
		t.Errorf("models: %+v", m.Models)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Errorf("data/ left behind: %v", dataEntries(t, dir))
	}
	mustRun(t, "verify", dir)
}

func TestHFWorkNameIsStableAndSafe(t *testing.T) {
	a := hfWorkName("user/repo", "main", "sub/model.gguf")
	if a != hfWorkName("user/repo", "main", "sub/model.gguf") {
		t.Error("the folder name must not change between runs")
	}
	if a == hfWorkName("user/repo", "v2", "sub/model.gguf") || a == hfWorkName("user/repo", "main", "sub-model.gguf") {
		t.Error("different downloads must not share a folder")
	}
	if !strings.HasPrefix(a, "hf-user-repo-sub-model.gguf-") {
		t.Errorf("the name does not show the repository and file: %q", a)
	}
	evil := hfWorkName("user/repo", "main", "../../..\\x:y/"+strings.Repeat("a", 500))
	if strings.ContainsAny(evil, `/\:`) || len(evil) > 120 {
		t.Errorf("unsafe or too long folder name: %q", evil)
	}
}

// treeServer serves the repository listing and the file, announcing the
// given size for model.gguf, and counts the requests for the file itself.
type treeServer struct {
	*httptest.Server
	mu        sync.Mutex
	downloads int
}

func newTreeServer(t *testing.T, payload []byte, announced int64) *treeServer {
	t.Helper()
	s := &treeServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/user/repo":
			w.Write([]byte(`{"id":"user/repo"}`))
		case "/api/models/user/repo/tree/main":
			fmt.Fprintf(w, `[{"type":"file","path":"model.gguf","size":%d}]`, announced)
		case "/user/repo/resolve/main/model.gguf":
			s.mu.Lock()
			s.downloads++
			s.mu.Unlock()
			http.ServeContent(w, r, "model.gguf", time.Time{}, bytes.NewReader(payload))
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

// fakeCheckFits replaces the drive check of add-hf with check. The FAT32 rule
// itself is tested in package pack.
func fakeCheckFits(t *testing.T, check func(dir string, size int64) error) {
	t.Helper()
	old := checkFits
	checkFits = check
	t.Cleanup(func() { checkFits = old })
}

func TestAddHFRefusesFAT32BeforeDownloading(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	const gib = int64(1) << 30
	srv := newTreeServer(t, bigModel(), 5*gib)
	dir := newPack(t)
	fakeCheckFits(t, func(got string, size int64) error {
		if got != filepath.Join(dir, "models") || size != 5*gib {
			t.Errorf("checked %q with %d bytes", got, size)
		}
		return errors.New("format the USB stick as exFAT or NTFS")
	})

	code, _, errs := runCmd(t, "add-hf", dir, "--repo", "user/repo", "--file", "model.gguf")
	if code != 1 || !strings.Contains(errs, "exFAT or NTFS") {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	srv.mu.Lock()
	n := srv.downloads
	srv.mu.Unlock()
	if n != 0 {
		t.Errorf("%d download request(s) were made for a file that cannot fit", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); err == nil {
		t.Error("data/ was created before the check")
	}
}

func TestAddHFWithAnnouncedSizeStillWorks(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	payload := bigModel()
	srv := newTreeServer(t, payload, int64(len(payload)))
	var checked int64
	fakeCheckFits(t, func(dir string, size int64) error {
		checked = size
		return pack.CheckFits(dir, size)
	})
	dir := newPack(t)

	out, _ := mustRun(t, "add-hf", dir, "--repo", "user/repo", "--file", "model.gguf")
	if !strings.Contains(out, `added model "model"`) {
		t.Errorf("output: %q", out)
	}
	if srv.downloads == 0 {
		t.Error("the file was not downloaded")
	}
	if checked != int64(len(payload)) {
		t.Errorf("drive check got %d bytes, want %d", checked, len(payload))
	}
	mustRun(t, "verify", dir)
}
