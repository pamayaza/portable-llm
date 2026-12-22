package diskformat

import (
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/pamayaza/portable-llm/src/internal/drives"
)

func stick() drives.Drive {
	return drives.Drive{Path: `E:\`, Label: "USB", FileSystem: "FAT32", SizeBytes: 16 << 30, Removable: true}
}

func sysDrive() drives.Drive {
	return drives.Drive{Path: `C:\`, Label: "Windows", FileSystem: "NTFS", SizeBytes: 500 << 30, System: true}
}

func fixed() drives.Drive {
	return drives.Drive{Path: `D:\`, Label: "Data", FileSystem: "NTFS", SizeBytes: 1 << 40}
}

func req() Request {
	return Request{Path: `E:\`, FS: ExFAT, Label: "MYSTICK", Confirm: "E", Size: 16 << 30, CurrentFS: "FAT32", CurrentLabel: "USB"}
}

func TestCheckAcceptsARemovableDrive(t *testing.T) {
	d, label, err := Check("windows", req(), []drives.Drive{sysDrive(), stick()}, `C:\`, nil)
	if err != nil || d.Path != `E:\` || label != "MYSTICK" {
		t.Fatalf("got %+v %q %v", d, label, err)
	}
}

func TestCheckConfirmationForms(t *testing.T) {
	for _, c := range []string{"E", "e", "E:", " e: "} {
		r := req()
		r.Confirm = c
		if _, _, err := Check("windows", r, []drives.Drive{stick()}, `C:\`, nil); err != nil {
			t.Errorf("confirm %q refused: %v", c, err)
		}
	}
	for _, c := range []string{"", "D", "F:", "E:\\", "yes", "EE"} {
		r := req()
		r.Confirm = c
		if _, _, err := Check("windows", r, []drives.Drive{stick()}, `C:\`, nil); err == nil {
			t.Errorf("confirm %q must be refused", c)
		}
	}
}

func TestCheckRefusals(t *testing.T) {
	cases := []struct {
		name  string
		goos  string
		mod   func(*Request)
		list  []drives.Drive
		sys   string
		busy  []string
		match string
	}{
		{"not windows", "linux", nil, []drives.Drive{stick()}, `C:\`, nil, "Windows only"},
		{"system drive by flag", "windows", func(r *Request) { r.Path, r.Confirm = `C:\`, "C" }, []drives.Drive{sysDrive()}, `C:\`, nil, "holds Windows"},
		{"system drive by root", "windows", func(r *Request) { r.Path, r.Confirm = `C:\`, "C" }, []drives.Drive{{Path: `C:\`, Removable: true}}, `C:\`, nil, "holds Windows"},
		{"fixed disk", "windows", func(r *Request) { r.Path, r.Confirm = `D:\`, "D" }, []drives.Drive{fixed()}, `C:\`, nil, "not a removable"},
		{"drive gone", "windows", nil, []drives.Drive{sysDrive()}, `C:\`, nil, "not in the list"},
		{"bad file system", "windows", func(r *Request) { r.FS = "fat32" }, []drives.Drive{stick()}, `C:\`, nil, "exFAT or NTFS"},
		{"empty file system", "windows", func(r *Request) { r.FS = "" }, []drives.Drive{stick()}, `C:\`, nil, "exFAT or NTFS"},
		{"quote in label", "windows", func(r *Request) { r.Label = "A'; Remove-Item C:\\ -Recurse #" }, []drives.Drive{stick()}, `C:\`, nil, "up to 11"},
		{"label too long", "windows", func(r *Request) { r.Label = "TWELVECHARS!" }, []drives.Drive{stick()}, `C:\`, nil, "up to 11"},
		{"label with dollar", "windows", func(r *Request) { r.Label = "$(calc)" }, []drives.Drive{stick()}, `C:\`, nil, "up to 11"},
		{"folder path", "windows", func(r *Request) { r.Path = `E:\models` }, []drives.Drive{stick()}, `C:\`, nil, "not a drive"},
		{"unc path", "windows", func(r *Request) { r.Path = `\\server\share` }, []drives.Drive{stick()}, `C:\`, nil, "not a drive"},
		{"wizard runs from it", "windows", nil, []drives.Drive{stick()}, `C:\`, []string{`E:\tools\llm-wizard.exe`}, "using drive E"},
		{"another stick on the letter (size)", "windows", func(r *Request) { r.Size = 8 << 30 }, []drives.Drive{stick()}, `C:\`, nil, "not the drive you were shown"},
		{"another stick on the letter (name)", "windows", func(r *Request) { r.CurrentLabel = "OTHER" }, []drives.Drive{stick()}, `C:\`, nil, "not the drive you were shown"},
		{"another stick on the letter (file system)", "windows", func(r *Request) { r.CurrentFS = "NTFS" }, []drives.Drive{stick()}, `C:\`, nil, "not the drive you were shown"},
		{"no size sent", "windows", func(r *Request) { r.Size = 0 }, []drives.Drive{stick()}, `C:\`, nil, "not the drive you were shown"},
		{"building on it", "windows", nil, []drives.Drive{stick()}, `C:\`, []string{`c:\x`, `e:\pack`}, "using drive E"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := req()
			if c.mod != nil {
				c.mod(&r)
			}
			_, _, err := Check(c.goos, r, c.list, c.sys, c.busy)
			if err == nil || !strings.Contains(err.Error(), c.match) {
				t.Fatalf("got %v, want an error containing %q", err, c.match)
			}
		})
	}
}

func TestCheckEmptyLabelUsesDefault(t *testing.T) {
	r := req()
	r.Label = "  "
	_, label, err := Check("windows", r, []drives.Drive{stick()}, `C:\`, nil)
	if err != nil || label != DefaultLabel {
		t.Fatalf("label %q err %v", label, err)
	}
}

func TestLetter(t *testing.T) {
	for in, want := range map[string]byte{`E:\`: 'E', `e:`: 'E', ` z:\ `: 'Z'} {
		if got, err := Letter(in); err != nil || got != want {
			t.Errorf("%q: %c %v", in, got, err)
		}
	}
	for _, in := range []string{"", `E:\a`, `1:\`, `EE:\`, `/mnt/usb`, `\\?\E:\`} {
		if _, err := Letter(in); err == nil {
			t.Errorf("%q must be refused", in)
		}
	}
}

func TestScriptCarriesOnlyTheValidatedValues(t *testing.T) {
	s := Script('E', NTFS, "MY STICK", 16<<30)
	for _, want := range []string{"-ne 17179869184", "Join-Path $PSHOME 'powershell.exe'", "-DriveLetter E", "-FileSystem NTFS", "DriveType -ne ''Removable''", "IsBoot -or $d.IsSystem", "-NewFileSystemLabel ''MY STICK''", "-Verb RunAs", "FORMAT-OK", "FORMAT-CANCELLED", "FORMAT-FAILED"} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	if strings.Contains(Script('F', ExFAT, "X", 1), "NTFS") {
		t.Error("exFAT script mentions NTFS")
	}
	if !strings.Contains(Script('F', ExFAT, "X", 1), "-FileSystem exFAT") {
		t.Error("exFAT script lacks the file system")
	}
}

func TestScriptKeepsALabelThatLooksLikeAPlaceholder(t *testing.T) {
	s := Script('E', ExFAT, "LOGPATH", 1)
	if !strings.Contains(s, "-NewFileSystemLabel ''LOGPATH''") || !strings.Contains(s, "''@@LOGPATH@@''") {
		t.Errorf("the label and the log placeholder must be different strings:\n%s", s)
	}
	if strings.Contains(s, "powershell.exe -") || strings.Contains(s, "Start-Process powershell.exe") {
		t.Error("PowerShell must be started by its full path, not by a bare name")
	}
}

func TestEncodedCommandRoundTrips(t *testing.T) {
	in := "Write-Output 'h\u00e9llo'"
	raw, err := base64.StdEncoding.DecodeString(EncodedCommand(in))
	if err != nil || len(raw)%2 != 0 {
		t.Fatal(err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(u)); got != in {
		t.Fatalf("got %q", got)
	}
}

func TestResult(t *testing.T) {
	if err := Result("noise\r\nFORMAT-OK\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := Result("FORMAT-CANCELLED\n"); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("got %v", err)
	}
	err := Result("FORMAT-FAILED: the drive is in use\n")
	if err == nil || !strings.Contains(err.Error(), "the drive is in use") {
		t.Fatalf("got %v", err)
	}
	if err := Result(""); err == nil {
		t.Fatal("no answer must be an error")
	}
	long := Result("FORMAT-FAILED: " + strings.Repeat("x", 1000))
	if long == nil || len(long.Error()) > 400 {
		t.Fatalf("a long message must be cut: %d", len(long.Error()))
	}
}
