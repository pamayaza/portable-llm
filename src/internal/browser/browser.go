package browser

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Browser is a Chromium-based browser found on this computer.
type Browser struct {
	// Name is the name shown to the user, for example "Microsoft Edge".
	Name string
	// Path is the program to start.
	Path string
}

// Env gives Find what it needs from the system, so tests can replace it.
type Env struct {
	// GOOS is the operating system: "windows", "darwin" or anything else for
	// Linux and the other Unix systems.
	GOOS string
	// Getenv reads an environment variable.
	Getenv func(name string) string
	// LookPath finds a program in PATH, like exec.LookPath.
	LookPath func(name string) (string, error)
	// Exists reports whether a file exists.
	Exists func(path string) bool
	// RegAppPath returns the program registered under the Windows "App Paths"
	// key for an executable name such as "msedge.exe", or "".
	RegAppPath func(exe string) string
}

// DefaultEnv returns the real system.
func DefaultEnv() Env {
	return Env{
		GOOS:     runtime.GOOS,
		Getenv:   os.Getenv,
		LookPath: exec.LookPath,
		Exists: func(p string) bool {
			fi, err := os.Stat(p)
			return err == nil && fi.Mode().IsRegular()
		},
		RegAppPath: regAppPath,
	}
}

// candidate is one browser and where it may live.
type candidate struct {
	name string
	// winExe is the executable name used for the Windows "App Paths" lookup.
	winExe string
	// winRel are paths relative to ProgramFiles, ProgramFiles(x86) and
	// LocalAppData.
	winRel []string
	// macApp is the path of the program inside /Applications.
	macApp string
	// unixNames are program names looked up in PATH.
	unixNames []string
}

var candidates = []candidate{
	{
		name: "Microsoft Edge", winExe: "msedge.exe",
		winRel:    []string{`Microsoft\Edge\Application\msedge.exe`},
		macApp:    "Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		unixNames: []string{"microsoft-edge", "microsoft-edge-stable"},
	},
	{
		name: "Google Chrome", winExe: "chrome.exe",
		winRel:    []string{`Google\Chrome\Application\chrome.exe`},
		macApp:    "Google Chrome.app/Contents/MacOS/Google Chrome",
		unixNames: []string{"google-chrome", "google-chrome-stable"},
	},
	{
		name: "Brave", winExe: "brave.exe",
		winRel:    []string{`BraveSoftware\Brave-Browser\Application\brave.exe`},
		macApp:    "Brave Browser.app/Contents/MacOS/Brave Browser",
		unixNames: []string{"brave-browser", "brave"},
	},
	{
		name:      "Chromium",
		winRel:    []string{`Chromium\Application\chrome.exe`},
		macApp:    "Chromium.app/Contents/MacOS/Chromium",
		unixNames: []string{"chromium", "chromium-browser"},
	},
}

// Find returns the first Chromium-based browser it can locate. The order is
// Edge, Chrome, Brave, Chromium: Edge comes with Windows 10 and 11. On Linux
// the order is the one of the candidates too, and programs inside /snap/ are
// skipped, because a Snap package is not allowed to use a profile folder on a
// removable drive.
func Find(env Env) (Browser, bool) { return find(env, false) }

// FindForProfile is Find without Microsoft Edge. Edge signs a new profile in
// with the Windows account of the person using the PC (and turns sync on),
// which would copy that person's data onto the stick, and no command-line
// option turns that off. The other browsers do not do this on their own.
func FindForProfile(env Env) (Browser, bool) { return find(env, true) }

func find(env Env, skipEdge bool) (Browser, bool) {
	for _, c := range candidates {
		if skipEdge && c.winExe == "msedge.exe" {
			continue
		}
		if p := c.locate(env); p != "" {
			return Browser{Name: c.name, Path: p}, true
		}
	}
	return Browser{}, false
}

