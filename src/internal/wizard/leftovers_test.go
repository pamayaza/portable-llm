package wizard

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, p string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-age)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveLeftoversIsConservative(t *testing.T) {
	pk := t.TempDir()
	hour := time.Hour
	oldPart := filepath.Join(pk, "models", "m.gguf.123.part")
	freshPart := filepath.Join(pk, "models", "n.gguf.456.part")
	oldLic := filepath.Join(pk, "licenses", "m-LICENSE.789.part")
	similar := filepath.Join(pk, "models", "notes.part.txt")
	model := filepath.Join(pk, "models", "m.gguf")
	hfPart := filepath.Join(pk, "data", "tmp", "hf-x", "m.gguf.part")
	oldDir := filepath.Join(pk, "data", ".runtime-add-111")
	freshDir := filepath.Join(pk, "data", ".runtime-add-222")
	similarDir := filepath.Join(pk, "data", "runtime-add-333")
	busyDir := filepath.Join(pk, "data", ".runtime-add-444")
	write(t, oldPart, hour)
	write(t, freshPart, time.Minute)
	write(t, oldLic, hour)
	write(t, similar, hour)
	write(t, model, hour)
	write(t, hfPart, hour)
	write(t, filepath.Join(oldDir, "a", "f"), hour)
	os.Chtimes(filepath.Join(oldDir, "a"), time.Now().Add(-hour), time.Now().Add(-hour))
	os.Chtimes(oldDir, time.Now().Add(-hour), time.Now().Add(-hour))
	write(t, filepath.Join(freshDir, "f"), time.Minute)
	write(t, filepath.Join(similarDir, "f"), hour)
	write(t, filepath.Join(busyDir, "old"), hour)
	write(t, filepath.Join(busyDir, "new"), time.Minute)
	os.Chtimes(busyDir, time.Now().Add(-hour), time.Now().Add(-hour))

	removeLeftovers(pk, time.Now())

	gone := []string{oldPart, oldLic, oldDir}
	kept := []string{freshPart, similar, model, hfPart, freshDir, similarDir, busyDir}
	for _, p := range gone {
		if exists(p) {
			t.Errorf("%s was not removed", p)
		}
	}
	for _, p := range kept {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestRemoveLeftoversKeepsThePreviousRuntime(t *testing.T) {
	pk := t.TempDir()
	dir := filepath.Join(pk, "data", ".runtime-add-1")
	kept := filepath.Join(dir, "old", "llama-server")
	write(t, kept, time.Hour)
	// Judged a day later, so that every folder of the tree is old.
	removeLeftovers(pk, time.Now().Add(24*time.Hour))
	if !exists(kept) {
		t.Fatal("the only copy of the previous runtime was removed")
	}
}

func TestRemoveLeftoversMatchesOnlyTheNamesOfAddModel(t *testing.T) {
	pk := t.TempDir()
	gone := []string{"models/M.GGUF.42.part", "licenses/m-LICENSE.txt.42.part"}
	kept := []string{
		"models/movie.mkv.part", "models/m.gguf.part", "models/m.gguf.abc.part", "models/notes.42.part",
		"licenses/LICENSE.part", "licenses/notes.42.part", "licenses/m-LICENSE.part",
	}
	for _, p := range append(append([]string{}, gone...), kept...) {
		write(t, filepath.Join(pk, p), time.Hour)
	}
	removeLeftovers(pk, time.Now())
	for _, p := range gone {
		if exists(filepath.Join(pk, p)) {
			t.Errorf("%s was not removed", p)
		}
	}
	for _, p := range kept {
		if !exists(filepath.Join(pk, p)) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestSpaceEstimateCountsOnlyTheLargestArchiveSet(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	ids := []string{"linux-amd64-cpu", "windows-amd64-cuda-12.4"}
	var extracted, largest int64
	for _, id := range ids {
		d, k := targetBytes(mustTarget(t, h, id))
		extracted += k - d
		largest = max(largest, d)
	}
	req := h.request()
	req.Targets, req.Models = ids, nil
	want := ((extracted+largest)*105 + 99) / 100
	if got := h.plan(req).DiskBytes; got != want {
		t.Errorf("diskBytes = %d, want %d", got, want)
	}
}

func TestRemoveLeftoversNeverFollowsLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need rights on Windows")
	}
	pk := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "keep.part")
	write(t, victim, time.Hour)
	write(t, filepath.Join(outside, "dir", "f"), time.Hour)

	// A link named like a leftover, to a file and to a folder.
	os.MkdirAll(filepath.Join(pk, "models"), 0o755)
	os.MkdirAll(filepath.Join(pk, "data"), 0o755)
	os.Symlink(victim, filepath.Join(pk, "models", "link.gguf.1.part"))
	os.Symlink(filepath.Join(outside, "dir"), filepath.Join(pk, "data", ".runtime-add-9"))
	removeLeftovers(pk, time.Now())
	if !exists(victim) || !exists(filepath.Join(outside, "dir", "f")) {
		t.Fatal("something outside the pack was removed through a link")
	}

	// A link in place of the folders themselves is not entered.
	pk2 := t.TempDir()
	os.Symlink(outside, filepath.Join(pk2, "models"))
	os.Symlink(outside, filepath.Join(pk2, "data"))
	removeLeftovers(pk2, time.Now())
	if !exists(victim) {
		t.Fatal("a linked models folder was entered")
	}
}

func TestSpaceEstimateCountsTheKeptArchive(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	tg := mustTarget(t, h, "linux-amd64-cpu")
	download, disk := targetBytes(tg)
	if disk < download+download*25/10 {
		t.Errorf("disk %d does not count the archive (%d) next to the extracted files", disk, download)
	}
}

func TestPageHasTheLateFixes(t *testing.T) {
	b, err := assets.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	h, err := assets.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{"disableKeepFocus", "state.starting", "Starting the build...", "folderSeq", "targets-dropped"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	if !strings.Contains(string(h), `id="targets-dropped"`) {
		t.Error("index.html lacks the visible note for dropped computer types")
	}
}
