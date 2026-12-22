package wizard

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/hf"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/releases"
)

// tree lists every file and folder under dir, relative, with the size of files.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		line := filepath.ToSlash(rel)
		if d.IsDir() {
			line += "/"
		} else if info, ierr := d.Info(); ierr == nil {
			line += "=" + string(rune('0'+info.Size()%10))
		}
		out = append(out, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// localModel writes a small .gguf file (it starts with the GGUF magic, as a real
// one does, when it has room for it) and returns its path.
func localModel(t *testing.T, dir, name string, size int) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	data := payload(size)
	if size >= len(ggufMagic) {
		copy(data, ggufMagic)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckDest(t *testing.T) {
	h := newHarness(t, nil)
	sep := string(os.PathSeparator)
	file := filepath.Join(h.base, "plain.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	inProgram := filepath.Join(h.exe, "inner")
	if err := os.MkdirAll(inProgram, 0o755); err != nil {
		t.Fatal(err)
	}
	sysSub := filepath.Join(h.app.o.SystemRoot, "usb-test")
	if err := os.MkdirAll(sysSub, 0o755); err != nil {
		t.Fatal(err)
	}

	bad := map[string]string{
		"empty":                 "",
		"blank":                 "   ",
		"relative":              "relative" + sep + "dir",
		"dot":                   ".",
		"parent":                "..",
		"dotdot in the middle":  h.stick + sep + ".." + sep + "stick",
		"dotdot with slashes":   h.stick + "/../stick",
		"dotdot with backslash": h.stick + `\..\stick`,
		"file":                  file,
		"unc":                   `\\server\share`,
		"unc forward":           "//server/share",
		"device path":           `\\.\PhysicalDrive1`,
		"control character":     h.stick + "\x01",
		"too long":              h.stick + sep + strings.Repeat("a", 5000),
		"system drive root":     h.app.o.SystemRoot,
		"system root, trailing": h.app.o.SystemRoot + sep,
		"program folder":        h.exe,
		"inside the program":    inProgram,
	}
	for name, p := range bad {
		got, _, err := h.app.checkDest(p)
		if err == nil {
			t.Errorf("%s: %q was accepted as %q", name, p, got)
			continue
		}
		if msg := err.Error(); msg == "" || strings.Contains(msg, "internal") {
			t.Errorf("%s: unhelpful message %q", name, msg)
		}
	}

	// A missing folder is its own kind of refusal.
	_, _, err := h.app.checkDest(filepath.Join(h.base, "ghost"))
	if de, ok := err.(*destError); !ok || !de.missing {
		t.Errorf("a missing folder gave %v", err)
	}

	// Good ones: a sub folder of the system drive is fine, and spaces around are trimmed.
	for name, p := range map[string]string{"stick": h.stick, "padded": "  " + h.stick + "  ", "below the system root": sysSub, "trailing separator": h.stick + sep} {
		got, info, err := h.app.checkDest(p)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got != filepath.Clean(strings.TrimSpace(p)) || !info.Exists || info.FreeBytes != h.free {
			t.Errorf("%s: got %q %+v", name, got, info)
		}
	}
}

func TestPlanArithmetic(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	for _, s := range []system{{"windows", "amd64"}, {"linux", "amd64"}} {
		h.putLauncher(s)
	}
	req := h.request()
	req.Targets = []string{"windows-amd64-cpu", "linux-amd64-cpu"}
	// The Visual C++ files are on by default in the page; here too.
	req.VCRuntime = true
	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("errors: %v", p.Errors)
	}

	zipSize := int64(len(h.w.assets["llama-"+testTag+"-bin-win-cpu-x64.zip"].data))
	tarSize := int64(len(h.w.assets["llama-"+testTag+"-bin-ubuntu-x64.tar.gz"].data))
	modelSize := int64(len(h.w.repos["acme/tiny-gguf"].files[modelFile].data))

	if want := zipSize + tarSize + modelSize; p.DownloadBytes != want {
		t.Errorf("downloadBytes = %d, want %d", p.DownloadBytes, want)
	}
	// A zip counts 2.5 times, a tar.gz 3 times, plus the larger archive, which
	// is kept while it is extracted; the model once; plus 5 percent.
	raw := zipSize*25/10 + tarSize*3 + max(zipSize, tarSize) + modelSize
	if want := (raw*105 + 99) / 100; p.DiskBytes != want {
		t.Errorf("diskBytes = %d, want %d (raw %d)", p.DiskBytes, want, raw)
	}
	if p.Free != int64(h.free) || !p.Fits {
		t.Errorf("free = %d, fits = %v", p.Free, p.Fits)
	}
	if p.PackPath != filepath.Join(h.stick, "pack") {
		t.Errorf("packPath = %q", p.PackPath)
	}
	var titles []string
	for _, s := range p.Steps {
		titles = append(titles, s.Title)
	}
	wantSteps := []string{
		"Create the pack folder",
		"Download and add the runtime: Windows, Intel or AMD PC (CPU)",
		"Download and add the runtime: Linux, Intel or AMD PC (CPU)",
		"Copy the Visual C++ runtime files from this PC",
		"Download the model acme/tiny-gguf/" + modelFile,
		"Copy the llm-run programs",
		"Check the finished pack",
	}
	if !reflect.DeepEqual(titles, wantSteps) {
		t.Errorf("steps = %q\nwant    %q", titles, wantSteps)
	}
	if p.Steps[1].Bytes != zipSize || p.Steps[4].Bytes != modelSize {
		t.Errorf("step bytes = %+v", p.Steps)
	}
	if p.Warnings == nil || p.Errors == nil || p.Steps == nil {
		t.Error("lists must be [] and not null in the JSON")
	}

	// With CUDA the extra archive counts too; every archive is rounded on its own.
	req.Targets = []string{"windows-amd64-cuda-12.4"}
	req.VCRuntime = false
	p = h.plan(req)
	a := int64(len(h.w.assets["llama-"+testTag+"-bin-win-cuda-12.4-x64.zip"].data))
	b := int64(len(h.w.assets["cudart-llama-bin-win-cuda-12.4-x64.zip"].data))
	if p.DownloadBytes != a+b+modelSize {
		t.Errorf("cuda downloadBytes = %d, want %d", p.DownloadBytes, a+b+modelSize)
	}
	if raw := a*35/10 + b*35/10 + modelSize; p.DiskBytes != (raw*105+99)/100 {
		t.Errorf("cuda diskBytes = %d, want %d", p.DiskBytes, (raw*105+99)/100)
	}

	// A local model counts for the disk but not for the download.
	local := localModel(t, filepath.Join(h.base, "mine"), "mine-q4.gguf", 12345)
	req.Targets = []string{"linux-amd64-cpu"}
	req.Models = []modelRequest{{Kind: "file", Path: local}}
	p = h.plan(req)
	if p.DownloadBytes != tarSize {
		t.Errorf("local model: downloadBytes = %d, want %d", p.DownloadBytes, tarSize)
	}
	if want := ((tarSize*4+12345)*105 + 99) / 100; p.DiskBytes != want {
		t.Errorf("local model: diskBytes = %d, want %d", p.DiskBytes, want)
	}
	if !containsStep(p, "Copy the model mine-q4.gguf") {
		t.Errorf("steps = %+v", p.Steps)
	}
}

func containsStep(p planResponse, title string) bool {
	for _, s := range p.Steps {
		if s.Title == title {
			return true
		}
	}
	return false
}

func TestPlanDoesNotFit(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	h.free = 1 << 10
	p := h.plan(h.request())
	if p.Fits || !containsAny(p.Errors, "not enough free space") {
		t.Errorf("fits = %v, errors = %v", p.Fits, p.Errors)
	}
	// Just enough room passes.
	h.free = uint64(h.planDisk())
	p = h.plan(h.request())
	if !p.Fits || len(p.Errors) != 0 {
		t.Errorf("an exact fit: fits = %v, errors = %v", p.Fits, p.Errors)
	}
	h.free--
	if p = h.plan(h.request()); p.Fits {
		t.Error("one byte short still fits")
	}
}

// planDisk returns the diskBytes of the default request with plenty of room.
func (h *harness) planDisk() int64 {
	h.t.Helper()
	old := h.free
	h.free = 1 << 40
	defer func() { h.free = old }()
	return h.plan(h.request()).DiskBytes
}

func TestPlanNeedsAListedRelease(t *testing.T) {
	h := newHarness(t, nil)
	p := h.plan(h.request()) // the page has not listed the releases yet
	if !containsAny(p.Errors, "not in the list") {
		t.Errorf("errors = %v", p.Errors)
	}
	h.loadReleases()
	req := h.request()
	req.Tag = "b999"
	if p = h.plan(req); !containsAny(p.Errors, "not in the list") {
		t.Errorf("unknown tag: errors = %v", p.Errors)
	}
	req.Tag = ""
	if p = h.plan(req); !containsAny(p.Errors, "Choose a llama.cpp release") {
		t.Errorf("empty tag: errors = %v", p.Errors)
	}
}

func TestPlanErrors(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	h := newHarness(t, nil)
	h.loadReleases()
	sep := string(os.PathSeparator)
	dir := filepath.Join(h.base, "models")
	good := localModel(t, dir, "good-q4.gguf", 100)
	notGGUF := localModel(t, dir, "weights.bin", 100)
	empty := localModel(t, dir, "empty.gguf", 0)
	dupA := localModel(t, filepath.Join(dir, "a"), "same.gguf", 10)
	dupB := localModel(t, filepath.Join(dir, "b"), "same.gguf", 20)
	odd := localModel(t, dir, "___.gguf", 10)
	folder := filepath.Join(dir, "folder.gguf")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}

	hfModel := func(repo, file string) modelRequest { return modelRequest{Kind: "hf", Repo: repo, File: file} }
	cases := []struct {
		name   string
		mutate func(*planRequest)
		want   string
	}{
		{"no targets", func(r *planRequest) { r.Targets = nil }, "at least one runtime"},
		{"unknown target", func(r *planRequest) { r.Targets = []string{"windows-amd64-warp"} }, "not offered by release"},
		{"target twice", func(r *planRequest) { r.Targets = []string{"windows-amd64-cpu", "windows-amd64-cpu"} }, "chosen twice"},
		{"two cuda versions", func(r *planRequest) {
			r.Targets = []string{"windows-amd64-cuda-12.4", "windows-amd64-cuda-13.1"}
		}, "same folder"},
		{"too many targets", func(r *planRequest) { r.Targets = make([]string, 13) }, "Too many runtimes"},
		{"no models", func(r *planRequest) { r.Models = nil }, "at least one model"},
		{"too many models", func(r *planRequest) { r.Models = make([]modelRequest, 17) }, "Too many models"},
		{"unknown kind", func(r *planRequest) { r.Models = []modelRequest{{Kind: "url", Repo: "a/b"}} }, "must be \"hf\" or \"file\""},
		{"hf with a path", func(r *planRequest) {
			r.Models = []modelRequest{{Kind: "hf", Repo: "acme/tiny-gguf", File: modelFile, Path: good}}
		}, "not by path"},
		{"file with a repo", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: good, Repo: "acme/tiny-gguf"}} }, "not by repo and file"},
		{"hf repo is a link", func(r *planRequest) {
			r.Models = []modelRequest{hfModel("https://huggingface.co/acme/tiny-gguf", modelFile)}
		}, "not a Hugging Face repository"},
		{"hf repo malformed", func(r *planRequest) { r.Models = []modelRequest{hfModel("tiny", modelFile)} }, "not a Hugging Face repository"},
		{"hf repo traversal", func(r *planRequest) { r.Models = []modelRequest{hfModel("acme/..", modelFile)} }, "not a Hugging Face repository"},
		{"hf no file", func(r *planRequest) { r.Models = []modelRequest{hfModel("acme/tiny-gguf", "")} }, "choose a file"},
		{"hf file missing", func(r *planRequest) { r.Models = []modelRequest{hfModel("acme/tiny-gguf", "nope.gguf")} }, "no GGUF file named"},
		{"hf file traversal", func(r *planRequest) { r.Models = []modelRequest{hfModel("acme/tiny-gguf", "../"+modelFile)} }, "no GGUF file named"},
		{"hf split file", func(r *planRequest) {
			r.Models = []modelRequest{hfModel("acme/tiny-gguf", "split-00001-of-00002.gguf")}
		}, "split"},
		{"hf repo not found", func(r *planRequest) { r.Models = []modelRequest{hfModel("acme/ghost", "x.gguf")} }, "cannot check acme/ghost"},
		{"hf repo without gguf", func(r *planRequest) { r.Models = []modelRequest{hfModel("acme/empty-gguf", "x.gguf")} }, "no GGUF files"},
		{"hf gated without a token", func(r *planRequest) { r.Models = []modelRequest{hfModel("acme/gated-gguf", "g-q4.gguf")} }, "HF_TOKEN"},
		{"local missing", func(r *planRequest) {
			r.Models = []modelRequest{{Kind: "file", Path: filepath.Join(dir, "ghost.gguf")}}
		}, "cannot be read"},
		{"local relative", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: "good-q4.gguf"}} }, "not a full path"},
		{"local not gguf", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: notGGUF}} }, "not a .gguf file"},
		{"local folder", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: folder}} }, "not a regular file"},
		{"local empty", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: empty}} }, "is empty"},
		{"local dotdot", func(r *planRequest) {
			r.Models = []modelRequest{{Kind: "file", Path: dir + sep + "a" + sep + ".." + sep + "good-q4.gguf"}}
		}, "'..'"},
		{"local unc", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: `\\server\share\m.gguf`}} }, "network paths"},
		{"local empty path", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file"}} }, "choose the .gguf file"},
		{"id with a space", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: good, ID: "my model"}} }, "must start with a letter or digit"},
		{"id starts with a dash", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: good, ID: "-x"}} }, "must start with a letter or digit"},
		{"id with a slash", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: good, ID: "a/b"}} }, "must start with a letter or digit"},
		{"id too long", func(r *planRequest) {
			r.Models = []modelRequest{{Kind: "file", Path: good, ID: strings.Repeat("a", 65)}}
		}, "at most 64"},
		{"id cannot be derived", func(r *planRequest) { r.Models = []modelRequest{{Kind: "file", Path: odd}} }, "Give the model an id"},
		{"duplicate ids", func(r *planRequest) {
			r.Models = []modelRequest{{Kind: "file", Path: good, ID: "same"}, {Kind: "file", Path: dupA, ID: "same"}}
		}, "used by another model"},
		{"duplicate derived ids", func(r *planRequest) {
			r.Models = []modelRequest{{Kind: "file", Path: dupA}, {Kind: "file", Path: dupB}}
		}, "used by another model"},
		{"duplicate file names", func(r *planRequest) {
			r.Models = []modelRequest{{Kind: "file", Path: dupA, ID: "one"}, {Kind: "file", Path: dupB, ID: "two"}}
		}, "also called"},
		{"dest relative", func(r *planRequest) { r.Dest = "stick" }, "full path"},
		{"dest unc", func(r *planRequest) { r.Dest = `\\server\share` }, "Network paths"},
		{"dest dotdot", func(r *planRequest) { r.Dest = h.stick + sep + ".." + sep + "stick" }, "'..'"},
		{"dest missing", func(r *planRequest) { r.Dest = filepath.Join(h.base, "ghost") }, "does not exist"},
		{"dest system root", func(r *planRequest) { r.Dest = h.app.o.SystemRoot }, "operating system"},
		{"dest program folder", func(r *planRequest) { r.Dest = h.exe }, "wizard program"},
		{"dest empty", func(r *planRequest) { r.Dest = "" }, "Choose a drive"},
	}
	for _, c := range cases {
		req := h.request()
		c.mutate(&req)
		p := h.plan(req)
		if len(p.Errors) == 0 {
			t.Errorf("%s: no error (warnings %v)", c.name, p.Warnings)
			continue
		}
		if !containsAny(p.Errors, c.want) {
			t.Errorf("%s: errors %q do not mention %q", c.name, joinErrors(p), c.want)
		}
		if p.Fits && strings.HasPrefix(c.name, "dest") {
			t.Errorf("%s: fits with a bad destination", c.name)
		}
	}

	// The same request, unmodified, is fine: the cases above fail for their own reason.
	if p := h.plan(h.request()); len(p.Errors) != 0 {
		t.Errorf("the base request has errors: %v", p.Errors)
	}
}

