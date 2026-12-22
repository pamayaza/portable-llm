//go:build windows

package sysarch

import (
	"runtime"
	"testing"
)

// Windows 10 version 1709 and later have IsWow64Process2, so on any Windows this
// project supports the call must work and name a processor the packs know.
func TestHostMachineAsksWindows(t *testing.T) {
	machine, ok := hostMachine()
	if !ok {
		t.Fatal("IsWow64Process2 is not available or failed on this Windows")
	}
	got := fromMachine(machine)
	if got != "amd64" && got != "arm64" {
		t.Fatalf("host machine type %#x is not a supported processor (got %q)", machine, got)
	}
	// A program built for ARM runs natively on ARM only; an x64 build may run on either.
	if runtime.GOARCH == "arm64" && got != "arm64" {
		t.Errorf("an ARM build reports the host as %q", got)
	}
}
