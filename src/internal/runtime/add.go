package runtime

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// LicenseDest is where Add stores the llama.cpp license inside a pack.
const LicenseDest = "licenses/llama.cpp-LICENSE.txt"

// maxLicenseBytes caps the size of a license text read into memory.
const maxLicenseBytes = 4 << 20

var (
	validOS       = map[string]bool{"windows": true, "linux": true, "macos": true}
	validArch     = map[string]bool{"amd64": true, "arm64": true}
	validBackends = map[string]bool{"cpu": true, "cuda": true, "vulkan": true}
	versionRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

	// saveManifest is a variable so tests can simulate a failing save.
	saveManifest = manifest.Save

	// moveDir is a variable so tests can simulate a failing folder move.
	moveDir = moveWithRetry
)

// AddOptions describes the llama.cpp build to add to a pack.
type AddOptions struct {
	// Root is the pack folder; it must already contain pack.json.
	Root string
	// ArchivePath is the official llama.cpp release archive for this system:
	// a .zip (Windows) or a .tar.gz / .tgz (Linux and macOS). The format is
	// detected from the content of the file, not from its name.
	ArchivePath string
	// ExtraArchives are extracted into the same folder after ArchivePath, for
	// example the separate CUDA runtime DLL zip. Each may be a .zip or a
	// .tar.gz, whatever the format of ArchivePath.
	ExtraArchives []string
	// OS is "windows", "linux" or "macos".
	OS string
	// Arch is "amd64" or "arm64".
	Arch string
	// Backend is "cpu", "cuda" or "vulkan".
	Backend string
	// Version is the llama.cpp release, for example "b12839" (optional).
	Version string
	// ExpectedSHA256 is the hex SHA-256 of ArchivePath (optional). When set, Add
	// refuses an archive that does not match.
	ExpectedSHA256 string
	// LicenseFile is a license text to use when the archive contains none (optional).
	LicenseFile string
	// Context cancels the call (optional; nil means no cancellation). It is
	// checked while the archives are verified and extracted and right before
	// the runtime is registered. On cancel the pack is left as it was found and
	// the returned error wraps the context's error.
	Context context.Context
}

// ctxErr returns the error of ctx, or nil when ctx is nil or still alive.
func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// ctxReader fails a read as soon as its context is done, so a long copy can
// be cancelled between chunks.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := ctxErr(c.ctx); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func isCtxErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// cancelErr describes a cancelled Add; it wraps the context's error.
func cancelErr(err error) error {
	return fmt.Errorf("adding the runtime was cancelled: %w", err)
}

// undoStack collects the steps that revert what Add has done so far.
type undoStack []func()

func (u *undoStack) push(f func()) { *u = append(*u, f) }

func (u undoStack) run() {
	for i := len(u) - 1; i >= 0; i-- {
		u[i]()
	}
}

