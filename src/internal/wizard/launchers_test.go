package wizard

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

var linuxSel, _ = selectorFor("linux")
var macosSel, _ = selectorFor("macos")

func TestLauncherFilesNames(t *testing.T) {
	names := func(systems ...system) string {
		var out []string
		for _, lf := range launcherFiles(systems) {
			out = append(out, lf.name)
		}
		return strings.Join(out, ",")
	}
	for _, tc := range []struct {
		name    string
		systems []system
		want    string
	}{
		{"one Linux processor keeps llm-run", []system{{"linux", "amd64"}}, "llm-run"},
		{"one Linux ARM processor keeps llm-run", []system{{"linux", "arm64"}}, "llm-run"},
		{"both Linux processors", []system{{"linux", "amd64"}, {"linux", "arm64"}}, "llm-run-linux-amd64,llm-run-linux-arm64"},
		{"both Linux processors plus other systems", []system{{"windows", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}, {"macos", "arm64"}}, "llm-run.exe,llm-run-linux-amd64,llm-run-linux-arm64,llm-run-macos"},
		{"both Macs", []system{{"macos", "amd64"}, {"macos", "arm64"}}, "llm-run-macos-amd64,llm-run-macos-arm64"},
		{"one Mac keeps llm-run-macos", []system{{"macos", "arm64"}}, "llm-run-macos"},
	} {
		if got := names(tc.systems...); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// elfHeader returns the first bytes of an ELF file for the given machine.
func elfHeader(arch string) []byte {
	h := make([]byte, 64)
	copy(h, "\x7fELF")
	if arch == "arm64" {
		h[18], h[19] = 0xB7, 0
	} else {
		h[18], h[19] = 0x3E, 0
	}
	return h
}

// machoHeader returns the first bytes of a 64-bit little-endian Mach-O file.
func machoHeader(arch string) []byte {
	h := make([]byte, 64)
	copy(h, []byte{0xCF, 0xFA, 0xED, 0xFE})
	if arch == "arm64" {
		h[4], h[5], h[6], h[7] = 0x0C, 0, 0, 0x01
	} else {
		h[4], h[5], h[6], h[7] = 0x07, 0, 0, 0x01
	}
	return h
}

func TestElfArch(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"amd":    {elfHeader("amd64"), "amd64"},
		"arm":    {elfHeader("arm64"), "arm64"},
		"macAmd": {machoHeader("amd64"), "amd64"},
		"macArm": {machoHeader("arm64"), "arm64"},
		"fat":    {append([]byte{0xCA, 0xFE, 0xBA, 0xBE}, make([]byte, 60)...), ""},
		"script": {[]byte("#!/bin/sh\necho hi\n"), ""},
		"short":  {[]byte("\x7fELF"), ""},
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, tc.data, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := programArch(p); got != tc.want {
			t.Errorf("%s: programArch = %q, want %q", name, got, tc.want)
		}
	}
	if got := programArch(filepath.Join(dir, "missing")); got != "" {
		t.Errorf("missing file: %q", got)
	}
}

// An earlier single-processor llm-run is kept under its own name when the
// selector script takes over "llm-run".
func TestInstallLinuxSelectorKeepsTheOldProgram(t *testing.T) {
	dir := t.TempDir()
	old := elfHeader("amd64")
	if err := os.WriteFile(filepath.Join(dir, "llm-run"), old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installSelector(dir, linuxSel); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(filepath.Join(dir, "llm-run-linux-amd64"))
	if err != nil || string(kept) != string(old) {
		t.Errorf("the old program was not kept: %v", err)
	}
	script, _ := os.ReadFile(filepath.Join(dir, "llm-run"))
	if !strings.HasPrefix(string(script), "#!/bin/sh") || !strings.Contains(string(script), selectorMarker) {
		t.Errorf("llm-run is not the selector script: %q", script)
	}
	// Running it again is harmless: the script is not taken for a program.
	if err := installSelector(dir, linuxSel); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("files after installing twice: %d, want 2", len(entries))
	}
}

// runSelector runs the selector script of a system with fake uname and sysctl
// that report the given machine, over fake programs that print who they are.
func runSelector(t *testing.T, sel archPicker, uname string, appleChip, executable bool) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on this system")
	}
	dir := t.TempDir()
	if err := installSelector(dir, sel); err != nil {
		t.Fatal(err)
	}
	mode := os.FileMode(0o755)
	if !executable {
		mode = 0o644
	}
	for _, arch := range []string{"amd64", "arm64"} {
		prog := "#!/bin/sh\necho \"program " + arch + " $*\"\n"
		if err := os.WriteFile(filepath.Join(dir, sel.prefix+arch), []byte(prog), mode); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	chip := "0"
	if appleChip {
		chip = "1"
	}
	for name, body := range map[string]string{"uname": "echo " + uname, "sysctl": "echo " + chip} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(sh, filepath.Join(dir, sel.script), "--list")
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("selector failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestSelectorPicksTheProgramOfTheProcessor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the scripts run on Linux and macOS")
	}
	for machine, want := range map[string]string{"x86_64": "program amd64 --list", "aarch64": "program arm64 --list"} {
		if got := runSelector(t, linuxSel, machine, false, true); got != want {
			t.Errorf("linux, uname -m = %s: got %q, want %q", machine, got, want)
		}
	}
	// macOS: an Apple chip is told by sysctl even when uname says x86_64 (a translated shell).
	for name, tc := range map[string]struct {
		uname string
		chip  bool
		want  string
	}{
		"Intel Mac":                    {"x86_64", false, "program amd64 --list"},
		"Apple chip":                   {"arm64", true, "program arm64 --list"},
		"Apple chip, translated shell": {"x86_64", true, "program arm64 --list"},
	} {
		if got := runSelector(t, macosSel, tc.uname, tc.chip, true); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

// A stick that cannot mark files executable (exFAT) still starts: the script
// runs a copy of the program from a temporary folder and tells it where the pack is.
func TestSelectorWithoutTheExecuteBit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes mean nothing on Windows")
	}
	for _, sel := range pickers {
		got := runSelector(t, sel, "aarch64", true, false)
		if !strings.HasPrefix(got, "program arm64 --pack ") || !strings.HasSuffix(got, " --list") {
			t.Errorf("%s: got %q", sel.os, got)
		}
	}
}

