//go:build linux && (amd64 || arm64)

// The raw system call numbers used below (SYS_FADVISE64) have the signature
// used here only on amd64 and arm64; every other system gets pin_other.go.

package launch

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// pageSize is used to step through a mapping; the real page size is never
// smaller on the systems that run llm-run, so no page is skipped.
const pageSize = 4096

// PinExecutable loads the running executable into memory and asks the kernel to
// keep it there, so the program keeps working if the USB stick it runs from is
// pulled out. It is best effort: a failure is returned for information only
// and callers must not treat it as an error.
func PinExecutable() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	f, err := os.Open("/proc/self/maps")
	if err != nil {
		return err
	}
	defer f.Close()
	maps, err := parseMaps(bufio.NewScanner(f), exe)
	if err != nil {
		return err
	}
	mem, err := os.Open("/proc/self/mem")
	if err != nil {
		return err
	}
	defer mem.Close()
	var first error
	buf := make([]byte, 1)
	for _, m := range maps {
		// Reading one byte per page faults the page in.
		for a := m.start; a < m.end; a += pageSize {
			if _, err := mem.ReadAt(buf, int64(a)); err != nil && first == nil {
				first = err
			}
		}
		// Best effort: the limit on locked memory is often low.
		_, _, errno := syscall.Syscall(syscall.SYS_MLOCK, uintptr(m.start), uintptr(m.end-m.start), 0)
		if errno != 0 && first == nil {
			first = errno
		}
	}
	return first
}

// mapping is one readable memory range of the executable.
type mapping struct{ start, end uint64 }

// parseMaps returns the readable mappings of the file exe found in the lines
// of /proc/self/maps.
func parseMaps(sc *bufio.Scanner, exe string) ([]mapping, error) {
	var out []mapping
	for sc.Scan() {
		// address perms offset dev inode path
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 || len(fields[1]) < 1 || fields[1][0] != 'r' {
			continue
		}
		path := strings.Join(fields[5:], " ")
		path = strings.TrimSuffix(path, " (deleted)")
		if path != exe {
			continue
		}
		lo, hi, ok := strings.Cut(fields[0], "-")
		if !ok {
			continue
		}
		start, err1 := strconv.ParseUint(lo, 16, 64)
		end, err2 := strconv.ParseUint(hi, 16, 64)
		if err1 != nil || err2 != nil || end <= start {
			continue
		}
		out = append(out, mapping{start, end})
	}
	return out, sc.Err()
}

// dropCache asks the kernel to forget the cached pages of f, so the next read
// really goes to the device (posix_fadvise with POSIX_FADV_DONTNEED).
func dropCache(f *os.File) {
	const fadvDontNeed = 4
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, fadvDontNeed, 0, 0)
}
