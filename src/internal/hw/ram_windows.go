//go:build windows

package hw

import (
	"syscall"
	"unsafe"
)

// memoryStatusEx mirrors the Win32 MEMORYSTATUSEX structure.
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func totalRAM() uint64 {
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
	st := memoryStatusEx{}
	st.Length = uint32(unsafe.Sizeof(st))
	ok, _, _ := proc.Call(uintptr(unsafe.Pointer(&st)))
	if ok == 0 {
		return 0
	}
	return st.TotalPhys
}
