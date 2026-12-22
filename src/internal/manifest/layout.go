package manifest

import "path"

// multiArch lists the systems whose pack can hold the runtimes of both
// architectures at once. On the others a pack holds one processor type only:
// the runtime folder carries no architecture and both would share it.
//
// Windows can: its one llm-run.exe is an x64 program that also runs on an ARM
// PC (under emulation) and starts the native ARM runtime there. Linux and macOS
// can too, but Linux does not emulate x64 on ARM and macOS needs Rosetta for it,
// so their packs carry one llm-run program per processor and a small script that
// starts the right one.
var multiArch = map[string]bool{"windows": true, "linux": true, "macos": true}

// emulatesX64 lists the systems where an ARM PC runs x64 programs by itself.
// Only there may an x64 runtime stand in for a missing ARM one.
var emulatesX64 = map[string]bool{"windows": true}

// MultiArch reports whether a pack can hold runtimes of both architectures
// for the given system.
func MultiArch(os string) bool { return multiArch[os] }

// EmulatesX64 reports whether an ARM PC of the given system runs x64 programs
// without anything installed (Windows on ARM does; Linux does not).
func EmulatesX64(os string) bool { return emulatesX64[os] }

// RuntimeFolder returns the folder, relative to the pack root, where the
// runtime for a system, architecture and backend is installed.
//
//	amd64 (and every system that is not MultiArch):  bin/<os>/<backend>
//	arm64 on a MultiArch system:                     bin/<os>-arm64/<backend>
//
// The x64 folder is the one every earlier pack already uses, so nothing that
// exists moves. The path a runtime is actually registered under is always the
// one in pack.json, never this function: older packs keep their own.
func RuntimeFolder(os, arch, backend string) string {
	if MultiArch(os) && arch != "amd64" {
		return path.Join("bin", os+"-"+arch, backend)
	}
	return path.Join("bin", os, backend)
}

// ArchFor returns the architecture whose runtimes a computer of the given
// system and real processor should use from this pack. It is arch itself,
// except on a system that emulates x64 (Windows) where the pack has no runtime
// for arch but has one for amd64: an ARM PC then runs the x64 build, under emulation, which is
// slower but works. That is what an x64-only pack did before ARM runtimes could
// sit next to x64 ones, and it must keep working.
func (m *Manifest) ArchFor(os, arch string) string {
	if !EmulatesX64(os) || arch == "amd64" {
		return arch
	}
	has := func(a string) bool {
		for _, rt := range m.Runtimes {
			if rt.OS == os && rt.Arch == a {
				return true
			}
		}
		return false
	}
	if !has(arch) && has("amd64") {
		return "amd64"
	}
	return arch
}
