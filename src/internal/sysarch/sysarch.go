// Package sysarch reports the architecture of the processor a program is
// really running on, which on Windows can differ from the architecture the
// program itself was built for: Windows on ARM runs x64 programs under
// emulation, and then runtime.GOARCH says "amd64" on an ARM processor.
package sysarch

// Native returns the Go name ("amd64" or "arm64") of the processor of this
// computer. It falls back to the architecture the program was built for when
// the real one cannot be found out or is not one the packs support.
func Native() string { return native() }

// nativeFrom turns the answer of a machine-type probe into an architecture
// name. detect returns the machine type and whether the probe could answer; when
// it cannot, or the machine is not one the packs support, build is returned.
// It takes the probe as an argument so every system can test it.
func nativeFrom(detect func() (uint16, bool), build string) string {
	machine, ok := detect()
	if !ok {
		return build
	}
	if arch := fromMachine(machine); arch != "" {
		return arch
	}
	return build
}

// Machine types reported by IsWow64Process2 (IMAGE_FILE_MACHINE_*).
const (
	machineAMD64 = 0x8664
	machineARM64 = 0xAA64
)

// fromMachine maps a Windows machine type to a Go architecture name, or ""
// when it is not one the packs support.
func fromMachine(machine uint16) string {
	switch machine {
	case machineAMD64:
		return "amd64"
	case machineARM64:
		return "arm64"
	}
	return ""
}
