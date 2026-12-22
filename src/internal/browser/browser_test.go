package browser

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeEnv(goos string, files map[string]bool, path map[string]string, env map[string]string, reg map[string]string) Env {
	return Env{
		GOOS:   goos,
		Getenv: func(n string) string { return env[n] },
		LookPath: func(n string) (string, error) {
			if p, ok := path[n]; ok {
				return p, nil
			}
			return "", errors.New("not found")
		},
		Exists:     func(p string) bool { return files[p] },
		RegAppPath: func(exe string) string { return reg[exe] },
	}
}

func TestFindWindowsPrefersEdge(t *testing.T) {
	env := fakeEnv("windows", map[string]bool{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`: true,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`:        true,
	}, nil, map[string]string{"ProgramFiles": `C:\Program Files`, "ProgramFiles(x86)": `C:\Program Files (x86)`}, nil)
	b, ok := Find(env)
	if !ok || b.Name != "Microsoft Edge" || b.Path != `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe` {
		t.Fatalf("got %+v %v", b, ok)
	}
}

func TestFindWindowsChromeInLocalAppData(t *testing.T) {
	env := fakeEnv("windows", map[string]bool{
		`C:\LocalApps\Google\Chrome\Application\chrome.exe`: true,
	}, nil, map[string]string{"LocalAppData": `C:\LocalApps`}, nil)
	b, ok := Find(env)
	if !ok || b.Name != "Google Chrome" {
		t.Fatalf("got %+v %v", b, ok)
	}
}

func TestFindWindowsRegistryFallback(t *testing.T) {
	env := fakeEnv("windows", map[string]bool{`D:\Apps\Brave\brave.exe`: true}, nil,
		map[string]string{}, map[string]string{"brave.exe": `D:\Apps\Brave\brave.exe`})
	b, ok := Find(env)
	if !ok || b.Name != "Brave" || b.Path != `D:\Apps\Brave\brave.exe` {
		t.Fatalf("got %+v %v", b, ok)
	}
}

func TestFindWindowsRegistryPathMustExist(t *testing.T) {
	env := fakeEnv("windows", map[string]bool{}, nil, map[string]string{}, map[string]string{"msedge.exe": `Z:\gone\msedge.exe`})
	if b, ok := Find(env); ok {
		t.Fatalf("a registry entry for a missing file must not count: %+v", b)
	}
}

func TestFindLinuxOrderAndSnap(t *testing.T) {
	env := fakeEnv("linux", nil, map[string]string{
		"chromium":      "/snap/bin/chromium",
		"google-chrome": "/usr/bin/google-chrome",
	}, nil, nil)
	b, ok := Find(env)
	if !ok || b.Name != "Google Chrome" || b.Path != "/usr/bin/google-chrome" {
		t.Fatalf("got %+v %v", b, ok)
	}
	only := fakeEnv("linux", nil, map[string]string{"chromium": "/snap/bin/chromium"}, nil, nil)
	if b, ok := Find(only); ok {
		t.Fatalf("a Snap browser must be skipped: %+v", b)
	}
}

