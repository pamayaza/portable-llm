package vcruntime

import (
	"bytes"
	"debug/pe"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// NoticeDest is where Add stores the notice about the copied DLLs inside a pack.
const NoticeDest = "licenses/vcruntime-NOTICE.txt"

const (
	// minDLLBytes and maxDLLBytes bound the size of a file accepted as one of
	// the runtime DLLs. The real ones are a few hundred KiB to about 1 MiB; a
	// smaller or much larger file is a stub, a wrong file or a corrupt copy.
	minDLLBytes = 10 << 10
	maxDLLBytes = 8 << 20
)

// RequiredDLLs are the Visual C++ runtime libraries the official llama.cpp
// Windows x64 programs import. Use RequiredFor to get the list of an architecture.
var RequiredDLLs = []string{"vcruntime140.dll", "vcruntime140_1.dll", "msvcp140.dll"}

// requiredArm64 is the list for windows/arm64: the official llama.cpp arm64
// programs did not use vcruntime140_1.dll in the measured build (llama.cpp
// b13046 win-cpu-arm64, on a real Windows 11 ARM64 machine), so it is neither
// required nor copied. This is not claimed as a general fact.
var requiredArm64 = []string{"vcruntime140.dll", "msvcp140.dll"}

// RequiredFor returns the Visual C++ libraries that a windows runtime of the
// given architecture needs. The result must not be modified.
func RequiredFor(arch string) []string {
	if arch == "arm64" {
		return requiredArm64
	}
	return RequiredDLLs
}

// ErrWrongArch is wrapped by the errors about a DLL built for another
// processor type than the runtime it is meant for.
var ErrWrongArch = errors.New("the Visual C++ file is built for another processor type")

// machineOf maps an architecture to its PE machine type.
var machineOf = map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}

func machineName(m uint16) string {
	for a, v := range machineOf {
		if v == m {
			return a
		}
	}
	return fmt.Sprintf("machine type 0x%04X", m)
}

var (
	validArch     = map[string]bool{"amd64": true, "arm64": true}
	validBackends = map[string]bool{"cpu": true, "cuda": true, "vulkan": true}

	// renameFile is a variable so tests can simulate a failing rename.
	renameFile = os.Rename
)

const noticeText = `Microsoft Visual C++ runtime libraries

The files vcruntime140.dll, msvcp140.dll and (for x64 runtimes only)
vcruntime140_1.dll stored next to the llama.cpp programs in this pack are
Microsoft Visual C++ runtime libraries. They were copied from the
machine that built this pack, so that the llama.cpp programs can start on PCs
that do not have them installed.

These files belong to Microsoft and remain under Microsoft's own license
terms. Whoever shares this pack is responsible for checking that Microsoft's
redistribution terms for these files allow it.
`

// Options describes where to copy the DLLs to and from.
type Options struct {
	// Root is the pack folder; it must already contain pack.json.
	Root string
	// Backend is "cpu" (default), "cuda" or "vulkan".
	Backend string
	// Arch is "amd64" (default) or "arm64".
	Arch string
	// From is the folder to copy the DLLs from. Empty means the Windows
	// system folder, as given by SystemDir.
	From string
	// SystemDir returns the Windows system folder. The default reads the
	// SystemRoot environment variable and returns <SystemRoot>\System32.
	SystemDir func() string
}

// Result says what Add did.
type Result struct {
	// Folder is the runtime folder the DLLs went to, relative to Root.
	Folder string
	// Copied lists the DLLs written now.
	Copied []string
	// Kept lists the DLLs that were already there with identical content.
	Kept []string
}

// errNoSystemRoot is reported by the default SystemDir when SystemRoot is unset.
var errNoSystemRoot = errors.New("the SystemRoot environment variable is not set, so the Windows system folder cannot be found; run this on Windows, or pass --from with a folder that holds the Visual C++ runtime files (" + strings.Join(RequiredDLLs, ", ") + ")")

// CheckSource checks that dir holds every Visual C++ file a windows runtime of
// the given architecture needs, and that each one is built for that
// architecture. An error about another processor type wraps ErrWrongArch.
// An empty dir means the Windows system folder of this PC (systemDir, or the
// default when nil).
func CheckSource(dir string, systemDir func() string, arch string) error {
	o := Options{From: dir, SystemDir: systemDir}
	src, fromSystem, err := o.sourceDir()
	if err != nil {
		return err
	}
	for _, name := range RequiredFor(arch) {
		if _, err := readSource(src, name, fromSystem, arch); err != nil {
			return err
		}
	}
	return nil
}

