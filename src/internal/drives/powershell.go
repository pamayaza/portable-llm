package drives

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// windowsQuery lists the volumes that have a drive letter. It works without
// administrator rights. A redirected PowerShell writes in the console code page,
// which would corrupt a label such as "MUSICA" with an accent, so the query
// first asks for UTF-8 output.
const windowsQuery = "[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding $false; Get-Volume | Where-Object { $_.DriveLetter } | Select-Object DriveLetter,FileSystemLabel,FileSystem,DriveType,Size,SizeRemaining | ConvertTo-Json -Compress"

func listWindows(p Probes) ([]Drive, error) {
	if p.Run == nil {
		return nil, fmt.Errorf("drives: this system cannot run commands, so the drives cannot be listed")
	}
	out, err := p.Run("powershell", "-NoProfile", "-NonInteractive", "-Command", windowsQuery)
	if err != nil {
		return nil, fmt.Errorf("drives: could not ask Windows for the list of drives (%w); check that PowerShell is available and try again", err)
	}
	var system string
	if p.Getenv != nil {
		system = p.Getenv("SystemDrive")
	}
	list, err := parseWindowsVolumes(out, system)
	if err != nil {
		return nil, fmt.Errorf("drives: %w", err)
	}
	return list, nil
}

// psVolume mirrors one object of the PowerShell output. Every field is kept raw
// because PowerShell is not consistent: a drive letter can be a string or a
// character code, a drive type a name or a number, a size a number or null.
type psVolume struct {
	DriveLetter     json.RawMessage
	FileSystemLabel json.RawMessage
	FileSystem      json.RawMessage
	DriveType       json.RawMessage
	Size            json.RawMessage
	SizeRemaining   json.RawMessage
}

// parseWindowsVolumes reads the JSON printed by windowsQuery, which is an array
// or, when there is a single volume, one object. systemDrive is the value of the
// SystemDrive environment variable ("C:"). CD-ROM drives and volumes without a
// file system are left out; an object that cannot be read is skipped.
func parseWindowsVolumes(out, systemDrive string) ([]Drive, error) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "\ufeff"))
	if s == "" {
		return nil, nil
	}
	var items []json.RawMessage
	switch s[0] {
	case '[':
		if err := json.Unmarshal([]byte(s), &items); err != nil {
			return nil, fmt.Errorf("the list of Windows volumes is not valid: %w", err)
		}
	case '{':
		if !json.Valid([]byte(s)) {
			return nil, fmt.Errorf("the list of Windows volumes is not valid JSON")
		}
		items = []json.RawMessage{json.RawMessage(s)}
	default:
		return nil, fmt.Errorf("the list of Windows volumes is not in the expected format")
	}
	sysLetter := systemLetter(systemDrive)
	var list []Drive
	for _, raw := range items {
		var v psVolume
		if err := json.Unmarshal(raw, &v); err != nil {
			continue
		}
		letter := letterOf(v.DriveLetter)
		fs := rawString(v.FileSystem)
		if letter == 0 || fs == "" {
			continue
		}
		kind := driveType(v.DriveType)
		if kind == "cdrom" {
			continue
		}
		size := rawNumber(v.Size)
		free := min(rawNumber(v.SizeRemaining), size)
		list = append(list, Drive{
			Path:       string(rune(letter)) + `:\`,
			Label:      rawString(v.FileSystemLabel),
			FileSystem: fs,
			SizeBytes:  size,
			FreeBytes:  free,
			Removable:  kind == "removable",
			System:     sysLetter != 0 && letter == sysLetter,
		})
	}
	return list, nil
}

// systemLetter returns the upper-case letter of a value such as "C:" or "C:\",
// or 0 when there is none.
func systemLetter(v string) byte {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[1] == ':' && isLetter(v[0]) {
		return upper(v[0])
	}
	return 0
}

func isLetter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

func upper(b byte) byte {
	if b >= 'a' && b <= 'z' {
		return b - 'a' + 'A'
	}
	return b
}

// letterOf reads a drive letter given as "E" or as the character code 69, and
// returns it in upper case, or 0 when it is neither.
func letterOf(raw json.RawMessage) byte {
	s := rawString(raw)
	if len(s) == 1 && isLetter(s[0]) {
		return upper(s[0])
	}
	if n := rawNumber(raw); n < 128 && isLetter(byte(n)) {
		return upper(byte(n))
	}
	return 0
}

// driveType returns the drive type in lower case without separators
// ("removable", "fixed", "cdrom"), accepting the name or the numeric code.
func driveType(raw json.RawMessage) string {
	s := rawString(raw)
	if s == "" {
		s = strconv.FormatUint(rawNumber(raw), 10)
	}
	s = strings.ToLower(strings.NewReplacer("-", "", " ", "", "_", "").Replace(s))
	switch s {
	case "2":
		return "removable"
	case "3":
		return "fixed"
	case "4":
		return "remote"
	case "5":
		return "cdrom"
	}
	return s
}

// rawString returns the value of a JSON string, or "" for null, a missing value
// or anything that is not a string.
func rawString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// rawNumber returns the value of a JSON number, or 0 for null, a missing value,
// a negative number or anything that is not a number.
func rawNumber(raw json.RawMessage) uint64 {
	t := strings.TrimSpace(string(raw))
	if t == "" || t == "null" {
		return 0
	}
	if n, err := strconv.ParseUint(t, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil && f > 0 && f < 1<<63 {
		return uint64(f)
	}
	return 0
}
