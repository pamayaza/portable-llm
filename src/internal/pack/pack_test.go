package pack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// writeFile writes size deterministic pseudo-random bytes and returns the file's SHA-256.
func writeFile(t *testing.T, path string, size int) string {
	t.Helper()
	data := make([]byte, size)
	rand.New(rand.NewSource(int64(size))).Read(data)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func newPack(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "pack")
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	return root
}

// sourceFile creates a model file outside the pack.
func sourceFile(t *testing.T, name string, size int) (path, sum string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), name)
	return path, writeFile(t, path, size)
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func assertNames(t *testing.T, dir string, want ...string) {
	t.Helper()
	got := listDir(t, dir)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%s contains %v, want %v", dir, got, want)
	}
}

func loadManifest(t *testing.T, root string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func setFS(t *testing.T, fsType string, limit int64) {
	t.Helper()
	oldFS, oldLimit := fsTypeOf, maxFAT32FileSize
	fsTypeOf = func(string) string { return fsType }
	maxFAT32FileSize = limit
	t.Cleanup(func() { fsTypeOf, maxFAT32FileSize = oldFS, oldLimit })
}

func TestInitCreatesLayout(t *testing.T) {
	root := newPack(t)
	assertNames(t, root, "bin", "licenses", manifest.FileName, "mods", "models", "skills")
	m := loadManifest(t, root)
	if len(m.Models) != 0 || len(m.Runtimes) != 0 {
		t.Fatalf("new pack should be empty, got %+v", m)
	}
}

func TestInitIsIdempotentAndKeepsManifest(t *testing.T) {
	root := newPack(t)
	m := loadManifest(t, root)
	m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu"})
	if err := manifest.Save(root, m); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(root, manifest.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(root, manifest.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("Init overwrote an existing pack.json")
	}
}

func TestInitWritesReadmesAndKeepsExistingOnes(t *testing.T) {
	root := newPack(t)
	for _, name := range []string{"skills", "mods"} {
		b, err := os.ReadFile(filepath.Join(root, name, "README.md"))
		if err != nil || len(b) == 0 {
			t.Fatalf("%s/README.md missing: %v", name, err)
		}
	}
	mods, _ := os.ReadFile(filepath.Join(root, "mods", "README.md"))
	if !strings.Contains(string(mods), "Nothing in this folder is run today") {
		t.Fatalf("mods README must say that nothing is run:\n%s", mods)
	}
	skills, _ := os.ReadFile(filepath.Join(root, "skills", "README.md"))
	if !strings.Contains(string(skills), "--skills") || !strings.Contains(string(skills), "any file") {
		t.Fatalf("skills README must explain --skills and its reach:\n%s", skills)
	}
	mine := []byte("my own text\n")
	if err := os.WriteFile(filepath.Join(root, "skills", "README.md"), mine, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(root, "skills", "README.md"))
	if string(got) != string(mine) {
		t.Fatal("Init overwrote an existing README.md")
	}
}

func TestInitRefusesALinkedSkillsFolder(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(root, "skills")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	if err := Init(root); err == nil {
		t.Fatal("a skills folder that is a link must be refused")
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("something was written outside the pack: %v", entries)
	}
}

func TestInitEmptyRoot(t *testing.T) {
	if err := Init(""); err == nil {
		t.Fatal("expected an error for an empty root")
	}
}

func TestAddModelCopiesAndUpdatesManifest(t *testing.T) {
	root := newPack(t)
	src, sum := sourceFile(t, "Tiny-Model.Q4.gguf", 3<<20+12345)

	got, err := AddModel(AddModelOptions{Root: root, Source: src})
	if err != nil {
		t.Fatal(err)
	}
	want := manifest.Model{ID: "tiny-model.q4", Path: "models/Tiny-Model.Q4.gguf", Size: 3<<20 + 12345, SHA256: sum, Source: "local"}
	if got != want {
		t.Fatalf("model = %+v, want %+v", got, want)
	}

	dstSum, dstSize, err := hashFile(nil, filepath.Join(root, "models", "Tiny-Model.Q4.gguf"))
	if err != nil {
		t.Fatal(err)
	}
	if dstSum != sum || dstSize != got.Size {
		t.Fatalf("copy differs: sum %s size %d", dstSum, dstSize)
	}
	m := loadManifest(t, root)
	if len(m.Models) != 1 || m.Models[0] != want {
		t.Fatalf("manifest models = %+v", m.Models)
	}
	assertNames(t, filepath.Join(root, "models"), "Tiny-Model.Q4.gguf")
	assertNames(t, filepath.Join(root, "licenses"))
	assertNames(t, root, "bin", "licenses", manifest.FileName, "mods", "models", "skills")
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("the source file must be left alone: %v", err)
	}
}

func TestAddModelExplicitID(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "weights.GGUF", 1000)
	got, err := AddModel(AddModelOptions{Root: root, Source: src, ID: "My_Model-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "My_Model-1" || got.Path != "models/weights.GGUF" {
		t.Fatalf("unexpected model %+v", got)
	}
}

func TestInvalidExplicitID(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "a.gguf", 100)
	for _, id := range []string{"-bad", "has space", "../x", "a/b", string(rune(0xe9))} {
		if _, err := AddModel(AddModelOptions{Root: root, Source: src, ID: id}); err == nil {
			t.Errorf("id %q should be rejected", id)
		}
	}
	assertNames(t, filepath.Join(root, "models"))
}

