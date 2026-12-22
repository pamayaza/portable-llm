//go:build windows

package sysarch

import (
	"runtime"
	"syscall"
	"unsafe"
)

var procIsWow64Process2 = syscall.NewLazyDLL("kernel32.dll").NewProc("IsWow64Process2")

// native asks Windows (10 version 1709 and later) for the machine type of the
// processor. On an older Windows the call does not exist, and the build
// architecture is the best answer there is.
func native() string { return nativeFrom(hostMachine, runtime.GOARCH) }

// hostMachine returns the machine type of the real processor.
func hostMachine() (uint16, bool) {
	if procIsWow64Process2.Find() != nil {
		return 0, false
	}
	var process, host uint16
	// ^uintptr(0) is the pseudo handle of the current process.
	r, _, _ := procIsWow64Process2.Call(^uintptr(0), uintptr(unsafe.Pointer(&process)), uintptr(unsafe.Pointer(&host)))
	if r == 0 {
		return 0, false
	}
	return host, true
}
