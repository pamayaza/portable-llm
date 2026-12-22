package wizard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// Windows for Intel or AMD PCs and Windows on ARM can be chosen together: the
// plan has no error, notes the shared launcher and the untested ARM runtime,
// and builds one pack that holds both, in separate folders, with one llm-run.exe.
func TestBuildWindowsX64AndARMTogether(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"windows", "amd64"})
	h.putLauncher(system{"windows", "arm64"})
	req := h.request()
	req.Targets = []string{"windows-amd64-cpu", "windows-arm64-cpu"}
	req.VCRuntime = false

	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("the plan for x64 plus ARM was refused: %v", p.Errors)
	}
	if !containsAny(p.Warnings, "not been tested on a real ARM PC") {
		t.Errorf("warnings = %q, want the untested-ARM note", p.Warnings)
	}
	if !containsStep(p, "Download and add the runtime: Windows on ARM, ARM PC, such as Snapdragon (CPU)") {
		t.Errorf("steps = %+v", p.Steps)
	}

	v := h.waitJob(h.startBuild(req))
	if v.State != stateDone || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	m, err := manifest.Load(h.packPath())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, rt := range m.Runtimes {
		got[rt.Arch] = rt.Path
	}
	if got["amd64"] != "bin/windows/cpu" || got["arm64"] != "bin/windows-arm64/cpu" || len(m.Runtimes) != 2 {
		t.Errorf("runtimes = %+v", m.Runtimes)
	}
	for _, folder := range []string{"bin/windows/cpu", "bin/windows-arm64/cpu"} {
		if !exists(filepath.Join(h.packPath(), filepath.FromSlash(folder), "llama-server.exe")) {
			t.Errorf("%s has no llama-server.exe", folder)
		}
	}
	// One launcher, the x64 one: Windows on ARM runs it under emulation.
	b, err := os.ReadFile(filepath.Join(h.packPath(), "llm-run.exe"))
	if err != nil || string(b) != "launcher for windows-amd64" {
		t.Errorf("llm-run.exe = %q (%v)", b, err)
	}
	// The pack stays a format 1 pack, readable by programs that know no ARM folder.
	if m.FormatVersion != 1 {
		t.Errorf("format_version = %d", m.FormatVersion)
	}
}

// Adding Windows on ARM to a pack that holds only x64 keeps what is there:
// the x64 runtime, its folder and the launcher stay as they were.
func TestBuildAddsARMToAnX64PackUnchanged(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"windows", "amd64"})
	h.putLauncher(system{"windows", "arm64"})
	req := h.request()
	req.VCRuntime = false
	req.Targets = []string{"windows-amd64-cpu"}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("first build = %+v", v)
	}
	before, err := os.ReadFile(filepath.Join(h.packPath(), "llm-run.exe"))
	if err != nil {
		t.Fatal(err)
	}

	req.Reuse = true
	req.Targets = []string{"windows-amd64-cpu", "windows-arm64-cpu"}
	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("the plan for x64 plus ARM was refused: %v", p.Errors)
	}
	if !containsStep(p, "Download and add the runtime: Windows, Intel or AMD PC (CPU) (already in the pack)") {
		t.Errorf("the x64 runtime was planned again: %+v", p.Steps)
	}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("second build = %+v", v)
	}
	m, err := manifest.Load(h.packPath())
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, rt := range m.Runtimes {
		paths = append(paths, rt.Arch+"="+rt.Path)
	}
	if strings.Join(paths, " ") != "amd64=bin/windows/cpu arm64=bin/windows-arm64/cpu" {
		t.Errorf("runtimes = %v", paths)
	}
	after, _ := os.ReadFile(filepath.Join(h.packPath(), "llm-run.exe"))
	if string(after) != string(before) {
		t.Errorf("llm-run.exe changed: %q -> %q", before, after)
	}
}
