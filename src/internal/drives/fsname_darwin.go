package drives

import "syscall"

// filesystemName returns the file system name that statfs reports for the
// volume ("apfs", "hfs", "msdos", "exfat"), normalized like the other systems.
func filesystemName(_ string, st *syscall.Statfs_t) string {
	name := make([]byte, 0, len(st.Fstypename))
	for _, c := range st.Fstypename {
		if c == 0 {
			break
		}
		name = append(name, byte(c))
	}
	return normalizeFS(string(name))
}
