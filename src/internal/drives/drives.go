package drives

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

// runTimeout is generous because listing Windows volumes through PowerShell can
// take several seconds on a cold start.
const runTimeout = 30 * time.Second

// Drive is one place where a pack could go.
type Drive struct {
	// Path is the root to write to: "E:\" on Windows, a mount point elsewhere.
	Path string
	// Label is the name the owner gave the drive. It can be empty.
	Label string
	// FileSystem is "NTFS", "exFAT", "FAT32", "ext4" and so on, or "" when unknown.
	FileSystem string
	SizeBytes  uint64
	FreeBytes  uint64
	// Removable is true for USB sticks, SD cards and similar drives.
	Removable bool
	// System is true for the drive that holds the operating system.
	System bool
}

// Probes is everything List needs from the real system, so tests can replace it.
type Probes struct {
	// GOOS is the operating system name, as in runtime.GOOS.
	GOOS string
	// Run runs a command and returns its standard output.
	Run func(name string, args ...string) (string, error)
	// ReadFile reads a whole file.
	ReadFile func(path string) ([]byte, error)
	// Getenv reads an environment variable.
	Getenv func(string) string
	// Stat reports whether a path exists. A nil Stat means "assume it does".
	Stat func(path string) (os.FileInfo, error)
}

// DefaultProbes returns probes backed by the real system.
func DefaultProbes() Probes {
	return Probes{
		GOOS:     runtime.GOOS,
		Run:      runCommand,
		ReadFile: os.ReadFile,
		Getenv:   os.Getenv,
		Stat:     os.Stat,
	}
}

// runCommand runs name with args and returns its standard output. Standard
// error is discarded so it can never end up mixed into parsed output.
func runCommand(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// List returns the drives where a pack could go, removable ones first, then
// other drives, then the system drive. A volume that cannot be read is skipped;
// an error means the system could not be asked at all. On a system that is not
// Windows, Linux or macOS the list is empty and there is no error.
func List(p Probes) ([]Drive, error) {
	var (
		list []Drive
		err  error
	)
	switch p.GOOS {
	case "windows":
		list, err = listWindows(p)
	case "linux":
		list, err = listLinux(p)
	case "darwin":
		list, err = listDarwin(p)
	}
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []Drive{}
	}
	sortDrives(list)
	return list, nil
}

// sortDrives orders removable drives first, then other non-system drives, then
// the system drive (even if it is removable: it is the last place to suggest),
// each group by path.
func sortDrives(list []Drive) {
	slices.SortStableFunc(list, func(a, b Drive) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if c := strings.Compare(strings.ToUpper(a.Path), strings.ToUpper(b.Path)); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
}

func rank(d Drive) int {
	switch {
	case d.System:
		return 2
	case d.Removable:
		return 0
	}
	return 1
}

// exists reports whether path can be seen through the probes; with no Stat probe
// it assumes it can.
func exists(p Probes, path string) bool {
	if p.Stat == nil {
		return true
	}
	_, err := p.Stat(path)
	return err == nil
}

// normalizeFS gives a file system the name Windows would show, so the same disk
// reads the same on every system. The FAT family is reported as "FAT32" because
// every variant shares its 4 GiB file limit. Unknown or generic names (the FUSE
// placeholders) give "".
func normalizeFS(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "", "fuse", "fuseblk", "unknown", "none":
		return ""
	case "vfat", "msdos", "fat", "fat32", "fat16", "fat12":
		return "FAT32"
	case "exfat":
		return "exFAT"
	case "ntfs", "ntfs3", "ntfs-3g":
		return "NTFS"
	case "refs":
		return "ReFS"
	}
	return n
}
