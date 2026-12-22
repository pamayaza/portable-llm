package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pamayaza/portable-llm/src/internal/hf"
	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/pack"
)

// hfBaseURL is the Hugging Face host. Empty means the real one; tests point
// it at a local server so they never touch the network.
var hfBaseURL = ""

var (
	validOS       = []string{"windows", "linux", "macos"}
	validArch     = []string{"amd64", "arm64"}
	validBackends = []string{"cpu", "cuda", "vulkan"}
)

func oneOf(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func cmdInit(args []string, stdout io.Writer) error {
	set := flag.NewFlagSet("init", flag.ContinueOnError)
	pos, err := parseFlags(set, args)
	if err != nil {
		return err
	}
	dir, err := packDirArg("init", pos)
	if err != nil {
		return err
	}
	if err := pack.Init(dir); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "pack ready in %s (models/, licenses/, bin/, skills/, mods/, pack.json)\n", dir)
	return nil
}

func cmdAddModel(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	set := flag.NewFlagSet("add-model", flag.ContinueOnError)
	file := set.String("file", "", "path of the .gguf file")
	id := set.String("id", "", "model id (default: derived from the file name)")
	license := set.String("license", "", "path of the model license text")
	pos, err := parseFlags(set, args)
	if err != nil {
		return err
	}
	dir, err := packDirArg("add-model", pos)
	if err != nil {
		return err
	}
	if *file == "" {
		return usagef("add-model needs --file <path.gguf>")
	}
	prog := newProgress(stderr, "copying "+filepath.Base(*file))
	m, err := addModelCtx(ctx, pack.AddModelOptions{
		Root:        dir,
		Source:      *file,
		ID:          *id,
		LicenseFile: *license,
		Context:     ctx,
		Progress:    prog.update,
	})
	if err != nil {
		return err
	}
	printAddedModel(stdout, stderr, m)
	return nil
}

func printAddedModel(stdout, stderr io.Writer, m manifest.Model) {
	fmt.Fprintf(stdout, "added model %q: %s, %s, sha256 %s\n", m.ID, m.Path, humanSize(m.Size), shortHash(m.SHA256))
	if m.LicenseFile == "" {
		fmt.Fprintf(stderr, "warning: model %q has no license file: add one with --license so the pack can be distributed legally\n", m.ID)
	}
}

// requirePack fails with a helpful message when dir holds no pack.json.
func requirePack(dir string) error {
	if _, err := manifest.Load(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%q is not a pack folder (there is no %s in it): create it first with llm-pack init", dir, manifest.FileName)
		}
		return err
	}
	return nil
}

// abortCopy is the value addModelCtx panics with to stop a copy.
type abortCopy struct{ err error }

// addModelCtx runs pack.AddModel so that cancelling ctx stops the copy.
// pack.AddModel takes no context, so the progress callback (called after every
// chunk of the copy) aborts it by panicking with abortCopy, recovered here.
// The panic unwinds through AddModel's deferred Close calls, which release the
// files; AddModel's own cleanup only runs on a returned error, so the
// ".part" files this call left in models/ are removed here. Nothing else has
// been created at that point: the model is renamed into place and registered
// only after the last progress call.
func addModelCtx(ctx context.Context, opts pack.AddModelOptions) (m manifest.Model, err error) {
	if err := ctx.Err(); err != nil {
		return m, err
	}
	modelsDir := filepath.Join(opts.Root, "models")
	before := partFiles(modelsDir)
	inner := opts.Progress
	opts.Progress = func(done, total int64) {
		if done < total {
			if cerr := ctx.Err(); cerr != nil {
				panic(abortCopy{cerr})
			}
		}
		if inner != nil {
			inner(done, total)
		}
	}
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		ac, ok := r.(abortCopy)
		if !ok {
			panic(r)
		}
		for name := range partFiles(modelsDir) {
			if !before[name] {
				os.Remove(filepath.Join(modelsDir, name))
			}
		}
		m, err = manifest.Model{}, ac.err
	}()
	return pack.AddModel(opts)
}

// partFiles returns the names of the ".part" files in dir.
func partFiles(dir string) map[string]bool {
	out := map[string]bool{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".part") {
			out[e.Name()] = true
		}
	}
	return out
}

// keepFinishedDownload turns a finished download that could not be added to
// the pack (for example because the model id is taken) back into a ".part"
// file. The next run then asks the server for the bytes after the end of the
// file, finds nothing is missing, checks the hash and goes on without
// downloading the model again.
func keepFinishedDownload(dest string) {
	if fi, err := os.Lstat(dest); err == nil && fi.Mode().IsRegular() {
		os.Rename(dest, dest+".part")
	}
}

