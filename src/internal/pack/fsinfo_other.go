//go:build !windows && !linux

package pack

// detectFSType returns "" on systems where the file system type is not
// detected; an unknown type never blocks a copy.
func detectFSType(dir string) string {
	return ""
}
