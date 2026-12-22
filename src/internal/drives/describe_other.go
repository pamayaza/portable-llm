//go:build !windows && !linux && !darwin

package drives

// fillVolume leaves the sizes and the file system empty: this system is not
// supported for measuring a volume, and an unknown value never blocks anything.
func fillVolume(abs string, isDir bool, info *Info) error {
	return nil
}
