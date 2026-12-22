package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/vcruntime"
)

// fakeDLL returns bytes that pass the checks of vcruntime.Add: they start with
// "MZ" and are larger than its minimum size. tag makes the content differ.
func fakeDLL(tag string) []byte { return fakeDLLFor(0x8664, tag) }

// fakeDLLFor is fakeDLL with a minimal real PE header of the given machine type
// (0x8664 amd64, 0xAA64 arm64).
func fakeDLLFor(machine uint16, tag string) []byte {
	h := make([]byte, 0x58)
	copy(h, "MZ")
	h[0x3C] = 0x40
	copy(h[0x40:], "PE\x00\x00")
	h[0x44], h[0x45] = byte(machine), byte(machine>>8)
	return append(append(h, tag...), bytes.Repeat([]byte{0x90}, 20<<10)...)
}

// writeFakeDLLs writes the three runtime DLLs (amd64) into a new folder and returns it.
func writeFakeDLLs(t *testing.T, tag string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range vcruntime.RequiredDLLs {
		writeFile(t, filepath.Join(dir, name), fakeDLL(tag+name))
	}
	return dir
}

// writeFakeArm64DLLs writes what a Windows on ARM PC has: vcruntime140.dll and
// msvcp140.dll for arm64, and vcruntime140_1.dll for x64.
func writeFakeArm64DLLs(t *testing.T, tag string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range vcruntime.RequiredDLLs {
		m := uint16(0xAA64)
		if name == "vcruntime140_1.dll" {
			m = 0x8664
		}
		writeFile(t, filepath.Join(dir, name), fakeDLLFor(m, tag+name))
	}
	return dir
}

// newWindowsPack returns a pack with a windows/amd64/cpu runtime.
func newWindowsPack(t *testing.T) string {
	t.Helper()
	dir := newPack(t)
	archive := writeFile(t, filepath.Join(t.TempDir(), "llama.zip"), makeZip(t, map[string]string{
		"llama-server.exe": "not a real server", "LICENSE": "MIT",
	}))
	mustRun(t, "add-runtime", dir, "--archive", archive, "--backend", "cpu")
	return dir
}

func TestAddVCRuntime(t *testing.T) {
	dir := newWindowsPack(t)
	from := writeFakeDLLs(t, "v1")

	out, errs := mustRun(t, "add-vcruntime", dir, "--from", from)
	if errs != "" {
		t.Errorf("unexpected stderr: %q", errs)
	}
	rt, _ := loadManifest(t, dir).FindRuntime("windows", "amd64", "cpu")
	for _, name := range vcruntime.RequiredDLLs {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rt.Path), name))
		if err != nil || !bytes.Equal(got, fakeDLL("v1"+name)) {
			t.Errorf("%s was not copied next to llama-server.exe (%v)", name, err)
		}
		if !strings.Contains(out, name) {
			t.Errorf("the output does not name %s:\n%s", name, out)
		}
	}
	for _, want := range []string{rt.Path, "copied:", "Microsoft", "license terms", "licenses/vcruntime-NOTICE.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "kept") {
		t.Errorf("nothing was there before, so nothing was kept:\n%s", out)
	}
	if !fileExistsAt(t, dir, "licenses/vcruntime-NOTICE.txt") {
		t.Error("the Microsoft notice was not written")
	}
	mustRun(t, "verify", dir)

	// Again with the same files: everything is kept. With one changed file: only that one is copied.
	out, _ = mustRun(t, "add-vcruntime", dir, "--from", from)
	if !strings.Contains(out, "kept") || strings.Contains(out, "copied:") {
		t.Errorf("a second run with identical files should only keep them:\n%s", out)
	}
	writeFile(t, filepath.Join(from, "msvcp140.dll"), fakeDLL("v2"))
	out, _ = mustRun(t, "add-vcruntime", dir, "--from", from)
	if !strings.Contains(out, "copied: msvcp140.dll") || !strings.Contains(out, "kept") {
		t.Errorf("only the changed file should be copied:\n%s", out)
	}
}