func TestDeriveID(t *testing.T) {
	tests := []struct{ name, want string }{
		{"qwen3-0.6b-q4.gguf", "qwen3-0.6b-q4"},
		{"Qwen3-0.6B-Q4_K_M.GGUF", "qwen3-0.6b-q4_k_m"},
		{"my model (1).gguf", "my-model--1-"},
		{"__weird.gguf", "weird"},
		{"-.-a.gguf", "a"},
		{"naïve.gguf", "na-ve"},
		{"7b.gguf", "7b"},
		{".gguf", ""},
		{"___.gguf", ""},
	}
	for _, tc := range tests {
		if got := deriveID(tc.name); got != tc.want {
			t.Errorf("deriveID(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAddModelCannotDeriveID(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "___.gguf", 100)
	if _, err := AddModel(AddModelOptions{Root: root, Source: src}); err == nil || !strings.Contains(err.Error(), "explicit id") {
		t.Fatalf("expected an 'explicit id' error, got %v", err)
	}
}

func TestDuplicateID(t *testing.T) {
	root := newPack(t)
	a, _ := sourceFile(t, "a.gguf", 100)
	b, _ := sourceFile(t, "b.gguf", 200)
	if _, err := AddModel(AddModelOptions{Root: root, Source: a, ID: "same"}); err != nil {
		t.Fatal(err)
	}
	_, err := AddModel(AddModelOptions{Root: root, Source: b, ID: "same"})
	if err == nil || !strings.Contains(err.Error(), "already has a model with id") {
		t.Fatalf("expected a duplicate id error, got %v", err)
	}
	assertNames(t, filepath.Join(root, "models"), "a.gguf")
	if len(loadManifest(t, root).Models) != 1 {
		t.Fatal("manifest should still have one model")
	}
}

func TestDuplicateFileNameInManifest(t *testing.T) {
	root := newPack(t)
	a, _ := sourceFile(t, "model.gguf", 100)
	b, _ := sourceFile(t, "model.gguf", 200)
	if _, err := AddModel(AddModelOptions{Root: root, Source: a, ID: "one"}); err != nil {
		t.Fatal(err)
	}
	_, err := AddModel(AddModelOptions{Root: root, Source: b, ID: "two"})
	if err == nil || !strings.Contains(err.Error(), "already contains a model file named") {
		t.Fatalf("expected a duplicate file name error, got %v", err)
	}
	// The first model's file must be untouched.
	if sum, size, _ := hashFile(nil, filepath.Join(root, "models", "model.gguf")); size != 100 || sum == "" {
		t.Fatalf("existing model file was modified (size %d)", size)
	}
	assertNames(t, filepath.Join(root, "models"), "model.gguf")
}

func TestExistingDifferentFileIsNotOverwritten(t *testing.T) {
	root := newPack(t)
	existing := filepath.Join(root, "models", "model.gguf")
	oldSum := writeFile(t, existing, 500)
	src, _ := sourceFile(t, "model.gguf", 700)

	_, err := AddModel(AddModelOptions{Root: root, Source: src})
	if err == nil || !strings.Contains(err.Error(), "different file") {
		t.Fatalf("expected a 'different file' error, got %v", err)
	}
	if sum, _, _ := hashFile(nil, existing); sum != oldSum {
		t.Fatal("the existing file was overwritten")
	}
	assertNames(t, filepath.Join(root, "models"), "model.gguf")
	if len(loadManifest(t, root).Models) != 0 {
		t.Fatal("manifest must not change")
	}
}

func TestExistingIdenticalFileIsAdoptedAndKeptOnFailure(t *testing.T) {
	root := newPack(t)
	existing := filepath.Join(root, "models", "model.gguf")
	sum := writeFile(t, existing, 500)
	src, _ := sourceFile(t, "model.gguf", 500)

	var calls int
	got, err := AddModel(AddModelOptions{Root: root, Source: src, Progress: func(done, total int64) { calls++ }})
	if err != nil {
		t.Fatal(err)
	}
	if got.SHA256 != sum || calls == 0 {
		t.Fatalf("unexpected result %+v (progress calls %d)", got, calls)
	}

	// A failing add must not delete an identical file that was already there.
	root2 := newPack(t)
	existing2 := filepath.Join(root2, "models", "model.gguf")
	writeFile(t, existing2, 500)
	_, err = AddModel(AddModelOptions{Root: root2, Source: src, LicenseFile: filepath.Join(t.TempDir(), "missing.txt")})
	if err == nil {
		t.Fatal("expected an error for the missing license")
	}
	if _, err := os.Stat(existing2); err != nil {
		t.Fatalf("pre-existing model file was removed by the rollback: %v", err)
	}
}

func TestMissingSource(t *testing.T) {
	root := newPack(t)
	_, err := AddModel(AddModelOptions{Root: root, Source: filepath.Join(t.TempDir(), "nope.gguf")})
	if err == nil {
		t.Fatal("expected an error")
	}
	assertNames(t, filepath.Join(root, "models"))
}

func TestSourceNotGGUF(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "model.bin", 100)
	_, err := AddModel(AddModelOptions{Root: root, Source: src})
	if err == nil || !strings.Contains(err.Error(), ".gguf") {
		t.Fatalf("expected a .gguf error, got %v", err)
	}
	assertNames(t, filepath.Join(root, "models"))
}

func TestSourceIsDirectoryOrEmpty(t *testing.T) {
	root := newPack(t)
	dir := filepath.Join(t.TempDir(), "dir.gguf")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := AddModel(AddModelOptions{Root: root, Source: dir}); err == nil {
		t.Fatal("a directory must be rejected")
	}
	empty := filepath.Join(t.TempDir(), "empty.gguf")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AddModel(AddModelOptions{Root: root, Source: empty}); err == nil {
		t.Fatal("an empty file must be rejected")
	}
	assertNames(t, filepath.Join(root, "models"))
}

func TestPackNotInitialised(t *testing.T) {
	src, _ := sourceFile(t, "a.gguf", 100)
	_, err := AddModel(AddModelOptions{Root: t.TempDir(), Source: src})
	if err == nil || !strings.Contains(err.Error(), "init") {
		t.Fatalf("expected a 'not a pack' error, got %v", err)
	}
}

func TestRequiredOptions(t *testing.T) {
	if _, err := AddModel(AddModelOptions{Source: "a.gguf"}); err == nil {
		t.Error("empty root must fail")
	}
	if _, err := AddModel(AddModelOptions{Root: t.TempDir()}); err == nil {
		t.Error("empty source must fail")
	}
}

func TestLicenseCopy(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", 100)
	lic := filepath.Join(t.TempDir(), "LICENSE.txt")
	if err := os.WriteFile(lic, []byte("Apache-2.0 text"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := AddModel(AddModelOptions{Root: root, Source: src, LicenseFile: lic})
	if err != nil {
		t.Fatal(err)
	}
	if got.LicenseFile != "licenses/m-LICENSE.txt" {
		t.Fatalf("LicenseFile = %q", got.LicenseFile)
	}
	data, err := os.ReadFile(filepath.Join(root, "licenses", "m-LICENSE.txt"))
	if err != nil || string(data) != "Apache-2.0 text" {
		t.Fatalf("license copy wrong: %q %v", data, err)
	}
	if loadManifest(t, root).Models[0].LicenseFile != got.LicenseFile {
		t.Fatal("manifest does not record the license")
	}
	assertNames(t, filepath.Join(root, "licenses"), "m-LICENSE.txt")
}

func TestLicenseFailureRollsBackModel(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", 2<<20)
	badLicense := filepath.Join(t.TempDir(), "does-not-exist.txt")

	_, err := AddModel(AddModelOptions{Root: root, Source: src, LicenseFile: badLicense})
	if err == nil {
		t.Fatal("expected an error")
	}
	assertNames(t, filepath.Join(root, "models"))
	assertNames(t, filepath.Join(root, "licenses"))
	assertNames(t, root, "bin", "licenses", manifest.FileName, "mods", "models", "skills")
	if len(loadManifest(t, root).Models) != 0 {
		t.Fatal("manifest must be unchanged after a failure")
	}
}

func TestExistingLicenseIsNotOverwritten(t *testing.T) {
	root := newPack(t)
	old := filepath.Join(root, "licenses", "m-L.txt")
	if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	src, _ := sourceFile(t, "m.gguf", 100)
	lic := filepath.Join(t.TempDir(), "L.txt")
	if err := os.WriteFile(lic, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AddModel(AddModelOptions{Root: root, Source: src, LicenseFile: lic}); err == nil {
		t.Fatal("expected an error")
	}
	if data, _ := os.ReadFile(old); string(data) != "old" {
		t.Fatal("existing license was overwritten or removed")
	}
	assertNames(t, filepath.Join(root, "models"))
	assertNames(t, filepath.Join(root, "licenses"), "m-L.txt")
}

func TestFAT32Refusal(t *testing.T) {
	for _, fsType := range []string{"FAT32", "FAT", "fat32"} {
		t.Run(fsType, func(t *testing.T) {
			setFS(t, fsType, 500)
			root := newPack(t)
			src, _ := sourceFile(t, "big.gguf", 1000)
			_, err := AddModel(AddModelOptions{Root: root, Source: src})
			if err == nil || !strings.Contains(err.Error(), "exFAT or NTFS") {
				t.Fatalf("expected a FAT32 refusal mentioning exFAT or NTFS, got %v", err)
			}
			assertNames(t, filepath.Join(root, "models"))
			if len(loadManifest(t, root).Models) != 0 {
				t.Fatal("manifest must be unchanged")
			}
		})
	}
}

func TestFAT32GuardAllowsOtherCases(t *testing.T) {
	tests := []struct {
		name   string
		fsType string
		size   int
		limit  int64
	}{
		{"exFAT", "exFAT", 1000, 500},
		{"NTFS", "NTFS", 1000, 500},
		{"unknown", "", 1000, 500},
		{"FAT32 small file", "FAT32", 500, 500},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setFS(t, tc.fsType, tc.limit)
			root := newPack(t)
			src, _ := sourceFile(t, "big.gguf", tc.size)
			if _, err := AddModel(AddModelOptions{Root: root, Source: src}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProgressMonotonicAndEndsAtTotal(t *testing.T) {
	root := newPack(t)
	const size = 5<<20 + 17
	src, _ := sourceFile(t, "p.gguf", size)
	var dones []int64
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Progress: func(done, total int64) {
		if total != size {
			t.Errorf("total = %d, want %d", total, size)
		}
		dones = append(dones, done)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(dones) < 2 {
		t.Fatalf("expected several progress calls, got %d", len(dones))
	}
	for i := 1; i < len(dones); i++ {
		if dones[i] <= dones[i-1] {
			t.Fatalf("progress not increasing: %v", dones)
		}
	}
	if dones[len(dones)-1] != size {
		t.Fatalf("last progress = %d, want %d", dones[len(dones)-1], size)
	}
}

func TestNoStrayFilesAfterSuccess(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "clean.gguf", 1<<20+1)
	lic := filepath.Join(t.TempDir(), "LICENSE")
	if err := os.WriteFile(lic, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AddModel(AddModelOptions{Root: root, Source: src, LicenseFile: lic}); err != nil {
		t.Fatal(err)
	}
	assertNames(t, root, "bin", "licenses", manifest.FileName, "mods", "models", "skills")
	assertNames(t, filepath.Join(root, "models"), "clean.gguf")
	assertNames(t, filepath.Join(root, "licenses"), "clean-LICENSE")
	assertNames(t, filepath.Join(root, "bin"))
}

// setRename replaces renameFile for one test.
func setRename(t *testing.T, fn func(oldPath, newPath string) error) {
	t.Helper()
	old := renameFile
	renameFile = fn
	t.Cleanup(func() { renameFile = old })
}

func failRename(oldPath, newPath string) error {
	return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: errors.New("simulated cross-drive rename")}
}

// moveSource creates a source model whose content is returned too.
func moveSource(t *testing.T, name string, size int) (path, sum string, data []byte) {
	t.Helper()
	path, sum = sourceFile(t, name, size)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, sum, data
}

func assertFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s has different content than expected", path)
	}
}

func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s should not exist (err %v)", path, err)
	}
}

func TestMoveAdoptsFileWithoutCopying(t *testing.T) {
	root := newPack(t)
	src, sum, data := moveSource(t, "Big-Model.gguf", 2<<20+99)

	got, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum})
	if err != nil {
		t.Fatal(err)
	}
	want := manifest.Model{ID: "big-model", Path: "models/Big-Model.gguf", Size: 2<<20 + 99, SHA256: sum, Source: "local"}
	if got != want {
		t.Fatalf("model = %+v, want %+v", got, want)
	}
	assertGone(t, src)
	assertFileContent(t, filepath.Join(root, "models", "Big-Model.gguf"), data)
	assertNames(t, filepath.Join(root, "models"), "Big-Model.gguf")
	if m := loadManifest(t, root); len(m.Models) != 1 || m.Models[0] != want {
		t.Fatalf("manifest models = %+v", m.Models)
	}
}

func TestMoveTrustsKnownHashAndDoesNotRereadTheFile(t *testing.T) {
	root := newPack(t)
	src, realSum, data := moveSource(t, "m.gguf", 4096)
	known := strings.Repeat("ab", 32)
	if known == realSum {
		t.Fatal("test hash must differ from the real one")
	}

	got, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: known})
	if err != nil {
		t.Fatal(err)
	}
	if got.SHA256 != known {
		t.Fatalf("SHA256 = %s, want the known value %s (the file must not be re-hashed)", got.SHA256, known)
	}
	if loadManifest(t, root).Models[0].SHA256 != known {
		t.Fatal("manifest must record the known hash")
	}
	assertFileContent(t, filepath.Join(root, "models", "m.gguf"), data)
}