func cmdAddHF(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	set := flag.NewFlagSet("add-hf", flag.ContinueOnError)
	repo := set.String("repo", "", "Hugging Face repository, user/repo")
	file := set.String("file", "", "file inside the repository (.gguf)")
	revision := set.String("revision", hf.DefaultRevision, "branch, tag or commit")
	id := set.String("id", "", "model id (default: derived from the file name)")
	sha := set.String("sha256", "", "expected SHA-256 of the file")
	pos, err := parseFlags(set, args)
	if err != nil {
		return err
	}
	dir, err := packDirArg("add-hf", pos)
	if err != nil {
		return err
	}
	if *repo == "" || *file == "" {
		return usagef("add-hf needs --repo user/repo and --file <file.gguf>")
	}
	if err := requirePack(dir); err != nil {
		return err
	}

	opts := hf.Options{
		BaseURL:        hfBaseURL,
		Repo:           *repo,
		File:           *file,
		Revision:       *revision,
		Token:          hf.TokenFromEnv(), // the only source of the token
		ExpectedSHA256: *sha,
	}
	if err := checkHFFits(ctx, opts, dir); err != nil {
		return err
	}

	work, finish, err := hfWorkDir(dir, *repo, *revision, *file)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		finish(ok)
		if _, err := os.Stat(work); !ok && err == nil {
			fmt.Fprintf(stderr, "note: unfinished work was kept in %s so that running the same command again can resume the download; delete that folder to discard it\n", work)
		}
	}()

	// The license is small: fetch it first so a bad repo or token fails fast.
	licensePath := filepath.Join(work, "LICENSE")
	os.Remove(licensePath) // never reuse a license left by an earlier run
	haveLicense := true
	if lerr := hf.FetchLicense(ctx, opts, licensePath); lerr != nil {
		if !errors.Is(lerr, hf.ErrNoLicense) {
			return fmt.Errorf("fetching the license of %s: %w", *repo, lerr)
		}
		haveLicense = false
	}

	name := filepath.Base(filepath.FromSlash(*file))
	dest := filepath.Join(work, name)
	opts.Progress = newProgress(stderr, "downloading "+name).update
	wantSum, _, err := hf.Download(ctx, opts, dest)
	if err != nil {
		return err
	}

	// The download lies inside the pack, so AddModel renames it into models/
	// instead of copying it. Only a real copy (the rename was not possible)
	// shows progress: the first call of an adopted file is (size, size).
	copyProg := newProgress(stderr, "copying "+name)
	firstCall := true
	addOpts := pack.AddModelOptions{
		Root:        dir,
		Source:      dest,
		ID:          *id,
		Move:        true,
		KnownSHA256: wantSum,
		Context:     ctx,
		Progress: func(done, total int64) {
			if firstCall {
				firstCall = false
				if done >= total {
					return
				}
			}
			copyProg.update(done, total)
		},
	}
	if haveLicense {
		addOpts.LicenseFile = licensePath
	}
	m, err := addModelCtx(ctx, addOpts)
	if err != nil {
		keepFinishedDownload(dest)
		return err
	}
	ok = true // the model is registered: the download is no longer needed

	// Record where the model came from (AddModel registers local files).
	source := "hf:" + *repo + "/" + *file
	if mf, lerr := manifest.Load(dir); lerr == nil {
		for i := range mf.Models {
			if mf.Models[i].ID == m.ID {
				mf.Models[i].Source = source
				m.Source = source
			}
		}
		if serr := manifest.Save(dir, mf); serr != nil {
			fmt.Fprintf(stderr, "warning: the model was added but its source could not be recorded: %v\n", serr)
		}
	}

	printAddedModel(stdout, io.Discard, m)
	if !haveLicense {
		fmt.Fprintf(stderr, "warning: %s has no LICENSE, LICENSE.md or LICENSE.txt at its root, so model %q was added WITHOUT a license file: read the model card and add the license by hand before distributing the pack\n", *repo, m.ID)
	}
	return nil
}

// checkFits is pack.CheckFits. Tests replace it to simulate a FAT32 drive.
var checkFits = pack.CheckFits

// checkHFFits refuses, before the first byte is downloaded, a file that the
// pack's drive cannot hold (4 GiB or more on FAT32). The size is the one the
// repository listing announces. When the listing cannot be read or does not
// name the file, nothing is refused here: the download reports its own errors
// and AddModel repeats the check on the real size.
func checkHFFits(ctx context.Context, opts hf.Options, dir string) error {
	repo, err := hf.Inspect(ctx, opts)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return nil
	}
	for _, f := range repo.Files {
		if f.Path == opts.File {
			return checkFits(filepath.Join(dir, "models"), f.Size)
		}
	}
	return nil
}

