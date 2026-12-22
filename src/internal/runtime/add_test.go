package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

func mustFail(t *testing.T, err error, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	for _, w := range wants {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("error %q does not mention %q", err, w)
		}
	}
}

func TestAddHappyPathFlat(t *testing.T) {
	e := newEnv(t)
	z := e.zip("llama.zip",
		ent{name: "llama-server.exe", data: "SERVER"},
		ent{name: "ggml.dll", data: "DLL"},
		ent{name: "LICENSE", data: "MIT LICENSE TEXT"},
	)
	opts := e.opts(z)
	opts.ExpectedSHA256 = strings.ToUpper(sum(string(zipBytesOf(t, z))))
	rt, err := Add(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := manifest.Runtime{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu", Version: "b100", LicenseFile: "licenses/llama.cpp-LICENSE.txt"}
	if rt != want {
		t.Fatalf("runtime = %+v, want %+v", rt, want)
	}
	if e.read("bin/windows/cpu/llama-server.exe") != "SERVER" || e.read("bin/windows/cpu/ggml.dll") != "DLL" {
		t.Fatal("files were not extracted")
	}
	if e.read("licenses/llama.cpp-LICENSE.txt") != "MIT LICENSE TEXT" {
		t.Fatal("license was not copied")
	}
	got, ok := e.manifest().FindRuntime("windows", "amd64", "cpu")
	if !ok || got != want {
		t.Fatalf("manifest entry = %+v, want %+v", got, want)
	}
	entries, _ := os.ReadDir(filepath.Join(e.root, "data"))
	if len(entries) != 0 {
		t.Fatalf("temporary folders left in data/: %v", entries)
	}
}

func zipBytesOf(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAddKeepsZipStructureAndFindsNestedServer(t *testing.T) {
	e := newEnv(t)
	z := e.zip("llama.zip",
		ent{name: "build/", mode: os.ModeDir | 0o755},
		ent{name: "build/bin/llama-server", data: "SERVER", mode: 0o755},
		ent{name: "build/bin/libx.so", data: "SO"},
		ent{name: "docs/LICENSE.md", data: "NESTED LICENSE"},
	)
	opts := e.opts(z)
	opts.OS, opts.Backend = "linux", "vulkan"
	rt, err := Add(opts)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != "bin/linux/vulkan/build/bin" {
		t.Fatalf("path = %q", rt.Path)
	}
	if !e.exists("bin/linux/vulkan/build/bin/libx.so") {
		t.Fatal("structure was flattened")
	}
	if e.read("licenses/llama.cpp-LICENSE.txt") != "NESTED LICENSE" {
		t.Fatal("nested license was not found")
	}
}

func TestAddShallowestServerWins(t *testing.T) {
	e := newEnv(t)
	z := e.zip("llama.zip",
		ent{name: "b/c/llama-server.exe", data: "DEEP"},
		ent{name: "a/llama-server.exe", data: "SHALLOW"},
		ent{name: "LICENSE", data: "L"},
	)
	rt, err := Add(e.opts(z))
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != "bin/windows/cpu/a" {
		t.Fatalf("path = %q", rt.Path)
	}
}

func TestAddExtraZipMerged(t *testing.T) {
	e := newEnv(t)
	main := e.zip("llama.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE.txt", data: "L"})
	extra1 := e.zip("cuda1.zip", ent{name: "cudart64_12.dll", data: "CUDART"})
	extra2 := e.zip("cuda2.zip", ent{name: "cublas64_12.dll", data: "CUBLAS"})
	opts := e.opts(main)
	opts.Backend = "cuda"
	opts.ExtraArchives = []string{extra1, extra2}
	rt, err := Add(opts)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != "bin/windows/cuda" {
		t.Fatalf("path = %q", rt.Path)
	}
	for _, f := range []string{"llama-server.exe", "cudart64_12.dll", "cublas64_12.dll"} {
		if !e.exists("bin/windows/cuda/" + f) {
			t.Fatalf("%s missing", f)
		}
	}
}

func TestAddLaterZipOverwritesEarlier(t *testing.T) {
	e := newEnv(t)
	main := e.zip("llama.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"}, ent{name: "x.dll", data: "OLD"})
	extra := e.zip("extra.zip", ent{name: "x.dll", data: "NEW"})
	opts := e.opts(main)
	opts.ExtraArchives = []string{extra}
	if _, err := Add(opts); err != nil {
		t.Fatal(err)
	}
	if e.read("bin/windows/cpu/x.dll") != "NEW" {
		t.Fatal("extra zip did not overwrite")
	}
}

func TestAddServerMissing(t *testing.T) {
	e := newEnv(t)
	z := e.zip("llama.zip", ent{name: "other.exe", data: "X"}, ent{name: "LICENSE", data: "L"})
	before := e.snapshot()
	_, err := Add(e.opts(z))
	mustFail(t, err, "llama-server.exe")
	e.assertSame(before)

	// On Linux the expected name has no .exe.
	opts := e.opts(z)
	opts.OS = "linux"
	_, err = Add(opts)
	mustFail(t, err, "llama-server")
	if strings.Contains(err.Error(), ".exe") {
		t.Fatalf("linux error should not mention .exe: %v", err)
	}
	e.assertSame(before)
}

func TestAddTarGzForWindowsSuggestsOS(t *testing.T) {
	e := newEnv(t)
	// The name says .zip: the format must be detected from the content.
	a := e.tgz("llama.zip",
		tent{name: "llama-b1/llama-server", data: "S", mode: 0o755},
		tent{name: "llama-b1/LICENSE", data: "L"},
	)
	before := e.snapshot()
	_, err := Add(e.opts(a))
	mustFail(t, err, "llama-server.exe", "--os linux", "--os macos")
	e.assertSame(before)

	// A zip without the server gets no such hint.
	z := e.zip("llama.tar.gz", ent{name: "other.exe", data: "X"}, ent{name: "LICENSE", data: "L"})
	_, err = Add(e.opts(z))
	mustFail(t, err, "llama-server.exe")
	if strings.Contains(err.Error(), "--os") {
		t.Fatalf("zip error should not suggest --os: %v", err)
	}
	e.assertSame(before)
}

func TestAddLicenseSources(t *testing.T) {
	t.Run("from zip wins over LicenseFile", func(t *testing.T) {
		e := newEnv(t)
		z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "ZIP LICENSE"})
		opts := e.opts(z)
		opts.LicenseFile = e.file("mine.txt", "FILE LICENSE")
		if _, err := Add(opts); err != nil {
			t.Fatal(err)
		}
		if e.read(LicenseDest) != "ZIP LICENSE" {
			t.Fatal("zip license should win")
		}
	})
	t.Run("from LicenseFile", func(t *testing.T) {
		e := newEnv(t)
		z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"})
		opts := e.opts(z)
		opts.LicenseFile = e.file("mine.txt", "FILE LICENSE")
		rt, err := Add(opts)
		if err != nil {
			t.Fatal(err)
		}
		if e.read(LicenseDest) != "FILE LICENSE" || rt.LicenseFile != LicenseDest {
			t.Fatal("license file was not used")
		}
	})
	t.Run("missing", func(t *testing.T) {
		e := newEnv(t)
		z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"})
		before := e.snapshot()
		_, err := Add(e.opts(z))
		mustFail(t, err, "LICENSE", "LicenseFile")
		e.assertSame(before)
	})
	t.Run("LicenseFile unreadable", func(t *testing.T) {
		e := newEnv(t)
		z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"})
		opts := e.opts(z)
		opts.LicenseFile = filepath.Join(e.base, "nope.txt")
		before := e.snapshot()
		_, err := Add(opts)
		mustFail(t, err, "license")
		e.assertSame(before)
	})
}

