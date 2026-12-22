package drives

import (
	"os"
	"path/filepath"
	"syscall"
)

// magicNames maps the f_type value of statfs to a file system name, for when
// /proc/mounts cannot be used. Only the file systems a pack could sit on matter.
var magicNames = map[uint32]string{
	0xEF53:     "ext4", // ext2, ext3 and ext4 share this value
	0x9123683E: "btrfs",
	0x58465342: "xfs",
	0xF2F52010: "f2fs",
	0x4D44:     "FAT32",
	0x5346544E: "NTFS",
	0x2011BAB0: "exFAT",
	0x01021994: "tmpfs",
	0x794C7630: "overlay",
}

// filesystemName returns the file system name of the volume that holds dir. It
// asks /proc/mounts first because that gives the exact name (exfat, vfat, ntfs3)
// and falls back to the number statfs reported.
func filesystemName(dir string, st *syscall.Statfs_t) string {
	resolved := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		resolved = r
	}
	if data, err := os.ReadFile("/proc/mounts"); err == nil {
		if name := fsTypeForPath(parseMounts(string(data)), resolved); name != "" {
			return name
		}
	}
	return magicNames[uint32(st.Type)]
}