// Add extracts the llama.cpp archive (and any extra archives, each a .zip or a
// .tar.gz) into bin/<os>/<backend>/ of the pack, stores the license in
// licenses/ and registers the runtime in pack.json, replacing an existing entry
// for the same os, arch and backend. The returned Runtime is the entry that was
// saved.
//
// Symbolic links inside a .tar.gz are written as regular copies of their
// target, because the drive of a portable pack is usually exFAT, which cannot
// store links.
//
// Add either completes fully or leaves the pack as it found it: the archives
// are first extracted into a temporary folder under data/, and the final folder
// is swapped in only once everything has been checked.
func Add(opts AddOptions) (rt manifest.Runtime, err error) {
	wantSHA, err := opts.check()
	if err != nil {
		return manifest.Runtime{}, err
	}
	if cerr := ctxErr(opts.Context); cerr != nil {
		return manifest.Runtime{}, cancelErr(cerr)
	}
	m, err := manifest.Load(opts.Root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return manifest.Runtime{}, fmt.Errorf("%q is not an initialised pack: pack.json was not found there; create the pack first", opts.Root)
		}
		return manifest.Runtime{}, err
	}

	// Open and verify every archive before touching the pack.
	paths := append([]string{opts.ArchivePath}, opts.ExtraArchives...)
	archives := make([]*archive, 0, len(paths))
	defer func() {
		for _, a := range archives {
			a.f.Close()
		}
	}()
	for i, p := range paths {
		sum := ""
		if i == 0 {
			sum = wantSHA
		}
		a, aerr := openArchive(opts.Context, p, sum)
		if aerr != nil {
			return manifest.Runtime{}, aerr
		}
		archives = append(archives, a)
	}

	relTarget := targetFolder(m, opts)
	target := filepath.Join(opts.Root, filepath.FromSlash(relTarget))
	replacing := false
	for _, r := range m.Runtimes {
		if r.OS != opts.OS || r.Backend != opts.Backend {
			continue
		}
		if r.Arch == opts.Arch {
			replacing = true
		} else if pathWithin(r.Path, relTarget) {
			return manifest.Runtime{}, fmt.Errorf("the pack already holds a %s/%s/%s runtime, and the folder %s can hold only one architecture; use a separate pack for %s", r.OS, r.Arch, r.Backend, relTarget, opts.Arch)
		}
	}
	targetExists := false
	if fi, lerr := os.Lstat(target); lerr == nil {
		if !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return manifest.Runtime{}, fmt.Errorf("%s exists but is not a plain folder; remove it first", relTarget)
		}
		targetExists = true
		if entries, _ := os.ReadDir(target); len(entries) > 0 && !replacing {
			return manifest.Runtime{}, fmt.Errorf("the folder %s already exists and is not part of a registered runtime; move it away or remove it, then try again", relTarget)
		}
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return manifest.Runtime{}, lerr
	}

	var undo undoStack
	var work string
	var restoreErr error // set when the replaced runtime could not be put back
	defer func() {
		if err != nil {
			undo.run()
			if restoreErr != nil {
				rt = manifest.Runtime{}
				err = fmt.Errorf("%w; ALSO the previous runtime could not be put back in %s (%v); your previous files are kept in %s, move them back by hand", err, relTarget, restoreErr, filepath.Join(work, "old"))
			}
		}
	}()

	// Stage everything under data/ first.
	if err = mkdirTracked(&undo, opts.Root, "data"); err != nil {
		return manifest.Runtime{}, err
	}
	work, err = os.MkdirTemp(filepath.Join(opts.Root, "data"), ".runtime-add-")
	if err != nil {
		return manifest.Runtime{}, fmt.Errorf("creating a temporary folder in the pack's data folder: %w", err)
	}
	undo.push(func() {
		// work/old may hold the only copy of the previous runtime: never
		// delete it when it could not be restored.
		if restoreErr == nil {
			os.RemoveAll(work)
		}
	})
	stage := filepath.Join(work, "new")
	if err = os.Mkdir(stage, 0o755); err != nil {
		return manifest.Runtime{}, err
	}
	var b budget
	for _, a := range archives {
		if err = extractArchive(opts.Context, a, filepath.Base(a.path), stage, &b); err != nil {
			if isCtxErr(err) {
				err = cancelErr(err)
			}
			return manifest.Runtime{}, err
		}
	}

	// Locate llama-server.
	serverName := "llama-server"
	if opts.OS == "windows" {
		serverName += ".exe"
	}
	serverPath, found, err := findFirst(stage, func(n string) bool { return strings.EqualFold(n, serverName) })
	if err != nil {
		return manifest.Runtime{}, err
	}
	if !found {
		// The Windows releases are zips, so a .tar.gz here is most likely a
		// Linux or macOS build added without saying so.
		if opts.OS == "windows" && archives[0].kind == kindTarGz {
			return manifest.Runtime{}, fmt.Errorf("%s was not found in the extracted files; the archive is a .tar.gz, the format of the Linux and macOS releases, but the target system is windows: pass --os linux or --os macos to match the archive, or use the Windows .zip release", serverName)
		}
		return manifest.Runtime{}, fmt.Errorf("%s was not found in the extracted files; make sure the archive is the llama.cpp release for %s (it must contain %s), and for CUDA also pass the extra DLL zip", serverName, opts.OS, serverName)
	}
	relDir, err := filepath.Rel(stage, filepath.Dir(serverPath))
	if err != nil {
		return manifest.Runtime{}, err
	}
	rtPath := relTarget
	if relDir != "." {
		rtPath = path.Join(relTarget, filepath.ToSlash(relDir))
	}

	// Find the license before changing anything.
	licenseText, err := findLicense(stage, opts.LicenseFile)
	if err != nil {
		return manifest.Runtime{}, err
	}

	if err = ctxErr(opts.Context); err != nil {
		return manifest.Runtime{}, cancelErr(err)
	}

	// Swap the staged folder into place.
	if err = mkdirTracked(&undo, opts.Root, path.Dir(relTarget)); err != nil {
		return manifest.Runtime{}, err
	}
	if targetExists {
		old := filepath.Join(work, "old")
		if err = moveDir(target, old); err != nil {
			return manifest.Runtime{}, fmt.Errorf("replacing %s failed: %w; close llama-server and anything using that folder, then try again", relTarget, err)
		}
		undo.push(func() {
			// A partly removed new tree would block the move back.
			if _, serr := os.Lstat(target); serr == nil {
				if rerr := os.RemoveAll(target); rerr != nil {
					restoreErr = rerr
					return
				}
			}
			if merr := moveDir(old, target); merr != nil {
				restoreErr = merr
			}
		})
	}
	if err = moveDir(stage, target); err != nil {
		return manifest.Runtime{}, fmt.Errorf("moving the extracted files to %s failed: %w", relTarget, err)
	}
	undo.push(func() { os.RemoveAll(target) })

	// License.
	if err = mkdirTracked(&undo, opts.Root, "licenses"); err != nil {
		return manifest.Runtime{}, err
	}
	licensePath := filepath.Join(opts.Root, filepath.FromSlash(LicenseDest))
	prev, rerr := os.ReadFile(licensePath)
	hadPrev := rerr == nil
	if err = writeFileAtomic(licensePath, licenseText); err != nil {
		return manifest.Runtime{}, fmt.Errorf("writing the license file: %w", err)
	}
	undo.push(func() {
		if hadPrev {
			writeFileAtomic(licensePath, prev)
		} else {
			os.Remove(licensePath)
		}
	})

	// Last chance to cancel: after this the runtime is registered.
	if err = ctxErr(opts.Context); err != nil {
		return manifest.Runtime{}, cancelErr(err)
	}

	// Register in the manifest.
	rt = manifest.Runtime{
		OS:          opts.OS,
		Arch:        opts.Arch,
		Backend:     opts.Backend,
		Path:        rtPath,
		Version:     opts.Version,
		LicenseFile: LicenseDest,
	}
	replaced := false
	for i := range m.Runtimes {
		if m.Runtimes[i].OS == rt.OS && m.Runtimes[i].Arch == rt.Arch && m.Runtimes[i].Backend == rt.Backend {
			m.Runtimes[i] = rt
			replaced = true
		}
	}
	if !replaced {
		m.Runtimes = append(m.Runtimes, rt)
	}
	if err = saveManifest(opts.Root, m); err != nil {
		return manifest.Runtime{}, fmt.Errorf("saving pack.json: %w", err)
	}

	// Success: drop the temporary folder (and the replaced runtime inside it).
	os.RemoveAll(work)
	return rt, nil
}