func TestSelectorRefusesAnUnknownProcessor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the scripts run on Linux and macOS")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on this system")
	}
	for _, sel := range pickers {
		dir, bin := t.TempDir(), t.TempDir()
		if err := installSelector(dir, sel); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(bin, "uname"), []byte("#!/bin/sh\necho riscv64\n"), 0o755)
		os.WriteFile(filepath.Join(bin, "sysctl"), []byte("#!/bin/sh\necho 0\n"), 0o755)
		cmd := exec.Command(sh, filepath.Join(dir, sel.script))
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "not supported") {
			t.Errorf("%s: err = %v, output %q", sel.os, err, out)
		}
	}
}

// A pack with Linux runtimes for both processors builds with the selector script.
func TestBuildLinuxX64AndARMTogether(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"linux", "amd64"})
	h.putLauncher(system{"linux", "arm64"})
	req := h.request()
	req.VCRuntime = false
	req.Targets = []string{"linux-amd64-cpu", "linux-arm64-cpu"}
	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if !containsAny(p.Warnings, "sh llm-run") || !containsAny(p.Warnings, "not been tested on a real ARM PC") {
		t.Errorf("warnings = %q", p.Warnings)
	}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	m, err := manifest.Load(h.packPath())
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, rt := range m.Runtimes {
		paths[rt.Arch] = rt.Path
	}
	if !strings.HasPrefix(paths["amd64"], "bin/linux/cpu") || !strings.HasPrefix(paths["arm64"], "bin/linux-arm64/cpu") {
		t.Errorf("runtime paths = %v", paths)
	}
	for name, want := range map[string]string{"llm-run-linux-amd64": "launcher for linux-amd64", "llm-run-linux-arm64": "launcher for linux-arm64"} {
		b, err := os.ReadFile(filepath.Join(h.packPath(), name))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q (%v)", name, b, err)
		}
	}
	script, err := os.ReadFile(filepath.Join(h.packPath(), "llm-run"))
	if err != nil || !strings.Contains(string(script), selectorMarker) {
		t.Errorf("llm-run is not the selector: %q (%v)", script, err)
	}
}

