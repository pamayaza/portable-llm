package main

import (
	"io"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

func packWith(archs ...string) *manifest.Manifest {
	m := manifest.New()
	for _, a := range archs {
		path := "bin/windows/cpu"
		if a == "arm64" {
			path = "bin/windows-arm64/cpu"
		}
		m.Runtimes = append(m.Runtimes, manifest.Runtime{OS: "windows", Arch: a, Backend: "cpu", Path: path})
	}
	return m
}

func TestParseArch(t *testing.T) {
	for in, want := range map[string]string{"": "", "amd64": "amd64", "X64": "amd64", "x86_64": "amd64", "arm64": "arm64", " aarch64 ": "arm64"} {
		got, err := parseArch(in)
		if err != nil || got != want {
			t.Errorf("parseArch(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	if _, err := parseArch("riscv"); err == nil || !strings.Contains(err.Error(), "amd64") {
		t.Errorf("parseArch(riscv) error = %v", err)
	}
	if _, err := parseArgs([]string{"--arch", "sparc"}, io.Discard); err == nil {
		t.Error("an unknown --arch was accepted")
	}
	c, err := parseArgs([]string{"--arch", "arm64"}, io.Discard)
	if err != nil || c.arch != "arm64" {
		t.Errorf("--arch arm64: %+v, %v", c, err)
	}
}

func TestCheckForcedArch(t *testing.T) {
	if err := checkForcedArch("windows", "amd64", "arm64"); err == nil {
		t.Error("an Intel or AMD PC was allowed to force the ARM runtime")
	}
	if err := checkForcedArch("linux", "arm64", "amd64"); err == nil {
		t.Error("a Linux ARM PC was allowed to force the x64 runtime, which it cannot run")
	}
	for _, c := range [][3]string{{"macos", "arm64", "amd64"}, {"windows", "arm64", "amd64"}, {"windows", "arm64", "arm64"}, {"windows", "amd64", "amd64"}, {"linux", "arm64", "arm64"}, {"linux", "amd64", "amd64"}} {
		if err := checkForcedArch(c[0], c[1], c[2]); err != nil {
			t.Errorf("checkForcedArch(%s, %s, %s) = %v", c[0], c[1], c[2], err)
		}
	}
}

func TestArchNotice(t *testing.T) {
	both := packWith("amd64", "arm64")
	x64Only := packWith("amd64")
	for _, tc := range []struct {
		name   string
		m      *manifest.Manifest
		chosen string
		forced bool
		want   string // part of the notice; "" means no notice
	}{
		{"x64 pack on an x64 PC says nothing", x64Only, "amd64", false, ""},
		{"x64 pack on an ARM PC says it is emulated", x64Only, "arm64", false, "under emulation"},
		{"pack with both says which one is used", both, "arm64", false, "Runtime architecture: arm64"},
		{"forced x64 on a pack with both", both, "amd64", true, "chosen with --arch"},
		{"forced ARM on an x64 pack falls back and says so", x64Only, "arm64", true, "emulation"},
	} {
		got := archNotice(tc.m, "windows", tc.chosen, tc.forced)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: notice = %q, want it to contain %q", tc.name, got, tc.want)
		}
	}
	// Another system is never touched.
	if got := archNotice(both, "linux", "arm64", false); got != "" {
		t.Errorf("linux notice = %q", got)
	}
}

func TestArchHint(t *testing.T) {
	both := packWith("amd64", "arm64")
	if got := archHint(packWith("amd64"), "windows", "amd64", "amd64"); got != "" {
		t.Errorf("single-architecture pack hint = %q", got)
	}
	// Windows on ARM can try the x64 runtime under emulation.
	got := archHint(both, "windows", "arm64", "arm64")
	if !strings.Contains(got, "windows/arm64") || !strings.Contains(got, "--arch amd64") {
		t.Errorf("hint = %q", got)
	}
	// An Intel or AMD PC, or a Linux ARM PC, cannot run the other one: never suggest a value that --arch refuses.
	for _, tc := range []struct{ os, native, chosen string }{
		{"windows", "amd64", "amd64"}, {"linux", "amd64", "amd64"}, {"linux", "arm64", "arm64"},
	} {
		pk := both
		if tc.os == "linux" {
			pk = manifest.New()
			for _, arch := range []string{"amd64", "arm64"} {
				pk.Runtimes = append(pk.Runtimes, manifest.Runtime{OS: "linux", Arch: arch, Backend: "cpu", Path: "bin/linux/cpu"})
			}
		}
		got := archHint(pk, tc.os, tc.native, tc.chosen)
		if strings.Contains(got, "--arch") || !strings.Contains(got, tc.os+"/"+tc.chosen) {
			t.Errorf("archHint(%s, native %s) = %q", tc.os, tc.native, got)
		}
	}
}