func TestFindDarwin(t *testing.T) {
	env := fakeEnv("darwin", map[string]bool{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome": true}, nil, nil, nil)
	b, ok := Find(env)
	if !ok || b.Name != "Google Chrome" {
		t.Fatalf("got %+v %v", b, ok)
	}
}

func TestFindNothing(t *testing.T) {
	for _, goos := range []string{"windows", "darwin", "linux"} {
		if b, ok := Find(fakeEnv(goos, nil, nil, nil, nil)); ok {
			t.Fatalf("%s: found %+v in an empty system", goos, b)
		}
	}
}

func TestProfileArgs(t *testing.T) {
	got := ProfileArgs(`E:\pack\data\browser`, "http://127.0.0.1:18420/")
	want := []string{`--user-data-dir=E:\pack\data\browser`, "--no-first-run", "--no-default-browser-check", "http://127.0.0.1:18420/"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestParseRegDefault(t *testing.T) {
	out := "\r\nHKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\App Paths\\msedge.exe\r\n    (Default)    REG_SZ    C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe\r\n    Path    REG_SZ    C:\\x\r\n"
	if got := parseRegDefault(out); got != `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe` {
		t.Fatalf("got %q", got)
	}
	if got := parseRegDefault("nothing here"); got != "" {
		t.Fatalf("got %q", got)
	}
}

type recorder struct {
	startPath string
	startArgs []string
	startErr  error
	sysURL    string
	sysErr    error
}

func (r *recorder) opener(profile string, env Env, log *bytes.Buffer) *Opener {
	return &Opener{
		ProfileDir: profile, Env: env, Log: log,
		Start:  func(p string, a []string) error { r.startPath, r.startArgs = p, a; return r.startErr },
		System: func(u string) error { r.sysURL = u; return r.sysErr },
	}
}

func chromeEnv() Env {
	return fakeEnv("linux", nil, map[string]string{"google-chrome": "/usr/bin/google-chrome"}, nil, nil)
}

func TestOpenUsesProfile(t *testing.T) {
	var log bytes.Buffer
	r := &recorder{}
	if err := r.opener("/pack/data/browser", chromeEnv(), &log).Open("http://127.0.0.1:18420/"); err != nil {
		t.Fatal(err)
	}
	if r.startPath != "/usr/bin/google-chrome" || r.sysURL != "" {
		t.Fatalf("start %q system %q", r.startPath, r.sysURL)
	}
	if r.startArgs[0] != "--user-data-dir=/pack/data/browser" || r.startArgs[len(r.startArgs)-1] != "http://127.0.0.1:18420/" {
		t.Fatalf("args %q", r.startArgs)
	}
	if !strings.Contains(log.String(), "kept there, on the USB stick") || !strings.Contains(log.String(), "Close that browser window") {
		t.Fatalf("log %q", log.String())
	}
}

func TestOpenWithoutChromiumFallsBackAndSaysSo(t *testing.T) {
	var log bytes.Buffer
	r := &recorder{}
	if err := r.opener("/pack/data/browser", fakeEnv("linux", nil, nil, nil, nil), &log).Open("http://127.0.0.1:1/"); err != nil {
		t.Fatal(err)
	}
	if r.sysURL != "http://127.0.0.1:1/" || r.startPath != "" {
		t.Fatalf("system %q start %q", r.sysURL, r.startPath)
	}
	if !strings.Contains(log.String(), "does not travel with the USB stick") {
		t.Fatalf("log %q", log.String())
	}
}

func TestOpenStartFailureFallsBack(t *testing.T) {
	var log bytes.Buffer
	r := &recorder{startErr: errors.New("boom")}
	if err := r.opener("/p", chromeEnv(), &log).Open("http://127.0.0.1:1/"); err != nil {
		t.Fatal(err)
	}
	if r.sysURL == "" || !strings.Contains(log.String(), "boom") {
		t.Fatalf("system %q log %q", r.sysURL, log.String())
	}
}

func TestOpenWithoutProfileUsesSystemSilently(t *testing.T) {
	var log bytes.Buffer
	r := &recorder{}
	if err := r.opener("", chromeEnv(), &log).Open("http://127.0.0.1:1/"); err != nil {
		t.Fatal(err)
	}
	if r.sysURL == "" || r.startPath != "" || log.Len() != 0 {
		t.Fatalf("system %q start %q log %q", r.sysURL, r.startPath, log.String())
	}
}

func TestOpenRefusesOtherSchemes(t *testing.T) {
	r := &recorder{}
	for _, u := range []string{"--remote-debugging-port=1", "file:///etc/passwd", "javascript:alert(1)", ""} {
		if err := r.opener("/p", chromeEnv(), nil).Open(u); err == nil {
			t.Fatalf("%q must be refused", u)
		}
	}
	if r.startPath != "" || r.sysURL != "" {
		t.Fatal("nothing may be started for a refused address")
	}
}

func TestFindForProfileSkipsEdge(t *testing.T) {
	env := fakeEnv("windows", map[string]bool{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`: true,
	}, nil, map[string]string{"ProgramFiles(x86)": `C:\Program Files (x86)`}, nil)
	if b, ok := FindForProfile(env); ok {
		t.Fatalf("Edge must not be used for a profile on the stick: %+v", b)
	}
	env = fakeEnv("windows", map[string]bool{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`: true,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`:        true,
	}, nil, map[string]string{"ProgramFiles": `C:\Program Files`, "ProgramFiles(x86)": `C:\Program Files (x86)`}, nil)
	if b, ok := FindForProfile(env); !ok || b.Name != "Google Chrome" {
		t.Fatalf("got %+v %v", b, ok)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckProfile(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		bad   bool
	}{
		{"missing folder", nil, false},
		{"fresh profile", map[string]string{
			"Local State":         `{"profile":{"info_cache":{"Default":{"name":"Person 1","user_name":""}}}}`,
			"Default/Preferences": `{"account_info":[],"sync":{"has_been_enabled":false}}`,
		}, false},
		{"unreadable json is ignored", map[string]string{"Default/Preferences": `{not json`}, false},
		{"account in preferences", map[string]string{"Default/Preferences": `{"account_info":[{"email":"a@b.c"}]}`}, true},
		{"sync was on", map[string]string{"Profile 1/Preferences": `{"sync":{"has_been_enabled":true}}`}, true},
		{"google account id", map[string]string{"Default/Preferences": `{"google":{"services":{"account_id":"123"}}}`}, true},
		{"user in profile list", map[string]string{"Local State": `{"profile":{"info_cache":{"Default":{"user_name":"x@y.z"}}}}`}, true},
		{"gaia id in profile list", map[string]string{"Local State": `{"profile":{"info_cache":{"Default":{"gaia_id":"42"}}}}`}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range c.files {
				writeFile(t, filepath.Join(dir, filepath.FromSlash(name)), content)
			}
			err := CheckProfile(dir)
			if (err != nil) != c.bad {
				t.Fatalf("CheckProfile = %v, want problem: %v", err, c.bad)
			}
			if err != nil && (strings.Contains(err.Error(), "a@b.c") || strings.Contains(err.Error(), "x@y.z")) {
				t.Fatalf("the message must not repeat account data: %v", err)
			}
		})
	}
}

func TestOpenRefusesProfileWithAccount(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "Default", "Preferences"), `{"account_info":[{"email":"a@b.c"}]}`)
	var log bytes.Buffer
	r := &recorder{}
	if err := r.opener(dir, chromeEnv(), &log).Open("http://127.0.0.1:1/"); err != nil {
		t.Fatal(err)
	}
	if r.startPath != "" || r.sysURL == "" {
		t.Fatalf("the profile must not be used: start %q system %q", r.startPath, r.sysURL)
	}
	if !strings.Contains(log.String(), "was not used") || strings.Contains(log.String(), "a@b.c") {
		t.Fatalf("log %q", log.String())
	}
}