func TestMoveProgressIsCalledOnceAtTheEnd(t *testing.T) {
	root := newPack(t)
	const size = 3<<20 + 5
	src, sum, _ := moveSource(t, "p.gguf", size)
	var calls [][2]int64
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		Progress: func(done, total int64) { calls = append(calls, [2]int64{done, total}) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0] != [2]int64{size, size} {
		t.Fatalf("progress calls = %v, want exactly one (%d, %d)", calls, int64(size), int64(size))
	}
}

func TestMoveRenameFailureFallsBackToCopyAndRemovesSource(t *testing.T) {
	setRename(t, failRename)
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 3<<20+7)
	var last int64
	got, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		Progress: func(done, total int64) { last = done }})
	if err != nil {
		t.Fatal(err)
	}
	if got.SHA256 != sum || got.Size != int64(len(data)) {
		t.Fatalf("unexpected model %+v", got)
	}
	if last != int64(len(data)) {
		t.Fatalf("last progress = %d, want %d", last, len(data))
	}
	assertGone(t, src)
	assertFileContent(t, filepath.Join(root, "models", "m.gguf"), data)
	assertNames(t, filepath.Join(root, "models"), "m.gguf")
	if len(loadManifest(t, root).Models) != 1 {
		t.Fatal("manifest should have the model")
	}
}

