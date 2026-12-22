package manifest

import "testing"

func TestRuntimeFolder(t *testing.T) {
	for _, tc := range []struct{ os, arch, backend, want string }{
		{"windows", "amd64", "cpu", "bin/windows/cpu"},
		{"windows", "arm64", "cpu", "bin/windows-arm64/cpu"},
		{"windows", "arm64", "vulkan", "bin/windows-arm64/vulkan"},
		{"linux", "amd64", "cpu", "bin/linux/cpu"},
		{"linux", "arm64", "cpu", "bin/linux-arm64/cpu"},
		{"macos", "arm64", "cpu", "bin/macos-arm64/cpu"},
		{"macos", "amd64", "cpu", "bin/macos/cpu"},
	} {
		if got := RuntimeFolder(tc.os, tc.arch, tc.backend); got != tc.want {
			t.Errorf("RuntimeFolder(%s,%s,%s) = %q, want %q", tc.os, tc.arch, tc.backend, got, tc.want)
		}
	}
}

func TestArchFor(t *testing.T) {
	pack := func(rts ...Runtime) *Manifest { return &Manifest{Runtimes: rts} }
	x64 := Runtime{OS: "windows", Arch: "amd64", Backend: "cpu"}
	arm := Runtime{OS: "windows", Arch: "arm64", Backend: "cpu"}
	linuxX64 := Runtime{OS: "linux", Arch: "amd64", Backend: "cpu"}
	for _, tc := range []struct {
		name string
		m    *Manifest
		os   string
		arch string
		want string
	}{
		{"x64 PC, x64 pack", pack(x64), "windows", "amd64", "amd64"},
		{"ARM PC, pack with both", pack(x64, arm), "windows", "arm64", "arm64"},
		{"ARM PC, ARM-only pack", pack(arm), "windows", "arm64", "arm64"},
		{"ARM PC, x64-only pack runs emulated", pack(x64), "windows", "arm64", "amd64"},
		{"ARM PC, empty pack", pack(), "windows", "arm64", "arm64"},
		{"x64 PC, ARM-only pack stays x64 (no runtime, honest error)", pack(arm), "windows", "amd64", "amd64"},
		{"Linux ARM never falls back to x64", pack(linuxX64), "linux", "arm64", "arm64"},
	} {
		if got := tc.m.ArchFor(tc.os, tc.arch); got != tc.want {
			t.Errorf("%s: ArchFor(%s,%s) = %q, want %q", tc.name, tc.os, tc.arch, got, tc.want)
		}
	}
}
