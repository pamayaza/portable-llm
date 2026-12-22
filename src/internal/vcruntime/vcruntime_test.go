package vcruntime

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

const runtimePath = "bin/windows/cpu"

// fakeDLL returns synthetic library content: the MZ signature, then size-2
// bytes that differ per seed.
func fakeDLL(seed byte, size int) []byte { return fakeDLLFor(0x8664, seed, size) }

// fakeDLLFor is fakeDLL with a minimal real PE header of the given machine type.
func fakeDLLFor(machine uint16, seed byte, size int) []byte {
	b := bytes.Repeat([]byte{seed}, size)
	for i := 0; i < 0x40; i++ {
		b[i] = 0
	}
	copy(b, "MZ")
	b[0x3C] = 0x40 // e_lfanew
	copy(b[0x40:], "PE\x00\x00")
	b[0x44], b[0x45] = byte(machine), byte(machine>>8)
	for i := 0x46; i < 0x58; i++ { // sections, symbols and optional header: none
		b[i] = 0
	}
	return b
}

// env is a temporary world: base/pack is the pack, base/from holds source DLLs.
type env struct {
	t    *testing.T
	base string
	root string
	from string
}

// newEnv creates a pack with a windows/amd64/cpu runtime folder and a source
// folder holding the three synthetic DLLs.
func newEnv(t *testing.T) *env {
	t.Helper()
	base := t.TempDir()
	e := &env{t: t, base: base, root: filepath.Join(base, "pack"), from: filepath.Join(base, "from")}
	if err := os.MkdirAll(filepath.Join(e.root, filepath.FromSlash(runtimePath)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.from, 0o755); err != nil {
		t.Fatal(err)
	}
	m := manifest.New()
	m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "windows", Arch: "amd64", Backend: "cpu", Path: runtimePath})
	if err := manifest.Save(e.root, m); err != nil {
		t.Fatal(err)
	}
	for i, name := range RequiredDLLs {
		e.write(e.from, name, fakeDLL(byte('a'+i), 20<<10))
	}
	return e
}

func (e *env) write(dir, name string, data []byte) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) opts() Options { return Options{Root: e.root, From: e.from} }

func (e *env) dest(name string) string {
	return filepath.Join(e.root, filepath.FromSlash(runtimePath), name)
}