// Add copies the Visual C++ runtime DLLs (RequiredFor the architecture) into the
// folder of the pack's windows/<arch>/<backend> runtime, next to llama-server.exe, and writes
// licenses/vcruntime-NOTICE.txt. The manifest does not change.
//
// Add checks every source file before it writes anything, and writes each file
// through a temporary name followed by a rename. If a step fails, the files
// this call created are removed and the files it replaced are put back.
func Add(opts Options) (res Result, err error) {
	root := opts.Root
	if strings.TrimSpace(root) == "" {
		return Result{}, errors.New("the pack folder is empty; pass the folder that contains pack.json")
	}
	if fi, serr := os.Stat(root); serr != nil || !fi.IsDir() {
		return Result{}, fmt.Errorf("the pack folder %q does not exist or is not a folder", root)
	}
	backend, arch := opts.Backend, opts.Arch
	if backend == "" {
		backend = "cpu"
	}
	if arch == "" {
		arch = "amd64"
	}
	if !validBackends[backend] {
		return Result{}, fmt.Errorf("backend %q must be cpu, cuda or vulkan", backend)
	}
	if !validArch[arch] {
		return Result{}, fmt.Errorf("arch %q must be amd64 or arm64", arch)
	}

	m, err := manifest.Load(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Result{}, fmt.Errorf("%q is not an initialised pack: pack.json was not found there; create the pack first", root)
		}
		return Result{}, err
	}
	rt, ok := m.FindRuntime("windows", arch, backend)
	if !ok {
		return Result{}, fmt.Errorf("the pack has no windows/%s/%s runtime yet; run add-runtime for windows/%s/%s first, then add the Visual C++ runtime", arch, backend, arch, backend)
	}
	targetDir, err := resolveFolder(root, rt.Path)
	if err != nil {
		return Result{}, err
	}

	// Read and check every source file before writing anything.
	srcDir, fromSystem, err := opts.sourceDir()
	if err != nil {
		return Result{}, err
	}
	required := RequiredFor(arch)
	steps := make([]step, 0, len(required))
	for _, name := range required {
		data, rerr := readSource(srcDir, name, fromSystem, arch)
		if rerr != nil {
			return Result{}, rerr
		}
		st := step{name: name, dest: filepath.Join(targetDir, name), data: data}
		prev, exists, perr := readExisting(st.dest, rt.Path+"/"+name)
		if perr != nil {
			return Result{}, perr
		}
		st.prev, st.hadPrev = prev, exists
		steps = append(steps, st)
	}

	// Check the licenses folder and the notice before writing anything too.
	licDir := filepath.Join(root, "licenses")
	licExists := false
	if fi, lerr := os.Lstat(licDir); lerr == nil {
		if !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return Result{}, errors.New("licenses must be a plain folder inside the pack, but it is not; remove or rename it, then try again")
		}
		licExists = true
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return Result{}, lerr
	}
	noticePath := filepath.Join(root, filepath.FromSlash(NoticeDest))
	noticePrev, noticeHad, err := readExisting(noticePath, NoticeDest)
	if err != nil {
		return Result{}, err
	}

	var undo undoStack
	defer func() {
		if err != nil {
			if failed := undo.run(); len(failed) > 0 {
				err = fmt.Errorf("%w; ALSO these changes could not be undone, check them by hand: %s", err, strings.Join(failed, ", "))
			}
		}
	}()

	for _, st := range steps {
		if st.hadPrev && bytes.Equal(st.prev, st.data) {
			res.Kept = append(res.Kept, st.name)
			continue
		}
		if err = writeAtomic(st.dest, st.data); err != nil {
			return Result{}, fmt.Errorf("copying %s into %s failed: %w; close llama-server and anything else using that folder, then try again", st.name, rt.Path, err)
		}
		undo.push(st.dest, func() error {
			if st.hadPrev {
				return writeAtomic(st.dest, st.prev)
			}
			return os.Remove(st.dest)
		})
		res.Copied = append(res.Copied, st.name)
	}

	if !licExists {
		if err = os.Mkdir(licDir, 0o755); err != nil {
			return Result{}, fmt.Errorf("creating folder %q: %w", licDir, err)
		}
		undo.push("licenses", func() error { return os.Remove(licDir) }) // only removes it if empty
	}
	if !noticeHad || !bytes.Equal(noticePrev, []byte(noticeText)) {
		if err = writeAtomic(noticePath, []byte(noticeText)); err != nil {
			return Result{}, fmt.Errorf("writing %s: %w", NoticeDest, err)
		}
		undo.push(NoticeDest, func() error {
			if noticeHad {
				return writeAtomic(noticePath, noticePrev)
			}
			return os.Remove(noticePath)
		})
	}

	res.Folder = rt.Path
	return res, nil
}

// step is one DLL to put in the runtime folder.
type step struct {
	name    string
	dest    string
	data    []byte // the new content
	prev    []byte // the content already at dest, when hadPrev
	hadPrev bool
}

// undoStack collects the steps that revert what Add has done so far.
type undoStack struct {
	names []string
	funcs []func() error
}

func (u *undoStack) push(name string, f func() error) {
	u.names = append(u.names, name)
	u.funcs = append(u.funcs, f)
}

// run reverts everything, newest first, and returns the names of the steps
// that failed.
func (u *undoStack) run() []string {
	var failed []string
	for i := len(u.funcs) - 1; i >= 0; i-- {
		if err := u.funcs[i](); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = append(failed, u.names[i])
		}
	}
	return failed
}

