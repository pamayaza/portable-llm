// Package diskformat formats a removable drive from the wizard, so a person
// does not have to leave the program to make a USB stick that can hold large
// models (FAT32 cannot hold a file of 4 GiB or more).
//
// It is the one place where the program erases something that is not its own
// pack, so every rule here is deliberately strict and checked again at the
// moment of the call: the drive must be in a fresh list of the drives, it must
// be removable, it must not be the system drive or a drive the wizard is
// running from or building on, and the person must have typed its drive
// letter. Only Windows is supported: Format-Volume needs administrator
// rights, which Windows asks for with its own prompt.
package diskformat

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/pamayaza/portable-llm/src/internal/drives"
)

// FS is a file system the wizard can create.
type FS string

const (
	// ExFAT has no 4 GiB limit and is read by Windows, macOS and Linux.
	ExFAT FS = "exfat"
	// NTFS has no 4 GiB limit; macOS reads it but does not write to it.
	NTFS FS = "ntfs"
)

// DefaultLabel is the volume name used when the person gives none.
const DefaultLabel = "PORTABLELLM"

// maxLabel is the longest volume name both file systems accept (exFAT: 11).
const maxLabel = 11

// timeout bounds the whole call: the administrator prompt waits for a person.
const timeout = 5 * time.Minute

var (
	labelRe  = regexp.MustCompile(`^[A-Za-z0-9 _-]*$`)
	letterRe = regexp.MustCompile(`^([A-Za-z]):\\?$`)
)

// Request is what the page sends.
type Request struct {
	// Path is the drive root as the drive list shows it, such as `E:\`.
	Path string
	// FS is the file system to create.
	FS FS
	// Label is the new volume name; empty means DefaultLabel.
	Label string
	// Confirm is what the person typed: the drive letter, with or without ":".
	Confirm string
	// Size, CurrentFS and CurrentLabel describe the drive as the page showed it
	// to the person. They must still match the drive on that letter: a stick
	// pulled and replaced by another one, which Windows gave the same letter,
	// is refused.
	Size         uint64
	CurrentFS    string
	CurrentLabel string
}

// Letter returns the upper-case drive letter of path, or an error when path is
// not the root of a lettered drive.
func Letter(path string) (byte, error) {
	m := letterRe.FindStringSubmatch(strings.TrimSpace(path))
	if m == nil {
		return 0, fmt.Errorf("%q is not a drive such as E:\\", path)
	}
	return byte(strings.ToUpper(m[1])[0]), nil
}

// Check decides whether req may be carried out. list is a fresh list of the
// drives; systemRoot is the root of the drive that holds the operating system;
// busy are paths the wizard is using (its own program, the folder it was
// started in, the pack it is building): a drive that holds any of them is
// refused. On success it returns the drive and the label to use.
func Check(goos string, req Request, list []drives.Drive, systemRoot string, busy []string) (drives.Drive, string, error) {
	if goos != "windows" {
		return drives.Drive{}, "", errors.New("formatting from the wizard works on Windows only. Format the stick with your system's disk tool (exFAT or NTFS) and then choose it here")
	}
	if req.FS != ExFAT && req.FS != NTFS {
		return drives.Drive{}, "", errors.New("choose exFAT or NTFS")
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = DefaultLabel
	}
	if len(label) > maxLabel || !labelRe.MatchString(label) {
		return drives.Drive{}, "", fmt.Errorf("the name of the drive can have up to %d letters, digits, spaces, '-' or '_'", maxLabel)
	}
	letter, err := Letter(req.Path)
	if err != nil {
		return drives.Drive{}, "", err
	}
	typed := strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(req.Confirm)), ":")
	if typed != string(letter) {
		return drives.Drive{}, "", fmt.Errorf("to confirm, type the drive letter (%c) exactly", letter)
	}
	if sys, err := Letter(systemRoot); err == nil && sys == letter {
		return drives.Drive{}, "", errors.New("this is the drive that holds Windows; the wizard never formats it")
	}
	var found *drives.Drive
	for i := range list {
		if l, err := Letter(list[i].Path); err == nil && l == letter {
			found = &list[i]
			break
		}
	}
	if found == nil {
		return drives.Drive{}, "", fmt.Errorf("drive %c: is not in the list of drives any more; plug the stick in again and refresh the list", letter)
	}
	if found.System {
		return drives.Drive{}, "", errors.New("this is the drive that holds Windows; the wizard never formats it")
	}
	if !found.Removable {
		return drives.Drive{}, "", fmt.Errorf("drive %c: is not a removable drive (Windows lists it as a fixed disk), so the wizard will not format it. Use Windows' own disk tool if you are sure", letter)
	}
	for _, p := range busy {
		if l, err := Letter(volumeRoot(p)); err == nil && l == letter {
			return drives.Drive{}, "", fmt.Errorf("the wizard is using drive %c: (%s), so it cannot format it", letter, p)
		}
	}
	if req.Size == 0 || req.Size != found.SizeBytes || !strings.EqualFold(req.CurrentFS, found.FileSystem) || req.CurrentLabel != found.Label {
		return drives.Drive{}, "", fmt.Errorf("drive %c: is not the drive you were shown (its size, name or file system changed); refresh the list and choose it again", letter)
	}
	return *found, label, nil
}