func TestMoveFallbackKeepsSourceWhenAddFails(t *testing.T) {
	setRename(t, failRename)
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 2<<20)
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		LicenseFile: filepath.Join(t.TempDir(), "missing.txt")})
	if err == nil {
		t.Fatal("expected an error for the missing license")
	}
	assertFileContent(t, src, data)
	assertNames(t, filepath.Join(root, "models"))
	assertNames(t, filepath.Join(root, "licenses"))
	if len(loadManifest(t, root).Models) != 0 {
		t.Fatal("manifest must be unchanged")
	}
}

func TestMoveRollbackMovesFileBackWhenLicenseFails(t *testing.T) {
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 2<<20+3)
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		LicenseFile: filepath.Join(t.TempDir(), "does-not-exist.txt")})
	if err == nil {
		t.Fatal("expected an error")
	}
	assertFileContent(t, src, data)
	assertNames(t, filepath.Join(root, "models"))
	assertNames(t, filepath.Join(root, "licenses"))
	assertNames(t, root, "bin", "licenses", manifest.FileName, "mods", "models", "skills")
	if len(loadManifest(t, root).Models) != 0 {
		t.Fatal("manifest must be unchanged after a failure")
	}
}

func TestMoveRollbackMovesFileBackWhenManifestSaveFails(t *testing.T) {
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 1000)
	// Another process adds the same id between the first check and the save.
	lic := filepath.Join(t.TempDir(), "L.txt")
	if err := os.WriteFile(lic, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := AddModel(AddModelOptions{Root: root, Source: src, ID: "x", Move: true, KnownSHA256: sum, LicenseFile: lic,
		Progress: func(done, total int64) {
			m := loadManifest(t, root)
			m.Models = append(m.Models, manifest.Model{ID: "x", Path: "models/other.gguf", Size: 1, SHA256: strings.Repeat("0", 64), Source: "local"})
			if err := manifest.Save(root, m); err != nil {
				t.Error(err)
			}
		}})
	if err == nil || !strings.Contains(err.Error(), "already has a model with id") {
		t.Fatalf("expected a duplicate id error, got %v", err)
	}
	assertFileContent(t, src, data)
	assertNames(t, filepath.Join(root, "models"))
	assertNames(t, filepath.Join(root, "licenses"))
}

