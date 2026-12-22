package pack

import (
	"path/filepath"
	"syscall"
	"unsafe"
)

var procGetVolumeInformationW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetVolumeInformationW")

// detectFSType returns the file system name ("NTFS", "exFAT", "FAT32", ...) of
// the volume that holds dir, or "" when it cannot be determined.
func detectFSType(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	vol := filepath.VolumeName(abs)
	if vol == "" {
		return ""
	}
	root, err := syscall.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return ""
	}
	name := make([]uint16, 64)
	ret, _, _ := procGetVolumeInformationW.Call(
		uintptr(unsafe.Pointer(root)),
		0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&name[0])),
		uintptr(len(name)),
	)
	if ret == 0 {
		return ""
	}
	return syscall.UTF16ToString(name)
}