// check validates the options and returns the normalised expected SHA-256.
func (o AddOptions) check() (string, error) {
	if strings.TrimSpace(o.Root) == "" {
		return "", errors.New("the pack folder is empty; pass the folder that contains pack.json")
	}
	if fi, err := os.Stat(o.Root); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("the pack folder %q does not exist or is not a folder", o.Root)
	}
	if o.ArchivePath == "" {
		return "", errors.New("no llama.cpp archive given; download the release (.zip for Windows, .tar.gz for Linux and macOS) from https://github.com/ggml-org/llama.cpp/releases and pass its path")
	}
	for _, a := range o.ExtraArchives {
		if a == "" {
			return "", errors.New("an extra archive path is empty")
		}
	}
	if !validOS[o.OS] {
		return "", fmt.Errorf("os %q must be windows, linux or macos", o.OS)
	}
	if !validArch[o.Arch] {
		return "", fmt.Errorf("arch %q must be amd64 or arm64", o.Arch)
	}
	if !validBackends[o.Backend] {
		return "", fmt.Errorf("backend %q must be cpu, cuda or vulkan", o.Backend)
	}
	if o.Version != "" && !versionRe.MatchString(o.Version) {
		return "", fmt.Errorf("version %q must be short and use only letters, digits, '.', '_', '+' or '-' (for example b12839)", o.Version)
	}
	return normalizeSHA(o.ExpectedSHA256)
}

