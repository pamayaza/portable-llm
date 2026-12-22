//go:build !(linux && (amd64 || arm64))

package launch

import "os"

// PinExecutable does nothing on this system; it exists so callers need no
// build tags.
func PinExecutable() error { return nil }

// dropCache does nothing on this system.
func dropCache(f *os.File) {}
