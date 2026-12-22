//go:build linux

package pack

import (
	"os"
	"path/filepath"

	"github.com/pamayaza/portable-llm/src/internal/drives"
)

// mountsFile is the kernel's list of mounted volumes. Tests replace it.
var mountsFile = "/proc/mounts"

// detectFSType returns the file system name of the volume that holds dir, read
// from the mount table, or "" when it cannot be determined.
func detectFSType(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	data, err := os.ReadFile(mountsFile)
	if err != nil {
		return ""
	}
	return drives.FSTypeFromMounts(string(data), abs)
}
