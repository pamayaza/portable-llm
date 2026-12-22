package drives

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// dfRow is one line of df output.
type dfRow struct {
	Source     string
	SizeBytes  uint64
	FreeBytes  uint64
	MountPoint string
}

// dfLine matches a line of "df -P -B1" (Linux) and of "df -k" (macOS, which
// adds three inode columns). The file system and the mount point may contain
// spaces, so they are cut out by the numeric columns around them.
var dfLine = regexp.MustCompile(`^(.*?)\s+(\d+)\s+(\d+)\s+(\d+)\s+(?:\d+%|-)(?:\s+\d+\s+\d+\s+(?:\d+%|-))?\s+(/.*)$`)

// parseDF reads the lines of df output that hold a volume and ignores the rest
// (the header, blank lines, anything unexpected). unit is the number of bytes in
// one block of the output: 1 for "df -B1", 1024 for "df -k". A row whose size
// does not fit in 64 bits is skipped.
func parseDF(out string, unit uint64) []dfRow {
	var rows []dfRow
	for _, line := range strings.Split(out, "\n") {
		m := dfLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		size, ok1 := blocksToBytes(m[2], unit)
		free, ok2 := blocksToBytes(m[4], unit)
		if !ok1 || !ok2 {
			continue
		}
		rows = append(rows, dfRow{
			Source:     strings.TrimSpace(m[1]),
			SizeBytes:  size,
			FreeBytes:  min(free, size),
			MountPoint: m[5],
		})
	}
	return rows
}

func blocksToBytes(blocks string, unit uint64) (uint64, bool) {
	n, err := strconv.ParseUint(blocks, 10, 64)
	if err != nil || unit == 0 || n > math.MaxUint64/unit {
		return 0, false
	}
	return n * unit, true
}

const volumesDir = "/Volumes/"

// listDarwin lists the root volume (the system drive) and the volumes mounted
// directly under /Volumes. macOS does not say which of them are removable, so
// none is marked so.
func listDarwin(p Probes) ([]Drive, error) {
	if p.Run == nil {
		return nil, fmt.Errorf("drives: this system cannot run commands, so the drives cannot be listed")
	}
	out, err := p.Run("df", "-k")
	if err != nil {
		return nil, fmt.Errorf("drives: could not ask macOS for the list of drives (%w); try again", err)
	}
	return darwinDrives(p, parseDF(out, 1024)), nil
}

// darwinDrives builds the drive list from the rows of "df -k". A /Volumes entry
// on the same device as the root is the root again (the startup disk shows up
// there on some versions), so it is dropped.
func darwinDrives(p Probes, rows []dfRow) []Drive {
	var root *dfRow
	for i := range rows {
		if rows[i].MountPoint == "/" {
			root = &rows[i]
			break
		}
	}
	var list []Drive
	if root != nil && exists(p, "/") {
		list = append(list, Drive{Path: "/", SizeBytes: root.SizeBytes, FreeBytes: root.FreeBytes, System: true})
	}
	seen := map[string]bool{}
	for _, r := range rows {
		name, ok := strings.CutPrefix(r.MountPoint, volumesDir)
		if !ok || name == "" || strings.Contains(name, "/") || seen[r.MountPoint] {
			continue
		}
		if root != nil && r.Source == root.Source {
			continue
		}
		if !exists(p, r.MountPoint) {
			continue
		}
		seen[r.MountPoint] = true
		list = append(list, Drive{Path: r.MountPoint, Label: name, SizeBytes: r.SizeBytes, FreeBytes: r.FreeBytes})
	}
	return list
}
