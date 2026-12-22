package runtime

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MaxUncompressedBytes caps the total uncompressed size of everything Add
// extracts (the main archive and all extra archives together). It protects
// against zip bombs. It is a variable so tests can lower it.
var MaxUncompressedBytes int64 = 2 << 30 // 2 GiB

// MaxEntries caps the total number of archive entries (files, folders and
// links) Add processes across all archives. It is a variable so tests can
// lower it.
var MaxEntries = 5000

// budget tracks how much a call to Add has extracted so far, across all archives.
type budget struct {
	entries int
	bytes   int64
}

// reservedNames are Windows device names. Writing a file called "nul.txt" on
// Windows opens the device instead, so they are refused on every system: a
// pack is meant to travel between systems.
var reservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// checkEntryName validates the name of a zip entry and returns it without any
// trailing slash. It rejects absolute paths, "..", backslashes, drive letters
// and anything else that could resolve outside the extraction folder.
func checkEntryName(name string) (string, error) {
	switch {
	case name == "":
		return "", errors.New("the name is empty")
	case strings.Contains(name, `\`):
		return "", errors.New(`the name contains a backslash ("\")`)
	case strings.Contains(name, ":"):
		return "", errors.New(`the name contains ":" (drive letter or alternate data stream)`)
	case strings.HasPrefix(name, "/"):
		return "", errors.New("the name is an absolute path")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("the name contains a control character")
		}
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return "", errors.New("the name is empty")
	}
	for _, el := range strings.Split(trimmed, "/") {
		switch {
		case el == "":
			return "", errors.New("the name contains an empty path element")
		case el == "." || el == "..":
			return "", fmt.Errorf("the name contains %q, which could leave the target folder", el)
		case strings.HasSuffix(el, ".") || strings.HasSuffix(el, " "):
			return "", errors.New("a path element ends with a dot or a space")
		}
		stem := el
		if i := strings.IndexByte(stem, '.'); i >= 0 {
			stem = stem[:i]
		}
		if reservedNames[strings.ToLower(stem)] {
			return "", fmt.Errorf("the name %q is a reserved Windows device name", el)
		}
	}
	return trimmed, nil
}

// within reports whether target is inside dir (or equal to it).
func within(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// extractArchive extracts a, whatever its format, into dest under the shared
// budget b.
func extractArchive(ctx context.Context, a *archive, label, dest string, b *budget) error {
	if a.kind == kindTarGz {
		return extractTarGz(ctx, a.f, label, dest, b)
	}
	return extractZip(ctx, a.zr, label, dest, b)
}

type zipItem struct {
	f   *zip.File
	rel string
	dir bool
}

// extractZip validates every entry of zr first and only then writes them under
// dest, so a malicious archive is rejected before anything is written.
// Later archives extracted into the same dest overwrite files of earlier ones.
func extractZip(ctx context.Context, zr *zip.Reader, label, dest string, b *budget) error {
	if b.entries+len(zr.File) > MaxEntries {
		return fmt.Errorf("%s has too many entries (limit is %d in total); this does not look like a llama.cpp release", label, MaxEntries)
	}
	items := make([]zipItem, 0, len(zr.File))
	seen := make(map[string]bool, len(zr.File))
	total := b.bytes
	for _, f := range zr.File {
		rel, err := checkEntryName(f.Name)
		if err != nil {
			return fmt.Errorf("%s contains an unsafe entry %q: %w; refusing to extract it", label, f.Name, err)
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("%s contains the symbolic link %q; links are not allowed in a pack, refusing to extract it", label, f.Name)
		}
		isDir := mode.IsDir()
		if !isDir && mode&os.ModeType != 0 {
			return fmt.Errorf("%s contains %q, which is not a regular file; refusing to extract it", label, f.Name)
		}
		if !isDir {
			key := strings.ToLower(rel)
			if seen[key] {
				return fmt.Errorf("%s contains the file %q more than once; refusing to extract it", label, rel)
			}
			seen[key] = true
			size := f.UncompressedSize64
			if size > uint64(MaxUncompressedBytes) || total+int64(size) > MaxUncompressedBytes {
				return fmt.Errorf("%s would extract more than %d bytes in total (zip-bomb protection); refusing to extract it", label, MaxUncompressedBytes)
			}
			total += int64(size)
		}
		items = append(items, zipItem{f: f, rel: rel, dir: isDir})
	}
	b.entries += len(items)
	b.bytes = total

	for _, it := range items {
		if err := ctxErr(ctx); err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(it.rel))
		if !within(dest, target) {
			return fmt.Errorf("%s: entry %q resolves outside the target folder; refusing to extract it", label, it.f.Name)
		}
		if it.dir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("creating folder for %q: %w", it.rel, err)
			}
			continue
		}
		if err := extractFile(ctx, it, target, label); err != nil {
			return err
		}
	}
	return nil
}

// filePerm returns the permission bits for an extracted file. The server
// program is always executable, even when the zip carries no permission bits
// (zips made on Windows never do, so a repacked Linux or macOS release would
// otherwise be unrunnable). Any other file keeps the executable bit only if
// the zip set it.
func filePerm(rel string, zipMode os.FileMode) os.FileMode {
	switch strings.ToLower(filepath.Base(rel)) {
	case "llama-server", "llama-server.exe":
		return 0o755
	}
	if zipMode.Perm()&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

func extractFile(ctx context.Context, it zipItem, target, label string) (err error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("creating folder for %q: %w", it.rel, err)
	}
	perm := filePerm(it.rel, it.f.Mode())
	rc, err := it.f.Open()
	if err != nil {
		return fmt.Errorf("%s: reading %q: %w", label, it.rel, err)
	}
	defer rc.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("writing %q: %w", it.rel, err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("writing %q: %w", it.rel, cerr)
		}
	}()
	want := int64(it.f.UncompressedSize64)
	n, err := io.Copy(out, io.LimitReader(ctxReader{ctx, rc}, want+1))
	if err != nil {
		if isCtxErr(err) {
			return err
		}
		return fmt.Errorf("%s: extracting %q: %w", label, it.rel, err)
	}
	if n != want {
		return fmt.Errorf("%s: entry %q does not match the size in its header; the zip is corrupt or malicious", label, it.rel)
	}
	return nil
}
