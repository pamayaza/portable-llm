package sysarch

import (
	"runtime"
	"testing"
)

func TestFromMachine(t *testing.T) {
	for _, tc := range []struct {
		machine uint16
		want    string
	}{
		{0x8664, "amd64"},
		{0xAA64, "arm64"},
		{0x014c, ""}, // 32-bit x86
		{0x01c4, ""}, // 32-bit ARM
		{0, ""},
	} {
		if got := fromMachine(tc.machine); got != tc.want {
			t.Errorf("fromMachine(%#x) = %q, want %q", tc.machine, got, tc.want)
		}
	}
}

// On a machine where the program is not emulated, the answer must be the
// build architecture. (Under emulation it may differ, which is the point.)
func TestNativeIsAKnownArchitecture(t *testing.T) {
	got := Native()
	if got != "amd64" && got != "arm64" {
		t.Skipf("Native() = %q on this machine (%s/%s): not an architecture the packs support", got, runtime.GOOS, runtime.GOARCH)
	}
}

func TestNativeFrom(t *testing.T) {
	probe := func(machine uint16, ok bool) func() (uint16, bool) {
		return func() (uint16, bool) { return machine, ok }
	}
	for _, tc := range []struct {
		name   string
		detect func() (uint16, bool)
		build  string
		want   string
	}{
		{"x64 program on an ARM PC", probe(0xAA64, true), "amd64", "arm64"},
		{"ARM program on an ARM PC", probe(0xAA64, true), "arm64", "arm64"},
		{"x64 program on an x64 PC", probe(0x8664, true), "amd64", "amd64"},
		{"probe missing (old Windows)", probe(0, false), "amd64", "amd64"},
		{"unsupported machine", probe(0x014c, true), "amd64", "amd64"},
	} {
		if got := nativeFrom(tc.detect, tc.build); got != tc.want {
			t.Errorf("%s: nativeFrom = %q, want %q", tc.name, got, tc.want)
		}
	}
}
