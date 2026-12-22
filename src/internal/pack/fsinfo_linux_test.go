//go:build linux

package pack

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectFSTypeFromMounts(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := mountsFile
	t.Cleanup(func() { mountsFile = old })
	mountsFile = filepath.Join(t.TempDir(), "mounts")

	for kernelName, want := range map[string]string{"vfat": "FAT32", "exfat": "exFAT", "fuseblk": ""} {
		table := "/dev/sda1 / ext4 rw 0 0\n/dev/sdb1 " + dir + " " + kernelName + " rw 0 0\n"
		if err := os.WriteFile(mountsFile, []byte(table), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := detectFSType(dir); got != want {
			t.Errorf("%s: got %q, want %q", kernelName, got, want)
		}
		if got := isFAT(detectFSType(dir)); got != (want == "FAT32") {
			t.Errorf("%s: isFAT = %v", kernelName, got)
		}
	}

	mountsFile = filepath.Join(dir, "missing")
	if got := detectFSType(dir); got != "" {
		t.Errorf("without a mount table: got %q, want an empty name", got)
	}
}
