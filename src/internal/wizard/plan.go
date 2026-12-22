package wizard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/pamayaza/portable-llm/src/internal/drives"
	"github.com/pamayaza/portable-llm/src/internal/hf"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/releases"
	"github.com/pamayaza/portable-llm/src/internal/vcruntime"
)

const (
	// maxTargets and maxModels bound one request; the page offers far fewer.
	maxTargets = 12
	maxModels  = 16
	// maxPathLen bounds every path and name received from the page.
	maxPathLen = 4096
	// fat32Limit is the size from which a file does not fit on a FAT32 drive.
	fat32Limit = int64(4) << 30
	// ggufMagic is how every GGUF file starts.
	ggufMagic = "GGUF"
)

var (
	idRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	idInvalidRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

// modelRequest is one model the page asks for: a Hugging Face file
// (kind "hf", with repo and file) or a local file (kind "file", with path).
type modelRequest struct {
	Kind string `json:"kind"`
	Repo string `json:"repo"`
	File string `json:"file"`
	Path string `json:"path"`
	ID   string `json:"id"`
}

// planRequest is the body of POST /api/plan and POST /api/build.
type planRequest struct {
	Dest      string         `json:"dest"`
	Tag       string         `json:"tag"`
	Targets   []string       `json:"targets"`
	Models    []modelRequest `json:"models"`
	VCRuntime bool           `json:"vcruntime"`
	// Reuse allows adding to a pack that already exists in the destination.
	Reuse bool `json:"reuse"`
}

type planStepJSON struct {
	Title string `json:"title"`
	Bytes int64  `json:"bytes"`
}

// planResponse is the answer of POST /api/plan.
type planResponse struct {
	PackPath      string         `json:"packPath"`
	Steps         []planStepJSON `json:"steps"`
	DownloadBytes int64          `json:"downloadBytes"`
	DiskBytes     int64          `json:"diskBytes"`
	Free          int64          `json:"free"`
	Fits          bool           `json:"fits"`
	// NeedsReuse is true when the plan is refused only until the person agrees
	// to add to the pack that is already in the folder.
	NeedsReuse bool     `json:"needsReuse"`
	Warnings   []string `json:"warnings"`
	Errors     []string `json:"errors"`
}

type stepKind int

const (
	stepInit stepKind = iota
	stepRuntime
	stepVCRuntime
	stepModel
	stepLaunchers
	stepVerify
)

// stepSpec is one step of a build; the plan and the job share the list.
type stepSpec struct {
	kind  stepKind
	idx   int // index into targets or models, for stepRuntime and stepModel
	title string
	bytes int64
}

// plannedTarget is a runtime the build will add.
type plannedTarget struct {
	t releases.Target
	// skip is true when the pack already holds this runtime of this release.
	skip bool
}

// plannedModel is a model the build will add.
type plannedModel struct {
	kind string // "hf" or "file"
	repo string
	file string // hf: path inside the repository
	path string // file: local path
	id   string // the id the model gets in the pack
	name string // the file name inside models/
	size int64
	// sha is the SHA-256 the server announced (hf only), or "".
	sha     string
	license string
	gated   bool
	// skip is true when the pack already holds this very model.
	skip bool
	// packSHA is the SHA-256 pack.json records for a skipped model.
	packSHA string
}

// label is how the model is named in messages.
func (m plannedModel) label() string {
	if m.kind == "hf" {
		return m.repo + "/" + m.file
	}
	return m.name
}

// buildPlan is a validated request. Nothing in it has been written anywhere.
type buildPlan struct {
	resp     planResponse
	dest     string
	packPath string
	tag      string
	targets  []plannedTarget
	models   []plannedModel
	// vcruntime is true when the Visual C++ files are copied (a windows target
	// is selected and the page asked for them).
	vcruntime bool
	systems   []system // the distinct systems of the targets
	steps     []stepSpec
	// packExists is true when pack.json is already in the pack folder.
	packExists bool
	// resume is true when the existing pack is added to.
	resume bool
}

func (p *buildPlan) ok() bool { return len(p.resp.Errors) == 0 }

func (p *buildPlan) errorf(format string, args ...any) {
	p.resp.Errors = append(p.resp.Errors, fmt.Sprintf(format, args...))
}

func (p *buildPlan) warnf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	for _, w := range p.resp.Warnings {
		if w == msg {
			return
		}
	}
	p.resp.Warnings = append(p.resp.Warnings, msg)
}

// destError is a destination folder that cannot be used. missing is true when
// the folder simply does not exist.
type destError struct {
	msg     string
	path    string
	missing bool
}

func (e *destError) Error() string { return e.msg }

