package pack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

const (
	copyBufferSize = 1 << 20  // 1 MiB
	maxLicenseSize = 10 << 20 // license texts are small; refuse anything bigger
)

var (
	// fsTypeOf returns the file system type of the volume holding a folder
	// ("NTFS", "exFAT", "FAT32", ...), or "" when unknown. Tests replace it.
	fsTypeOf = detectFSType

	// maxFAT32FileSize is the largest file a FAT or FAT32 volume can hold
	// (4 GiB minus one byte). Tests lower it to exercise the guard.
	maxFAT32FileSize int64 = 4294967295

	// renameFile moves a file; AddModel uses it to adopt and to restore the
	// source model. Tests replace it to simulate a rename that fails.
	renameFile = os.Rename

	// hashInput wraps every stream that is hashed on its own (the re-read of a
	// copy and the comparison with an existing file). Tests replace it to
	// cancel in the middle of a hash.
	hashInput = func(r io.Reader) io.Reader { return r }

	idRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	sha256Re    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	idInvalidRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

// AddModelOptions says which local .gguf file to add to which pack.
type AddModelOptions struct {
	// Root is the pack folder; it must have been created with Init.
	Root string
	// Source is the path of the local .gguf file to copy (or, with Move, to
	// adopt) into the pack.
	Source string
	// ID is the model id in pack.json. When empty it is derived from the file name.
	ID string
	// LicenseFile is an optional license text to copy into licenses/.
	LicenseFile string
	// Progress, when not nil, is called while copying with the bytes copied so
	// far and the total size. done only grows and the last call has done == total.
	// When the file is adopted by a rename it is called once with (size, size).
	Progress func(done, total int64)
	// Move adopts Source instead of copying it: the file is renamed into
	// models/ and is not read again, so a big download needs no extra disk
	// space or time. The fast path needs Source on the same drive as the pack;
	// when the rename is not possible AddModel falls back to a verified copy
	// and removes Source once the model is registered. Source is never removed
	// unless the model was registered successfully, and a model that was
	// renamed is moved back to Source if a later step fails.
	Move bool
	// KnownSHA256 is the lowercase hex SHA-256 of Source. It is required when
	// Move is true (the file is trusted, not re-hashed) and ignored otherwise.
	KnownSHA256 string
	// Context, when not nil, cancels the add: it is checked before anything is
	// touched, between the chunks of every copy and hash, and once more right
	// before the model is registered in pack.json. A cancel is cleaned up like any other failure
	// and the error wraps the context's error. Nil means no cancellation.
	Context context.Context
	// Origin is stored as the model's source in pack.json, for example
	// "hf:user/repo/file.gguf". When empty it is "local".
	Origin string
}

// ctxErr returns the error of ctx when it is done, and nil when ctx is nil.
func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("adding the model was cancelled: %w", err)
	}
	return nil
}