func TestPlanVCRuntime(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	req := h.request()
	req.VCRuntime = true
	if p := h.plan(req); len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	} else if !containsStep(p, "Copy the Visual C++ runtime files from this PC") {
		t.Errorf("steps = %+v", p.Steps)
	}

	// One of the three files is missing.
	if err := os.Remove(filepath.Join(h.app.o.VCRuntimeFrom, "msvcp140.dll")); err != nil {
		t.Fatal(err)
	}
	if p := h.plan(req); !containsAny(p.Errors, "msvcp140.dll was not found") {
		t.Errorf("errors = %v", p.Errors)
	}

	// Meaningless without a Windows runtime: a warning, and no step.
	req.Targets = []string{"linux-amd64-cpu"}
	p := h.plan(req)
	if len(p.Errors) != 0 || !containsAny(p.Warnings, "only for Windows") || containsStep(p, "Copy the Visual C++ runtime files from this PC") {
		t.Errorf("linux target: errors %v warnings %v steps %+v", p.Errors, p.Warnings, p.Steps)
	}

	// Without a source on a computer that is not Windows, the copy cannot work.
	if runtime.GOOS != "windows" {
		h.app.o.VCRuntimeFrom = ""
		req.Targets = []string{"windows-amd64-cpu"}
		if p := h.plan(req); !containsAny(p.Errors, "does not run Windows") {
			t.Errorf("errors = %v", p.Errors)
		}
	}
	// A system folder given by the options is used.
	h.app.o.VCRuntimeFrom = ""
	h.app.o.VCRuntimeSystemDir = func() string { return "" }
	req.Targets = []string{"windows-amd64-cpu"}
	if p := h.plan(req); !containsAny(p.Errors, "cannot be found") {
		t.Errorf("an empty system folder: errors = %v", p.Errors)
	}
}