func (c candidate) locate(env Env) string {
	switch env.GOOS {
	case "windows":
		for _, base := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			root := env.Getenv(base)
			if root == "" {
				continue
			}
			for _, rel := range c.winRel {
				p := root + `\` + rel
				if env.Exists(p) {
					return p
				}
			}
		}
		if c.winExe != "" && env.RegAppPath != nil {
			if p := env.RegAppPath(c.winExe); p != "" && env.Exists(p) {
				return p
			}
		}
	case "darwin":
		p := "/Applications/" + c.macApp
		if env.Exists(p) {
			return p
		}
	default:
		for _, n := range c.unixNames {
			p, err := env.LookPath(n)
			if err != nil || p == "" || strings.HasPrefix(p, "/snap/") {
				continue
			}
			return p
		}
	}
	return ""
}

// ProfileArgs is the command line that starts a Chromium-based browser with
// the profile folder dir and opens url. The url comes last.
func ProfileArgs(dir, url string) []string {
	return []string{
		"--user-data-dir=" + dir,
		"--no-first-run",
		"--no-default-browser-check",
		url,
	}
}

// regDefaultRe matches the "(Default)" value line printed by `reg query`.
var regDefaultRe = regexp.MustCompile(`(?m)^\s*\(Default\)\s+REG_SZ\s+(.+?)\s*$`)

// parseRegDefault returns the default value in the output of `reg query`.
func parseRegDefault(out string) string {
	m := regDefaultRe.FindStringSubmatch(out)
	if m == nil {
		return ""
	}
	return strings.Trim(m[1], `"`)
}

func regAppPath(exe string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	for _, hive := range []string{"HKLM", "HKCU"} {
		key := hive + `\SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\` + exe
		out, err := exec.Command("reg", "query", key, "/ve").Output()
		if err != nil {
			continue
		}
		if p := parseRegDefault(string(out)); p != "" {
			return p
		}
	}
	return ""
}

// OpenSystem opens url in the user's default browser. The command is started
// without a shell, so the URL is never interpreted.
func OpenSystem(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return startDetached(cmd)
}

func startDetached(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot run %s: %w", cmd.Path, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// Opener opens pages in a browser with a profile inside the pack.
type Opener struct {
	// ProfileDir is the profile folder. Empty means the system's default
	// browser is always used.
	ProfileDir string
	// Env is the system; the zero value means DefaultEnv().
	Env Env
	// Start starts a browser program; nil means start it and let it run.
	Start func(path string, args []string) error
	// System opens the default browser; nil means OpenSystem.
	System func(url string) error
	// Log receives one short message about what was opened; nil discards it.
	Log io.Writer
}

// Open opens url. It uses Chrome, Brave or Chromium with the pack profile when
// there is one and falls back to the default browser otherwise, saying so on
// Log. It returns an error only when nothing could be started.
func (o *Opener) Open(url string) error {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return errors.New("only http and https addresses can be opened")
	}
	system := o.System
	if system == nil {
		system = OpenSystem
	}
	if o.ProfileDir == "" {
		return system(url)
	}
	env := o.Env
	if env.Getenv == nil {
		env = DefaultEnv()
	}
	if err := CheckProfile(o.ProfileDir); err != nil {
		o.logf("The browser profile in %s was not used: %v. It could hold the data of a person's account. "+
			"Delete that folder to start a clean profile. The page opens in your default browser instead.\n", filepath.ToSlash(o.ProfileDir), err)
		return system(url)
	}
	b, ok := FindForProfile(env)
	if !ok {
		o.logf("No browser that is safe to use with a profile on the stick (Chrome, Brave or Chromium) was found, so the page opens in your default browser. " +
			"Its chat list stays on this PC and does not travel with the USB stick.\n")
		return system(url)
	}
	start := o.Start
	if start == nil {
		start = func(path string, args []string) error { return startDetached(exec.Command(path, args...)) }
	}
	if err := start(b.Path, ProfileArgs(o.ProfileDir, url)); err != nil {
		o.logf("Could not start %s (%v), so the page opens in your default browser. "+
			"Its chat list stays on this PC and does not travel with the USB stick.\n", b.Name, err)
		return system(url)
	}
	o.logf("Opened %s with its own profile in %s: the chat list is kept there, on the USB stick. "+
		"Close that browser window before you remove the stick.\n", b.Name, filepath.ToSlash(o.ProfileDir))
	return nil
}

func (o *Opener) logf(format string, args ...any) {
	if o.Log != nil {
		fmt.Fprintf(o.Log, format, args...)
	}
}
