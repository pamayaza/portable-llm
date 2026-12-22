package pack

import (
	"fmt"
	"os"
	"path/filepath"
)

// CheckFits says whether a file of size bytes can be stored on the file system
// of dir. It applies the same rule and gives the same error as the guard
// inside AddModel: a FAT or FAT32 volume cannot hold a file of 4 GiB or more.
// dir does not need to exist yet: the nearest existing parent is checked. A
// file system of unknown type is allowed.
func CheckFits(dir string, size int64) error {
	if size <= maxFAT32FileSize {
		return nil
	}
	if isFAT(fsTypeOf(nearestExisting(dir))) {
		return fmt.Errorf("the model is %d bytes, but the pack folder is on a FAT32 drive, which cannot hold files of 4 GiB or more: format the USB stick as exFAT or NTFS and try again", size)
	}
	return nil
}

// nearestExisting returns dir or, when it does not exist, its closest parent
// that does.
func nearestExisting(dir string) string {
	p := dir
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}