// checkDest validates the folder the pack goes in and describes its volume.
// The folder must be an existing, absolute, local directory outside the
// wizard's own program folder, and not the root of the system drive.
func (a *app) checkDest(raw string) (string, drives.Info, error) {
	p := strings.TrimSpace(raw)
	bad := func(format string, args ...any) (string, drives.Info, error) {
		return "", drives.Info{}, &destError{msg: fmt.Sprintf(format, args...)}
	}
	switch {
	case p == "":
		return bad("Choose a drive or type the full path of the folder where the pack should go.")
	case len(p) > maxPathLen || hasControl(p):
		return bad("This is not a usable folder path. Choose a drive from the list or type the full path of a folder.")
	case strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//"):
		return bad("Network paths (like \\\\server\\share) are not supported. Choose a drive of this computer, for example your USB stick.")
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return bad("The folder path must not contain '..'. Type the full path of the folder instead.")
		}
	}
	if !filepath.IsAbs(p) {
		return bad("The folder must be given as a full path (on Windows it starts with a drive letter, for example E:\\). Choose a drive from the list or type the full path.")
	}
	if runtime.GOOS == "windows" && strings.Contains(strings.TrimPrefix(p, filepath.VolumeName(p)), ":") {
		return bad("The folder path must not contain a ':' after the drive letter.")
	}
	clean := filepath.Clean(p)

	st, err := os.Stat(clean)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", drives.Info{}, &destError{msg: fmt.Sprintf("The folder %s does not exist. Create it first, or choose another folder.", clean), path: clean, missing: true}
	case err != nil:
		return bad("The folder %s cannot be used: %v.", clean, errText(err))
	case !st.IsDir():
		return bad("%s is a file, not a folder. Choose the folder where the pack should go.", clean)
	}

	if a.o.SystemRoot != "" && samePath(clean, a.o.SystemRoot) {
		return bad("%s is the root of the drive that holds your operating system. The wizard will not write there: choose your USB stick, or a folder you created for the pack.", clean)
	}
	if a.o.ExeDir != "" && insidePath(clean, a.o.ExeDir) {
		return bad("%s is the folder of the wizard program itself. Choose another folder or your USB stick, so the wizard's own files stay untouched.", clean)
	}

	info, err := a.o.Describe(clean)
	if err != nil {
		return bad("The wizard cannot read the free space of %s: %v.", clean, errText(err))
	}
	if !info.Exists {
		return "", drives.Info{}, &destError{msg: fmt.Sprintf("The folder %s does not exist. Create it first, or choose another folder.", clean), path: clean, missing: true}
	}
	return clean, info, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// errText returns the innermost reason of an error, without the file path the
