package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// packTemp is the pack's temporary area, <pack>/data/tmp. It lies on the same
// drive as the pack, so a finished download can be renamed into models/
// instead of copied. It remembers which of data/ and data/tmp this command had
// to create, so that release removes only those, and only when they are empty.
type packTemp struct {
	dataDir, tmpDir string
	createdData     bool
	createdTmp      bool
}

func openPackTemp(packDir string) (*packTemp, error) {
	p := &packTemp{
		dataDir: filepath.Join(packDir, "data"),
		tmpDir:  filepath.Join(packDir, "data", "tmp"),
	}
	_, dataErr := os.Stat(p.dataDir)
	_, tmpErr := os.Stat(p.tmpDir)
	p.createdData = errors.Is(dataErr, fs.ErrNotExist)
	p.createdTmp = errors.Is(tmpErr, fs.ErrNotExist)
	if err := os.MkdirAll(p.tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("cannot create %q: %w", p.tmpDir, err)
	}
	return p, nil
}

// release removes data/tmp and data/ when this command created them and they
// are empty. os.Remove never deletes a folder that still has something in it.
func (p *packTemp) release() {
	if p.createdTmp {
		os.Remove(p.tmpDir)
	}
	if p.createdData {
		os.Remove(p.dataDir)
	}
}

// tempWorkDir creates a private temporary folder in <pack>/data/tmp. The
// returned cleanup removes only what this call created: the folder, and
// data/tmp and data/ when they did not exist before and are empty again.
func tempWorkDir(packDir, prefix string) (work string, cleanup func(), err error) {
	pt, err := openPackTemp(packDir)
	if err != nil {
		return "", nil, err
	}
	work, err = os.MkdirTemp(pt.tmpDir, prefix)
	if err != nil {
		pt.release()
		return "", nil, fmt.Errorf("cannot create a temporary folder in %q: %w", pt.tmpDir, err)
	}
	return work, func() {
		os.RemoveAll(work)
		pt.release()
	}, nil
}

var hfNameInvalidRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// hfWorkName builds the name of the folder add-hf downloads into. It shows the
// repository and the file, and ends with a short hash of repository, revision
// and file so that two different downloads never share a folder.
func hfWorkName(repo, revision, file string) string {
	clean := hfNameInvalidRe.ReplaceAllString(repo+"-"+file, "-")
	if len(clean) > 80 {
		clean = clean[:80]
	}
	sum := sha256.Sum256([]byte(repo + "|" + revision + "|" + file))
	return "hf-" + clean + "-" + hex.EncodeToString(sum[:4])
}

// hfWorkDir returns the folder add-hf downloads into: data/tmp/hf-<name>
// inside the pack (same drive as the pack). The name depends only on the
// repository, revision and file, so a later run of the same command finds the
// ".part" file of an interrupted download and resumes it. finish(true) removes
// the folder; finish(false) keeps a partial download for the next run and
// removes the folder only when nothing else is in it. Either way data/tmp and
// data/ go away when this command (or the interrupted run it continues)
// created them and they are empty again.
func hfWorkDir(packDir, repo, revision, file string) (work string, finish func(success bool), err error) {
	pt, err := openPackTemp(packDir)
	if err != nil {
		return "", nil, err
	}
	work = filepath.Join(pt.tmpDir, hfWorkName(repo, revision, file))
	// An earlier interrupted run of this command created the parents too.
	if _, werr := os.Stat(work); werr == nil {
		pt.createdData, pt.createdTmp = true, true
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		pt.release()
		return "", nil, fmt.Errorf("cannot create %q: %w", work, err)
	}
	return work, func(success bool) {
		if success {
			os.RemoveAll(work)
		} else {
			// Keep a partial download, but not the small license copy; the
			// folder goes away when nothing else is in it.
			os.Remove(filepath.Join(work, "LICENSE"))
			os.Remove(filepath.Join(work, "LICENSE.part"))
			os.Remove(work) // only succeeds when empty
		}
		pt.release()
	}, nil
}