func TestMoveBackFailureNamesWhereTheModelIs(t *testing.T) {
	var calls int
	setRename(t, func(oldPath, newPath string) error {
		calls++
		if calls == 1 {
			return os.Rename(oldPath, newPath)
		}
		return failRename(oldPath, newPath)
	})
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 5000)
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		LicenseFile: filepath.Join(t.TempDir(), "does-not-exist.txt")})
	if err == nil {
		t.Fatal("expected an error")
	}
	destPath := filepath.Join(root, "models", "m.gguf")
	for _, want := range []string{destPath, "could NOT be moved back", src, "cannot open the license file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	// The only copy must still exist where the error says it is.
	assertFileContent(t, destPath, data)
	assertGone(t, src)
}

func TestMoveBackRefusesToReplaceSomethingAtSource(t *testing.T) {
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 700)
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		LicenseFile: filepath.Join(t.TempDir(), "does-not-exist.txt"),
		Progress: func(done, total int64) {
			// The user drops a new file on the old path right after the rename.
			if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
				t.Error(err)
			}
		}})
	if err == nil || !strings.Contains(err.Error(), "could NOT be moved back") {
		t.Fatalf("expected a could-not-move-back error, got %v", err)
	}
	assertFileContent(t, src, []byte("new"))
	assertFileContent(t, filepath.Join(root, "models", "m.gguf"), data)
}