// AddModel copies a local .gguf file into root/models, verifies the copy (size
// and SHA-256 read back from the destination), and registers it in pack.json.
// It returns the manifest entry it added.
//
// On any failure the files it created are removed, so the pack is left as it
// was. A model file that already exists in models/ is only reused when its
// content is identical to Source; otherwise AddModel refuses to touch it.
//
// With opts.Move the file is adopted instead of copied (see AddModelOptions).
// If removing Source fails after a successful add, the model stays registered
// and the leftover file is simply left where it is.
func AddModel(opts AddModelOptions) (model manifest.Model, err error) {
	if err = ctxErr(opts.Context); err != nil {
		return model, err
	}
	if opts.Root == "" {
		return model, errors.New("pack folder is required")
	}
	if opts.Source == "" {
		return model, errors.New("source model file is required")
	}
	if opts.Move && !sha256Re.MatchString(opts.KnownSHA256) {
		return model, errors.New("moving a model needs its SHA-256 as 64 lowercase hex characters (KnownSHA256): compute it first, or copy the file instead of moving it")
	}
	m, err := manifest.Load(opts.Root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return model, fmt.Errorf("%q is not a pack folder (there is no %s in it): create it first with the init command", opts.Root, manifest.FileName)
		}
		return model, err
	}

	if !strings.HasSuffix(strings.ToLower(opts.Source), ".gguf") {
		return model, fmt.Errorf("source %q is not a .gguf file: only GGUF models can be added", opts.Source)
	}
	var src *os.File
	var info os.FileInfo
	if opts.Move {
		// Lstat, not Open: nothing may hold the file open while it is renamed,
		// and a link would be renamed itself instead of the model it points to.
		info, err = os.Lstat(opts.Source)
		if err != nil {
			return model, fmt.Errorf("cannot open the source model: %w", err)
		}
	} else {
		src, err = os.Open(opts.Source)
		if err != nil {
			return model, fmt.Errorf("cannot open the source model: %w", err)
		}
		defer src.Close()
		info, err = src.Stat()
		if err != nil {
			return model, fmt.Errorf("cannot read the source model: %w", err)
		}
	}
	if !info.Mode().IsRegular() {
		return model, fmt.Errorf("source %q is not a regular file", opts.Source)
	}
	size := info.Size()
	if size == 0 {
		return model, fmt.Errorf("source %q is empty (0 bytes): the download or export probably failed", opts.Source)
	}

	name := filepath.Base(opts.Source)
	id := opts.ID
	if id == "" {
		id = deriveID(name)
		if id == "" {
			return model, fmt.Errorf("cannot derive a model id from the file name %q: pass an explicit id", name)
		}
	}
	if !idRe.MatchString(id) {
		return model, fmt.Errorf("model id %q must start with a letter or digit and use only letters, digits, '.', '_' or '-'", id)
	}
	if _, dup := m.FindModel(id); dup {
		return model, fmt.Errorf("the pack already has a model with id %q: choose another id", id)
	}

	modelRel := "models/" + name
	if err := manifest.ValidRelPath(modelRel); err != nil {
		return model, fmt.Errorf("the file name %q cannot be stored in a pack (%v): rename the file and try again", name, err)
	}
	for _, md := range m.Models {
		if strings.EqualFold(md.Path, modelRel) {
			return model, fmt.Errorf("the pack already contains a model file named %q (model id %q): rename the source file", name, md.ID)
		}
	}

	modelsDir := filepath.Join(opts.Root, "models")
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		return model, fmt.Errorf("cannot create folder %q: %w", modelsDir, err)
	}
	if size > maxFAT32FileSize && isFAT(fsTypeOf(modelsDir)) {
		return model, fmt.Errorf("the model is %d bytes, but the pack folder is on a FAT32 drive, which cannot hold files of 4 GiB or more: format the USB stick as exFAT or NTFS and try again", size)
	}

	destPath := filepath.Join(modelsDir, name)

	// Files created by this call are removed again if anything below fails; a
	// model adopted by rename is moved back to Source instead, never deleted.
	var created []string
	moved := false
	defer func() {
		if err == nil {
			return
		}
		for _, p := range created {
			os.Remove(p)
		}
		if moved {
			if backErr := restoreSource(destPath, opts.Source); backErr != nil {
				err = fmt.Errorf("%w; the model file could NOT be moved back to %q (%v) and is now at %q: keep it there or move it back by hand", err, opts.Source, backErr, destPath)
			}
		}
	}()

	var sum string
	removeSource := false // Move only: Source is removed after full success
	existing, statErr := os.Lstat(destPath)
	switch {
	case statErr == nil && opts.Move:
		sum, err = adoptExistingKnown(opts.Context, opts.KnownSHA256, size, destPath, existing, opts.Progress)
		if err != nil {
			return model, err
		}
		// Never delete Source when it already is the file inside the pack.
		removeSource = !os.SameFile(info, existing)
	case statErr == nil:
		sum, err = adoptExisting(opts.Context, src, size, destPath, existing, opts.Progress)
		if err != nil {
			return model, err
		}
	case !errors.Is(statErr, fs.ErrNotExist):
		return model, fmt.Errorf("cannot check %q: %w", destPath, statErr)
	default:
		if opts.Move && renameFile(opts.Source, destPath) == nil {
			moved = true
			sum = opts.KnownSHA256
			if opts.Progress != nil {
				opts.Progress(size, size)
			}
			break
		}
		if opts.Move {
			// The rename is not possible (usually Source is on another drive):
			// copy and verify instead; Source is removed after full success.
			src, err = os.Open(opts.Source)
			if err != nil {
				return model, fmt.Errorf("cannot open the source model: %w", err)
			}
			defer src.Close()
			removeSource = true
		}
		sum, err = copyVerified(opts.Context, src, size, modelsDir, destPath, opts.Progress)
		if err != nil {
			return model, err
		}
		created = append(created, destPath)
	}

	origin := opts.Origin
	if origin == "" {
		origin = "local"
	}
	model = manifest.Model{ID: id, Path: modelRel, Size: size, SHA256: sum, Source: origin}

	if opts.LicenseFile != "" {
		licensesDir := filepath.Join(opts.Root, "licenses")
		if err = os.MkdirAll(licensesDir, 0o755); err != nil {
			return model, fmt.Errorf("cannot create folder %q: %w", licensesDir, err)
		}
		licName := id + "-" + filepath.Base(opts.LicenseFile)
		licRel := "licenses/" + licName
		if err = manifest.ValidRelPath(licRel); err != nil {
			return model, fmt.Errorf("the license file name %q cannot be stored in a pack (%v): rename the file and try again", filepath.Base(opts.LicenseFile), err)
		}
		licPath := filepath.Join(licensesDir, licName)
		if _, statErr := os.Lstat(licPath); statErr == nil {
			return model, fmt.Errorf("a license file %q already exists in the pack: remove it or choose another model id", licRel)
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return model, fmt.Errorf("cannot check %q: %w", licPath, statErr)
		}
		if err = copyLicense(opts.LicenseFile, licensesDir, licPath); err != nil {
			return model, err
		}
		created = append(created, licPath)
		model.LicenseFile = licRel
	}

	// A cancel that arrived after the last chunk still takes effect.
	if err = ctxErr(opts.Context); err != nil {
		return model, err
	}

	// Reload so changes made to pack.json while we were copying are not lost.
	m, err = manifest.Load(opts.Root)
	if err != nil {
		return model, err
	}
	if _, dup := m.FindModel(id); dup {
		err = fmt.Errorf("the pack already has a model with id %q: choose another id", id)
		return model, err
	}
	m.Models = append(m.Models, model)
	if err = manifest.Save(opts.Root, m); err != nil {
		return model, fmt.Errorf("cannot update %s: %w", manifest.FileName, err)
	}
	if removeSource {
		if src != nil {
			src.Close() // Windows cannot delete a file that is still open
		}
		os.Remove(opts.Source)
	}
	return model, nil
}