func TestPlanVCRuntimeArchitecture(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	req := h.request()
	req.VCRuntime = true
	// x64 files (this fake PC) for an arm64 target: a warning, and no copy step.
	req.Targets = []string{"windows-arm64-cpu"}
	if len(h.plan(req).Errors) != 0 {
		t.Skipf("the test release has no windows arm64 build: %v", h.plan(req).Errors)
	}
	p := h.plan(req)
	if len(p.Errors) != 0 || !containsAny(p.Warnings, "not built for windows/arm64") || containsStep(p, "Copy the Visual C++ runtime files from this PC") {
		t.Errorf("arm64 only: errors %v warnings %v steps %+v", p.Errors, p.Warnings, p.Steps)
	}

	// Files for arm64 match: no warning, the step stays.
	h.app.o.VCRuntimeFrom = h.makeVCDirFor("arm-dlls", 0xAA64)
	p = h.plan(req)
	if len(p.Errors) != 0 || containsAny(p.Warnings, "not built for") || !containsStep(p, "Copy the Visual C++ runtime files from this PC") {
		t.Errorf("arm64 files: errors %v warnings %v steps %+v", p.Errors, p.Warnings, p.Steps)
	}
}

func TestPlanFileSystemRules(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	h := newHarness(t, nil)
	h.loadReleases()
	big := h.request()
	big.Models = []modelRequest{{Kind: "hf", Repo: "acme/big-gguf", File: "big-q8.gguf"}}

	h.fsName = "FAT32"
	p := h.plan(big)
	if !containsAny(p.Errors, "big-q8.gguf") || !containsAny(p.Errors, "FAT32") || !containsAny(p.Errors, "4 GiB") {
		t.Errorf("FAT32 with a 5 GiB model: errors = %v", p.Errors)
	}
	// A small model on FAT32 is allowed.
	if p := h.plan(h.request()); len(p.Errors) != 0 {
		t.Errorf("FAT32 with a small model: errors = %v", p.Errors)
	}
	// The limit is exactly 4 GiB: a file of 4 GiB does not fit, one byte less does.
	h.fsName = "FAT32"
	edge := h.request()
	edge.Models = []modelRequest{{Kind: "hf", Repo: "acme/edge-gguf", File: "e4.gguf"}}
	if p := h.plan(edge); !containsAny(p.Errors, "e4.gguf") || !containsAny(p.Errors, "FAT32") {
		t.Errorf("4 GiB on FAT32: errors = %v", p.Errors)
	}
	edge.Models[0].File = "e3.gguf"
	if p := h.plan(edge); containsAny(p.Errors, "FAT32") {
		t.Errorf("4 GiB minus one byte on FAT32: errors = %v", p.Errors)
	}

	// Every spelling of the FAT family has the limit.
	for _, name := range []string{"FAT", "vfat", "fat32"} {
		h.fsName = name
		if p := h.plan(big); !containsAny(p.Errors, "FAT32") {
			t.Errorf("file system %q is not treated as FAT32: %v", name, p.Errors)
		}
	}
	for _, fsName := range []string{"exFAT", "NTFS", "ext4"} {
		h.fsName = fsName
		if p := h.plan(big); containsAny(p.Errors, "FAT32") || len(p.Errors) != 0 {
			t.Errorf("%s with a 5 GiB model: errors = %v", fsName, p.Errors)
		}
	}

	// A file system the wizard does not know, or cannot read.
	h.fsName = "weirdfs"
	if p := h.plan(h.request()); !containsAny(p.Warnings, "does not recognise") || !containsAny(p.Warnings, "weirdfs") || len(p.Errors) != 0 {
		t.Errorf("unknown file system: %v / %v", p.Warnings, p.Errors)
	}
	h.fsName = ""
	if p := h.plan(h.request()); !containsAny(p.Warnings, "could not find out the file system") {
		t.Errorf("unreadable file system: %v", p.Warnings)
	}
	h.fsName = "exFAT"
	if p := h.plan(h.request()); containsAny(p.Warnings, "recognise") || containsAny(p.Warnings, "find out") {
		t.Errorf("exFAT is known: %v", p.Warnings)
	}

	// Linux and macOS may not run programs from exFAT, NTFS or FAT.
	for _, fsName := range []string{"exFAT", "NTFS", "FAT32"} {
		h.fsName = fsName
		req := h.request()
		req.Targets = []string{"macos-arm64-cpu"}
		if p := h.plan(req); !containsAny(p.Warnings, "Linux and macOS may refuse") || !containsAny(p.Warnings, fsName) {
			t.Errorf("macos on %s: %v", fsName, p.Warnings)
		}
	}
	h.fsName = "ext4"
	req := h.request()
	req.Targets = []string{"linux-amd64-cpu"}
	if p := h.plan(req); containsAny(p.Warnings, "may refuse") {
		t.Errorf("linux on ext4 warns: %v", p.Warnings)
	}
	h.fsName = "exFAT"
	req.Targets = []string{"windows-amd64-cpu"}
	if p := h.plan(req); containsAny(p.Warnings, "may refuse") {
		t.Errorf("windows on exFAT warns: %v", p.Warnings)
	}
}