func TestAddHashCheck(t *testing.T) {
	e := newEnv(t)
	z := e.zip("llama.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
	before := e.snapshot()

	opts := e.opts(z)
	opts.ExpectedSHA256 = sum("something else")
	_, err := Add(opts)
	mustFail(t, err, "SHA-256 mismatch")
	e.assertSame(before)

	opts.ExpectedSHA256 = "not-hex"
	_, err = Add(opts)
	mustFail(t, err, "SHA-256")
	e.assertSame(before)

	opts.ExpectedSHA256 = sum(string(zipBytesOf(t, z)))
	if _, err := Add(opts); err != nil {
		t.Fatal(err)
	}
}

func TestAddReplacesExistingRuntime(t *testing.T) {
	e := newEnv(t)
	z1 := e.zip("v1.zip", ent{name: "llama-server.exe", data: "S1"}, ent{name: "old.dll", data: "OLD"}, ent{name: "LICENSE", data: "L1"})
	opts := e.opts(z1)
	opts.Version = "b1"
	if _, err := Add(opts); err != nil {
		t.Fatal(err)
	}
	// Another backend to check it is left alone.
	zv := e.zip("vk.zip", ent{name: "llama-server.exe", data: "VK"}, ent{name: "LICENSE", data: "L1"})
	vopts := e.opts(zv)
	vopts.Backend = "vulkan"
	if _, err := Add(vopts); err != nil {
		t.Fatal(err)
	}

	z2 := e.zip("v2.zip", ent{name: "llama-server.exe", data: "S2"}, ent{name: "new.dll", data: "NEW"}, ent{name: "LICENSE", data: "L2"})
	opts = e.opts(z2)
	opts.Version = "b2"
	if _, err := Add(opts); err != nil {
		t.Fatal(err)
	}
	m := e.manifest()
	if len(m.Runtimes) != 2 {
		t.Fatalf("want 2 runtimes, got %+v", m.Runtimes)
	}
	cpu, _ := m.FindRuntime("windows", "amd64", "cpu")
	if cpu.Version != "b2" {
		t.Fatalf("not replaced: %+v", cpu)
	}
	if e.read("bin/windows/cpu/llama-server.exe") != "S2" || !e.exists("bin/windows/cpu/new.dll") {
		t.Fatal("new files missing")
	}
	if e.exists("bin/windows/cpu/old.dll") {
		t.Fatal("stale file of the replaced runtime was left behind")
	}
	if e.read("bin/windows/vulkan/llama-server.exe") != "VK" {
		t.Fatal("other backend was touched")
	}
	if e.read(LicenseDest) != "L2" {
		t.Fatal("license not refreshed")
	}
}

func TestAddRollbackKeepsOldRuntimeOnFailure(t *testing.T) {
	e := newEnv(t)
	z1 := e.zip("v1.zip", ent{name: "llama-server.exe", data: "S1"}, ent{name: "LICENSE", data: "L1"})
	if _, err := Add(e.opts(z1)); err != nil {
		t.Fatal(err)
	}
	before := e.snapshot()

	bad := e.zip("bad.zip", ent{name: "nothing.txt", data: "x"}, ent{name: "LICENSE", data: "L2"})
	if _, err := Add(e.opts(bad)); err == nil {
		t.Fatal("expected failure")
	}
	e.assertSame(before)
}

func TestAddRollbackWhenManifestSaveFails(t *testing.T) {
	for _, replace := range []bool{false, true} {
		e := newEnv(t)
		if replace {
			z1 := e.zip("v1.zip", ent{name: "llama-server.exe", data: "S1"}, ent{name: "old.dll", data: "O"}, ent{name: "LICENSE", data: "L1"})
			if _, err := Add(e.opts(z1)); err != nil {
				t.Fatal(err)
			}
		}
		before := e.snapshot()
		orig := saveManifest
		saveManifest = func(string, *manifest.Manifest) error { return errors.New("disk full") }
		z2 := e.zip("v2.zip", ent{name: "llama-server.exe", data: "S2"}, ent{name: "LICENSE", data: "L2"})
		_, err := Add(e.opts(z2))
		saveManifest = orig
		mustFail(t, err, "disk full")
		e.assertSame(before)
	}
}

func TestAddRollbackKeepsOldRuntimeWhenRestoreFails(t *testing.T) {
	e := newEnv(t)
	z1 := e.zip("v1.zip", ent{name: "llama-server.exe", data: "S1"}, ent{name: "LICENSE", data: "L1"})
	if _, err := Add(e.opts(z1)); err != nil {
		t.Fatal(err)
	}
	origSave, origMove := saveManifest, moveDir
	defer func() { saveManifest, moveDir = origSave, origMove }()
	saveManifest = func(string, *manifest.Manifest) error { return errors.New("disk full") }
	moveDir = func(from, to string) error {
		if filepath.Base(from) == "old" { // the restore step
			return errors.New("simulated lock")
		}
		return origMove(from, to)
	}
	z2 := e.zip("v2.zip", ent{name: "llama-server.exe", data: "S2"}, ent{name: "LICENSE", data: "L2"})
	_, err := Add(e.opts(z2))
	mustFail(t, err, "disk full", "could not be put back", "move them back by hand")

	entries, _ := os.ReadDir(filepath.Join(e.root, "data"))
	if len(entries) != 1 {
		t.Fatalf("the work folder holding the old runtime must be kept, data/ has %v", entries)
	}
	kept, rerr := os.ReadFile(filepath.Join(e.root, "data", entries[0].Name(), "old", "llama-server.exe"))
	if rerr != nil || string(kept) != "S1" {
		t.Fatalf("the previous runtime was lost: %q, %v", kept, rerr)
	}
}

func TestAddValidatesOptions(t *testing.T) {
	e := newEnv(t)
	z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
	cases := map[string]func(o *AddOptions){
		"os":         func(o *AddOptions) { o.OS = "beos" },
		"arch":       func(o *AddOptions) { o.Arch = "mips" },
		"backend":    func(o *AddOptions) { o.Backend = "metal" },
		"version":    func(o *AddOptions) { o.Version = "b1\nevil" },
		"no zip":     func(o *AddOptions) { o.ArchivePath = "" },
		"zip gone":   func(o *AddOptions) { o.ArchivePath = filepath.Join(e.base, "gone.zip") },
		"extra gone": func(o *AddOptions) { o.ExtraArchives = []string{filepath.Join(e.base, "gone.zip")} },
		"empty root": func(o *AddOptions) { o.Root = "" },
		"bad root":   func(o *AddOptions) { o.Root = filepath.Join(e.base, "nope") },
		"not a zip":  func(o *AddOptions) { o.ArchivePath = e.file("junk.zip", "this is not a zip") },
	}
	before := tree(t, e.root)
	for name, mod := range cases {
		o := e.opts(z)
		mod(&o)
		if _, err := Add(o); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
	if after := tree(t, e.root); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("a rejected Add changed the pack: %q", after)
	}

	// Uninitialised pack (no pack.json).
	empty := filepath.Join(e.base, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	o := e.opts(z)
	o.Root = empty
	_, err := Add(o)
	mustFail(t, err, "pack.json")
	entries, _ := os.ReadDir(empty)
	if len(entries) != 0 {
		t.Fatalf("Add wrote into an uninitialised folder: %v", entries)
	}
}

func TestAddRefusesUnregisteredExistingFolderAndOtherArch(t *testing.T) {
	e := newEnv(t)
	z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})

	// A folder somebody else put there must not be wiped.
	stray := filepath.Join(e.root, "bin", "windows", "cpu")
	if err := os.MkdirAll(stray, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stray, "mine.txt"), []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Add(e.opts(z))
	mustFail(t, err, "bin/windows/cpu")
	if e.read("bin/windows/cpu/mine.txt") != "precious" {
		t.Fatal("stray folder was modified")
	}
	if err := os.RemoveAll(filepath.Join(e.root, "bin")); err != nil {
		t.Fatal(err)
	}

	// Windows on ARM gets its own folder next to the x64 one.
	if _, err := Add(e.opts(z)); err != nil {
		t.Fatal(err)
	}
	o := e.opts(z)
	o.Arch = "arm64"
	if _, err = Add(o); err != nil {
		t.Fatalf("an ARM runtime next to an x64 one: %v", err)
	}
	paths := map[string]string{}
	for _, rt := range e.manifest().Runtimes {
		paths[rt.Arch] = rt.Path
	}
	if paths["amd64"] != "bin/windows/cpu" || paths["arm64"] != "bin/windows-arm64/cpu" || len(paths) != 2 {
		t.Errorf("runtime paths = %v", paths)
	}
	if e.read("bin/windows-arm64/cpu/llama-server.exe") != "S" || e.read("bin/windows/cpu/llama-server.exe") != "S" {
		t.Error("a runtime folder lost its llama-server.exe")
	}

	// Adding the ARM runtime again replaces it in its own folder.
	if _, err = Add(o); err != nil {
		t.Fatalf("replacing the ARM runtime: %v", err)
	}
	if n := len(e.manifest().Runtimes); n != 2 {
		t.Errorf("%d runtimes after replacing, want 2", n)
	}
}