func (e *env) readDest(name string) []byte {
	e.t.Helper()
	b, err := os.ReadFile(e.dest(name))
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

// snapshot lists every file and folder under base with file contents.
func (e *env) snapshot() []string {
	e.t.Helper()
	var out []string
	err := filepath.WalkDir(e.base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(e.base, p)
		if rel == "." {
			return nil
		}
		line := filepath.ToSlash(rel)
		if d.IsDir() {
			line += "/"
		} else {
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			line += "=" + string(b)
		}
		out = append(out, line)
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func (e *env) assertSame(before []string) {
	e.t.Helper()
	if after := e.snapshot(); !reflect.DeepEqual(before, after) {
		e.t.Fatalf("the pack changed after a failed Add\nbefore: %.400q\nafter:  %.400q", before, after)
	}
}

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

func TestAddHappyPath(t *testing.T) {
	e := newEnv(t)
	manifestBefore, err := os.ReadFile(filepath.Join(e.root, manifest.FileName))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Add(e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if res.Folder != runtimePath {
		t.Fatalf("Folder = %q, want %q", res.Folder, runtimePath)
	}
	if !reflect.DeepEqual(res.Copied, RequiredDLLs) || len(res.Kept) != 0 {
		t.Fatalf("Copied = %v, Kept = %v", res.Copied, res.Kept)
	}
	for i, name := range RequiredDLLs {
		if !bytes.Equal(e.readDest(name), fakeDLL(byte('a'+i), 20<<10)) {
			t.Fatalf("%s was not copied correctly", name)
		}
	}
	manifestAfter, err := os.ReadFile(filepath.Join(e.root, manifest.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(manifestBefore, manifestAfter) {
		t.Fatal("pack.json changed")
	}
	entries, err := os.ReadDir(filepath.Join(e.root, filepath.FromSlash(runtimePath)))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(RequiredDLLs) {
		t.Fatalf("stray files in the runtime folder: %v", entries)
	}
}

func TestAddWritesNotice(t *testing.T) {
	e := newEnv(t)
	if _, err := Add(e.opts()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.root, "licenses", "vcruntime-NOTICE.txt"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range append([]string{"Microsoft", "own license", "redistribution terms", "machine that built this pack"}, RequiredDLLs...) {
		if !strings.Contains(text, want) {
			t.Fatalf("the notice does not mention %q:\n%s", want, text)
		}
	}
	for _, r := range text {
		if r > 126 || (r < 32 && r != '\n') {
			t.Fatalf("the notice has a non-ASCII or control character %q", r)
		}
	}
}

func TestAddKeepsExistingLicensesFolder(t *testing.T) {
	e := newEnv(t)
	lic := filepath.Join(e.root, "licenses")
	if err := os.Mkdir(lic, 0o755); err != nil {
		t.Fatal(err)
	}
	e.write(lic, "llama.cpp-LICENSE.txt", []byte("MIT"))
	if _, err := Add(e.opts()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(lic, "llama.cpp-LICENSE.txt")); err != nil || string(b) != "MIT" {
		t.Fatalf("an existing license file was disturbed: %q %v", b, err)
	}
}

func TestAddKeptVersusCopied(t *testing.T) {
	e := newEnv(t)
	if _, err := Add(e.opts()); err != nil {
		t.Fatal(err)
	}

	// A second run finds everything identical.
	res, err := Add(e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Kept, RequiredDLLs) || len(res.Copied) != 0 {
		t.Fatalf("second run: Copied = %v, Kept = %v", res.Copied, res.Kept)
	}

	// One file with different content is replaced, the others are kept.
	e.write(filepath.Join(e.root, filepath.FromSlash(runtimePath)), "msvcp140.dll", fakeDLL('z', 20<<10))
	res, err = Add(e.opts())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Copied, []string{"msvcp140.dll"}) || !reflect.DeepEqual(res.Kept, []string{"vcruntime140.dll", "vcruntime140_1.dll"}) {
		t.Fatalf("third run: Copied = %v, Kept = %v", res.Copied, res.Kept)
	}
	if !bytes.Equal(e.readDest("msvcp140.dll"), fakeDLL('c', 20<<10)) {
		t.Fatal("the different file was not replaced")
	}
}

func TestAddSizeBoundaries(t *testing.T) {
	e := newEnv(t)
	e.write(e.from, "vcruntime140.dll", fakeDLL('a', minDLLBytes))
	big := filepath.Join(e.from, "msvcp140.dll")
	if err := os.WriteFile(big, fakeDLL('b', maxDLLBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, maxDLLBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(e.opts()); err != nil {
		t.Fatalf("files exactly at the size limits must be accepted: %v", err)
	}
}

func TestAddRejectsBadSourceFiles(t *testing.T) {
	tooBig := func(e *env, name string) {
		p := filepath.Join(e.from, name)
		if err := os.WriteFile(p, []byte("MZ"), 0o644); err != nil {
			e.t.Fatal(err)
		}
		if err := os.Truncate(p, maxDLLBytes+1); err != nil {
			e.t.Fatal(err)
		}
	}
	cases := []struct {
		name   string
		mutate func(e *env)
		wants  []string
	}{
		{"missing", func(e *env) { os.Remove(filepath.Join(e.from, "vcruntime140_1.dll")) }, []string{"vcruntime140_1.dll", "was not found"}},
		{"too small", func(e *env) { e.write(e.from, "msvcp140.dll", fakeDLL('x', minDLLBytes-1)) }, []string{"msvcp140.dll", "too small"}},
		{"empty", func(e *env) { e.write(e.from, "msvcp140.dll", nil) }, []string{"msvcp140.dll", "too small"}},
		{"not MZ", func(e *env) {
			b := fakeDLL('x', 20<<10)
			copy(b, "PK")
			e.write(e.from, "vcruntime140.dll", b)
		}, []string{"vcruntime140.dll", "MZ"}},
		{"directory", func(e *env) {
			p := filepath.Join(e.from, "vcruntime140.dll")
			os.Remove(p)
			if err := os.Mkdir(p, 0o755); err != nil {
				e.t.Fatal(err)
			}
		}, []string{"vcruntime140.dll", "not a regular file"}},
		{"huge", func(e *env) { tooBig(e, "msvcp140.dll") }, []string{"msvcp140.dll", "too big"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			c.mutate(e)
			before := e.snapshot()
			_, err := Add(e.opts())
			mustFail(t, err, append(c.wants, e.from)...)
			if strings.Contains(err.Error(), "Redistributable") {
				t.Fatalf("the Redistributable hint belongs to the system folder only: %v", err)
			}
			e.assertSame(before)
		})
	}
}

func TestAddRefusesSymlinkedSourceFile(t *testing.T) {
	e := newEnv(t)
	real := filepath.Join(e.base, "elsewhere.dll")
	if err := os.WriteFile(real, fakeDLL('q', 20<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.from, "msvcp140.dll")
	os.Remove(link)
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	_, err := Add(e.opts())
	mustFail(t, err, "msvcp140.dll", "not a regular file")
}

func TestAddSystemFolderErrorsGiveAdvice(t *testing.T) {
	e := newEnv(t)
	os.Remove(filepath.Join(e.from, "msvcp140.dll"))
	o := Options{Root: e.root, SystemDir: func() string { return e.from }}
	_, err := Add(o)
	mustFail(t, err, "msvcp140.dll", e.from, "Visual C++ Redistributable", "THIS PC", "--from")

	o.SystemDir = func() string { return filepath.Join(e.base, "no-such-folder") }
	_, err = Add(o)
	mustFail(t, err, "does not exist", "Redistributable", "--from")
}

func TestAddUsesInjectedSystemDir(t *testing.T) {
	e := newEnv(t)
	res, err := Add(Options{Root: e.root, SystemDir: func() string { return e.from }})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Copied, RequiredDLLs) {
		t.Fatalf("Copied = %v", res.Copied)
	}
}

func TestAddFromWinsOverSystemDir(t *testing.T) {
	e := newEnv(t)
	called := false
	o := e.opts()
	o.SystemDir = func() string { called = true; return filepath.Join(e.base, "other") }
	if _, err := Add(o); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("SystemDir was consulted although From was set")
	}
}

func TestAddSystemRootUnset(t *testing.T) {
	e := newEnv(t)
	t.Setenv("SystemRoot", "")
	before := e.snapshot()
	_, err := Add(Options{Root: e.root})
	mustFail(t, err, "SystemRoot", "--from")
	e.assertSame(before)
}

func TestDefaultSystemDir(t *testing.T) {
	t.Setenv("SystemRoot", "")
	if got := defaultSystemDir(); got != "" {
		t.Fatalf("defaultSystemDir() = %q with SystemRoot unset", got)
	}
	root := filepath.Join("some", "windows")
	t.Setenv("SystemRoot", root)
	if got, want := defaultSystemDir(), filepath.Join(root, "System32"); got != want {
		t.Fatalf("defaultSystemDir() = %q, want %q", got, want)
	}
}

func TestAddRuntimeMissingInManifest(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name          string
		arch, backend string
		wants         []string
	}{
		{"other backend", "", "vulkan", []string{"windows/amd64/vulkan", "add-runtime"}},
		{"other arch", "arm64", "", []string{"windows/arm64/cpu", "add-runtime"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := e.opts()
			o.Arch, o.Backend = c.arch, c.backend
			_, err := Add(o)
			mustFail(t, err, c.wants...)
		})
	}
}

func TestAddRuntimeFolderMissingOnDisk(t *testing.T) {
	e := newEnv(t)
	if err := os.RemoveAll(filepath.Join(e.root, "bin")); err != nil {
		t.Fatal(err)
	}
	_, err := Add(e.opts())
	mustFail(t, err, runtimePath, "does not exist", "add-runtime")
}

func TestAddValidatesOptions(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name  string
		edit  func(o *Options)
		wants []string
	}{
		{"empty root", func(o *Options) { o.Root = "" }, []string{"pack folder"}},
		{"blank root", func(o *Options) { o.Root = "  " }, []string{"pack folder"}},
		{"missing root", func(o *Options) { o.Root = filepath.Join(e.base, "nope") }, []string{"does not exist"}},
		{"root without manifest", func(o *Options) { o.Root = e.from }, []string{"not an initialised pack"}},
		{"bad backend", func(o *Options) { o.Backend = "metal" }, []string{"backend", "cpu, cuda or vulkan"}},
		{"bad arch", func(o *Options) { o.Arch = "x86" }, []string{"arch", "amd64 or arm64"}},
		{"backend with path", func(o *Options) { o.Backend = "../cpu" }, []string{"backend"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := e.opts()
			c.edit(&o)
			_, err := Add(o)
			mustFail(t, err, c.wants...)
		})
	}
}

func TestAddDefaultsAreCPUAndAmd64(t *testing.T) {
	e := newEnv(t)
	o := e.opts()
	o.Backend, o.Arch = "", ""
	if _, err := Add(o); err != nil {
		t.Fatal(err)
	}
	o.Backend, o.Arch = "cpu", "amd64"
	res, err := Add(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Kept) != len(RequiredDLLs) {
		t.Fatalf("explicit cpu/amd64 should match the defaults: %+v", res)
	}
}

func TestAddOtherBackendFolder(t *testing.T) {
	e := newEnv(t)
	m := e.loadManifest()
	m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "windows", Arch: "arm64", Backend: "vulkan", Path: "bin/windows/vulkan/build/bin"})
	if err := manifest.Save(e.root, m); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.root, "bin", "windows", "vulkan", "build", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.write(e.from, "vcruntime140.dll", fakeDLLFor(0xAA64, 'x', 20<<10))
	e.write(e.from, "msvcp140.dll", fakeDLLFor(0xAA64, 'y', 20<<10))
	o := e.opts()
	o.Arch, o.Backend = "arm64", "vulkan"
	res, err := Add(o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Folder != "bin/windows/vulkan/build/bin" {
		t.Fatalf("Folder = %q", res.Folder)
	}
	if _, err := os.Stat(filepath.Join(dir, "msvcp140.dll")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.dest("msvcp140.dll")); err == nil {
		t.Fatal("the cpu runtime folder was touched")
	}
}

func (e *env) loadManifest() *manifest.Manifest {
	e.t.Helper()
	m, err := manifest.Load(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func TestResolveFolderRefusesEscapes(t *testing.T) {
	e := newEnv(t)
	for _, rel := range []string{"", "../outside", "bin/../../outside", "/abs/path", `bin\windows\cpu`, "C:/x", "bin//windows"} {
		if _, err := resolveFolder(e.root, rel); err == nil {
			t.Errorf("resolveFolder(%q) accepted an unsafe path", rel)
		}
	}
	got, err := resolveFolder(e.root, runtimePath)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(e.root, "bin", "windows", "cpu"); got != want {
		t.Fatalf("resolveFolder = %q, want %q", got, want)
	}
}

func TestAddRefusesSymlinkedRuntimeFolder(t *testing.T) {
	e := newEnv(t)
	outside := filepath.Join(e.base, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "windows", "cpu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(e.root, "bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(e.root, "bin")); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	_, err := Add(e.opts())
	mustFail(t, err, "plain folder")
	var found []string
	filepath.WalkDir(outside, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("wrote through a symlink: %v", found)
	}
}

func TestAddRefusesExistingDestinationThatIsNotAFile(t *testing.T) {
	e := newEnv(t)
	if err := os.Mkdir(e.dest("vcruntime140_1.dll"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := e.snapshot()
	_, err := Add(e.opts())
	mustFail(t, err, "vcruntime140_1.dll", "not a regular file")
	e.assertSame(before)
}

func TestAddRefusesLicensesThatIsAFile(t *testing.T) {
	e := newEnv(t)
	e.write(e.root, "licenses", []byte("not a folder"))
	before := e.snapshot()
	_, err := Add(e.opts())
	mustFail(t, err, "licenses", "plain folder")
	e.assertSame(before)
}

func TestAddRefusesNoticeThatIsAFolder(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.root, "licenses", "vcruntime-NOTICE.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := e.snapshot()
	_, err := Add(e.opts())
	mustFail(t, err, "vcruntime-NOTICE.txt", "not a regular file")
	e.assertSame(before)
}

// failRenameAt makes the n-th rename (counting from 1) fail once.
func failRenameAt(t *testing.T, n int) {
	t.Helper()
	orig := renameFile
	calls := 0
	renameFile = func(from, to string) error {
		calls++
		if calls == n {
			return fs.ErrPermission
		}
		return orig(from, to)
	}
	t.Cleanup(func() { renameFile = orig })
}

func TestAddRollbackLeavesNoStrayFiles(t *testing.T) {
	// Which rename fails: 1-3 are the DLLs, 4 is the notice.
	for n := 1; n <= 4; n++ {
		t.Run(string(rune('0'+n)), func(t *testing.T) {
			e := newEnv(t)
			before := e.snapshot()
			failRenameAt(t, n)
			res, err := Add(e.opts())
			mustFail(t, err)
			if n <= 3 {
				mustFail(t, err, RequiredDLLs[n-1], "try again")
			}
			if !reflect.DeepEqual(res, Result{}) {
				t.Fatalf("a failed Add returned %+v", res)
			}
			e.assertSame(before)
		})
	}
}

func TestAddRollbackRestoresReplacedFiles(t *testing.T) {
	e := newEnv(t)
	old1 := fakeDLL('o', 15<<10)
	old2 := fakeDLL('p', 15<<10)
	dir := filepath.Join(e.root, filepath.FromSlash(runtimePath))
	e.write(dir, "vcruntime140.dll", old1)
	e.write(dir, "vcruntime140_1.dll", old2)
	lic := filepath.Join(e.root, "licenses")
	if err := os.Mkdir(lic, 0o755); err != nil {
		t.Fatal(err)
	}
	e.write(lic, "vcruntime-NOTICE.txt", []byte("my own old notice"))
	before := e.snapshot()

	failRenameAt(t, 4) // the notice, after both DLLs were replaced
	_, err := Add(e.opts())
	mustFail(t, err, "vcruntime-NOTICE.txt")
	e.assertSame(before)
	if !bytes.Equal(e.readDest("vcruntime140.dll"), old1) || !bytes.Equal(e.readDest("vcruntime140_1.dll"), old2) {
		t.Fatal("the replaced DLLs were not restored")
	}
}

func TestAddReplacesOldNotice(t *testing.T) {
	e := newEnv(t)
	lic := filepath.Join(e.root, "licenses")
	if err := os.Mkdir(lic, 0o755); err != nil {
		t.Fatal(err)
	}
	e.write(lic, "vcruntime-NOTICE.txt", []byte("old"))
	if _, err := Add(e.opts()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(lic, "vcruntime-NOTICE.txt"))
	if err != nil || string(b) != noticeText {
		t.Fatalf("the notice was not refreshed: %q %v", b, err)
	}
}

func TestAddLeavesSourceUntouched(t *testing.T) {
	e := newEnv(t)
	var before []string
	for _, name := range RequiredDLLs {
		b, err := os.ReadFile(filepath.Join(e.from, name))
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, string(b))
	}
	if _, err := Add(e.opts()); err != nil {
		t.Fatal(err)
	}
	for i, name := range RequiredDLLs {
		b, err := os.ReadFile(filepath.Join(e.from, name))
		if err != nil || string(b) != before[i] {
			t.Fatalf("%s in the source folder changed", name)
		}
	}
}

func TestRequiredDLLs(t *testing.T) {
	want := []string{"vcruntime140.dll", "vcruntime140_1.dll", "msvcp140.dll"}
	if !reflect.DeepEqual(RequiredDLLs, want) {
		t.Fatalf("RequiredDLLs = %v", RequiredDLLs)
	}
}

func TestRequiredFor(t *testing.T) {
	if !reflect.DeepEqual(RequiredFor("amd64"), RequiredDLLs) {
		t.Errorf("amd64: %v", RequiredFor("amd64"))
	}
	if want := []string{"vcruntime140.dll", "msvcp140.dll"}; !reflect.DeepEqual(RequiredFor("arm64"), want) {
		t.Errorf("arm64: %v", RequiredFor("arm64"))
	}
}

// newArm64Env is newEnv for a windows/arm64/cpu runtime whose source folder
// holds arm64 vcruntime140.dll and msvcp140.dll and an x64 vcruntime140_1.dll,
// as Windows on ARM does.
func newArm64Env(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	m := manifest.New()
	m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "windows", Arch: "arm64", Backend: "cpu", Path: runtimePath})
	if err := manifest.Save(e.root, m); err != nil {
		t.Fatal(err)
	}
	e.write(e.from, "vcruntime140.dll", fakeDLLFor(0xAA64, 'x', 20<<10))
	e.write(e.from, "msvcp140.dll", fakeDLLFor(0xAA64, 'y', 20<<10))
	return e
}

func TestAddArm64SkipsVcruntime1401(t *testing.T) {
	e := newArm64Env(t)
	o := e.opts()
	o.Arch = "arm64"
	res, err := Add(o)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Copied, []string{"vcruntime140.dll", "msvcp140.dll"}) {
		t.Errorf("copied %v", res.Copied)
	}
	if _, err := os.Stat(e.dest("vcruntime140_1.dll")); err == nil {
		t.Error("vcruntime140_1.dll must not be copied for arm64")
	}
	// It is not even needed in the source folder.
	os.Remove(filepath.Join(e.from, "vcruntime140_1.dll"))
	if _, err := Add(o); err != nil {
		t.Fatal(err)
	}
}

func TestAddWrongArchRefused(t *testing.T) {
	// x64 files for an arm64 runtime.
	e := newEnv(t)
	m := manifest.New()
	m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "windows", Arch: "arm64", Backend: "cpu", Path: runtimePath})
	if err := manifest.Save(e.root, m); err != nil {
		t.Fatal(err)
	}
	before := e.snapshot()
	o := e.opts()
	o.Arch = "arm64"
	_, err := Add(o)
	mustFail(t, err, "vcruntime140.dll is for amd64", "windows/arm64", "--from")
	if !errors.Is(err, ErrWrongArch) {
		t.Errorf("not ErrWrongArch: %v", err)
	}
	e.assertSame(before)

	// From the system folder: the message says it is this PC's.
	o = Options{Root: e.root, Arch: "arm64", SystemDir: func() string { return e.from }}
	_, err = Add(o)
	mustFail(t, err, "THIS PC", "--from")
	e.assertSame(before)

	// One arm64 file among x64 ones, and arm64 files for an amd64 runtime.
	e2 := newArm64Env(t)
	e2.write(e2.from, "msvcp140.dll", fakeDLLFor(0x8664, 'y', 20<<10))
	before = e2.snapshot()
	o = e2.opts()
	o.Arch = "arm64"
	_, err = Add(o)
	mustFail(t, err, "msvcp140.dll is for amd64")
	e2.assertSame(before)

	e3 := newEnv(t)
	e3.write(e3.from, "vcruntime140_1.dll", fakeDLLFor(0xAA64, 'z', 20<<10))
	before = e3.snapshot()
	_, err = Add(e3.opts())
	mustFail(t, err, "vcruntime140_1.dll is for arm64", "windows/amd64")
	e3.assertSame(before)
}

func TestAmd64StillNeedsAllThree(t *testing.T) {
	e := newEnv(t)
	os.Remove(filepath.Join(e.from, "vcruntime140_1.dll"))
	_, err := Add(e.opts())
	mustFail(t, err, "vcruntime140_1.dll", "was not found")
}

func TestCheckSource(t *testing.T) {
	e := newArm64Env(t)
	if err := CheckSource(e.from, nil, "arm64"); err != nil {
		t.Error(err)
	}
	err := CheckSource(e.from, nil, "amd64")
	if !errors.Is(err, ErrWrongArch) {
		t.Errorf("amd64 over arm64 files: %v", err)
	}
	if err := CheckSource("", func() string { return e.from }, "arm64"); err != nil {
		t.Error(err)
	}
}