// volumeRoot returns the `X:\` part of a Windows path, or "" for anything else.
func volumeRoot(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && p[1] == ':' {
		return p[:2] + `\`
	}
	return ""
}

// Script returns the PowerShell program that formats the drive. It is built
// only from values Check has validated (a letter, one of two file systems and
// a label of letters, digits, spaces, '-' and '_'). It formats directly when
// the program already runs as administrator and otherwise starts one
// elevated PowerShell for the one command, so Windows shows its own prompt.
// It prints exactly one line that starts with FORMAT-OK, FORMAT-CANCELLED or
// FORMAT-FAILED.
func Script(letter byte, fs FS, label string, size uint64) string {
	fsName := "exFAT"
	if fs == NTFS {
		fsName = "NTFS"
	}
	// The elevated command checks the drive once more, right before it erases
	// it: the stick could have been pulled and another drive given its letter
	// since Check ran. It must still be a removable volume of the size the
	// person was shown, on a disk that is neither the boot nor the system disk.
	inner := fmt.Sprintf("$ErrorActionPreference='Stop'; try { "+
		"$v = Get-Volume -DriveLetter %[1]c; if ($v.DriveType -ne 'Removable') { throw 'drive %[1]c: is not a removable drive any more' }; "+
		"if ([uint64]$v.Size -ne %[4]d) { throw 'drive %[1]c: is not the drive you were shown (its size changed)' }; "+
		"$d = Get-Partition -DriveLetter %[1]c | Get-Disk; if ($d.IsBoot -or $d.IsSystem) { throw 'drive %[1]c: is on the disk that holds Windows' }; "+
		"Format-Volume -DriveLetter %[1]c -FileSystem %[2]s -NewFileSystemLabel '%[3]s' -Confirm:$false -Force | Out-Null; exit 0 "+
		"} catch { [IO.File]::WriteAllText('@@LOGPATH@@', $_.Exception.Message); exit 2 }", letter, fsName, label, size)
	return `$ErrorActionPreference = 'Stop'
$log = Join-Path $env:TEMP ('pllm-format-' + [guid]::NewGuid().ToString('N') + '.log')
$inner = '` + strings.ReplaceAll(inner, "'", "''") + `'.Replace('@@LOGPATH@@', $log.Replace("'", "''"))
$enc = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($inner))
$ps = Join-Path $PSHOME 'powershell.exe'
$admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
try {
  if ($admin) {
    $p = Start-Process -FilePath $ps -ArgumentList '-NoProfile','-NonInteractive','-EncodedCommand',$enc -Wait -PassThru -WindowStyle Hidden
  } else {
    $p = Start-Process -FilePath $ps -Verb RunAs -ArgumentList '-NoProfile','-NonInteractive','-EncodedCommand',$enc -Wait -PassThru -WindowStyle Hidden
  }
} catch {
  Write-Output 'FORMAT-CANCELLED'
  exit 0
}
if ($p.ExitCode -eq 0) { Write-Output 'FORMAT-OK'; exit 0 }
$msg = 'Windows could not format the drive.'
if (Test-Path -LiteralPath $log) { $msg = ((Get-Content -Raw -LiteralPath $log) -replace '\s+', ' ').Trim(); Remove-Item -LiteralPath $log -Force -ErrorAction SilentlyContinue }
Write-Output ('FORMAT-FAILED: ' + $msg)
exit 0
`
}

// EncodedCommand returns script as the value of PowerShell's -EncodedCommand
// (base64 of UTF-16LE), so no quoting of the script can go wrong.
func EncodedCommand(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}

// Result words what the script printed.
func Result(out string) error {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "FORMAT-OK":
			return nil
		case line == "FORMAT-CANCELLED":
			return errors.New("the administrator prompt was cancelled, so nothing was formatted")
		case strings.HasPrefix(line, "FORMAT-FAILED:"):
			msg := strings.TrimSpace(strings.TrimPrefix(line, "FORMAT-FAILED:"))
			if len(msg) > 300 {
				msg = msg[:300]
			}
			return fmt.Errorf("Windows could not format the drive: %s", msg)
		}
	}
	return errors.New("Windows gave no answer to the format request, so the drive was probably not formatted")
}

// Run formats the drive for a request that Check accepted.
func Run(ctx context.Context, d drives.Drive, fs FS, label string) error {
	letter, err := Letter(d.Path)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", EncodedCommand(Script(letter, fs, label, d.SizeBytes)))
	cmd.SysProcAttr = hideWindow()
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New("the format took longer than 5 minutes, so the wizard stopped waiting. Windows may still be formatting the drive: wait until it finishes, look at the drive in File Explorer, and refresh the list before you try again")
		}
		return fmt.Errorf("cannot run PowerShell to format the drive: %w", err)
	}
	return Result(out.String())
}