// A pack made before ARM folders existed may hold an ARM runtime in the shared
// bin/windows/<backend> folder. An x64 runtime of the same backend would land
// in that folder, so it is refused rather than mixed in.
func TestAddRefusesX64IntoALegacySharedARMFolder(t *testing.T) {
	e := newEnv(t)
	z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
	o := e.opts(z)
	o.Arch = "arm64"
	// Register the ARM runtime in the old shared folder by hand.
	m := e.manifest()
	m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "windows", Arch: "arm64", Backend: "cpu", Path: "bin/windows/cpu", Version: "b1"})
	if err := manifest.Save(e.root, m); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.root, "bin", "windows", "cpu"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The same ARM runtime again keeps using its old folder.
	if _, err := Add(o); err != nil {
		t.Fatalf("replacing a legacy ARM runtime: %v", err)
	}
	for _, rt := range e.manifest().Runtimes {
		if rt.Arch == "arm64" && rt.Path != "bin/windows/cpu" {
			t.Errorf("a legacy ARM runtime moved to %s", rt.Path)
		}
	}
	_, err := Add(e.opts(z))
	mustFail(t, err, "architecture")
}

func TestAddRefusesSymlinkedBin(t *testing.T) {
	e := newEnv(t)
	outside := filepath.Join(e.base, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(e.root, "bin")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	z := e.zip("l.zip", ent{name: "llama-server.exe", data: "S"}, ent{name: "LICENSE", data: "L"})
	_, err := Add(e.opts(z))
	mustFail(t, err, "plain folder")
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("wrote through a symlink: %v", entries)
	}
}
