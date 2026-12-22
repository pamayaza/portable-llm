package wizard

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/diskformat"
	"github.com/pamayaza/portable-llm/src/internal/drives"
)

type formatCall struct {
	path  string
	fs    diskformat.FS
	label string
	// detached is true when the context can never be cancelled by the request.
	detached bool
}

type formatWorld struct {
	mu    sync.Mutex
	calls []formatCall
	err   error
	// gate, when not nil, makes the fake format wait until it is closed.
	gate    chan struct{}
	started chan struct{}
}

func (f *formatWorld) run(ctx context.Context, d drives.Drive, fs diskformat.FS, label string) error {
	f.mu.Lock()
	f.calls = append(f.calls, formatCall{d.Path, fs, label, ctx.Done() == nil})
	f.mu.Unlock()
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.gate != nil {
		<-f.gate
	}
	return f.err
}

func (f *formatWorld) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func formatHarness(t *testing.T, goos string, fw *formatWorld, exeDir string) *harness {
	t.Helper()
	return newHarness(t, func(o *Options) {
		o.HostOS = goos
		o.Format = fw.run
		o.SystemRoot = `C:\`
		if exeDir != "" {
			o.ExeDir = exeDir
		}
		o.Drives = func() ([]drives.Drive, error) {
			return []drives.Drive{
				{Path: `C:\`, Label: "Windows", FileSystem: "NTFS", SizeBytes: 500 << 30, FreeBytes: 100 << 30, System: true},
				{Path: `D:\`, Label: "Data", FileSystem: "NTFS", SizeBytes: 1 << 40, FreeBytes: 500 << 30},
				{Path: `E:\`, Label: "USB", FileSystem: "FAT32", SizeBytes: 16 << 30, FreeBytes: 10 << 30, Removable: true},
			}, nil
		}
	})
}

func formatBody(path, confirm string) formatRequest {
	return formatRequest{Path: path, FileSystem: "exfat", Label: "MYSTICK", Confirm: confirm, Size: 16 << 30, CurrentFS: "FAT32", CurrentLabel: "USB"}
}

func TestFormatDrivesOfferFormatOnlyForRemovableOnWindows(t *testing.T) {
	for goos, want := range map[string]bool{"windows": true, "linux": false, "macos": false} {
		h := formatHarness(t, goos, &formatWorld{}, "")
		var out struct {
			Drives []driveJSON `json:"drives"`
		}
		if h.get("/api/drives", &out) != http.StatusOK {
			t.Fatal("drives failed")
		}
		for _, d := range out.Drives {
			expect := want && d.Path == `E:\`
			if d.CanFormat != expect {
				t.Errorf("%s: drive %s canFormat=%v, want %v", goos, d.Path, d.CanFormat, expect)
			}
		}
	}
}

func TestFormatHappyPath(t *testing.T) {
	fw := &formatWorld{}
	h := formatHarness(t, "windows", fw, "")
	h.app.markOwned(`E:\pack`)
	var out map[string]string
	if code, msg := h.post("/api/format", formatBody(`E:\`, "e:"), &out); code != http.StatusOK {
		t.Fatalf("%d %s", code, msg)
	}
	if fw.count() != 1 || fw.calls[0] != (formatCall{`E:\`, diskformat.ExFAT, "MYSTICK", true}) {
		t.Fatalf("calls %+v", fw.calls)
	}
	if out["path"] != `E:\` || out["label"] != "MYSTICK" {
		t.Fatalf("answer %+v", out)
	}
	if h.app.isOwned(`E:\pack`) {
		t.Error("the wizard still thinks it owns a pack on the drive it just erased")
	}
}

func TestFormatRefusals(t *testing.T) {
	cases := []struct {
		name  string
		goos  string
		body  formatRequest
		exe   string
		match string
	}{
		{"not windows", "linux", formatBody(`E:\`, "E"), "", "Windows only"},
		{"wrong confirmation", "windows", formatBody(`E:\`, "D"), "", "type the drive letter"},
		{"no confirmation", "windows", formatBody(`E:\`, ""), "", "type the drive letter"},
		{"system drive", "windows", formatBody(`C:\`, "C"), "", "holds Windows"},
		{"fixed disk", "windows", formatBody(`D:\`, "D"), "", "not a removable"},
		{"missing drive", "windows", formatBody(`F:\`, "F"), "", "not in the list"},
		{"a folder", "windows", formatBody(`E:\models`, "E"), "", "not a drive"},
		{"program on the drive", "windows", formatBody(`E:\`, "E"), `E:\tools`, "using drive E"},
		{"another stick on the letter", "windows", func() formatRequest { b := formatBody(`E:\`, "E"); b.Size = 8 << 30; return b }(), "", "not the drive you were shown"},
		{"injection in the label", "windows", formatRequest{Path: `E:\`, FileSystem: "exfat", Label: "x'; calc #", Confirm: "E", Size: 16 << 30, CurrentFS: "FAT32", CurrentLabel: "USB"}, "", "up to 11"},
		{"bad file system", "windows", formatRequest{Path: `E:\`, FileSystem: "ext4", Label: "X", Confirm: "E", Size: 16 << 30, CurrentFS: "FAT32", CurrentLabel: "USB"}, "", "exFAT or NTFS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fw := &formatWorld{}
			h := formatHarness(t, c.goos, fw, c.exe)
			code, msg := h.post("/api/format", c.body, nil)
			if code != http.StatusBadRequest || !strings.Contains(msg, c.match) || !strings.HasPrefix(msg, "Nothing was formatted") {
				t.Fatalf("%d %q, want 400 containing %q", code, msg, c.match)
			}
			if fw.count() != 0 {
				t.Fatal("the drive must not be touched")
			}
		})
	}
}

func TestBusyPathsFollowLinks(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symbolic links are not available here:", err)
	}
	got := busyPaths(link)
	want, _ := filepath.EvalSymlinks(real)
	found := false
	for _, p := range got {
		if p == want {
			found = true
		}
	}
	if !found {
		t.Errorf("busyPaths(%q) = %v, want it to include %q", link, got, want)
	}
}

func TestFormatFailureIsReported(t *testing.T) {
	fw := &formatWorld{err: context.DeadlineExceeded}
	h := formatHarness(t, "windows", fw, "")
	h.app.markOwned(`E:\pack`)
	code, msg := h.post("/api/format", formatBody(`E:\`, "E"), nil)
	if code != http.StatusInternalServerError || !strings.Contains(msg, "was not formatted") {
		t.Fatalf("%d %q", code, msg)
	}
	if !h.app.isOwned(`E:\pack`) {
		t.Error("a failed format must not make the wizard forget the pack")
	}
	fw.err = nil
	if code, msg := h.post("/api/format", formatBody(`E:\`, "E"), nil); code != http.StatusOK {
		t.Fatalf("a new try must work after a failure: %d %s", code, msg)
	}
}

func TestFormatRefusedWhileBuilding(t *testing.T) {
	fw := &formatWorld{}
	h := formatHarness(t, "windows", fw, "")
	h.app.mu.Lock()
	h.app.running = &job{id: "x"}
	h.app.mu.Unlock()
	code, msg := h.post("/api/format", formatBody(`E:\`, "E"), nil)
	if code != http.StatusConflict || !strings.Contains(msg, "build is running") || fw.count() != 0 {
		t.Fatalf("%d %q calls %d", code, msg, fw.count())
	}
}

func TestFormatBlocksBuildsAndSecondFormat(t *testing.T) {
	fw := &formatWorld{gate: make(chan struct{}), started: make(chan struct{}, 1)}
	h := formatHarness(t, "windows", fw, "")
	done := make(chan int, 1)
	go func() {
		code, _ := h.post("/api/format", formatBody(`E:\`, "E"), nil)
		done <- code
	}()
	var openGate sync.Once
	release := func() { openGate.Do(func() { close(fw.gate) }) }
	t.Cleanup(release) // a failed check must not leave the handler waiting forever
	select {
	case <-fw.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the first format never reached the fake")
	}
	if code, msg := h.post("/api/format", formatBody(`E:\`, "E"), nil); code != http.StatusConflict || !strings.Contains(msg, "already being formatted") {
		t.Errorf("second format: %d %q", code, msg)
	}
	if _, err := h.app.startJob(&buildPlan{}); err == nil || !strings.Contains(err.Error(), "being formatted") {
		t.Errorf("a build must not start during a format: %v", err)
	}
	release()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("first format: %d", code)
	}
	if fw.count() != 1 {
		t.Fatalf("calls %d", fw.count())
	}
}

func TestFormatNeedsTheSessionKey(t *testing.T) {
	fw := &formatWorld{}
	h := formatHarness(t, "windows", fw, "")
	none := ""
	code, _, _ := h.do(reqSpec{method: http.MethodPost, path: "/api/format", body: `{"path":"E:\\","filesystem":"exfat","label":"X","confirm":"E"}`, contentType: "application/json", token: &none})
	if code != http.StatusForbidden || fw.count() != 0 {
		t.Fatalf("status %d calls %d", code, fw.count())
	}
}
