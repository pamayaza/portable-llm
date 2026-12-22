package drives

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Info describes a folder (or file) and the volume that holds it.
type Info struct {
	// Path is the absolute, cleaned form of the path that was asked about.
	Path string
	// FileSystem is "NTFS", "exFAT", "FAT32", "ext4" and so on, or "" when unknown.
	FileSystem string
	SizeBytes  uint64
	// FreeBytes is the space available to the current user.
	FreeBytes uint64
	// Exists is false when nothing is at Path; the other fields are then empty.
	Exists bool
}

// Describe reports the free space and the file system of the volume that holds
// path. A path that does not exist is not an error: it gives Exists false and
// nothing else, so a caller can tell "not created yet" from "cannot be read".
// The file system name is best effort and is "" when it cannot be determined.
func Describe(path string) (Info, error) {
	if strings.TrimSpace(path) == "" {
		return Info{}, errors.New("drives: no folder was given, so there is nothing to describe")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Info{}, fmt.Errorf("drives: %q is not a usable path: %w", path, err)
	}
	st, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return Info{Path: abs}, nil
		}
		return Info{}, fmt.Errorf("drives: cannot look at %s: %w", abs, err)
	}
	info := Info{Path: abs, Exists: true}
	if err := fillVolume(abs, st.IsDir(), &info); err != nil {
		return Info{}, err
	}
	return info, nil
}
