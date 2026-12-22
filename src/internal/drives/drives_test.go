package drives

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

const gib = uint64(1) << 30

// powershellArray is the output of the Windows query on a PC with a system disk,
// a data disk without a label, two removable drives, a DVD drive, a partition
// with no file system, and two volumes that PowerShell wrote in an odd way.
const powershellArray = `[{"DriveLetter":"C","FileSystemLabel":"Windows-SSD","FileSystem":"NTFS","DriveType":"Fixed","Size":1021821579264,"SizeRemaining":55308529664},` +
	`{"DriveLetter":"D","FileSystemLabel":null,"FileSystem":"NTFS","DriveType":"Fixed","Size":2000396742656,"SizeRemaining":1500000000000},` +
	`{"DriveLetter":"E","FileSystemLabel":"USB STICK","FileSystem":"exFAT","DriveType":"Removable","Size":128000000000,"SizeRemaining":127000000000},` +
	`{"DriveLetter":"F","FileSystemLabel":"OLD CARD","FileSystem":"FAT32","DriveType":"Removable","Size":15920000000,"SizeRemaining":15900000000},` +
	`{"DriveLetter":"G","FileSystemLabel":"INSTALL","FileSystem":"CDFS","DriveType":"CD-ROM","Size":4700000000,"SizeRemaining":0},` +
	`{"DriveLetter":"H","FileSystemLabel":"","FileSystem":"","DriveType":"Fixed","Size":0,"SizeRemaining":0},` +
	`{"DriveLetter":73,"FileSystemLabel":"CODED","FileSystem":"NTFS","DriveType":2,"Size":64000000000,"SizeRemaining":null},` +
	`{"DriveLetter":"J","FileSystemLabel":"ODD","FileSystem":"NTFS","DriveType":"Fixed","Size":1000,"SizeRemaining":5000}]`

const powershellSingle = `{"DriveLetter":"C","FileSystemLabel":"Windows-SSD","FileSystem":"NTFS","DriveType":"Fixed","Size":1021821579264,"SizeRemaining":55308529664}`