// caller already shows.
func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// resolved returns p with links followed when possible, and in lower case on
// Windows, so two spellings of one folder compare equal.
func resolved(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func samePath(a, b string) bool { return resolved(a) == resolved(b) }

// insidePath reports whether child is parent or lies inside it.
func insidePath(child, parent string) bool {
	rel, err := filepath.Rel(resolved(parent), resolved(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// ownKey is the key a pack folder is remembered by in a.owned.
func ownKey(packPath string) string { return resolved(packPath) }

func (a *app) isOwned(packPath string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.owned[ownKey(packPath)]
}

func (a *app) markOwned(packPath string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.owned[ownKey(packPath)] = true
}

// deriveID builds a model id from a file name the way pack.AddModel does:
// lower case, ".gguf" removed, other characters replaced by '-', leading
// non-alphanumerics trimmed. It returns "" when nothing usable is left.
func deriveID(fileName string) string {
	s := strings.ToLower(fileName)
	s = strings.TrimSuffix(s, ".gguf")
	s = idInvalidRe.ReplaceAllString(s, "-")
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

// humanSize formats a byte count with binary units.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

func clampInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// diskFactor says how many times the size of an archive ends up on the drive:
// a tar.gz grows to about 3 times (links become copies), a zip to about 2.5.
// It returns the factor in tenths.
func diskFactor(name string) int64 {
	if strings.HasSuffix(strings.ToLower(name), ".zip") {
		return 25
	}
	return 30
}

// targetBytes returns the download size of a target and the space it needs on
// the drive while it is added: the archives plus the extracted files. The
// archives are removed before the next target is downloaded.
func targetBytes(t releases.Target) (download, disk int64) {
	for _, as := range append([]releases.Asset{t.Archive}, t.Extra...) {
		download += as.Size
		// The archive itself stays in data/tmp while it is extracted, next to
		// the extracted files.
		disk += as.Size + as.Size*diskFactor(as.Name)/10
	}
	return download, disk
}

// makePlan validates a request and works out what a build would do. It never
// writes anything. The returned plan always has a response; the build may only
// start when the plan has no errors.
func (a *app) makePlan(ctx context.Context, req planRequest) *buildPlan {
	p := &buildPlan{}
	p.resp.Steps, p.resp.Warnings, p.resp.Errors = []planStepJSON{}, []string{}, []string{}

	var info drives.Info
	destOK := false
	dest, di, err := a.checkDest(req.Dest)
	if err != nil {
		p.errorf("%s", err.Error())
	} else {
		destOK = true
		p.dest, info = dest, di
		p.packPath = filepath.Join(dest, "pack")
		p.resp.PackPath = p.packPath
		p.resp.Free = clampInt64(info.FreeBytes)
	}

	if destOK {
		a.checkPackFolder(p, req.Reuse)
	}
	a.planTargets(p, req)
	a.planModels(ctx, p, req)
	a.finishPlan(p, req, info, destOK)
	return p
}

// checkPackFolder looks at <dest>/pack and decides whether it can be used.
func (a *app) checkPackFolder(p *buildPlan, reuse bool) {
	fi, err := os.Lstat(p.packPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		p.errorf("The wizard cannot look at %s: %v.", p.packPath, errText(err))
		return
	case !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0:
		p.errorf("%s already exists and is not a normal folder. Remove or rename it, or choose another destination.", p.packPath)
		return
	}
	// A link inside the pack would send files outside it.
	for _, name := range []string{"models", "licenses", "bin", "data", "data/tmp"} {
		sub := filepath.Join(p.packPath, filepath.FromSlash(name))
		if si, err := os.Lstat(sub); err == nil && (!si.IsDir() || si.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
			p.errorf("%s already exists and is not a normal folder. Remove or rename it, or choose another destination.", sub)
			return
		}
	}
	mf, merr := os.Lstat(filepath.Join(p.packPath, manifest.FileName))
	if merr == nil && mf.Mode().IsRegular() {
		p.packExists = true
		if !a.isOwned(p.packPath) && !reuse {
			p.resp.NeedsReuse = true
			p.errorf("The folder %s already holds a pack that this wizard session did not create. To add to the existing pack, tick \"Add to the pack already in this folder\" under Advanced, just above the Build button, or pick another destination.", p.packPath)
			return
		}
		p.resume = true
		p.warnf("The existing pack in %s will be added to. Nothing already in it is removed; a runtime for the same system and backend is replaced.", p.packPath)
		return
	}
	if merr != nil && !errors.Is(merr, fs.ErrNotExist) {
		p.errorf("The wizard cannot look at %s: %v.", filepath.Join(p.packPath, manifest.FileName), errText(merr))
		return
	}
	entries, rerr := os.ReadDir(p.packPath)
	if rerr != nil {
		p.errorf("The wizard cannot read the folder %s: %v.", p.packPath, errText(rerr))
		return
	}
	if len(entries) > 0 {
		p.errorf("The folder %s already exists, is not empty and is not a pack. Remove it or choose another destination.", p.packPath)
	}
}

// planTargets resolves the release and the runtimes the request names.
func (a *app) planTargets(p *buildPlan, req planRequest) {
	if !tagRe.MatchString(req.Tag) {
		p.errorf("Choose a llama.cpp release from the list.")
		return
	}
	rel, ok := a.release(req.Tag)
	if !ok {
		p.errorf("Release %s is not in the list the wizard loaded. Go back to the release step and choose one from the list.", quoteTag(req.Tag))
		return
	}
	p.tag = rel.Tag
	switch {
	case len(req.Targets) == 0:
		p.errorf("Choose at least one runtime (for example Windows, Intel or AMD PC).")
		return
	case len(req.Targets) > maxTargets:
		p.errorf("Too many runtimes were chosen (the limit is %d).", maxTargets)
		return
	}
	offered := map[string]releases.Target{}
	for _, t := range releases.Targets(rel) {
		offered[t.ID] = t
	}
	seen := map[string]bool{}
	for _, id := range req.Targets {
		t, ok := offered[id]
		switch {
		case seen[id]:
			p.errorf("The runtime %s was chosen twice.", quoteTag(id))
			continue
		case !ok:
			p.errorf("The runtime %s is not offered by release %s. Choose one from the list.", quoteTag(id), rel.Tag)
			continue
		}
		seen[id] = true
		p.targets = append(p.targets, plannedTarget{t: t})
	}

	byFolder := map[string]releases.Target{} // os/backend -> first target
	byExe := map[string]releases.Target{}    // launcher file name -> first target
	for _, pt := range p.targets {
		t := pt.t
		folder := manifest.RuntimeFolder(t.OS, t.Arch, t.Backend)
		if prev, dup := byFolder[folder]; dup {
			p.errorf("%q and %q would go in the same folder of the pack (%s). Choose only one of them.", prev.Label, t.Label, folder)
		} else {
			byFolder[folder] = t
		}
		// The launcher is copied next to pack.json under a fixed name (llm-run,
		// llm-run.exe or llm-run-macos), so two systems that share the name
		// would overwrite each other.
		exe := system{t.OS, t.Arch}.packName()
		if prev, dup := byExe[exe]; !dup {
			byExe[exe] = t
		} else if prev.OS == t.OS && prev.Arch != t.Arch && !manifest.MultiArch(t.OS) {
			p.errorf("%q and %q are for different processors of the same system. A pack holds one launcher program per system, so choose one processor type per system.", prev.Label, t.Label)
		} else if prev.OS != t.OS {
			p.errorf("%q and %q would both need a launcher program called %s next to pack.json, and one would overwrite the other. Make a second stick or pack for one of them.", prev.Label, t.Label, exe)
		}
		s := system{t.OS, t.Arch}
		seenSystem := false
		for _, have := range p.systems {
			seenSystem = seenSystem || have == s
		}
		if !seenSystem {
			p.systems = append(p.systems, s)
		}
	}
	p.systems = oneLauncherPerSystem(p.systems)
	p.noteSharedLauncher()
}

// oneLauncherPerSystem drops the ARM Windows program when the x64 one is also
// to be copied. Both would be called llm-run.exe, and the x64 program is the one
// that serves both processors: Windows on ARM runs it under emulation, and it
// then starts the native ARM runtime of the pack.
func oneLauncherPerSystem(systems []system) []system {
	hasX64 := false
	for _, s := range systems {
		hasX64 = hasX64 || (s.os == "windows" && s.arch == "amd64")
	}
	if !hasX64 {
		return systems
	}
	out := make([]system, 0, len(systems))
	for _, s := range systems {
		if s.os == "windows" && s.arch != "amd64" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// noteSharedLauncher tells the person, in plain words, that one program serves
// both Windows processors, so they know nothing has to be chosen by hand.
func (p *buildPlan) noteSharedLauncher() {
	x64, arm := false, false
	for _, pt := range p.targets {
		if pt.t.OS == "windows" {
			x64 = x64 || pt.t.Arch == "amd64"
			arm = arm || pt.t.Arch == "arm64"
		}
	}
	if x64 && arm {
		p.warnf("This pack will hold the Windows runtime for Intel or AMD PCs and the one for ARM PCs. One llm-run.exe serves both: on an ARM PC it starts the ARM runtime by itself. The ARM runtime has not been tested on a real ARM PC.")
	}
	for _, sel := range multiSystems(p.systems) {
		who, other, tried := "Linux", "Intel or AMD PCs and ARM PCs", "The script and the Intel or AMD program were tried only in an Ubuntu virtual machine, not on a real PC; the ARM program has not been tested on a real ARM PC."
		why := "Linux does not run x64 programs on an ARM PC"
		if sel.os == "macos" {
			who, other, tried = "macOS", "Macs with an Intel chip and Macs with an Apple chip", "Neither version has been tried on a real Mac."
			why = "A pack that depends on Rosetta would fail on a Mac without it"
		}
		p.warnf("This pack will hold the %s runtime for %s. %s, so the pack gets one llm-run program per processor (%samd64 and %sarm64) and a small script called %s that starts the right one. Start it with \"sh %s\": it works on a stick that cannot mark files executable. %s", who, other, why, sel.prefix, sel.prefix, sel.script, sel.script, tried)
	}
}

// planModels validates every model of the request.
func (a *app) planModels(ctx context.Context, p *buildPlan, req planRequest) {
	switch {
	case len(req.Models) == 0:
		p.errorf("Choose at least one model.")
		return
	case len(req.Models) > maxModels:
		p.errorf("Too many models were chosen (the limit is %d).", maxModels)
		return
	}
	inspected := map[string]*hf.Repo{} // one inspection per repository and plan
	inspectErr := map[string]error{}
	ids := map[string]bool{}
	names := map[string]bool{}

	for i, mr := range req.Models {
		where := fmt.Sprintf("Model %d", i+1)
		var pm plannedModel
		switch mr.Kind {
		case "hf":
			if mr.Path != "" {
				p.errorf("%s: a Hugging Face model is named by repo and file, not by path.", where)
				continue
			}
			var ok bool
			if pm, ok = a.planHFModel(ctx, p, where, mr, inspected, inspectErr); !ok {
				continue
			}
		case "file":
			if mr.Repo != "" || mr.File != "" {
				p.errorf("%s: a local model is named by path, not by repo and file.", where)
				continue
			}
			size, err := checkLocalModel(mr.Path)
			if err != nil {
				p.errorf("%s: %s", where, err.Error())
				continue
			}
			pm = plannedModel{kind: "file", path: mr.Path, name: filepath.Base(mr.Path), size: size}
		default:
			p.errorf("%s: the kind must be \"hf\" or \"file\".", where)
			continue
		}

		pm.id = mr.ID
		if pm.id == "" {
			pm.id = deriveID(pm.name)
			if pm.id == "" {
				p.errorf("%s: an id cannot be made from the file name %q. Give the model an id of your own.", where, pm.name)
				continue
			}
		}
		if len(pm.id) > 64 || !idRe.MatchString(pm.id) {
			p.errorf("%s: the id %q must start with a letter or digit, use only letters, digits, '.', '_' or '-', and be at most 64 characters long.", where, pm.id)
			continue
		}
		if err := manifest.ValidRelPath("models/" + pm.name); err != nil {
			p.errorf("%s: the file name %q cannot be stored in a pack (%v). Rename the file and try again.", where, pm.name, err)
			continue
		}
		if ids[pm.id] {
			p.errorf("%s: the id %q is used by another model of this request. Give each model its own id.", where, pm.id)
			continue
		}
		if names[strings.ToLower(pm.name)] {
			p.errorf("%s: another model of this request is also called %q. A pack cannot hold two files with the same name.", where, pm.name)
			continue
		}
		ids[pm.id] = true
		names[strings.ToLower(pm.name)] = true
		p.models = append(p.models, pm)
	}
}

// planHFModel checks a Hugging Face model against the inspected repository.
func (a *app) planHFModel(ctx context.Context, p *buildPlan, where string, mr modelRequest, inspected map[string]*hf.Repo, inspectErr map[string]error) (plannedModel, bool) {
	if len(mr.Repo) > maxPathLen || len(mr.File) > maxPathLen {
		p.errorf("%s: the repository or file name is too long.", where)
		return plannedModel{}, false
	}
	repo, file, err := hf.ParseRef(mr.Repo)
	if err != nil || file != "" || repo != mr.Repo {
		p.errorf("%s: %q is not a Hugging Face repository; write it as user/repo, for example unsloth/Qwen3-0.6B-GGUF.", where, mr.Repo)
		return plannedModel{}, false
	}
	if mr.File == "" {
		p.errorf("%s: choose a file of %s.", where, repo)
		return plannedModel{}, false
	}
	if _, done := inspected[repo]; !done {
		if _, failed := inspectErr[repo]; !failed {
			info, err := a.inspectRepo(ctx, repo)
			if err != nil {
				inspectErr[repo] = err
			} else {
				inspected[repo] = &info
			}
		}
	}
	if err := inspectErr[repo]; err != nil {
		p.errorf("%s: the wizard cannot check %s on Hugging Face: %s.", where, repo, a.say(err))
		return plannedModel{}, false
	}
	info := inspected[repo]
	var found *hf.RepoFile
	for i := range info.Files {
		if info.Files[i].Path == mr.File {
			found = &info.Files[i]
		}
	}
	switch {
	case found == nil:
		p.errorf("%s: %s has no GGUF file named %q. Choose one from the list of files.", where, repo, mr.File)
		return plannedModel{}, false
	case found.Split:
		p.errorf("%s: %q is one part of a model split in several files, which the wizard cannot handle. Choose a single-file version of the model.", where, mr.File)
		return plannedModel{}, false
	}
	if info.Gated && hf.TokenFromEnv() == "" {
		p.errorf("%s: %s is gated: you must accept its terms on the model page first. Then set the HF_TOKEN environment variable to your Hugging Face access token and start the wizard again.", where, repo)
		return plannedModel{}, false
	}
	return plannedModel{
		kind: "hf", repo: repo, file: found.Path, name: path.Base(found.Path), size: found.Size,
		sha: found.SHA256, license: info.License, gated: info.Gated,
	}, true
}

// checkLocalModel validates the path of a local model and returns its size.
func checkLocalModel(p string) (int64, error) {
	switch {
	case p == "" || len(p) > maxPathLen || hasControl(p):
		return 0, errors.New("choose the .gguf file of the model.")
	case strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//"):
		return 0, errors.New("network paths (like \\\\server\\share) are not supported. Copy the file to this computer first.")
	case !filepath.IsAbs(p):
		return 0, fmt.Errorf("%q is not a full path. Choose the file again.", p)
	case !strings.HasSuffix(strings.ToLower(p), ".gguf"):
		return 0, fmt.Errorf("%q is not a .gguf file; only GGUF models can be added.", p)
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return 0, fmt.Errorf("the path %q must not contain '..'. Type the full path of the file.", p)
		}
	}
	// Lstat, not Stat: a link could point at any file the wizard can read, and
	// the build copies what the path names.
	st, err := os.Lstat(p)
	switch {
	case err != nil:
		return 0, fmt.Errorf("the file %q cannot be read: %v.", p, errText(err))
	case st.Mode()&os.ModeSymlink != 0:
		return 0, fmt.Errorf("%q is a link (a shortcut), not the model file itself. Choose the real .gguf file.", p)
	case !st.Mode().IsRegular():
		return 0, fmt.Errorf("%q is not a regular file. Choose the .gguf file itself.", p)
	case st.Size() == 0:
		return 0, fmt.Errorf("the file %q is empty (0 bytes); the download or export probably failed.", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return 0, fmt.Errorf("the file %q cannot be read: %v.", p, errText(err))
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != ggufMagic {
		return 0, fmt.Errorf("%q does not look like a GGUF model (a GGUF file starts with the letters GGUF), so it was not accepted. Choose a model file downloaded from Hugging Face or exported as GGUF.", p)
	}
	return st.Size(), nil
}

// finishPlan checks the plan against the pack that is already there, adds the
// warnings, works out the sizes and lists the steps.
func (a *app) finishPlan(p *buildPlan, req planRequest, info drives.Info, destOK bool) {
	if destOK && p.resume {
		a.markSkips(p)
	}

	// Visual C++ runtime.
	hasWindows := false
	for _, pt := range p.targets {
		hasWindows = hasWindows || pt.t.OS == "windows"
	}
	switch {
	case req.VCRuntime && !hasWindows:
		p.warnf("The Visual C++ runtime files are only for Windows, and no Windows runtime was chosen, so they will not be copied.")
	case req.VCRuntime:
		p.vcruntime = true
		a.checkVCSource(p)
	}

	// Sizes.
	var download, disk, archives int64 // archives: the largest set of one target
	for _, pt := range p.targets {
		if pt.skip {
			continue
		}
		d, k := targetBytes(pt.t)
		download += d
		disk += k - d
		archives = max(archives, d)
	}
	disk += archives
	for _, m := range p.models {
		if m.skip {
			continue
		}
		// A partial download of an earlier build is resumed, not started over.
		have := int64(0)
		if destOK && p.resume {
			have = a.partialBytes(p.packPath, m)
		}
		disk += m.size - have
		if m.kind == "hf" {
			download += m.size - have
		}
	}
	p.resp.DownloadBytes = download
	p.resp.DiskBytes = (disk*105 + 99) / 100 // plus a safety margin of 5 percent
	p.resp.Fits = destOK && p.resp.DiskBytes <= p.resp.Free
	if destOK && !p.resp.Fits {
		p.errorf("There is not enough free space on the drive: about %s are needed (including a safety margin) but only %s are free. Free some space or choose a larger drive.",
			humanSize(p.resp.DiskBytes), humanSize(p.resp.Free))
	}

	if destOK {
		a.volumeChecks(p, info)
	}
	a.targetWarnings(p, info, destOK)
	a.modelWarnings(p)
	p.listSteps()
}

// markSkips marks what the existing pack already holds and refuses what would
// clash with it.
func (a *app) markSkips(p *buildPlan) {
	m, err := manifest.Load(p.packPath)
	if err != nil {
		p.errorf("The existing pack in %s cannot be read (%s). Fix or remove it, or choose another destination.", p.packPath, errText(err))
		return
	}
	for i, pt := range p.targets {
		t := pt.t
		exe := system{t.OS, t.Arch}.packName()
		for _, rt := range m.Runtimes {
			sharedLauncher := rt.OS == t.OS && manifest.MultiArch(t.OS)
			if rt.OS == t.OS && rt.Backend == t.Backend && rt.Arch != t.Arch && pathWithin(rt.Path, manifest.RuntimeFolder(t.OS, t.Arch, t.Backend)) {
				p.errorf("The existing pack already holds a %s/%s/%s runtime, and its folder holds one processor type only. Use another destination for %s.", rt.OS, rt.Arch, rt.Backend, t.Arch)
			} else if (rt.OS != t.OS || rt.Arch != t.Arch) && !sharedLauncher && (system{rt.OS, rt.Arch}).packName() == exe {
				p.errorf("The existing pack already holds a runtime for %s/%s, whose launcher program has the same name as the one for %s/%s (%s next to pack.json), so adding it would overwrite that program. Use another destination for %s.", rt.OS, rt.Arch, t.OS, t.Arch, exe, t.Label)
			}
		}
		rt, ok := m.FindRuntime(t.OS, t.Arch, t.Backend)
		if !ok || rt.Version != p.tag || !runtimeThere(p.packPath, rt) {
			continue
		}
		// pack.json does not say which CUDA version a runtime holds, so a CUDA
		// runtime is only known to be the chosen one when this session added it.
		if t.Backend == releases.BackendCUDA && !a.installedHere(p.packPath, t, p.tag) {
			p.warnf("The pack already holds a CUDA runtime for %s/%s, and pack.json does not say which CUDA version it is. %q will be downloaded and will replace it.", t.OS, t.Arch, t.Label)
			continue
		}
		p.targets[i].skip = true
	}
	// A pack that already holds a Windows x64 runtime has the x64 llm-run.exe,
	// which also serves ARM PCs. Copying the ARM program over it would break
	// every x64 PC that uses the pack.
	for _, rt := range m.Runtimes {
		if rt.OS == "windows" && rt.Arch == "amd64" {
			p.systems = withoutWindowsARM(p.systems)
		}
	}
	p.systems = withExistingMulti(p.systems, m)
	for i, pm := range p.models {
		if ex, ok := m.FindModel(pm.id); ok {
			same := (pm.kind == "hf" && ex.Source == "hf:"+pm.repo+"/"+pm.file) ||
				(pm.kind == "file" && ex.Source == "local" && ex.Size == pm.size)
			if !same {
				p.errorf("The existing pack already holds a different model with the id %q. Give this model another id.", pm.id)
				continue
			}
			file := filepath.Join(p.packPath, filepath.FromSlash(ex.Path))
			if fi, err := os.Stat(file); err != nil || !fi.Mode().IsRegular() || fi.Size() != ex.Size {
				p.errorf("pack.json lists the model %q, but its file %s is missing or incomplete. Remove that model from pack.json and its license from the licenses folder, or choose another destination.", ex.ID, file)
				continue
			}
			p.models[i].skip = true
			p.models[i].packSHA = ex.SHA256
			continue
		}
		for _, ex := range m.Models {
			if strings.EqualFold(ex.Path, "models/"+pm.name) {
				p.errorf("The existing pack already holds a model file named %q (model id %q). Rename the file or choose another destination.", pm.name, ex.ID)
			}
		}
	}
}

// runtimeThere reports whether the program of a registered runtime is on disk.
func runtimeThere(packPath string, rt manifest.Runtime) bool {
	entries, err := os.ReadDir(filepath.Join(packPath, filepath.FromSlash(rt.Path)))
	if err != nil {
		return false
	}
	server := "llama-server"
	if rt.OS == "windows" {
		server += ".exe"
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), server) && !e.IsDir() {
			return true
		}
	}
	return false
}

// checkVCSource makes sure the Visual C++ files can be found on this PC and
// warns about the Windows targets they are not built for.
func (a *app) checkVCSource(p *buildPlan) {
	dir := a.o.VCRuntimeFrom
	if dir == "" {
		sys := a.o.VCRuntimeSystemDir
		switch {
		case sys != nil:
			dir = sys()
		case runtime.GOOS != "windows":
			p.errorf("The Visual C++ runtime files are copied from the Windows system folder, and this computer does not run Windows. Turn that option off.")
			return
		default:
			if root := os.Getenv("SystemRoot"); root != "" {
				dir = filepath.Join(root, "System32")
			}
		}
	}
	if dir == "" {
		p.errorf("The Windows system folder cannot be found, so the Visual C++ runtime files cannot be copied. Turn that option off.")
		return
	}
	// Every Windows target needs files built for its own processor type.
	matching := 0
	seen := map[string]bool{}
	for _, pt := range p.targets {
		t := pt.t
		if t.OS != "windows" || seen[t.Arch] {
			continue
		}
		seen[t.Arch] = true
		err := vcruntime.CheckSource(dir, nil, t.Arch)
		switch {
		case err == nil:
			matching++
		case errors.Is(err, vcruntime.ErrWrongArch):
			p.warnf("The Visual C++ runtime files found in %s are not built for windows/%s, so they will not be copied for the %s runtime (it may not start on a PC without them). To get them, run the wizard from a PC of that type, or give a folder that holds the files for %s.", dir, t.Arch, t.Arch, t.Arch)
		default:
			p.errorf("%s, so the Visual C++ runtime files cannot be copied. Install the Microsoft Visual C++ Redistributable on this PC, or turn that option off.", errText(err))
			return
		}
	}
	if matching == 0 {
		p.vcruntime = false // nothing to copy, so no step either
	}
}

// volumeChecks warns about the file system of the destination and refuses
// models that cannot be stored on it.
func (a *app) volumeChecks(p *buildPlan, info drives.Info) {
	kind := classifyFS(info.FileSystem)
	if kind == fsUnknown {
		if strings.TrimSpace(info.FileSystem) == "" {
			p.warnf("The wizard could not find out the file system of the destination drive, so it cannot tell whether large models fit on it.")
		} else {
			p.warnf("The wizard does not recognise the file system of the destination drive (%s), so it cannot tell whether large models fit on it.", info.FileSystem)
		}
	}
	if kind == fsFAT {
		for _, m := range p.models {
			if !m.skip && m.size >= fat32Limit {
				p.errorf("The model %q is %s, but the destination drive is formatted as FAT32, which cannot hold a file of 4 GiB or more. Format the stick as exFAT or NTFS (this erases it), or choose a smaller model.", m.name, humanSize(m.size))
			}
		}
	}
	// Linux and macOS may refuse to run programs from these file systems.
	switch strings.ToLower(strings.TrimSpace(info.FileSystem)) {
	case "exfat", "ntfs", "fat", "fat12", "fat16", "fat32", "vfat", "msdos":
		for _, pt := range p.targets {
			if pt.t.OS != "windows" {
				p.warnf("Linux and macOS may refuse to run programs directly from a stick formatted as %s. If llm-run does not start there, copy the pack to the computer's own disk first. This is not verified.", info.FileSystem)
				break
			}
		}
	}
}

// targetWarnings words what to know about each chosen runtime.
func (a *app) targetWarnings(p *buildPlan, info drives.Info, destOK bool) {
	for _, pt := range p.targets {
		t := pt.t
		if !t.Verified() {
			p.warnf("The publisher of llama.cpp did not publish a SHA-256 checksum for every file of %q, so the wizard cannot check that download against the publisher.", t.Label)
		}
		if t.Backend == releases.BackendCUDA {
			p.warnf("%q needs an NVIDIA graphics card and an NVIDIA driver that matches this CUDA version on the PC where the stick is used.", t.Label)
		}
	}
	for _, s := range p.systems {
		if _, found := a.findLauncher(s); !found {
			p.warnf("The llm-run program for %s (%s) was not found next to the wizard, so it will not be copied to the pack. Copy it next to pack.json by hand, or build it with scripts/build.ps1.", s.os, s.arch)
		}
	}
}

// modelPageURL is the page of a repository on Hugging Face, where its license is.
func modelPageURL(repo string) string {
	return "https://huggingface.co/" + repo
}

// modelWarnings reminds the person to read every license.
func (a *app) modelWarnings(p *buildPlan) {
	for _, m := range p.models {
		switch {
		case m.kind == "file":
			p.warnf("Model %q is a local file, so the wizard cannot know its license. Read it before you share the stick.", m.name)
		case m.license == "":
			p.warnf("Model %q declares no license on its Hugging Face page. Without a license you may not be allowed to share it: read the model page (%s) before you share the stick.", m.label(), modelPageURL(m.repo))
		default:
			p.warnf("Model %q is under the license %q, as declared by its author. Read it before you share the stick: %s", m.label(), m.license, modelPageURL(m.repo))
		}
		if m.gated {
			p.warnf("Model %q is gated: its author asks you to accept terms that may limit sharing. Read them before you share the stick.", m.label())
		}
	}
}

// listSteps fills p.steps and the steps of the response, in the order the job
// runs them.
func (p *buildPlan) listSteps() {
	add := func(s stepSpec) { p.steps = append(p.steps, s) }
	add(stepSpec{kind: stepInit, title: "Create the pack folder"})
	for i, pt := range p.targets {
		s := stepSpec{kind: stepRuntime, idx: i, title: "Download and add the runtime: " + pt.t.Label}
		if pt.skip {
			s.title += " (already in the pack)"
		} else {
			s.bytes, _ = targetBytes(pt.t)
		}
		add(s)
	}
	if p.vcruntime {
		add(stepSpec{kind: stepVCRuntime, title: "Copy the Visual C++ runtime files from this PC"})
	}
	var modelBytes int64
	for i, m := range p.models {
		s := stepSpec{kind: stepModel, idx: i}
		switch {
		case m.skip:
			s.title = "Add the model " + m.label() + " (already in the pack)"
		case m.kind == "hf":
			s.title, s.bytes = "Download the model "+m.label(), m.size
			modelBytes += m.size
		default:
			s.title, s.bytes = "Copy the model "+m.name, m.size
			modelBytes += m.size
		}
		add(s)
	}
	add(stepSpec{kind: stepLaunchers, title: "Copy the llm-run programs"})
	add(stepSpec{kind: stepVerify, title: "Check the finished pack", bytes: modelBytes})
	for _, s := range p.steps {
		p.resp.Steps = append(p.resp.Steps, planStepJSON{Title: s.title, Bytes: s.bytes})
	}
}

// installedKey names a runtime slot of a pack in a.installed.
func installedKey(packPath string, t releases.Target) string {
	return ownKey(packPath) + "|" + t.OS + "/" + t.Arch + "/" + t.Backend
}

// installedHere reports whether this session added exactly this target, of
// this release, to the pack.
func (a *app) installedHere(packPath string, t releases.Target, tag string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.installed[installedKey(packPath, t)] == t.ID+"|"+tag
}

func (a *app) markInstalled(packPath string, t releases.Target, tag string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.installed[installedKey(packPath, t)] = t.ID + "|" + tag
}

// partialBytes returns how many bytes of a Hugging Face model an earlier,
// interrupted build already left in the pack's temporary folder. A build
// resumes that download, so those bytes need no new space.
func (a *app) partialBytes(packPath string, m plannedModel) int64 {
	if m.kind != "hf" {
		return 0
	}
	rev := a.hfOptions(m.repo, m.file).Revision
	if rev == "" {
		rev = hf.DefaultRevision
	}
	part := filepath.Join(packPath, "data", "tmp", hfWorkName(m.repo, rev, m.file), m.name+".part")
	fi, err := os.Lstat(part)
	if err != nil || !fi.Mode().IsRegular() {
		return 0
	}
	return min(fi.Size(), m.size)
}

// withoutWindowsARM removes the Windows ARM program from a list of systems.
func withoutWindowsARM(systems []system) []system {
	out := make([]system, 0, len(systems))
	for _, s := range systems {
		if s.os == "windows" && s.arch != "amd64" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// pathWithin reports whether p is folder or lies inside it (both slash paths).
func pathWithin(p, folder string) bool {
	return p == folder || strings.HasPrefix(p, folder+"/")
}

// withExistingMulti adds, for a pack that already holds a Linux or macOS runtime
// of one processor, that processor to the programs to copy when the plan adds the
// other one. Both are then in the pack together with the selector script, and an
// existing program is not replaced by the script alone.
func withExistingMulti(systems []system, m *manifest.Manifest) []system {
	for _, sel := range pickers {
		planned := map[string]bool{}
		for _, s := range systems {
			if s.os == sel.os {
				planned[s.arch] = true
			}
		}
		if len(planned) == 0 {
			continue
		}
		for _, rt := range m.Runtimes {
			if rt.OS == sel.os && !planned[rt.Arch] {
				planned[rt.Arch] = true
				systems = append(systems, system{sel.os, rt.Arch})
			}
		}
	}
	return systems
}