func TestPlanWarnings(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	h := newHarness(t, nil)
	h.loadReleases()

	// Targets without digests, CUDA, missing launchers.
	req := h.request()
	req.Targets = []string{"windows-amd64-vulkan", "linux-amd64-cpu"}
	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if !containsAny(p.Warnings, "did not publish a SHA-256") || !containsAny(p.Warnings, "Vulkan") {
		t.Errorf("unverified target: %v", p.Warnings)
	}
	if n := countContaining(p.Warnings, "did not publish a SHA-256"); n != 1 {
		t.Errorf("the verified linux target was reported too: %d warnings", n)
	}
	if !containsAny(p.Warnings, "llm-run program for windows") || !containsAny(p.Warnings, "llm-run program for linux") {
		t.Errorf("missing launchers: %v", p.Warnings)
	}
	h.putLauncher(system{"windows", "amd64"})
	h.putLauncher(system{"linux", "amd64"})
	if p = h.plan(req); containsAny(p.Warnings, "llm-run program") {
		t.Errorf("launchers exist but are reported missing: %v", p.Warnings)
	}

	req.Targets = []string{"windows-amd64-cuda-12.4"}
	if p = h.plan(req); !containsAny(p.Warnings, "NVIDIA") || !containsAny(p.Warnings, "CUDA 12.4") {
		t.Errorf("cuda: %v", p.Warnings)
	}
	if containsAny(p.Warnings, "did not publish") {
		t.Errorf("the cuda target has digests for both archives: %v", p.Warnings)
	}

	// Licenses are always mentioned and quoted.
	req = h.request()
	if p = h.plan(req); !containsAny(p.Warnings, `"apache-2.0"`) || !containsAny(p.Warnings, "Read it before you share") {
		t.Errorf("license warning: %v", p.Warnings)
	}
	req.Models = []modelRequest{{Kind: "hf", Repo: "acme/nolicense-gguf", File: "n-q4.gguf"}}
	if p = h.plan(req); !containsAny(p.Warnings, "declares no license") {
		t.Errorf("no license: %v", p.Warnings)
	}
	local := localModel(t, filepath.Join(h.base, "mine"), "mine-q4.gguf", 10)
	req.Models = []modelRequest{{Kind: "file", Path: local}}
	if p = h.plan(req); !containsAny(p.Warnings, "cannot know its license") {
		t.Errorf("local license: %v", p.Warnings)
	}

	// A gated model: an error without a token, a warning with one.
	req.Models = []modelRequest{{Kind: "hf", Repo: "acme/gated-gguf", File: "g-q4.gguf"}}
	if p = h.plan(req); !containsAny(p.Errors, "HF_TOKEN") {
		t.Errorf("gated without a token: %v", p.Errors)
	}
	t.Setenv("HF_TOKEN", fakeHFToken)
	p = h.plan(req)
	if len(p.Errors) != 0 || !containsAny(p.Warnings, "is gated") || !containsAny(p.Warnings, `"llama3.2"`) {
		t.Errorf("gated with a token: errors %v warnings %v", p.Errors, p.Warnings)
	}
	for _, s := range append(p.Errors, p.Warnings...) {
		if strings.Contains(s, fakeHFToken) {
			t.Errorf("the token is in a message: %q", s)
		}
	}
}