func TestMoveRequiresValidKnownSHA256(t *testing.T) {
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 300)
	bad := map[string]string{
		"missing":   "",
		"too short": sum[:63],
		"too long":  sum + "0",
		"uppercase": strings.ToUpper(sum),
		"not hex":   strings.Repeat("g", 64),
		"spaces":    " " + sum[1:],
	}
	for name, known := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: known})
			if err == nil || !strings.Contains(err.Error(), "KnownSHA256") {
				t.Fatalf("expected a KnownSHA256 error, got %v", err)
			}
			assertFileContent(t, src, data)
			assertNames(t, filepath.Join(root, "models"))
		})
	}
}

func TestMoveFalseIgnoresKnownSHA256(t *testing.T) {
	root := newPack(t)
	src, sum, data := moveSource(t, "m.gguf", 900)
	got, err := AddModel(AddModelOptions{Root: root, Source: src, KnownSHA256: "not a hash"})
	if err != nil {
		t.Fatal(err)
	}
	if got.SHA256 != sum {
		t.Fatalf("a copy must record the real hash, got %s", got.SHA256)
	}
	assertFileContent(t, src, data)
	assertFileContent(t, filepath.Join(root, "models", "m.gguf"), data)
}

func TestMoveStillAppliesFAT32Guard(t *testing.T) {
	setFS(t, "FAT32", 500)
	root := newPack(t)
	src, sum, data := moveSource(t, "big.gguf", 1000)
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum})
	if err == nil || !strings.Contains(err.Error(), "exFAT or NTFS") {
		t.Fatalf("expected a FAT32 refusal, got %v", err)
	}
	assertFileContent(t, src, data)
	assertNames(t, filepath.Join(root, "models"))
}