func TestAddVCRuntimeBackendAndArch(t *testing.T) {
	dir := newPack(t)
	archive := writeFile(t, filepath.Join(t.TempDir(), "llama.zip"), makeZip(t, map[string]string{"llama-server.exe": "x", "LICENSE": "MIT"}))
	mustRun(t, "add-runtime", dir, "--archive", archive, "--backend", "vulkan", "--arch", "arm64")
	from := writeFakeArm64DLLs(t, "arm")

	// The default (cpu, amd64) has no runtime here.
	if code, _, errs := runCmd(t, "add-vcruntime", dir, "--from", from); code != 1 || !strings.Contains(errs, "windows/amd64/cpu") {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	out, _ := mustRun(t, "add-vcruntime", dir, "--from", from, "--backend", "vulkan", "--arch", "arm64")
	if !strings.Contains(out, "windows/arm64/vulkan") {
		t.Errorf("output: %q", out)
	}
	rt, _ := loadManifest(t, dir).FindRuntime("windows", "arm64", "vulkan")
	if fileExistsAt(t, dir, rt.Path+"/vcruntime140_1.dll") || !fileExistsAt(t, dir, rt.Path+"/vcruntime140.dll") || !fileExistsAt(t, dir, rt.Path+"/msvcp140.dll") {
		t.Errorf("arm64 must get vcruntime140.dll and msvcp140.dll only; output:\n%s", out)
	}
	mustRun(t, "verify", dir)

	// x64 files for the arm64 runtime are refused and nothing is left behind.
	code, _, errs := runCmd(t, "add-vcruntime", dir, "--from", writeFakeDLLs(t, "x64"), "--backend", "vulkan", "--arch", "arm64")
	if code != 1 || !strings.Contains(errs, "is for amd64 but the runtime is windows/arm64") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
}

func TestAddVCRuntimeWrongArchLeavesNothing(t *testing.T) {
	dir := newWindowsPack(t) // amd64
	code, _, errs := runCmd(t, "add-vcruntime", dir, "--from", writeFakeArm64DLLs(t, "arm"))
	if code != 1 || !strings.Contains(errs, "is for arm64 but the runtime is windows/amd64") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
	rt, _ := loadManifest(t, dir).FindRuntime("windows", "amd64", "cpu")
	if fileExistsAt(t, dir, rt.Path+"/vcruntime140.dll") || fileExistsAt(t, dir, "licenses/vcruntime-NOTICE.txt") {
		t.Error("something was copied although the architecture does not match")
	}
}

func TestAddVCRuntimeErrors(t *testing.T) {
	from := writeFakeDLLs(t, "v1")

	t.Run("runtime missing", func(t *testing.T) {
		dir := newPack(t)
		code, out, errs := runCmd(t, "add-vcruntime", dir, "--from", from)
		if code != 1 || !strings.Contains(errs, "no windows/amd64/cpu runtime") || !strings.Contains(errs, "add-runtime") {
			t.Errorf("exit %d, stderr %q", code, errs)
		}
		if strings.Contains(errs, "Usage:") {
			t.Errorf("a runtime error is not a usage error: %q", errs)
		}
		if out != "" {
			t.Errorf("stdout should stay empty: %q", out)
		}
		if _, err := os.Stat(filepath.Join(dir, "licenses", "vcruntime-NOTICE.txt")); err == nil {
			t.Error("the notice was written although nothing was copied")
		}
	})

	t.Run("not a pack", func(t *testing.T) {
		code, _, errs := runCmd(t, "add-vcruntime", t.TempDir(), "--from", from)
		if code != 1 || !strings.Contains(errs, "pack.json") {
			t.Errorf("exit %d, stderr %q", code, errs)
		}
	})

	t.Run("a DLL is missing", func(t *testing.T) {
		dir := newWindowsPack(t)
		partial := writeFakeDLLs(t, "v1")
		if err := os.Remove(filepath.Join(partial, "msvcp140.dll")); err != nil {
			t.Fatal(err)
		}
		code, _, errs := runCmd(t, "add-vcruntime", dir, "--from", partial)
		if code != 1 || !strings.Contains(errs, "msvcp140.dll") {
			t.Errorf("exit %d, stderr %q", code, errs)
		}
		rt, _ := loadManifest(t, dir).FindRuntime("windows", "amd64", "cpu")
		if fileExistsAt(t, dir, rt.Path+"/vcruntime140.dll") {
			t.Error("a DLL was copied although the set is incomplete")
		}
	})

	t.Run("the folder does not exist", func(t *testing.T) {
		dir := newWindowsPack(t)
		code, _, errs := runCmd(t, "add-vcruntime", dir, "--from", filepath.Join(t.TempDir(), "nowhere"))
		if code != 1 || !strings.Contains(errs, "does not exist") {
			t.Errorf("exit %d, stderr %q", code, errs)
		}
	})

	t.Run("a file that is not a program", func(t *testing.T) {
		dir := newWindowsPack(t)
		bad := writeFakeDLLs(t, "v1")
		writeFile(t, filepath.Join(bad, "vcruntime140.dll"), bytes.Repeat([]byte("x"), 20<<10))
		code, _, errs := runCmd(t, "add-vcruntime", dir, "--from", bad)
		if code != 1 || !strings.Contains(errs, "MZ") {
			t.Errorf("exit %d, stderr %q", code, errs)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		dir := newWindowsPack(t)
		var out, errb bytes.Buffer
		code := runContext(newCancelAfter(0), []string{"add-vcruntime", dir, "--from", from}, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "cancelled") {
			t.Errorf("exit %d, stderr %q", code, errb.String())
		}
	})
}

func TestUsageListsTheNewFeatures(t *testing.T) {
	for _, want := range []string{
		"llm-pack add-vcruntime", "--from", "--archive", "--extra-archive", "--zip", "--extra-zip",
		".zip", ".tar.gz", "data/tmp", "moves", "github.com/ggml-org/llama.cpp", "Microsoft",
	} {
		if !strings.Contains(usageText, want) {
			t.Errorf("the usage text lacks %q", want)
		}
	}
	if code, out, _ := runCmd(t, "add-vcruntime", "--help"); code != 0 || !strings.Contains(out, "add-vcruntime") {
		t.Errorf("add-vcruntime --help: exit %d, stdout %q", code, out)
	}
}

func TestTokenIsRejectedOnEveryCommand(t *testing.T) {
	const canary = "hf_FLAG_SECRET"
	dir := newPack(t)
	for _, cmd := range []string{"add-hf", "add-runtime", "add-vcruntime", "add-model"} {
		code, out, errs := runCmd(t, cmd, dir, "--token", canary)
		if code != 2 || !strings.Contains(errs, "HF_TOKEN") || strings.Contains(out+errs, canary) {
			t.Errorf("%s --token: exit %d, stderr %q", cmd, code, errs)
		}
	}
}