func loadPack(cmd string, args []string) (string, *manifest.Manifest, error) {
	set := flag.NewFlagSet(cmd, flag.ContinueOnError)
	pos, err := parseFlags(set, args)
	if err != nil {
		return "", nil, err
	}
	dir, err := packDirArg(cmd, pos)
	if err != nil {
		return "", nil, err
	}
	m, err := manifest.Load(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil, fmt.Errorf("%q is not a pack folder (there is no %s in it)", dir, manifest.FileName)
		}
		return "", nil, err
	}
	return dir, m, nil
}

func cmdList(args []string, stdout io.Writer) error {
	dir, m, err := loadPack("list", args)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Pack: %s\n\n", dir)

	fmt.Fprintf(stdout, "Models (%d):\n", len(m.Models))
	if len(m.Models) == 0 {
		fmt.Fprintln(stdout, "  none yet: add one with add-model or add-hf")
	}
	for _, md := range m.Models {
		fmt.Fprintf(stdout, "  %-28s %10s  sha256 %s  %s\n", md.ID, humanSize(md.Size), shortHash(md.SHA256), md.Path)
	}

	fmt.Fprintf(stdout, "\nRuntimes (%d):\n", len(m.Runtimes))
	if len(m.Runtimes) == 0 {
		fmt.Fprintln(stdout, "  none yet: add one with add-runtime")
	}
	for _, rt := range m.Runtimes {
		ver := rt.Version
		if ver == "" {
			ver = "unknown version"
		}
		fmt.Fprintf(stdout, "  %-22s %-16s %s\n", rt.OS+"/"+rt.Arch+"/"+rt.Backend, ver, rt.Path)
	}

	for _, md := range m.Models {
		if md.LicenseFile == "" {
			fmt.Fprintf(stdout, "\nwarning: model %q has no license file\n", md.ID)
		} else if !fileExists(filepath.Join(dir, filepath.FromSlash(md.LicenseFile))) {
			fmt.Fprintf(stdout, "\nwarning: the license file %s of model %q is missing\n", md.LicenseFile, md.ID)
		}
	}
	return nil
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func cmdVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	dir, m, err := loadPack("verify", args)
	if err != nil {
		return err
	}
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	for _, md := range m.Models {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(dir, filepath.FromSlash(md.Path))
		info, err := os.Stat(path)
		switch {
		case err != nil:
			add("model %q: file %s is missing or unreadable (%v)", md.ID, md.Path, errText(err))
		case !info.Mode().IsRegular():
			add("model %q: %s is not a regular file", md.ID, md.Path)
		case info.Size() != md.Size:
			add("model %q: %s is %d bytes but pack.json says %d: the file is truncated or was replaced", md.ID, md.Path, info.Size(), md.Size)
		default:
			sum, herr := hashWithProgress(ctx, path, newProgress(stderr, "checking "+filepath.Base(path)), info.Size())
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if herr != nil {
				add("model %q: cannot read %s: %v", md.ID, md.Path, errText(herr))
			} else if sum != md.SHA256 {
				add("model %q: %s is corrupted: SHA-256 is %s but pack.json says %s", md.ID, md.Path, shortHash(sum), shortHash(md.SHA256))
			}
		}
		if md.LicenseFile != "" && !fileExists(filepath.Join(dir, filepath.FromSlash(md.LicenseFile))) {
			add("model %q: license file %s is missing", md.ID, md.LicenseFile)
		}
	}

	for _, rt := range m.Runtimes {
		name := rt.OS + "/" + rt.Arch + "/" + rt.Backend
		rtDir := filepath.Join(dir, filepath.FromSlash(rt.Path))
		entries, err := os.ReadDir(rtDir)
		if err != nil {
			add("runtime %s: folder %s is missing or unreadable (%v)", name, rt.Path, errText(err))
		} else {
			server := "llama-server"
			if rt.OS == "windows" {
				server += ".exe"
			}
			found := false
			for _, e := range entries {
				if strings.EqualFold(e.Name(), server) && !e.IsDir() {
					found = true
				}
			}
			if !found {
				add("runtime %s: %s was not found in %s", name, server, rt.Path)
			}
		}
		if rt.LicenseFile != "" && !fileExists(filepath.Join(dir, filepath.FromSlash(rt.LicenseFile))) {
			add("runtime %s: license file %s is missing", name, rt.LicenseFile)
		}
	}

	if len(problems) > 0 {
		fmt.Fprintf(stderr, "verify FAILED: %d problem(s) in %s\n", len(problems), dir)
		for _, p := range problems {
			fmt.Fprintf(stderr, "  - %s\n", p)
		}
		return &problemsError{count: len(problems)}
	}
	fmt.Fprintf(stdout, "OK: %d model(s) and %d runtime(s) verified in %s\n", len(m.Models), len(m.Runtimes), dir)
	return nil
}

// errText returns the innermost reason of an error without the file path,
// which the caller already shows.
func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func hashWithProgress(ctx context.Context, path string, p *progress, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var done int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			done += int64(n)
			p.update(done, size)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
