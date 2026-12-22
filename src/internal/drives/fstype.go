package drives

// FSTypeFromMounts returns the normalized file system name ("FAT32", "exFAT",
// ...) of the mount that holds dir, given the contents of /proc/mounts. dir
// must be an absolute path with symbolic links resolved. It returns "" when the
// type cannot be told.
func FSTypeFromMounts(mounts, dir string) string {
	return fsTypeForPath(parseMounts(mounts), dir)
}
