package main

import (
	"fmt"
	"strings"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// parseArch turns the value of --arch into the architecture name packs use.
// An empty value means the option was not given.
func parseArch(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return "", nil
	case "amd64", "x64", "x86_64":
		return "amd64", nil
	case "arm64", "aarch64":
		return "arm64", nil
	}
	return "", fmt.Errorf("--arch %q is not known: use amd64 (Intel or AMD processor) or arm64 (ARM processor), or leave it out to use the processor of this PC", v)
}

// checkForcedArch refuses an --arch the processor of this PC cannot run. An
// Intel or AMD PC cannot run ARM programs, and a Linux ARM PC cannot run x64
// ones. Windows on ARM emulates x64, and a Mac with an Apple chip does with
// Rosetta when it is installed, so those are left to try.
func checkForcedArch(osName, native, forced string) error {
	if forced == "arm64" && native == "amd64" {
		return fmt.Errorf("--arch arm64 cannot work here: this PC has an Intel or AMD processor and cannot run ARM runtimes. Use --arch amd64, or leave --arch out")
	}
	if forced == "amd64" && native == "arm64" && osName == "linux" {
		return fmt.Errorf("--arch amd64 cannot work here: this PC has an ARM processor and %s does not run x64 programs on it. Use --arch arm64, or leave --arch out", osName)
	}
	return nil
}

// packArchs lists the architectures the pack has runtimes for on a system.
func packArchs(m *manifest.Manifest, osName string) []string {
	var out []string
	for _, rt := range m.Runtimes {
		seen := false
		for _, a := range out {
			seen = seen || a == rt.Arch
		}
		if rt.OS == osName && !seen {
			out = append(out, rt.Arch)
		}
	}
	return out
}

// archNotice says which runtime architecture is used and why, or returns ""
// when nothing out of the ordinary happens (a single-architecture pack on a PC
// that matches it). chosen is the architecture asked for: the processor of this
// PC, or the one given with --arch.
func archNotice(m *manifest.Manifest, osName, chosen string, forced bool) string {
	used := m.ArchFor(osName, chosen)
	emulated := used != chosen
	switch {
	case emulated && forced:
		return fmt.Sprintf("Runtime architecture: %s (chosen with --arch). The pack has no %s runtime, so the x64 one is used; on an ARM PC that runs under emulation, which is slower.", used, chosen)
	case emulated:
		return "This PC has an ARM processor, but the pack has no ARM runtime, so the x64 runtime is used under emulation. It is slower; add an ARM runtime with llm-pack to run natively."
	case forced:
		return fmt.Sprintf("Runtime architecture: %s (chosen with --arch).", used)
	case len(packArchs(m, osName)) > 1:
		return fmt.Sprintf("Runtime architecture: %s (the processor of this PC). Use --arch to choose the other one.", used)
	}
	return ""
}

// archHint is added to a start failure when the pack holds more than one
// architecture, so the error says which runtime was tried and how to try the
// other one. It never switches on its own: a runtime that fails to start is
// reported, not silently replaced by a slower emulated one.
func archHint(m *manifest.Manifest, osName, native, chosen string) string {
	if len(packArchs(m, osName)) < 2 {
		return ""
	}
	used := m.ArchFor(osName, chosen)
	other := "arm64"
	if used == "arm64" {
		other = "amd64"
	}
	if checkForcedArch(osName, native, other) != nil {
		// This PC cannot run the other one, so suggesting it would only lead to a second error.
		return fmt.Sprintf(" (runtime tried: %s/%s)", osName, used)
	}
	return fmt.Sprintf(" (runtime tried: %s/%s; to try the %s one, run llm-run with --arch %s)", osName, used, other, other)
}

// manifestOSName turns a Go GOOS value into the system name packs use.
func manifestOSName(goos string) string {
	if goos == "darwin" {
		return "macos"
	}
	return goos
}