func TestMoveKeepsSourceChecks(t *testing.T) {
	root := newPack(t)
	empty := filepath.Join(t.TempDir(), "empty.gguf")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	known := strings.Repeat("a", 64)
	if _, err := AddModel(AddModelOptions{Root: root, Source: empty, Move: true, KnownSHA256: known}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("an empty source must be rejected, got %v", err)
	}
	bin, _, _ := moveSource(t, "model.bin", 100)
	if _, err := AddModel(AddModelOptions{Root: root, Source: bin, Move: true, KnownSHA256: known}); err == nil || !strings.Contains(err.Error(), ".gguf") {
		t.Errorf("a non-gguf source must be rejected, got %v", err)
	}
	dir := filepath.Join(t.TempDir(), "dir.gguf")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := AddModel(AddModelOptions{Root: root, Source: dir, Move: true, KnownSHA256: known}); err == nil {
		t.Error("a directory must be rejected")
	}
	missing := filepath.Join(t.TempDir(), "nope.gguf")
	if _, err := AddModel(AddModelOptions{Root: root, Source: missing, Move: true, KnownSHA256: known}); err == nil {
		t.Error("a missing source must be rejected")
	}
	ok, _, _ := moveSource(t, "ok.gguf", 100)
	if _, err := AddModel(AddModelOptions{Root: root, Source: ok, ID: "-bad", Move: true, KnownSHA256: known}); err == nil {
		t.Error("an invalid id must be rejected")
	}
	assertNames(t, filepath.Join(root, "models"))
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("the source must be left alone: %v", err)
	}
}