// sourceDir returns the folder to copy from and whether it is the system folder.
func (o Options) sourceDir() (dir string, fromSystem bool, err error) {
	if o.From != "" {
		dir = o.From
	} else {
		fromSystem = true
		sys := o.SystemDir
		if sys == nil {
			sys = defaultSystemDir
		}
		dir = sys()
		if dir == "" {
			return "", true, errNoSystemRoot
		}
	}
	if fi, serr := os.Stat(dir); serr != nil || !fi.IsDir() {
		return "", fromSystem, fmt.Errorf("the folder \"%s\" to copy the Visual C++ runtime from does not exist or is not a folder%s", dir, sourceHint(fromSystem))
	}
	return dir, fromSystem, nil
}

// defaultSystemDir returns <SystemRoot>\System32, or "" when SystemRoot is unset.
func defaultSystemDir() string {
	sr := os.Getenv("SystemRoot")
	if sr == "" {
		return ""
	}
	return filepath.Join(sr, "System32")
}

func sourceHint(fromSystem bool) string {
	if fromSystem {
		return "; install the Microsoft Visual C++ Redistributable on THIS PC, or pass --from with a folder that holds " + strings.Join(RequiredDLLs, ", ")
	}
	return ""
}

// resolveFolder turns the runtime path from the manifest into a folder inside
// root, refusing anything that escapes root or goes through a symbolic link or
// junction.
func resolveFolder(root, rel string) (string, error) {
	if err := manifest.ValidRelPath(rel); err != nil {
		return "", fmt.Errorf("the runtime folder in pack.json is not safe: %w", err)
	}
	cur := root
	for _, el := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, el)
		fi, err := os.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", fmt.Errorf("the runtime folder %s listed in pack.json does not exist; run add-runtime again", rel)
		case err != nil:
			return "", err
		case !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0:
			return "", fmt.Errorf("%q must be a plain folder inside the pack, but it is not (a link or a file); remove it and run add-runtime again", cur)
		}
	}
	back, err := filepath.Rel(root, cur)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("the runtime folder %s would be outside the pack", rel)
	}
	return cur, nil
}

// readSource reads one DLL from dir and checks it looks like a real one.
func readSource(dir, name string, fromSystem bool, arch string) ([]byte, error) {
	p := filepath.Join(dir, name)
	hint := sourceHint(fromSystem)
	li, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s was not found in \"%s\"%s", name, dir, hint)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot look at %s in \"%s\": %w", name, dir, err)
	}
	if !li.Mode().IsRegular() {
		return nil, fmt.Errorf("%s in \"%s\" is not a regular file (it is a folder or a link)%s", name, dir, hint)
	}
	if err := checkSize(name, dir, li.Size(), hint); err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s in \"%s\": %w", name, dir, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(li, fi) {
		return nil, fmt.Errorf("%s in \"%s\" changed while it was being read; try again", name, dir)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDLLBytes+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read %s in \"%s\": %w", name, dir, err)
	}
	if err := checkSize(name, dir, int64(len(data)), hint); err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(data, []byte("MZ")) {
		return nil, fmt.Errorf("%s in \"%s\" is not a Windows program file (it does not start with MZ)%s", name, dir, hint)
	}
	f2, perr := pe.NewFile(bytes.NewReader(data))
	if perr != nil {
		return nil, fmt.Errorf("%s in \"%s\" is not a valid Windows program file (%v)%s", name, dir, perr, hint)
	}
	if want := machineOf[arch]; f2.Machine != want {
		extra := "; pass --from with a folder that holds " + strings.Join(RequiredFor(arch), ", ") + " built for " + arch
		if fromSystem {
			extra = "; the Windows system folder of THIS PC holds files for another processor type, so pass --from with a folder that holds " + strings.Join(RequiredFor(arch), ", ") + " built for " + arch
		}
		return nil, fmt.Errorf("%s is for %s but the runtime is windows/%s (in \"%s\")%s: %w", name, machineName(f2.Machine), arch, dir, extra, ErrWrongArch)
	}
	return data, nil
}

func checkSize(name, dir string, size int64, hint string) error {
	switch {
	case size < minDLLBytes:
		return fmt.Errorf("%s in \"%s\" is only %d bytes, too small to be the real library (at least %d expected)%s", name, dir, size, minDLLBytes, hint)
	case size > maxDLLBytes:
		return fmt.Errorf("%s in \"%s\" is larger than %d bytes, too big to be the real library%s", name, dir, maxDLLBytes, hint)
	}
	return nil
}

// readExisting reads the file at p when there is one. A missing file is not an
// error; a folder, a link or a very large file is, because Add must not
// replace something it does not understand. rel is only used in messages.
func readExisting(p, rel string) (data []byte, exists bool, err error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s already exists in the pack but is not a regular file; remove it first", rel)
	}
	if fi.Size() > maxDLLBytes {
		return nil, false, fmt.Errorf("%s already exists in the pack and is larger than %d bytes; remove it first if you want it replaced", rel, maxDLLBytes)
	}
	data, err = os.ReadFile(p)
	if err != nil {
		return nil, false, fmt.Errorf("cannot read the existing %s: %w", rel, err)
	}
	return data, true, nil
}

// writeAtomic writes data to a temporary file next to p and renames it over p.
func writeAtomic(p string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-vcruntime-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := renameFile(name, p); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
