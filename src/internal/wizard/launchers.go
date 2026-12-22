package wizard

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// selectorMarker is on the second line of the selector scripts, so the wizard
// can tell a script from a real llm-run program.
const selectorMarker = "# portable-llm: starts the llm-run program that fits this processor"

// selectorTail is shared by the Linux and macOS scripts: it checks the program,
// starts it, or runs a copy of it when the stick cannot mark files executable.
// SCRIPT and PREFIX are replaced by the file names of the system.
const selectorTail = `prog="$here/PREFIX$arch"
if [ ! -f "$prog" ]; then
  echo "llm-run: $prog is missing, so this pack cannot start on a $arch computer." >&2
  exit 1
fi
if [ -x "$prog" ]; then
  exec "$prog" "$@"
fi
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT INT TERM
cp "$prog" "$tmp/llm-run" && chmod +x "$tmp/llm-run" || { echo "llm-run: cannot make $prog executable." >&2; exit 1; }
"$tmp/llm-run" --pack "$here" "$@"
`

// linuxSelector is the "llm-run" file of a pack that holds Linux runtimes for
// both processors. Linux does not run x64 programs on an ARM PC, so the pack
// has one llm-run program per processor, and this script starts the right one.
//
// A stick formatted as exFAT keeps no execute permission, so the script cannot
// be started directly there: it is meant to be run as "sh llm-run", and it does
// not need the permission itself. When the program it starts has none either,
// it runs a copy from a temporary folder (--pack tells that copy where the pack is).
const linuxSelector = `#!/bin/sh
` + selectorMarker + `
# Start it with:  sh SCRIPT   (works on a stick that cannot mark files executable)
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd) || exit 1
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "llm-run: this processor ($(uname -m)) is not supported; the pack has programs for x86_64 and aarch64." >&2; exit 1 ;;
esac
` + selectorTail

// macosSelector is the "llm-run-macos" file of a pack with macOS runtimes for
// both chips. It does not rely on Rosetta (which may not be installed): each chip
// gets a program built for it. hw.optional.arm64 is 1 on an Apple chip even when
// the shell itself runs translated.
const macosSelector = `#!/bin/sh
` + selectorMarker + `
# Start it with:  sh SCRIPT   (works on a stick that cannot mark files executable)
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd) || exit 1
if [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = "1" ]; then
  arch=arm64
else
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    arm64) arch=arm64 ;;
    *) echo "llm-run: this processor ($(uname -m)) is not supported; the pack has programs for Intel and Apple chips." >&2; exit 1 ;;
  esac
fi
` + selectorTail

// archPicker describes how a system with a program per processor is packed.
type archPicker struct {
	os     string // system name
	script string // the file people start; also the selector script
	prefix string // programs are <prefix><arch>
	body   string
}

var pickers = []archPicker{
	{"linux", "llm-run", "llm-run-linux-", linuxSelector},
	{"macos", "llm-run-macos", "llm-run-macos-", macosSelector},
}

// selectorFor returns the selector of a system, if it has one.
func selectorFor(os string) (archPicker, bool) {
	for _, sel := range pickers {
		if sel.os == os {
			return sel, true
		}
	}
	return archPicker{}, false
}

// script returns the script text with the file names filled in.
func (sel archPicker) text() string {
	r := strings.NewReplacer("SCRIPT", sel.script, "PREFIX", sel.prefix)
	return r.Replace(sel.body)
}

// hasBoth reports whether the systems include the system for both processors.
func (sel archPicker) hasBoth(systems []system) bool {
	amd, arm := false, false
	for _, s := range systems {
		if s.os == sel.os {
			amd = amd || s.arch == "amd64"
			arm = arm || s.arch == "arm64"
		}
	}
	return amd && arm
}

// multiSystems lists the selectors that apply: the systems that have both processors.
func multiSystems(systems []system) []archPicker {
	var out []archPicker
	for _, sel := range pickers {
		if sel.hasBoth(systems) {
			out = append(out, sel)
		}
	}
	return out
}

// launcherFile is one llm-run program to copy next to pack.json.
type launcherFile struct {
	sys  system
	name string
}

// launcherFiles gives the file name each system's program gets in the pack.
// For a system with both processors, the programs are <prefix><arch> and the
// usual name (llm-run, llm-run-macos) becomes the selector script.
func launcherFiles(systems []system) []launcherFile {
	out := make([]launcherFile, 0, len(systems))
	for _, s := range systems {
		name := s.packName()
		if sel, ok := selectorFor(s.os); ok && sel.hasBoth(systems) {
			name = sel.prefix + s.arch
		}
		out = append(out, launcherFile{s, name})
	}
	return out
}

// programArch returns "amd64" or "arm64" for an ELF (Linux) or Mach-O (macOS)
// program, or "" for anything else (a script, a universal binary, no file).
func programArch(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := make([]byte, 20)
	if n, _ := f.Read(h); n < 20 {
		return ""
	}
	if bytes.HasPrefix(h, []byte("\x7fELF")) {
		switch uint16(h[18]) | uint16(h[19])<<8 { // e_machine, little endian
		case 0x3E:
			return "amd64"
		case 0xB7:
			return "arm64"
		}
		return ""
	}
	if bytes.HasPrefix(h, []byte{0xCF, 0xFA, 0xED, 0xFE}) { // 64-bit Mach-O, little endian
		switch uint32(h[4]) | uint32(h[5])<<8 | uint32(h[6])<<16 | uint32(h[7])<<24 { // cputype
		case 0x01000007:
			return "amd64"
		case 0x0100000C:
			return "arm64"
		}
	}
	return ""
}

// installSelector writes the selector script under the system's usual name. If
// an earlier build left a real program there (a pack that held one processor),
// it is renamed to <prefix><arch> first, so the pack keeps a program that works
// even when the wizard has no new copy of it.
func installSelector(packPath string, sel archPicker) error {
	dest := filepath.Join(packPath, sel.script)
	if arch := programArch(dest); arch != "" {
		keep := filepath.Join(packPath, sel.prefix+arch)
		if _, err := os.Lstat(keep); err != nil {
			if err := os.Rename(dest, keep); err != nil {
				return fmt.Errorf("keeping the existing %s program as %s: %w", sel.script, filepath.Base(keep), err)
			}
		}
	}
	tmp := dest + ".part"
	if err := os.WriteFile(tmp, []byte(sel.text()), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
