package runtime

import (
	"archive/tar"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// maxLinkHops is the longest chain of symbolic links followed to reach a
// regular file (libllama.so -> libllama.so.1 -> libllama.so.1.1.0 is 2 hops).
const maxLinkHops = 8

// maxLinkTargetLen caps the length of a symbolic link target.
const maxLinkTargetLen = 4096

// perEntryStreamSlack is the room per entry that the decompressed tar stream
// may use beyond file contents: the 512 byte header, block padding and the
// extended headers of long names.
const perEntryStreamSlack = 8 << 10

var errStreamTooBig = errors.New("the decompressed stream is larger than the extraction limit")

// guardReader fails once more than left bytes have been read from r. It bounds
// the decompressed stream itself, whatever the headers claim.
type guardReader struct {
	r    io.Reader
	left int64
}

func (g *guardReader) Read(p []byte) (int, error) {
	if g.left <= 0 {
		return 0, errStreamTooBig
	}
	if int64(len(p)) > g.left {
		p = p[:g.left]
	}
	n, err := g.r.Read(p)
	g.left -= int64(n)
	return n, err
}

type tarKind int

const (
	tarFile tarKind = iota + 1
	tarLink
	tarDir
)

// tarEntry is what extractTarGz remembers about one entry of the archive.
type tarEntry struct {
	rel    string
	kind   tarKind
	perm   os.FileMode // files: the permission bits written to disk
	size   int64       // files: the number of bytes written to disk
	target string      // links: the target exactly as stored in the archive
}

// extractTarGz extracts a .tar.gz read from f (from its start) into dest.
// Every name gets the same checks as in a zip, the byte and entry budgets count
// what is actually read from the decompressed stream, and symbolic links are
// written as regular copies of their final target (an exFAT drive cannot store
// links). Nothing is trusted until the whole archive has been read; the caller
// removes dest when an error is returned.
func extractTarGz(ctx context.Context, f *os.File, label, dest string, b *budget) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("%s: reading the archive: %w", label, err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s is not a valid .tar.gz file: %w", label, err)
	}
	defer gz.Close()
	remaining := MaxUncompressedBytes - b.bytes
	slots := int64(MaxEntries - b.entries)
	if remaining < 0 || slots < 0 {
		return tooManyBytesErr(label)
	}
	guard := &guardReader{r: ctxReader{ctx, gz}, left: remaining + slots*perEntryStreamSlack + (1 << 20)}
	tr := tar.NewReader(guard)

	entries := make(map[string]*tarEntry) // lower-case name -> entry (files and links)
	dirs := make(map[string]bool)         // lower-case name of every folder entry
	var links []*tarEntry

	for {
		if err := ctxErr(ctx); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return tarReadErr(label, err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue // metadata about the archive, not a file
		}
		rel, err := checkEntryName(hdr.Name)
		if err != nil {
			return fmt.Errorf("%s contains an unsafe entry %q: %w; refusing to extract it", label, hdr.Name, err)
		}
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink:
		case tar.TypeLink:
			return fmt.Errorf("%s contains the hard link %q; hard links are not allowed in a pack, refusing to extract it", label, hdr.Name)
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return fmt.Errorf("%s contains %q, which is a device or a pipe and not a regular file; refusing to extract it", label, hdr.Name)
		default:
			return fmt.Errorf("%s contains %q, whose type (%q) is not a regular file, a folder or a symbolic link; refusing to extract it", label, hdr.Name, string(hdr.Typeflag))
		}
		if b.entries+1 > MaxEntries {
			return fmt.Errorf("%s has too many entries (limit is %d in total); this does not look like a llama.cpp release", label, MaxEntries)
		}
		b.entries++
		key := strings.ToLower(rel)
		target := filepath.Join(dest, filepath.FromSlash(rel))
		if !within(dest, target) {
			return fmt.Errorf("%s: entry %q resolves outside the target folder; refusing to extract it", label, hdr.Name)
		}

		if hdr.Typeflag == tar.TypeDir {
			if entries[key] != nil {
				return fmt.Errorf("%s contains %q both as a folder and as a file or link; refusing to extract it", label, rel)
			}
			dirs[key] = true
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("creating folder for %q: %w", rel, err)
			}
			continue
		}

		if strings.HasSuffix(hdr.Name, "/") {
			return fmt.Errorf("%s: the entry %q is a file or link whose name ends with a slash; refusing to extract it", label, hdr.Name)
		}
		if entries[key] != nil {
			return fmt.Errorf("%s contains the file %q more than once; refusing to extract it", label, rel)
		}
		if dirs[key] {
			return fmt.Errorf("%s contains %q both as a folder and as a file or link; refusing to extract it", label, rel)
		}

		if hdr.Typeflag == tar.TypeSymlink {
			if err := checkLinkTarget(hdr.Linkname); err != nil {
				return fmt.Errorf("%s contains the symbolic link %q -> %q, which is not allowed: %w; refusing to extract it", label, rel, hdr.Linkname, err)
			}
			e := &tarEntry{rel: rel, kind: tarLink, target: hdr.Linkname}
			entries[key] = e
			links = append(links, e)
			continue
		}

		left := MaxUncompressedBytes - b.bytes
		if hdr.Size < 0 || hdr.Size > left {
			return tooManyBytesErr(label)
		}
		perm := filePerm(rel, hdr.FileInfo().Mode())
		n, err := writeLimited(target, perm, ctxReader{ctx, tr}, left, rel)
		b.bytes += n // count what was really read, not what the header said
		switch {
		case errors.Is(err, errStreamTooBig) || errors.Is(err, errTooBig):
			return tooManyBytesErr(label)
		case err != nil && isCtxErr(err):
			return err
		case err != nil && isTarCorrupt(err):
			return tarReadErr(label, err)
		case err != nil:
			return err
		case n != hdr.Size:
			return fmt.Errorf("%s: entry %q does not match the size in its header; the archive is corrupt or malicious", label, rel)
		}
		entries[key] = &tarEntry{rel: rel, kind: tarFile, perm: perm, size: n}
	}

	// The tar reader stops at its end marker. Read the rest of the gzip stream
	// so its CRC32 and length trailer are verified, as the zip path does for
	// every file; the guard keeps this bounded.
	if _, err := io.Copy(io.Discard, guard); err != nil {
		return tarReadErr(label, err)
	}

	// Resolve and materialize the links now that every possible target is known.
	sort.Slice(links, func(i, j int) bool { return links[i].rel < links[j].rel })
	for _, l := range links {
		if err := ctxErr(ctx); err != nil {
			return err
		}
		final, err := resolveLink(l, entries, dirs)
		if err != nil {
			return fmt.Errorf("%s contains the symbolic link %q -> %q, which is not allowed: %w; refusing to extract it", label, l.rel, l.target, err)
		}
		if err := materializeLink(dest, l, final, b); err != nil {
			if errors.Is(err, errTooBig) {
				return tooManyBytesErr(label)
			}
			return err
		}
	}
	return nil
}