// archiveKind is the format of an archive, detected from its content.
type archiveKind int

const (
	kindZip archiveKind = iota + 1
	kindTarGz
)

type archive struct {
	path string
	f    *os.File
	kind archiveKind
	zr   *zip.Reader // set for kindZip only
}

// detectKind recognises an archive by its first bytes: a zip starts with
// "PK\x03\x04" (or "PK\x05\x06" when it is empty), a gzip file with 0x1F 0x8B.
// The file name is deliberately ignored.
func detectKind(head []byte) (archiveKind, bool) {
	switch {
	case len(head) >= 4 && head[0] == 0x50 && head[1] == 0x4B &&
		((head[2] == 0x03 && head[3] == 0x04) || (head[2] == 0x05 && head[3] == 0x06)):
		return kindZip, true
	case len(head) >= 2 && head[0] == 0x1F && head[1] == 0x8B:
		return kindTarGz, true
	}
	return 0, false
}

// openArchive opens a .zip or .tar.gz archive, optionally verifying its SHA-256
// on the same open handle that is later read, so the file cannot change in
// between.
func openArchive(ctx context.Context, p, wantSHA string) (*archive, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("cannot open the archive %q: %w", p, err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%q is not a regular file", p)
	}
	if wantSHA != "" {
		h := sha256.New()
		if _, err := io.Copy(h, ctxReader{ctx, f}); err != nil {
			f.Close()
			if isCtxErr(err) {
				return nil, cancelErr(err)
			}
			return nil, fmt.Errorf("reading %q: %w", p, err)
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
			f.Close()
			return nil, fmt.Errorf("SHA-256 mismatch for %s: expected %s but the file has %s; the download is corrupt or not the file you expected, download it again", filepath.Base(p), wantSHA, got)
		}
	}
	var head [4]byte
	n, _ := f.ReadAt(head[:], 0) // a short file is detected below
	if n == 0 {
		f.Close()
		return nil, fmt.Errorf("the archive %q is empty", p)
	}
	kind, ok := detectKind(head[:n])
	if !ok {
		f.Close()
		return nil, fmt.Errorf("%q is not a supported archive: only .zip and .tar.gz (or .tgz) files are accepted, whatever their name; download the official llama.cpp release for your system", p)
	}
	a := &archive{path: p, f: f, kind: kind}
	switch kind {
	case kindZip:
		zr, err := zip.NewReader(f, fi.Size())
		if err != nil && !(errors.Is(err, zip.ErrInsecurePath) && zr != nil) {
			f.Close()
			return nil, fmt.Errorf("%q is not a valid zip file: %w", p, err)
		}
		a.zr = zr
	case kindTarGz:
		// Check the gzip header now so that a broken file fails before the
		// pack is touched; the stream is read again from the start later.
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			f.Close()
			return nil, fmt.Errorf("reading %q: %w", p, err)
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("%q is not a valid .tar.gz file: %w", p, err)
		}
		gz.Close()
	}
	return a, nil
}