func TestParseWindowsVolumesArray(t *testing.T) {
	got, err := parseWindowsVolumes(powershellArray, "C:")
	if err != nil {
		t.Fatal(err)
	}
	want := []Drive{
		{Path: `C:\`, Label: "Windows-SSD", FileSystem: "NTFS", SizeBytes: 1021821579264, FreeBytes: 55308529664, System: true},
		{Path: `D:\`, FileSystem: "NTFS", SizeBytes: 2000396742656, FreeBytes: 1500000000000},
		{Path: `E:\`, Label: "USB STICK", FileSystem: "exFAT", SizeBytes: 128000000000, FreeBytes: 127000000000, Removable: true},
		{Path: `F:\`, Label: "OLD CARD", FileSystem: "FAT32", SizeBytes: 15920000000, FreeBytes: 15900000000, Removable: true},
		{Path: `I:\`, Label: "CODED", FileSystem: "NTFS", SizeBytes: 64000000000, Removable: true},
		{Path: `J:\`, Label: "ODD", FileSystem: "NTFS", SizeBytes: 1000, FreeBytes: 1000}, // free space never exceeds the size
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseWindowsVolumes:\n got %+v\nwant %+v", got, want)
	}
}

func TestParseWindowsVolumesSingleObject(t *testing.T) {
	got, err := parseWindowsVolumes(" \ufeff"+powershellSingle+"\r\n", `c:\`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Drive{{Path: `C:\`, Label: "Windows-SSD", FileSystem: "NTFS", SizeBytes: 1021821579264, FreeBytes: 55308529664, System: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestParseWindowsVolumesEdgeCases(t *testing.T) {
	if got, err := parseWindowsVolumes("  \r\n", "C:"); err != nil || len(got) != 0 {
		t.Fatalf("blank output must give an empty list, got %+v, %v", got, err)
	}
	if got, err := parseWindowsVolumes("[]", "C:"); err != nil || len(got) != 0 {
		t.Fatalf("an empty array must give an empty list, got %+v, %v", got, err)
	}
	for _, bad := range []string{"not json", "[{", `{"DriveLetter":`} {
		if _, err := parseWindowsVolumes(bad, "C:"); err == nil {
			t.Errorf("parseWindowsVolumes(%q) must fail", bad)
		}
	}
	// One broken element must not hide the others.
	got, err := parseWindowsVolumes(`[7, null, "x", {"DriveLetter":"E","FileSystem":"exFAT","DriveType":"Removable","Size":10,"SizeRemaining":4}]`, "")
	if err != nil || len(got) != 1 || got[0].Path != `E:\` || got[0].System {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestSystemLetter(t *testing.T) {
	for in, want := range map[string]byte{"C:": 'C', "d:": 'D', `E:\`: 'E', " C: ": 'C', "": 0, "C": 0, "1:": 0, `\\server`: 0} {
		if got := systemLetter(in); got != want {
			t.Errorf("systemLetter(%q) = %q, want %q", in, got, want)
		}
	}
}

const procMounts = `sysfs /sys sysfs rw,nosuid,nodev,noexec,relatime 0 0
proc /proc proc rw,nosuid,nodev,noexec,relatime 0 0
/dev/nvme0n1p2 / ext4 rw,relatime,errors=remount-ro 0 0
tmpfs /run tmpfs rw,nosuid,nodev,noexec,relatime,size=1625420k,mode=755 0 0
/dev/nvme0n1p1 /boot/efi vfat rw,relatime,fmask=0077,dmask=0077 0 0
/dev/sdb1 /media/alice/MY\040STICK exfat rw,nosuid,nodev,relatime,uid=1000 0 0
/dev/sdc1 /run/media/alice/CAMERA vfat rw,nosuid,nodev,relatime 0 0
/dev/sdd1 /mnt/data ext4 rw,relatime 0 0
/dev/loop3 /snap/core/1234 squashfs ro,nodev,relatime 0 0
/dev/sde1 /media/alice/BROKEN ntfs3 rw,relatime 0 0
//nas/share /mnt/nas cifs rw,relatime 0 0
/dev/sdf1 /mnt/old ext4 rw 0 0
/dev/sdg1 /mnt/old ntfs3 rw 0 0
`

const dfRoot = `Filesystem     1-blocks        Used   Available Capacity Mounted on
/dev/nvme0n1p2 502392410112 98765432100 378000000000      21% /
`

const dfStick = `Filesystem       1-blocks      Used   Available Capacity Mounted on
/dev/sdb1     31914983424 914983424 31000000000       3% /media/alice/MY STICK
`

func linuxProbes() Probes {
	df := map[string]string{
		"/":                       dfRoot,
		"/media/alice/MY STICK":   dfStick,
		"/run/media/alice/CAMERA": "Filesystem 1-blocks Used Available Capacity Mounted on\n/dev/sdc1 15920000000 1000000 15919000000 1% /run/media/alice/CAMERA\n",
		"/mnt/data":               "Filesystem 1-blocks Used Available Capacity Mounted on\n/dev/sdd1 1000204886016 300000000000 700204886016 30% /mnt/data\n",
		"/mnt/old":                "Filesystem 1-blocks Used Available Capacity Mounted on\n/dev/sdg1 2000000000000 1000000000000 1000000000000 50% /mnt/old\n",
	}
	return Probes{
		GOOS:     "linux",
		ReadFile: func(path string) ([]byte, error) { return []byte(procMounts), nil },
		Run: func(name string, args ...string) (string, error) {
			if name != "df" || len(args) != 3 || args[0] != "-P" || args[1] != "-B1" {
				return "", errors.New("unexpected command " + name + " " + strings.Join(args, " "))
			}
			out, ok := df[args[2]]
			if !ok {
				return "", errors.New("df: " + args[2] + ": No such file or directory")
			}
			return out, nil
		},
		Stat: func(string) (os.FileInfo, error) { return nil, nil },
	}
}

func TestParseMounts(t *testing.T) {
	got := parseMounts("/dev/sdb1 /media/alice/MY\\040STICK exfat rw 0 0\n\nshort line\r\n/dev/sdc1 /mnt/tab\\011x ext4 rw 0 0\n")
	want := []mount{
		{Source: "/dev/sdb1", MountPoint: "/media/alice/MY STICK", FSType: "exfat"},
		{Source: "/dev/sdc1", MountPoint: "/mnt/tab\tx", FSType: "ext4"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestUnescapeMount(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:       "plain",
		`a\040b`:      "a b",
		`a\134b`:      `a\b`,
		`a\012b`:      "a\nb",
		`a\040\040b`:  "a  b",
		`a\04`:        `a\04`,
		`a\9990`:      `a\9990`,
		`a\400`:       `a\400`, // would not fit in a byte
		`trailing\\`:  `trailing\\`,
		`\040`:        " ",
		`caf\303\251`: "caf" + string([]byte{0xc3, 0xa9}),
	} {
		if got := unescapeMount(in); got != want {
			t.Errorf("unescapeMount(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseDFLinux(t *testing.T) {
	rows := parseDF(dfStick, 1)
	want := []dfRow{{Source: "/dev/sdb1", SizeBytes: 31914983424, FreeBytes: 31000000000, MountPoint: "/media/alice/MY STICK"}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("got %+v, want %+v", rows, want)
	}
	if got := parseDF("", 1); len(got) != 0 {
		t.Fatalf("empty output gave %+v", got)
	}
	if got := parseDF("df: cannot read\nFilesystem 1-blocks Used Available Capacity Mounted on\n", 1); len(got) != 0 {
		t.Fatalf("a header and an error gave %+v", got)
	}
	// A size that cannot be held in 64 bits is skipped.
	if got := parseDF("/dev/x 18446744073709551615 1 1 1% /mnt/x\n", 1024); len(got) != 0 {
		t.Fatalf("overflowing size gave %+v", got)
	}
}

func TestListLinux(t *testing.T) {
	got, err := List(linuxProbes())
	if err != nil {
		t.Fatal(err)
	}
	want := []Drive{
		{Path: "/media/alice/MY STICK", Label: "MY STICK", FileSystem: "exFAT", SizeBytes: 31914983424, FreeBytes: 31000000000, Removable: true},
		{Path: "/run/media/alice/CAMERA", Label: "CAMERA", FileSystem: "FAT32", SizeBytes: 15920000000, FreeBytes: 15919000000, Removable: true},
		{Path: "/mnt/data", Label: "data", FileSystem: "ext4", SizeBytes: 1000204886016, FreeBytes: 700204886016},
		{Path: "/mnt/old", Label: "old", FileSystem: "NTFS", SizeBytes: 2000000000000, FreeBytes: 1000000000000}, // the later mount hides the first
		{Path: "/", FileSystem: "ext4", SizeBytes: 502392410112, FreeBytes: 378000000000, System: true},
	}
	// "/run/media/..." sorts before "/media/..." only if paths were compared
	// alone, so check the groups separately from the order inside the group.
	sortDrives(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got:\n%+v\nwant:\n%+v", got, want)
	}
	if !got[0].Removable || !got[1].Removable || got[len(got)-1].Path != "/" {
		t.Fatalf("removable drives must come first and the system drive last: %+v", got)
	}
}

func TestListLinuxSkipsUnreadableVolumes(t *testing.T) {
	p := linuxProbes()
	p.Stat = func(path string) (os.FileInfo, error) {
		if path == "/mnt/data" {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}
	got, err := List(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range got {
		if d.Path == "/mnt/data" {
			t.Fatalf("a mount point that cannot be seen must be skipped: %+v", got)
		}
		if strings.HasSuffix(d.Path, "BROKEN") {
			t.Fatalf("a volume whose df failed must be skipped: %+v", got)
		}
	}
	if len(got) != 4 {
		t.Fatalf("the other volumes must stay, got %+v", got)
	}
}

func TestListLinuxErrors(t *testing.T) {
	p := linuxProbes()
	p.ReadFile = func(string) ([]byte, error) { return nil, errors.New("denied") }
	if _, err := List(p); err == nil {
		t.Fatal("an unreadable /proc/mounts must be an error")
	}
	p = linuxProbes()
	p.Run = nil
	if _, err := List(p); err == nil {
		t.Fatal("a missing Run probe must be an error")
	}
}

const dfMac = `Filesystem          1024-blocks      Used Available Capacity iused      ifree %iused  Mounted on
/dev/disk3s1s1        971350180  15204412 508283392     3%  426301 5082833920    0%   /
devfs                       219       219         0   100%     758          0  100%   /dev
/dev/disk3s6          971350180   6291456 508283392     2%       2 5082833920    0%   /System/Volumes/VM
/dev/disk3s5          971350180 435000000 508283392    47% 1750000 5082833920    0%   /System/Volumes/Data
map auto_home                 0         0         0   100%       0          0  100%   /System/Volumes/Data/home
/dev/disk4s1           62500000     12500  62487500     1%      16 4294967263    0%   /Volumes/MY USB
/dev/disk5s1          976490576 123456789 853033787    13%       0          0  100%   /Volumes/Backup Disk
/dev/disk3s1s1        971350180  15204412 508283392     3%  426301 5082833920    0%   /Volumes/Macintosh HD
/dev/disk6s1            1000000    500000    500000    50%       0          0    -    /Volumes/com.apple.TimeMachine.localsnapshots/Backups
`

func darwinProbes() Probes {
	return Probes{
		GOOS: "darwin",
		Run: func(name string, args ...string) (string, error) {
			if name != "df" || len(args) != 1 || args[0] != "-k" {
				return "", errors.New("unexpected command " + name)
			}
			return dfMac, nil
		},
		Stat: func(string) (os.FileInfo, error) { return nil, nil },
	}
}

func TestParseDFMac(t *testing.T) {
	rows := parseDF(dfMac, 1024)
	if len(rows) != 9 {
		t.Fatalf("want 9 rows, got %d: %+v", len(rows), rows)
	}
	if rows[5].MountPoint != "/Volumes/MY USB" || rows[5].Source != "/dev/disk4s1" ||
		rows[5].SizeBytes != 62500000*1024 || rows[5].FreeBytes != 62487500*1024 {
		t.Fatalf("a mount point with a space was not read: %+v", rows[5])
	}
	if rows[4].Source != "map auto_home" || rows[4].MountPoint != "/System/Volumes/Data/home" {
		t.Fatalf("a source with a space was not read: %+v", rows[4])
	}
}

func TestListDarwin(t *testing.T) {
	got, err := List(darwinProbes())
	if err != nil {
		t.Fatal(err)
	}
	want := []Drive{
		{Path: "/Volumes/Backup Disk", Label: "Backup Disk", SizeBytes: 976490576 * 1024, FreeBytes: 853033787 * 1024},
		{Path: "/Volumes/MY USB", Label: "MY USB", SizeBytes: 62500000 * 1024, FreeBytes: 62487500 * 1024},
		{Path: "/", SizeBytes: 971350180 * 1024, FreeBytes: 508283392 * 1024, System: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got:\n%+v\nwant:\n%+v", got, want)
	}
}

func TestListDarwinErrorsAndMissingVolume(t *testing.T) {
	p := darwinProbes()
	p.Run = func(string, ...string) (string, error) { return "", errors.New("boom") }
	if _, err := List(p); err == nil {
		t.Fatal("a failing df must be an error")
	}
	p = darwinProbes()
	p.Stat = func(path string) (os.FileInfo, error) {
		if path == "/Volumes/MY USB" {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}
	got, err := List(p)
	if err != nil || len(got) != 2 {
		t.Fatalf("an unreadable volume must be skipped, got %+v, %v", got, err)
	}
}

func TestListWindows(t *testing.T) {
	var gotName string
	var gotArgs []string
	p := Probes{
		GOOS: "windows",
		Run: func(name string, args ...string) (string, error) {
			gotName, gotArgs = name, args
			return powershellArray, nil
		},
		Getenv: func(key string) string {
			if key == "SystemDrive" {
				return "C:"
			}
			return ""
		},
	}
	got, err := List(p)
	if err != nil {
		t.Fatal(err)
	}
	if gotName != "powershell" || len(gotArgs) != 4 || gotArgs[0] != "-NoProfile" || gotArgs[1] != "-NonInteractive" ||
		gotArgs[2] != "-Command" || !strings.Contains(gotArgs[3], "Get-Volume") || !strings.Contains(gotArgs[3], "ConvertTo-Json -Compress") {
		t.Fatalf("unexpected command %q %q", gotName, gotArgs)
	}
	var paths []string
	for _, d := range got {
		paths = append(paths, d.Path)
	}
	// Removable (E, F, I), then other non-system (D, J), then the system drive (C).
	if want := []string{`E:\`, `F:\`, `I:\`, `D:\`, `J:\`, `C:\`}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("order %q, want %q", paths, want)
	}
	if got[0].FileSystem != "exFAT" || got[1].FileSystem != "FAT32" || got[5].FileSystem != "NTFS" || !got[5].System {
		t.Fatalf("file systems or system flag wrong: %+v", got)
	}
}

func TestListWindowsSingleVolumeAndErrors(t *testing.T) {
	p := Probes{GOOS: "windows", Run: func(string, ...string) (string, error) { return powershellSingle, nil }}
	got, err := List(p) // no Getenv: nothing is marked as the system drive
	if err != nil || len(got) != 1 || got[0].System {
		t.Fatalf("got %+v, %v", got, err)
	}
	p.Run = func(string, ...string) (string, error) { return "", errors.New("powershell not found") }
	if _, err := List(p); err == nil || !strings.Contains(err.Error(), "PowerShell") {
		t.Fatalf("a failing PowerShell must be an error that names it, got %v", err)
	}
	p.Run = func(string, ...string) (string, error) { return "Get-Volume: access denied", nil }
	if _, err := List(p); err == nil {
		t.Fatal("output that is not JSON must be an error")
	}
	p.Run = nil
	if _, err := List(p); err == nil {
		t.Fatal("a missing Run probe must be an error")
	}
}

func TestListOtherSystemsIsEmpty(t *testing.T) {
	for _, goos := range []string{"freebsd", "plan9", ""} {
		got, err := List(Probes{GOOS: goos})
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("GOOS %q: got %#v, %v; want an empty, non-nil list and no error", goos, got, err)
		}
	}
}

func TestSortDrives(t *testing.T) {
	list := []Drive{
		{Path: `C:\`, System: true},
		{Path: `Z:\`, Removable: true},
		{Path: `d:\`},
		{Path: `B:\`},
		{Path: `E:\`, Removable: true},
		{Path: `A:\`, Removable: true, System: true}, // a removable system drive is still last
	}
	sortDrives(list)
	var got []string
	for _, d := range list {
		got = append(got, d.Path)
	}
	if want := []string{`E:\`, `Z:\`, `B:\`, `d:\`, `A:\`, `C:\`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNormalizeFS(t *testing.T) {
	for in, want := range map[string]string{
		"vfat": "FAT32", "msdos": "FAT32", "FAT32": "FAT32", "exfat": "exFAT", "exFAT": "exFAT",
		"ntfs": "NTFS", "ntfs3": "NTFS", "NTFS": "NTFS", "ext4": "ext4", "APFS": "apfs",
		"fuseblk": "", "fuse": "", "": "", "  ": "",
	} {
		if got := normalizeFS(in); got != want {
			t.Errorf("normalizeFS(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFSTypeForPath(t *testing.T) {
	mounts := parseMounts(procMounts)
	for dir, want := range map[string]string{
		"/":                                 "ext4",
		"/home/alice/packs":                 "ext4",
		"/boot/efi":                         "FAT32",
		"/boot/efi/EFI":                     "FAT32",
		"/boot/efilike":                     "ext4", // not inside /boot/efi
		"/media/alice/MY STICK":             "exFAT",
		"/media/alice/MY STICK/pack/models": "exFAT",
		"/mnt/old/x":                        "NTFS", // the later mount wins
		"/mnt/nas":                          "cifs",
		"relative":                          "",
	} {
		if got := fsTypeForPath(mounts, dir); got != want {
			t.Errorf("fsTypeForPath(%q) = %q, want %q", dir, got, want)
		}
	}
	if got := fsTypeForPath(nil, "/x"); got != "" {
		t.Errorf("no mounts must give an empty name, got %q", got)
	}
}

func TestDefaultProbes(t *testing.T) {
	p := DefaultProbes()
	if p.GOOS == "" || p.Run == nil || p.ReadFile == nil || p.Getenv == nil || p.Stat == nil {
		t.Fatalf("every probe must be set: %+v", p)
	}
}

func TestDescribeTempDir(t *testing.T) {
	dir := t.TempDir()
	info, err := Describe(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Exists {
		t.Fatal("an existing folder must have Exists true")
	}
	if info.Path == "" || !strings.EqualFold(strings.TrimRight(info.Path, `\/`), strings.TrimRight(dir, `\/`)) {
		t.Errorf("Path = %q, want %q", info.Path, dir)
	}
	if info.SizeBytes <= info.FreeBytes {
		t.Errorf("SizeBytes %d must be greater than FreeBytes %d", info.SizeBytes, info.FreeBytes)
	}
	if info.FreeBytes == 0 {
		t.Error("the test machine has no free space at all: FreeBytes is 0")
	}
	if info.SizeBytes < gib/1024 {
		t.Errorf("SizeBytes %d is implausibly small", info.SizeBytes)
	}
	t.Logf("Describe(%s) = %+v", dir, info)
}

func TestDescribeFile(t *testing.T) {
	file := dirWithFile(t)
	info, err := Describe(file)
	if err != nil || !info.Exists || info.SizeBytes == 0 {
		t.Fatalf("a file is described by its volume, got %+v, %v", info, err)
	}
}

func TestDescribeMissingPath(t *testing.T) {
	dir := t.TempDir()
	missing := dir + string(os.PathSeparator) + "not" + string(os.PathSeparator) + "here"
	info, err := Describe(missing)
	if err != nil {
		t.Fatalf("a missing path is not an error: %v", err)
	}
	if info.Exists || info.SizeBytes != 0 || info.FreeBytes != 0 || info.FileSystem != "" || info.Path == "" {
		t.Fatalf("a missing path must give Exists false and no sizes, got %+v", info)
	}
	// A path that runs through a file cannot exist either.
	through, err := Describe(dirWithFile(t) + string(os.PathSeparator) + "child")
	if err != nil || through.Exists {
		t.Fatalf("a path through a file must give Exists false, got %+v, %v", through, err)
	}
}

func TestDescribeEmptyPath(t *testing.T) {
	for _, in := range []string{"", "   "} {
		if _, err := Describe(in); err == nil {
			t.Errorf("Describe(%q) must fail", in)
		}
	}
}

func TestDescribeRelativePathIsAbsolute(t *testing.T) {
	info, err := Describe(".")
	if err != nil || !info.Exists {
		t.Fatalf("got %+v, %v", info, err)
	}
	if !strings.HasPrefix(info.Path, string(os.PathSeparator)) && !(len(info.Path) > 2 && info.Path[1] == ':') {
		t.Errorf("Path %q must be absolute", info.Path)
	}
}

// dirWithFile creates a small file in a fresh temporary folder and returns its path.
func dirWithFile(t *testing.T) string {
	t.Helper()
	file := t.TempDir() + string(os.PathSeparator) + "a.txt"
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}