func tooManyBytesErr(label string) error {
	return fmt.Errorf("%s would extract more than %d bytes in total (zip-bomb protection); refusing to extract it", label, MaxUncompressedBytes)
}

func isTarCorrupt(err error) bool {
	var fe flate.CorruptInputError
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, tar.ErrHeader) ||
		errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader) || errors.As(err, &fe)
}

// tarReadErr turns an error of the gzip or tar reader into a message.
func tarReadErr(label string, err error) error {
	if isCtxErr(err) {
		return err
	}
	if errors.Is(err, errStreamTooBig) {
		return tooManyBytesErr(label)
	}
	return fmt.Errorf("%s is corrupt or is not a valid .tar.gz file: %w", label, err)
}

// checkLinkTarget applies the checks on a link target that need no knowledge of
// the other entries.
func checkLinkTarget(t string) error {
	switch {
	case t == "":
		return errors.New("the target is empty")
	case len(t) > maxLinkTargetLen:
		return errors.New("the target is too long")
	case strings.Contains(t, `\`):
		return errors.New(`the target contains a backslash ("\")`)
	case strings.Contains(t, ":"):
		return errors.New(`the target contains ":" (drive letter or alternate data stream)`)
	case strings.HasPrefix(t, "/"):
		return errors.New("the target is an absolute path")
	}
	for _, r := range t {
		if r < 0x20 || r == 0x7f {
			return errors.New("the target contains a control character")
		}
	}
	return nil
}

// lookupLinkTarget resolves the target of link l against the folder that holds
// the link and returns the entry it names.
func lookupLinkTarget(l *tarEntry, entries map[string]*tarEntry, dirs map[string]bool) (*tarEntry, error) {
	joined := path.Join(path.Dir(l.rel), l.target)
	if joined == ".." || strings.HasPrefix(joined, "../") || path.IsAbs(joined) {
		return nil, errors.New("the target leaves the extraction folder")
	}
	if joined == "." {
		return nil, errors.New("the target is the extraction folder itself, not a file")
	}
	key := strings.ToLower(joined)
	if e := entries[key]; e != nil {
		return e, nil
	}
	if dirs[key] {
		return nil, fmt.Errorf("the target %q is a folder, not a file", joined)
	}
	return nil, fmt.Errorf("the target %q does not exist in the archive as a file or link", joined)
}

// resolveLink follows l through other links (at most maxLinkHops of them) and
// returns the regular file at the end of the chain.
func resolveLink(l *tarEntry, entries map[string]*tarEntry, dirs map[string]bool) (*tarEntry, error) {
	visited := map[*tarEntry]bool{l: true}
	cur := l
	for hop := 1; hop <= maxLinkHops; hop++ {
		next, err := lookupLinkTarget(cur, entries, dirs)
		if err != nil {
			return nil, err
		}
		if next.kind == tarFile {
			return next, nil
		}
		if visited[next] {
			return nil, errors.New("the links form a loop")
		}
		visited[next] = true
		cur = next
	}
	return nil, fmt.Errorf("the chain of links is longer than %d links", maxLinkHops)
}

var errTooBig = errors.New("more bytes than the extraction limit")

// writeLimited creates target (and its folder) and copies at most left bytes of
// r into it, failing with errTooBig when r holds more. It returns how many
// bytes were written.
func writeLimited(target string, perm os.FileMode, r io.Reader, left int64, rel string) (n int64, err error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, fmt.Errorf("creating folder for %q: %w", rel, err)
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return 0, fmt.Errorf("writing %q: %w", rel, err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("writing %q: %w", rel, cerr)
		}
	}()
	n, err = io.Copy(out, io.LimitReader(r, left+1))
	if err != nil {
		return n, err
	}
	if n > left {
		return n, errTooBig
	}
	return n, nil
}

// materializeLink writes the link l as a regular copy of the file final, with
// the permissions of final (and executable when the link itself is named
// llama-server).
func materializeLink(dest string, l, final *tarEntry, b *budget) error {
	src := filepath.Join(dest, filepath.FromSlash(final.rel))
	target := filepath.Join(dest, filepath.FromSlash(l.rel))
	if !within(dest, src) || !within(dest, target) {
		return fmt.Errorf("the symbolic link %q resolves outside the target folder; refusing to extract it", l.rel)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("copying the target of the symbolic link %q: %w", l.rel, err)
	}
	defer in.Close()
	n, err := writeLimited(target, filePerm(l.rel, final.perm), in, MaxUncompressedBytes-b.bytes, l.rel)
	b.bytes += n
	return err
}
