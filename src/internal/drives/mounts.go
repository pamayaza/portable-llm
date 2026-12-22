package drives

import (
	"fmt"
	"path"
	"strings"
)

// mount is one line of /proc/mounts.
type mount struct {
	Source     string
	MountPoint string
	FSType     string
	ReadOnly   bool
}

// removableMountDirs are where desktop Linux mounts USB sticks and cards.
var removableMountDirs = []string{"/media/", "/run/media/"}

// otherMountDirs are where people mount extra disks by hand.
var otherMountDirs = []string{"/mnt/"}

// parseMounts reads the contents of /proc/mounts. Mount points can hold spaces
// and a few other characters, which the file writes as octal escapes (\040 for a
// space); they are decoded here. Short or blank lines are skipped.
func parseMounts(data string) []mount {
	var mounts []mount
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		mounts = append(mounts, mount{
			Source:     unescapeMount(f[0]),
			MountPoint: unescapeMount(f[1]),
			FSType:     f[2],
			ReadOnly:   len(f) > 3 && hasOption(f[3], "ro"),
		})
	}
	return mounts
}

// hasOption reports whether the comma-separated mount options hold name.
func hasOption(options, name string) bool {
	for _, o := range strings.Split(options, ",") {
		if o == name {
			return true
		}
	}
	return false
}

// unescapeMount decodes the \ooo octal escapes of /proc/mounts. A backslash that
// is not followed by three octal digits is kept as it is.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) && s[i+1] <= '3' {
			b = append(b, (s[i+1]-'0')<<6|(s[i+2]-'0')<<3|(s[i+3]-'0'))
			i += 3
			continue
		}
		b = append(b, s[i])
	}
	return string(b)
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// fsTypeForPath returns the normalized file system name of the mount that holds
// dir: the one with the longest mount point that contains it. It returns "" when
// nothing matches or the type is not informative.
func fsTypeForPath(mounts []mount, dir string) string {
	best := -1
	for i, m := range mounts {
		if !within(m.MountPoint, dir) {
			continue
		}
		// With equal length the later entry wins: it was mounted on top.
		if best < 0 || len(m.MountPoint) >= len(mounts[best].MountPoint) {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return normalizeFS(mounts[best].FSType)
}

// within reports whether dir is mountPoint or lies inside it.
func within(mountPoint, dir string) bool {
	if mountPoint == "/" {
		return strings.HasPrefix(dir, "/")
	}
	return dir == mountPoint || strings.HasPrefix(dir, mountPoint+"/")
}

// listLinux lists the real disks mounted in the usual places for removable and
// extra disks, plus the root mount as the system drive.
func listLinux(p Probes) ([]Drive, error) {
	if p.ReadFile == nil || p.Run == nil {
		return nil, fmt.Errorf("drives: this system cannot read files and run commands, so the drives cannot be listed")
	}
	data, err := p.ReadFile("/proc/mounts")
	if err != nil {
		return nil, fmt.Errorf("drives: could not read the list of mounted disks (%w); try again", err)
	}
	// A later mount on the same directory hides the earlier one: keep the last.
	last := map[string]int{}
	mounts := parseMounts(string(data))
	for i, m := range mounts {
		last[m.MountPoint] = i
	}
	var list []Drive
	for i, m := range mounts {
		if last[m.MountPoint] != i || !strings.HasPrefix(m.Source, "/dev/") {
			continue
		}
		// Nothing can be built on a read-only disk (a DVD or an image file).
		if m.ReadOnly && m.MountPoint != "/" {
			continue
		}
		d := Drive{Path: m.MountPoint, FileSystem: normalizeFS(m.FSType)}
		switch {
		case m.MountPoint == "/":
			d.System = true
		case hasAnyPrefix(m.MountPoint, removableMountDirs):
			d.Removable = true
			d.Label = path.Base(m.MountPoint)
		case hasAnyPrefix(m.MountPoint, otherMountDirs):
			d.Label = path.Base(m.MountPoint)
		default:
			continue
		}
		if !exists(p, m.MountPoint) {
			continue
		}
		out, err := p.Run("df", "-P", "-B1", m.MountPoint)
		if err != nil {
			continue // unreadable volume: skip it, keep the others
		}
		rows := parseDF(out, 1)
		if len(rows) == 0 {
			continue
		}
		d.SizeBytes, d.FreeBytes = rows[len(rows)-1].SizeBytes, rows[len(rows)-1].FreeBytes
		list = append(list, d)
	}
	return list, nil
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if len(s) > len(p) && strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
