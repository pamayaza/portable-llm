package runtime

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// ent is one entry of a synthetic zip.
type ent struct {
	name string
	data string
	mode os.FileMode // zero means a plain file
}

func zipBytes(t *testing.T, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range ents {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// env is a temporary world: base/pack is the pack, base/zips holds the zips.
type env struct {
	t    *testing.T
	base string
	root string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "pack")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "zips"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Save(root, manifest.New()); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, base: base, root: root}
}

// zip writes a zip into base/zips and returns its path.
func (e *env) zip(name string, ents ...ent) string {
	e.t.Helper()
	p := filepath.Join(e.base, "zips", name)
	if err := os.WriteFile(p, zipBytes(e.t, ents...), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) file(name, content string) string {
	e.t.Helper()
	p := filepath.Join(e.base, "zips", name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) opts(zipPath string) AddOptions {
	return AddOptions{Root: e.root, ArchivePath: zipPath, OS: "windows", Arch: "amd64", Backend: "cpu", Version: "b100"}
}

func (e *env) manifest() *manifest.Manifest {
	e.t.Helper()
	m, err := manifest.Load(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *env) read(rel string) string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(rel)))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func (e *env) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(e.root, filepath.FromSlash(rel)))
	return err == nil
}

// tree lists every file and folder under dir, relative, with file contents.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		line := filepath.ToSlash(rel)
		if line == "zips" && d.IsDir() {
			return fs.SkipDir // the test inputs; they may change between snapshots
		}
		if d.IsDir() {
			line += "/"
		} else {
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			line += "=" + string(b)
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

// assertPackUntouched compares the pack and its surroundings with an earlier snapshot.
func (e *env) snapshot() []string { return tree(e.t, e.base) }

func (e *env) assertSame(before []string) {
	e.t.Helper()
	after := tree(e.t, e.base)
	if !reflect.DeepEqual(before, after) {
		e.t.Fatalf("pack changed after a failed Add\nbefore: %q\nafter:  %q", before, after)
	}
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