// Adding Linux ARM to a pack that holds only the x64 program keeps that program
// (even when the wizard has no copy of it any more) and puts the selector over "llm-run".
func TestBuildAddsLinuxARMToAnX64PackKeepingItsProgram(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	x64 := h.putLauncher(system{"linux", "amd64"})
	h.putLauncher(system{"linux", "arm64"})
	if err := os.WriteFile(x64, elfHeader("amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := h.request()
	req.VCRuntime = false
	req.Targets = []string{"linux-amd64-cpu"}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("first build = %+v", v)
	}
	if err := os.Remove(x64); err != nil { // the wizard has no x64 program for the second build
		t.Fatal(err)
	}
	req.Reuse = true
	req.Targets = []string{"linux-arm64-cpu"}
	if p := h.plan(req); len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("second build = %+v", v)
	}
	kept, err := os.ReadFile(filepath.Join(h.packPath(), "llm-run-linux-amd64"))
	if err != nil || string(kept) != string(elfHeader("amd64")) {
		t.Errorf("the x64 program was lost: %v", err)
	}
	script, _ := os.ReadFile(filepath.Join(h.packPath(), "llm-run"))
	if !strings.Contains(string(script), selectorMarker) {
		t.Errorf("llm-run = %q", script)
	}
}

// A pack with macOS runtimes for both chips builds with the selector script
// and one program per chip; the runtimes sit in their own folders.
func TestBuildMacOSIntelAndAppleChipTogether(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"macos", "amd64"})
	h.putLauncher(system{"macos", "arm64"})
	req := h.request()
	req.VCRuntime = false
	req.Targets = []string{"macos-amd64-cpu", "macos-arm64-cpu"}
	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if !containsAny(p.Warnings, "sh llm-run-macos") || !containsAny(p.Warnings, "Neither version has been tried on a real Mac") {
		t.Errorf("warnings = %q", p.Warnings)
	}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone || v.Result == nil {
		t.Fatalf("job = %+v", v)
	}
	m, err := manifest.Load(h.packPath())
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, rt := range m.Runtimes {
		paths[rt.Arch] = rt.Path
	}
	if !strings.HasPrefix(paths["amd64"], "bin/macos/cpu") || !strings.HasPrefix(paths["arm64"], "bin/macos-arm64/cpu") {
		t.Errorf("runtime paths = %v", paths)
	}
	for name, want := range map[string]string{"llm-run-macos-amd64": "launcher for darwin-amd64", "llm-run-macos-arm64": "launcher for darwin-arm64"} {
		b, err := os.ReadFile(filepath.Join(h.packPath(), name))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q (%v)", name, b, err)
		}
	}
	script, err := os.ReadFile(filepath.Join(h.packPath(), "llm-run-macos"))
	if err != nil || !strings.Contains(string(script), selectorMarker) || !strings.Contains(string(script), "hw.optional.arm64") {
		t.Errorf("llm-run-macos is not the selector: %q (%v)", script, err)
	}
}

// A pack with only the Apple-chip program keeps it when the Intel one is added.
func TestBuildAddsMacOSIntelToAnAppleChipPackKeepingItsProgram(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"macos", "amd64"})
	arm := h.putLauncher(system{"macos", "arm64"})
	if err := os.WriteFile(arm, machoHeader("arm64"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := h.request()
	req.VCRuntime = false
	req.Targets = []string{"macos-arm64-cpu"}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("first build = %+v", v)
	}
	if err := os.Remove(arm); err != nil {
		t.Fatal(err)
	}
	req.Reuse = true
	req.Targets = []string{"macos-amd64-cpu"}
	if p := h.plan(req); len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("second build = %+v", v)
	}
	kept, err := os.ReadFile(filepath.Join(h.packPath(), "llm-run-macos-arm64"))
	if err != nil || string(kept) != string(machoHeader("arm64")) {
		t.Errorf("the Apple-chip program was lost: %v", err)
	}
}