func countContaining(list []string, sub string) int {
	n := 0
	for _, s := range list {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

func TestPlanPackFolder(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	packPath := filepath.Join(h.stick, "pack")

	// A pack folder that does not exist yet, or is empty, is fine.
	if p := h.plan(h.request()); len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if err := os.MkdirAll(packPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if p := h.plan(h.request()); len(p.Errors) != 0 {
		t.Errorf("an empty pack folder: errors = %v", p.Errors)
	}

	// A folder with other things in it is not a pack.
	stray := filepath.Join(packPath, "holiday.jpg")
	if err := os.WriteFile(stray, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := h.plan(h.request()); !containsAny(p.Errors, "not empty and is not a pack") {
		t.Errorf("errors = %v", p.Errors)
	}
	os.Remove(stray)

	// A pack this session did not create needs the person's agreement.
	if err := manifest.Save(packPath, manifest.New()); err != nil {
		t.Fatal(err)
	}
	p := h.plan(h.request())
	if !containsAny(p.Errors, "did not create") || !containsAny(p.Errors, "add to the existing pack") || !containsAny(p.Errors, "under Advanced") || !p.NeedsReuse {
		t.Errorf("errors = %v", p.Errors)
	}
	req := h.request()
	req.Reuse = true
	p = h.plan(req)
	if len(p.Errors) != 0 || !containsAny(p.Warnings, "will be added to") {
		t.Errorf("reuse: errors %v warnings %v", p.Errors, p.Warnings)
	}
	// A pack the session created is added to without asking.
	h.app.markOwned(packPath)
	if p = h.plan(h.request()); len(p.Errors) != 0 {
		t.Errorf("an owned pack: errors = %v", p.Errors)
	}

	// A broken pack.json is not added to.
	if err := os.WriteFile(filepath.Join(packPath, manifest.FileName), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p = h.plan(h.request()); !containsAny(p.Errors, "cannot be read") {
		t.Errorf("a broken pack.json: errors = %v", p.Errors)
	}

	// A file called pack is in the way.
	if err := os.RemoveAll(packPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p = h.plan(h.request()); !containsAny(p.Errors, "not a normal folder") {
		t.Errorf("a file named pack: errors = %v", p.Errors)
	}
}

func TestPlanSkipsWhatThePackHolds(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	packPath := filepath.Join(h.stick, "pack")
	if err := os.MkdirAll(filepath.Join(packPath, "bin", "windows", "cpu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packPath, "bin", "windows", "cpu", "llama-server.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := manifest.New()
	m.Runtimes = []manifest.Runtime{{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu", Version: testTag}}
	m.Models = []manifest.Model{{ID: "tiny-q4", Path: "models/" + modelFile, Size: 5, SHA256: strings.Repeat("a", 64), Source: "hf:acme/tiny-gguf/" + modelFile}}
	if err := manifest.Save(packPath, m); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(packPath, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packPath, "models", modelFile), []byte("GGUF!"), 0o644); err != nil {
		t.Fatal(err)
	}

	req := h.request()
	req.Reuse = true
	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if !containsStep(p, "Download and add the runtime: Windows, Intel or AMD PC (CPU) (already in the pack)") ||
		!containsStep(p, "Add the model acme/tiny-gguf/"+modelFile+" (already in the pack)") {
		t.Errorf("steps = %+v", p.Steps)
	}
	if p.DownloadBytes != 0 || p.DiskBytes != 0 {
		t.Errorf("skipped items still count: download %d disk %d", p.DownloadBytes, p.DiskBytes)
	}

	// The same id for another model is a clash.
	m.Models[0].Source = "local"
	if err := manifest.Save(packPath, m); err != nil {
		t.Fatal(err)
	}
	if p = h.plan(req); !containsAny(p.Errors, "different model with the id") {
		t.Errorf("errors = %v", p.Errors)
	}
	// Another id for the same file name is a clash too.
	req.Models[0].ID = "other-id"
	if p = h.plan(req); !containsAny(p.Errors, "already holds a model file named") {
		t.Errorf("errors = %v", p.Errors)
	}

	// A runtime of another release is replaced, so it is planned again.
	m.Models = nil
	m.Runtimes[0].Version = "b1"
	if err := manifest.Save(packPath, m); err != nil {
		t.Fatal(err)
	}
	req.Models[0].ID = ""
	p = h.plan(req)
	if containsStep(p, "Download and add the runtime: Windows, Intel or AMD PC (CPU) (already in the pack)") || p.DownloadBytes == 0 {
		t.Errorf("an older runtime was skipped: %+v", p.Steps)
	}
	// Windows on ARM goes into its own folder, next to the x64 runtime.
	req.Targets = []string{"windows-arm64-cpu"}
	if p = h.plan(req); len(p.Errors) != 0 {
		t.Errorf("an ARM runtime next to an x64 one was refused: %v", p.Errors)
	}
}

func TestPlanNeverWrites(t *testing.T) {
	t.Setenv("HF_TOKEN", fakeHFToken)
	h := newHarness(t, nil)
	h.loadReleases()
	h.putLauncher(system{"windows", "amd64"})
	before := tree(t, h.base)
	local := localModel(t, filepath.Join(h.base, "mine"), "mine-q4.gguf", 10)
	before = tree(t, h.base)

	reqs := []planRequest{h.request()}
	r2 := h.request()
	r2.Targets = []string{"windows-amd64-cpu", "linux-amd64-cpu", "windows-amd64-vulkan"}
	r2.Models = []modelRequest{{Kind: "file", Path: local}, {Kind: "hf", Repo: "acme/gated-gguf", File: "g-q4.gguf"}}
	r2.VCRuntime = true
	r3 := h.request()
	r3.Dest = h.exe // refused
	reqs = append(reqs, r2, r3)
	for _, r := range reqs {
		h.plan(r)
	}
	if after := tree(t, h.base); !reflect.DeepEqual(before, after) {
		t.Errorf("a plan changed the disk\nbefore %q\nafter  %q", before, after)
	}
	if len(h.app.jobs) != 0 || len(h.app.owned) != 0 {
		t.Error("a plan started a build or claimed a pack")
	}
}

func TestPlanHTTPShape(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	code, body, hdr := h.do(reqSpec{method: http.MethodPost, path: "/api/plan", body: `{"dest":"","tag":"","targets":null,"models":null,"vcruntime":false}`, contentType: "application/json"})
	if code != 200 || !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") {
		t.Fatalf("status %d type %q", code, hdr.Get("Content-Type"))
	}
	for _, key := range []string{`"packPath"`, `"steps":[`, `"downloadBytes"`, `"diskBytes"`, `"free"`, `"fits":false`, `"warnings":[`, `"errors":[`} {
		if !strings.Contains(body, key) {
			t.Errorf("the answer lacks %s: %s", key, body)
		}
	}
}

func TestDeriveID(t *testing.T) {
	for in, want := range map[string]string{
		"Qwen3-0.6B-Q4_K_M.gguf": "qwen3-0.6b-q4_k_m",
		"My Model (v2).GGUF":     "my-model--v2-",
		"___.gguf":               "",
		"-a.gguf":                "a",
		"x.gguf":                 "x",
	} {
		if got := deriveID(in); got != want {
			t.Errorf("deriveID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHumanSize(t *testing.T) {
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 5 << 30: "5.0 GiB"} {
		if got := humanSize(in); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestPlanLocalModelMustBeARealGGUF(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	dir := filepath.Join(h.base, "models")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A file that is not a GGUF model, whatever its name says: it could be any
	// file the wizard can read.
	fake := filepath.Join(dir, "notes.gguf")
	if err := os.WriteFile(fake, []byte("this is not a model, just some private text"), 0o644); err != nil {
		t.Fatal(err)
	}
	tiny := filepath.Join(dir, "tiny.gguf")
	if err := os.WriteFile(tiny, []byte("GG"), 0o644); err != nil {
		t.Fatal(err)
	}
	real := localModel(t, dir, "real.gguf", 64)

	req := h.request()
	for _, bad := range []string{fake, tiny} {
		req.Models = []modelRequest{{Kind: "file", Path: bad}}
		if p := h.plan(req); !containsAny(p.Errors, "does not look like a GGUF model") {
			t.Errorf("%s: errors = %v", bad, p.Errors)
		}
	}
	req.Models = []modelRequest{{Kind: "file", Path: real}}
	if p := h.plan(req); len(p.Errors) != 0 {
		t.Errorf("a real GGUF header was refused: %v", p.Errors)
	}

	// A link is refused even when it points at a good model: the build would
	// copy whatever the link points at.
	link := filepath.Join(dir, "link.gguf")
	if err := os.Symlink(real, link); err != nil {
		t.Logf("cannot create a symbolic link here (%v); the link case is not checked", err)
		return
	}
	req.Models = []modelRequest{{Kind: "file", Path: link}}
	if p := h.plan(req); !containsAny(p.Errors, "is a link") {
		t.Errorf("a link: errors = %v", p.Errors)
	}
}

func TestPlanLauncherNameClash(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	req := h.request()

	// On the pack the macOS launcher is llm-run-macos, so it can sit next to the Linux llm-run.
	req.Targets = []string{"linux-amd64-cpu", "macos-arm64-cpu"}
	if p := h.plan(req); containsAny(p.Errors, "launcher program") {
		t.Errorf("linux + macos: errors = %v", p.Errors)
	}
	// Windows plus one other system is fine: llm-run.exe and llm-run differ.
	req.Targets = []string{"windows-amd64-cpu", "linux-amd64-cpu"}
	if p := h.plan(req); containsAny(p.Errors, "launcher program") {
		t.Errorf("windows + linux: errors = %v", p.Errors)
	}

	// The same goes for what an existing pack holds.
	packPath := filepath.Join(h.stick, "pack")
	m := manifest.New()
	m.Runtimes = []manifest.Runtime{
		{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu", Version: testTag},
		{OS: "linux", Arch: "amd64", Backend: "cpu", Path: "bin/linux/cpu", Version: testTag},
	}
	if err := os.MkdirAll(packPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Save(packPath, m); err != nil {
		t.Fatal(err)
	}
	req.Reuse = true
	// Both Windows processor types share llm-run.exe, so this is fine.
	req.Targets = []string{"windows-arm64-vulkan"}
	if p := h.plan(req); containsAny(p.Errors, "overwrite that program") {
		t.Errorf("windows arm64 next to windows amd64: errors = %v", p.Errors)
	}
	// Linux for both processors gets one program per processor and a selector script.
	req.Targets = []string{"linux-arm64-vulkan"}
	if p := h.plan(req); containsAny(p.Errors, "overwrite that program") {
		t.Errorf("linux arm64 next to linux amd64: errors = %v", p.Errors)
	}
	req.Targets = []string{"macos-arm64-cpu"}
	if p := h.plan(req); containsAny(p.Errors, "overwrite that program") {
		t.Errorf("macos next to linux: errors = %v", p.Errors)
	}
	req.Targets = []string{"windows-amd64-vulkan"} // same system as the pack: fine
	if p := h.plan(req); containsAny(p.Errors, "overwrite that program") {
		t.Errorf("same system: errors = %v", p.Errors)
	}
}

func TestPlanDoesNotMistakeAnotherCudaVersion(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	packPath := filepath.Join(h.stick, "pack")
	dir := filepath.Join(packPath, "bin", "windows", "cuda")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "llama-server.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := manifest.New()
	m.Runtimes = []manifest.Runtime{{OS: "windows", Arch: "amd64", Backend: "cuda", Path: "bin/windows/cuda", Version: testTag}}
	if err := manifest.Save(packPath, m); err != nil {
		t.Fatal(err)
	}
	req := h.request()
	req.Reuse = true
	req.Targets = []string{"windows-amd64-cuda-13.1"}
	skipTitle := cudaSkipTitle("13.1")

	// pack.json does not say which CUDA version it holds: the chosen one is
	// downloaded and replaces it, and the plan says so.
	p := h.plan(req)
	if containsStep(p, skipTitle) || p.DownloadBytes == 0 || !containsAny(p.Warnings, "which CUDA version") {
		t.Errorf("an unknown CUDA runtime was taken for the chosen one: steps %+v warnings %v", p.Steps, p.Warnings)
	}

	// When this session added 13.1 itself, it knows, and skips it. 12.4 is another version.
	h.app.markInstalled(packPath, releases.Target{ID: "windows-amd64-cuda-13.1", OS: "windows", Arch: "amd64", Backend: "cuda"}, testTag)
	if p = h.plan(req); !containsStep(p, skipTitle) {
		t.Errorf("the CUDA runtime added by this session was not recognised: %+v", p.Steps)
	}
	req.Targets = []string{"windows-amd64-cuda-12.4"}
	if p = h.plan(req); containsStep(p, cudaSkipTitle("12.4")) {
		t.Errorf("CUDA 12.4 was taken for 13.1: %+v", p.Steps)
	}
}

func TestPlanCountsThePartialDownloadAlreadyOnTheDrive(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	packPath := filepath.Join(h.stick, "pack")
	m := manifest.New()
	if err := os.MkdirAll(packPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Save(packPath, m); err != nil {
		t.Fatal(err)
	}
	h.app.markOwned(packPath)
	modelSize := int64(len(h.w.repos["acme/tiny-gguf"].files[modelFile].data))

	// Half of the model is already in the temporary folder of an earlier build.
	rev := h.app.hfOptions("acme/tiny-gguf", modelFile).Revision
	if rev == "" {
		rev = hf.DefaultRevision
	}
	work := filepath.Join(packPath, "data", "tmp", hfWorkName("acme/tiny-gguf", rev, modelFile))
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, modelFile+".part"), make([]byte, modelSize/2), 0o644); err != nil {
		t.Fatal(err)
	}

	req := h.request()
	req.Targets = []string{"linux-amd64-cpu"}
	tarDownload, tarDisk := targetBytes(mustTarget(t, h, "linux-amd64-cpu"))
	missing := modelSize - modelSize/2
	// Exactly enough for the runtime and the missing half of the model, and not
	// for the whole model.
	h.free = uint64(((tarDisk+missing)*105 + 99) / 100)
	p := h.plan(req)
	if !p.Fits || len(p.Errors) != 0 {
		t.Errorf("a resumable download was refused for space: fits %v errors %v (disk %d free %d)", p.Fits, p.Errors, p.DiskBytes, p.Free)
	}
	if want := tarDownload + missing; p.DownloadBytes != want {
		t.Errorf("downloadBytes = %d, want %d (the half that is already there is not downloaded again)", p.DownloadBytes, want)
	}

	// Without the partial file the same drive is too small.
	if err := os.RemoveAll(filepath.Join(packPath, "data")); err != nil {
		t.Fatal(err)
	}
	if p = h.plan(req); p.Fits || !containsAny(p.Errors, "not enough free space") {
		t.Errorf("without the partial file: fits %v errors %v", p.Fits, p.Errors)
	}
}

// mustTarget returns a target of the loaded release by id.
func mustTarget(t *testing.T, h *harness, id string) releases.Target {
	t.Helper()
	rel, ok := h.app.release(testTag)
	if !ok {
		t.Fatal("the release is not loaded")
	}
	for _, tg := range releases.Targets(rel) {
		if tg.ID == id {
			return tg
		}
	}
	t.Fatalf("no target %s", id)
	return releases.Target{}
}

// cudaSkipTitle is the plan step of a Windows CUDA runtime the pack already holds.
func cudaSkipTitle(version string) string {
	return "Download and add the runtime: Windows, NVIDIA card (CUDA " + version + ") (already in the pack)"
}

// Windows runtimes for both processor types share one pack, and the Visual C++
// step stays in the plan (it copies the files that fit each runtime).
func TestPlanVCRuntimeMixedArch(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	req := h.request()
	req.VCRuntime = true
	req.Targets = []string{"windows-amd64-cpu", "windows-arm64-cpu"}
	p := h.plan(req)
	if len(p.Errors) != 0 {
		t.Fatalf("errors = %v", p.Errors)
	}
	if !containsStep(p, "Copy the Visual C++ runtime files from this PC") {
		t.Errorf("steps = %+v", p.Steps)
	}
}