// findFirst searches root breadth-first and returns the shallowest regular
// file whose name satisfies match.
func findFirst(root string, match func(name string) bool) (string, bool, error) {
	queue := []string{root}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		entries, err := os.ReadDir(dir)
		if err != nil {
			return "", false, err
		}
		var subdirs []string
		for _, e := range entries {
			switch {
			case e.IsDir():
				subdirs = append(subdirs, filepath.Join(dir, e.Name()))
			case e.Type().IsRegular() && match(e.Name()):
				return filepath.Join(dir, e.Name()), true, nil
			}
		}
		queue = append(queue, subdirs...)
	}
	return "", false, nil
}

// findLicense returns the license text: the archive's own LICENSE if there is one,
// otherwise the file at fallback.
func findLicense(stage, fallback string) ([]byte, error) {
	p, found, err := findFirst(stage, func(n string) bool {
		switch strings.ToLower(n) {
		case "license", "license.txt", "license.md":
			return true
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	if !found {
		if fallback == "" {
			return nil, errors.New("the archive contains no LICENSE file; pass the llama.cpp license text with LicenseFile (copy LICENSE from https://github.com/ggml-org/llama.cpp), because a pack that redistributes llama.cpp must carry its license")
		}
		p = fallback
	}
	return readSmallFile(p)
}

func readSmallFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("cannot read the license file %q: %w", p, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the license %q is not a regular file", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxLicenseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read the license file %q: %w", p, err)
	}
	if len(data) > maxLicenseBytes {
		return nil, fmt.Errorf("the license file %q is larger than %d bytes; this does not look like a license text", p, maxLicenseBytes)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("the license file %q is empty", p)
	}
	return data, nil
}

// mkdirTracked creates the folder rel (slash-separated, relative to root),
// refusing symbolic links, and registers undo steps for every folder it creates.
func mkdirTracked(u *undoStack, root, rel string) error {
	cur := root
	for _, el := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, el)
		dir := cur
		fi, err := os.Lstat(dir)
		switch {
		case err == nil:
			if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !fi.IsDir() {
				return fmt.Errorf("%q must be a plain folder inside the pack, but it is not", dir)
			}
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Mkdir(dir, 0o755); err != nil {
				return fmt.Errorf("creating folder %q: %w", dir, err)
			}
			u.push(func() { os.Remove(dir) }) // only removes it if empty
		default:
			return err
		}
	}
	return nil
}

// writeFileAtomic writes data to a temporary file next to p and renames it.
func writeFileAtomic(p string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, p); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// moveWithRetry renames from to to. On Windows an antivirus scanner may hold a
// freshly written file for a moment, so a few retries are made.
func moveWithRetry(from, to string) error {
	var err error
	for i := 0; i < 4; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// targetFolder is the folder, relative to the pack root, the runtime goes in.
// A runtime already registered for the same system, architecture and backend
// keeps the folder it was added to, so that replacing it never moves it and a
// pack made before architectures had their own folders stays as it is. A new
// runtime gets manifest.RuntimeFolder.
func targetFolder(m *manifest.Manifest, opts AddOptions) string {
	for _, r := range m.Runtimes {
		if r.OS != opts.OS || r.Arch != opts.Arch || r.Backend != opts.Backend {
			continue
		}
		if parts := strings.SplitN(r.Path, "/", 4); len(parts) >= 3 && parts[0] == "bin" {
			return path.Join(parts[0], parts[1], parts[2])
		}
	}
	return manifest.RuntimeFolder(opts.OS, opts.Arch, opts.Backend)
}

// pathWithin reports whether p is folder or lies inside it (both slash paths).
func pathWithin(p, folder string) bool {
	return p == folder || strings.HasPrefix(p, folder+"/")
}
