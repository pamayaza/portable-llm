package drives

import (
	"fmt"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW   = kernel32.NewProc("GetDiskFreeSpaceExW")
	procGetVolumeInformationW = kernel32.NewProc("GetVolumeInformationW")
	procGetVolumePathNameW    = kernel32.NewProc("GetVolumePathNameW")
)

// fillVolume sets the size, the free space and the file system of the volume
// that holds abs. Only a failure to read the sizes is an error; a file system
// name that cannot be read stays "".
func fillVolume(abs string, isDir bool, info *Info) error {
	dir := abs
	if !isDir {
		dir = filepath.Dir(abs)
	}
	dirPtr, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return fmt.Errorf("drives: %q is not a usable path: %w", abs, err)
	}
	var freeToCaller, total, totalFree uint64
	ret, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(dirPtr)),
		uintptr(unsafe.Pointer(&freeToCaller)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if ret == 0 {
		return fmt.Errorf("drives: cannot read the free space of %s: %w", dir, callErr)
	}
	info.SizeBytes = total
	info.FreeBytes = min(freeToCaller, total)
	info.FileSystem = windowsFSName(dir)
	return nil
}

// windowsFSName returns the file system name of the volume that holds dir, or ""
// when it cannot be determined.
func windowsFSName(dir string) string {
	root := volumeRoot(dir)
	if root == "" {
		return ""
	}
	rootPtr, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return ""
	}
	name := make([]uint16, 64)
	ret, _, _ := procGetVolumeInformationW.Call(
		uintptr(unsafe.Pointer(rootPtr)),
		0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&name[0])),
		uintptr(len(name)),
	)
	if ret == 0 {
		return ""
	}
	return syscall.UTF16ToString(name)
}

// volumeRoot returns the root of the volume that holds dir, such as "E:\", also
// when dir lies inside a folder that another volume is mounted on. It falls back
// to the drive letter or share of dir, and to "" when there is none.
func volumeRoot(dir string) string {
	dirPtr, err := syscall.UTF16PtrFromString(dir)
	if err == nil {
		buf := make([]uint16, syscall.MAX_PATH+1)
		ret, _, _ := procGetVolumePathNameW.Call(
			uintptr(unsafe.Pointer(dirPtr)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
		)
		if ret != 0 {
			if root := syscall.UTF16ToString(buf); root != "" {
				return root
			}
		}
	}
	if vol := filepath.VolumeName(dir); vol != "" {
		return vol + `\`
	}
	return ""
}