func TestMoveDuplicateIDKeepsSource(t *testing.T) {
	root := newPack(t)
	a, _ := sourceFile(t, "a.gguf", 100)
	if _, err := AddModel(AddModelOptions{Root: root, Source: a, ID: "same"}); err != nil {
		t.Fatal(err)
	}
	b, sum, data := moveSource(t, "b.gguf", 200)
	_, err := AddModel(AddModelOptions{Root: root, Source: b, ID: "same", Move: true, KnownSHA256: sum})
	if err == nil || !strings.Contains(err.Error(), "already has a model with id") {
		t.Fatalf("expected a duplicate id error, got %v", err)
	}
	assertFileContent(t, b, data)
	assertNames(t, filepath.Join(root, "models"), "a.gguf")
}

func TestMoveExistingDifferentFileIsNotOverwritten(t *testing.T) {
	root := newPack(t)
	existing := filepath.Join(root, "models", "model.gguf")
	oldSum := writeFile(t, existing, 500)
	src, sum, data := moveSource(t, "model.gguf", 700)
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum})
	if err == nil || !strings.Contains(err.Error(), "different file") {
		t.Fatalf("expected a 'different file' error, got %v", err)
	}
	if got, _, _ := hashFile(nil, existing); got != oldSum {
		t.Fatal("the existing file was overwritten")
	}
	assertFileContent(t, src, data)

	// Same size but different content must be refused as well.
	src2, _, data2 := moveSource(t, "model.gguf", 500)
	_, err = AddModel(AddModelOptions{Root: root, Source: src2, Move: true, KnownSHA256: strings.Repeat("c", 64)})
	if err == nil || !strings.Contains(err.Error(), "different file") {
		t.Fatalf("expected a 'different file' error, got %v", err)
	}
	assertFileContent(t, src2, data2)
}

func TestMoveExistingIdenticalFileIsReusedAndSourceRemovedAfterSuccess(t *testing.T) {
	root := newPack(t)
	existing := filepath.Join(root, "models", "model.gguf")
	sum := writeFile(t, existing, 500)
	src, _, _ := moveSource(t, "model.gguf", 500)

	// A failing add keeps both files.
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		LicenseFile: filepath.Join(t.TempDir(), "missing.txt")})
	if err == nil {
		t.Fatal("expected an error for the missing license")
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("the source must stay when the add fails: %v", err)
	}
	if _, err := os.Stat(existing); err != nil {
		t.Fatalf("the pre-existing model file was removed by the rollback: %v", err)
	}

	var calls int
	got, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum,
		Progress: func(done, total int64) { calls++ }})
	if err != nil {
		t.Fatal(err)
	}
	if got.SHA256 != sum || calls != 1 {
		t.Fatalf("unexpected result %+v (progress calls %d)", got, calls)
	}
	assertGone(t, src)
	if _, err := os.Stat(existing); err != nil {
		t.Fatal(err)
	}
}

func TestMoveNeverDeletesSourceThatIsAlreadyInThePack(t *testing.T) {
	root := newPack(t)
	inPack := filepath.Join(root, "models", "model.gguf")
	sum := writeFile(t, inPack, 500)
	got, err := AddModel(AddModelOptions{Root: root, Source: inPack, Move: true, KnownSHA256: sum})
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "models/model.gguf" {
		t.Fatalf("unexpected model %+v", got)
	}
	if _, err := os.Stat(inPack); err != nil {
		t.Fatalf("the model file inside the pack was deleted: %v", err)
	}
}

func TestMoveNoStrayFilesAfterSuccess(t *testing.T) {
	root := newPack(t)
	src, sum, _ := moveSource(t, "clean.gguf", 1<<20+1)
	lic := filepath.Join(t.TempDir(), "LICENSE")
	if err := os.WriteFile(lic, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AddModel(AddModelOptions{Root: root, Source: src, LicenseFile: lic, Move: true, KnownSHA256: sum}); err != nil {
		t.Fatal(err)
	}
	assertNames(t, root, "bin", "licenses", manifest.FileName, "mods", "models", "skills")
	assertNames(t, filepath.Join(root, "models"), "clean.gguf")
	assertNames(t, filepath.Join(root, "licenses"), "clean-LICENSE")
	assertGone(t, src)
}
