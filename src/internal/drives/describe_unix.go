//go:build linux || darwin

package drives

import (
	"fmt"
	"syscall"
)

// fillVolume sets the size, the free space and the file system of the volume
// that holds abs. Only a failure to read the sizes is an error; a file system
// name that cannot be read stays "".
func fillVolume(abs string, _ bool, info *Info) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(abs, &st); err != nil {
		return fmt.Errorf("drives: cannot read the free space of %s: %w", abs, err)
	}
	block := uint64(st.Bsize)
	info.SizeBytes = uint64(st.Blocks) * block
	info.FreeBytes = min(uint64(st.Bavail)*block, info.SizeBytes)
	info.FileSystem = filesystemName(abs, &st)
	return nil
}