// restoreSource moves a model that was adopted by rename back to its original
// place. It refuses to replace anything that now exists at source.
func restoreSource(destPath, source string) error {
	if _, err := os.Lstat(source); err == nil {
		return fmt.Errorf("something else now exists at %q", source)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return renameFile(destPath, source)
}

// deriveID builds a model id from a file name: lowercase, ".gguf" removed,
// characters outside [A-Za-z0-9._-] replaced by '-', leading non-alphanumerics
// trimmed. It returns "" when nothing usable is left.
func deriveID(fileName string) string {
	s := strings.ToLower(fileName)
	s = strings.TrimSuffix(s, ".gguf")
	s = idInvalidRe.ReplaceAllString(s, "-")
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

func isFAT(fsType string) bool {
	t := strings.ToUpper(strings.TrimSpace(fsType))
	return t == "FAT32" || t == "FAT"
}

// adoptExisting handles a destination file that is already in models/ but not
// in the manifest. It is accepted only when it is identical to the source.
func adoptExisting(ctx context.Context, src *os.File, size int64, destPath string, existing os.FileInfo, progress func(done, total int64)) (string, error) {
	differ := fmt.Errorf("a different file named %q already exists in the pack's models folder: rename the source file or remove the old one", filepath.Base(destPath))
	if !existing.Mode().IsRegular() || existing.Size() != size {
		return "", differ
	}
	srcSum, _, err := hashReader(ctx, src)
	if err != nil {
		return "", fmt.Errorf("cannot read the source model: %w", err)
	}
	dstSum, dstSize, err := hashFile(ctx, destPath)
	if err != nil {
		return "", fmt.Errorf("cannot read %q: %w", destPath, err)
	}
	if dstSize != size || dstSum != srcSum {
		return "", differ
	}
	if progress != nil {
		progress(size, size)
	}
	return srcSum, nil
}

// adoptExistingKnown is adoptExisting for Move: the source is not read, its
// SHA-256 is the one the caller already knows.
func adoptExistingKnown(ctx context.Context, knownSum string, size int64, destPath string, existing os.FileInfo, progress func(done, total int64)) (string, error) {
	differ := fmt.Errorf("a different file named %q already exists in the pack's models folder: rename the source file or remove the old one", filepath.Base(destPath))
	if !existing.Mode().IsRegular() || existing.Size() != size {
		return "", differ
	}
	dstSum, dstSize, err := hashFile(ctx, destPath)
	if err != nil {
		return "", fmt.Errorf("cannot read %q: %w", destPath, err)
	}
	if dstSize != size || dstSum != knownSum {
		return "", differ
	}
	if progress != nil {
		progress(size, size)
	}
	return knownSum, nil
}

// copyVerified copies src to destPath through a ".part" file in the same
// folder, hashing while copying, then re-reads the copy and checks its size
// and SHA-256 before renaming it into place. It returns the SHA-256.
func copyVerified(ctx context.Context, src *os.File, size int64, dir, destPath string, progress func(done, total int64)) (sum string, err error) {
	tmp, err := os.CreateTemp(dir, filepath.Base(destPath)+".*.part")
	if err != nil {
		return "", fmt.Errorf("cannot create a file in %q (is the drive read-only or full?): %w", dir, err)
	}
	tmpPath := tmp.Name()
	closed := false
	defer func() {
		if !closed {
			tmp.Close()
		}
		if err != nil {
			os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	buf := make([]byte, copyBufferSize)
	var done int64
	for {
		if err = ctxErr(ctx); err != nil {
			return "", err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				return "", fmt.Errorf("cannot write to %q (is the drive full?): %w", dir, werr)
			}
			h.Write(buf[:n])
			done += int64(n)
			if done > size {
				return "", fmt.Errorf("the source model grew while it was being copied: do not modify it during the copy")
			}
			if progress != nil {
				progress(done, size)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", fmt.Errorf("cannot read the source model: %w", rerr)
		}
	}
	if done != size {
		return "", fmt.Errorf("the source model changed while it was being copied (read %d of %d bytes): try again", done, size)
	}
	sum = hex.EncodeToString(h.Sum(nil))

	if err = tmp.Sync(); err != nil {
		return "", fmt.Errorf("cannot flush %q to disk: %w", tmpPath, err)
	}
	closed = true
	if err = tmp.Close(); err != nil {
		return "", fmt.Errorf("cannot finish writing %q: %w", tmpPath, err)
	}

	gotSum, gotSize, err := hashFile(ctx, tmpPath)
	if err != nil {
		return "", fmt.Errorf("cannot re-read the copy for verification: %w", err)
	}
	if gotSize != size || gotSum != sum {
		err = fmt.Errorf("the copy does not match the original (size %d vs %d, SHA-256 differs: %t): the drive may be faulty, try another one", gotSize, size, gotSum != sum)
		return "", err
	}

	if _, statErr := os.Lstat(destPath); statErr == nil {
		err = fmt.Errorf("a file named %q appeared in the models folder while copying: try again", filepath.Base(destPath))
		return "", err
	}
	if err = os.Chmod(tmpPath, 0o644); err != nil {
		return "", fmt.Errorf("cannot set permissions on %q: %w", tmpPath, err)
	}
	if err = os.Rename(tmpPath, destPath); err != nil {
		return "", fmt.Errorf("cannot move the copy into place: %w", err)
	}
	return sum, nil
}

// copyLicense copies a small license text to destPath through a ".part" file.
func copyLicense(srcPath, dir, destPath string) (err error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("cannot open the license file: %w", err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("cannot read the license file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("license %q is not a regular file", srcPath)
	}
	if info.Size() > maxLicenseSize {
		return fmt.Errorf("license %q is %d bytes, which is too big for a license text (limit %d)", srcPath, info.Size(), maxLicenseSize)
	}

	tmp, err := os.CreateTemp(dir, filepath.Base(destPath)+".*.part")
	if err != nil {
		return fmt.Errorf("cannot create a file in %q: %w", dir, err)
	}
	tmpPath := tmp.Name()
	closed := false
	defer func() {
		if !closed {
			tmp.Close()
		}
		if err != nil {
			os.Remove(tmpPath)
		}
	}()

	n, err := io.Copy(tmp, io.LimitReader(in, maxLicenseSize+1))
	if err != nil {
		return fmt.Errorf("cannot copy the license file: %w", err)
	}
	if n > maxLicenseSize {
		err = fmt.Errorf("license %q is too big for a license text (limit %d bytes)", srcPath, maxLicenseSize)
		return err
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("cannot flush %q to disk: %w", tmpPath, err)
	}
	closed = true
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("cannot finish writing %q: %w", tmpPath, err)
	}
	if err = os.Chmod(tmpPath, 0o644); err != nil {
		return fmt.Errorf("cannot set permissions on %q: %w", tmpPath, err)
	}
	if err = os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("cannot move the license into place: %w", err)
	}
	return nil
}

// ctxReader fails with the context's error once ctx is done, which stops a
// hash between two chunks.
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

// hashReader returns the SHA-256 and length of r. ctx may be nil.
func hashReader(ctx context.Context, r io.Reader) (sum string, size int64, err error) {
	h := sha256.New()
	size, err = io.CopyBuffer(h, ctxReader{ctx, hashInput(r)}, make([]byte, copyBufferSize))
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

func hashFile(ctx context.Context, path string) (sum string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return hashReader(ctx, f)
}
