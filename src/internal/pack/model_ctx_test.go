package pack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

const ctxTestSize = 3*copyBufferSize + 12345 // several chunks

// assertNothingAdded checks the pack is exactly as Init left it.
func assertNothingAdded(t *testing.T, root string) {
	t.Helper()
	assertNames(t, filepath.Join(root, "models"))
	assertNames(t, filepath.Join(root, "licenses"))
	if n := len(loadManifest(t, root).Models); n != 0 {
		t.Fatalf("pack.json has %d models, want 0", n)
	}
}

func TestContextCancelledBeforeStart(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", ctxTestSize)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Context: ctx})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertNothingAdded(t, root)
	if _, statErr := os.Stat(src); statErr != nil {
		t.Fatalf("source must stay: %v", statErr)
	}
}

func TestContextCancelledMidCopy(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", ctxTestSize)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Context: ctx, Progress: func(done, total int64) {
		calls++
		if calls == 2 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls != 2 {
		t.Fatalf("copy went on after the cancel: %d progress calls", calls)
	}
	assertNothingAdded(t, root)
	assertNames(t, filepath.Dir(src), "m.gguf")
}

func TestContextCancelledAfterLastChunk(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", ctxTestSize)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Context: ctx, Progress: func(done, total int64) {
		if done == total {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertNothingAdded(t, root)
}

func TestContextCancelledAfterAdoptingExistingFile(t *testing.T) {
	// A cancel after the comparison is caught before registering,
	// and a file that was already in models/ is not ours to delete.
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", 1000)
	data, _ := os.ReadFile(src)
	dest := filepath.Join(root, "models", "m.gguf")
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Context: ctx, Progress: func(done, total int64) { cancel() }})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertNames(t, filepath.Join(root, "models"), "m.gguf")
	if n := len(loadManifest(t, root).Models); n != 0 {
		t.Fatalf("pack.json has %d models, want 0", n)
	}
}

func TestContextCancelWithMoveGivesTheFileBack(t *testing.T) {
	root := newPack(t)
	src, sum := sourceFile(t, "m.gguf", ctxTestSize)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum, Context: ctx,
		Progress: func(done, total int64) { cancel() }}) // called once after the rename
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertNothingAdded(t, root)
	got, _, hashErr := hashFile(nil, src)
	if hashErr != nil || got != sum {
		t.Fatalf("source was not moved back intact: %v", hashErr)
	}
}

func TestContextCancelWithMoveFallbackCopyKeepsSource(t *testing.T) {
	root := newPack(t)
	src, sum := sourceFile(t, "m.gguf", ctxTestSize)
	old := renameFile
	renameFile = func(a, b string) error { return errors.New("cross-device") }
	t.Cleanup(func() { renameFile = old })
	ctx, cancel := context.WithCancel(context.Background())
	_, err := AddModel(AddModelOptions{Root: root, Source: src, Move: true, KnownSHA256: sum, Context: ctx,
		Progress: func(done, total int64) { cancel() }})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertNothingAdded(t, root)
	if got, _, e := hashFile(nil, src); e != nil || got != sum {
		t.Fatalf("source must be intact: %v", e)
	}
}

func TestContextCancelRemovesTheLicenseToo(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", ctxTestSize)
	lic := filepath.Join(t.TempDir(), "LICENSE.txt")
	if err := os.WriteFile(lic, []byte("license text"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err := AddModel(AddModelOptions{Root: root, Source: src, LicenseFile: lic, Context: ctx, Progress: func(done, total int64) {
		if done == total {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertNothingAdded(t, root)
}

func TestNilContextBehavesAsBefore(t *testing.T) {
	root := newPack(t)
	src, sum := sourceFile(t, "m.gguf", ctxTestSize)
	got, err := AddModel(AddModelOptions{Root: root, Source: src})
	if err != nil {
		t.Fatal(err)
	}
	if got.SHA256 != sum || got.Source != "local" {
		t.Fatalf("got %+v", got)
	}
	m := loadManifest(t, root)
	if len(m.Models) != 1 || m.Models[0].Source != "local" {
		t.Fatalf("manifest models = %+v", m.Models)
	}
}

func TestLiveContextCompletes(t *testing.T) {
	root := newPack(t)
	src, _ := sourceFile(t, "m.gguf", ctxTestSize)
	if _, err := AddModel(AddModelOptions{Root: root, Source: src, Context: context.Background()}); err != nil {
		t.Fatal(err)
	}
	assertNames(t, filepath.Join(root, "models"), "m.gguf")
}

func TestOriginIsStored(t *testing.T) {
	for _, move := range []bool{false, true} {
		root := newPack(t)
		src, sum := sourceFile(t, "m.gguf", 5000)
		const origin = "hf:user/repo/m.gguf"
		got, err := AddModel(AddModelOptions{Root: root, Source: src, Origin: origin, Move: move, KnownSHA256: sum})
		if err != nil {
			t.Fatal(err)
		}
		if got.Source != origin {
			t.Fatalf("move=%v: returned source %q", move, got.Source)
		}
		var saved manifest.Model
		m := loadManifest(t, root)
		if len(m.Models) != 1 {
			t.Fatalf("models = %+v", m.Models)
		}
		saved = m.Models[0]
		if saved.Source != origin {
			t.Fatalf("move=%v: saved source %q, want %q", move, saved.Source, origin)
		}
	}
}

// cancelOnHash cancels during the first read of the hash number target
// (1-based) and returns the count of reads that delivered data afterwards.
func cancelOnHash(t *testing.T, target int, cancel context.CancelFunc) (after *int) {
	t.Helper()
	after = new(int)
	hashes := 0
	old := hashInput
	hashInput = func(r io.Reader) io.Reader {
		hashes++
		n, reads := hashes, 0
		return readerFunc(func(p []byte) (int, error) {
			got, err := r.Read(p)
			reads++
			if n == target && reads == 1 {
				cancel()
			} else if n >= target && got > 0 {
				*after++
			}
			return got, err
		})
	}
	t.Cleanup(func() { hashInput = old })
	return after
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestContextCancelledWhileHashing(t *testing.T) {
	cases := []struct {
		name     string
		existing bool // an identical file is already in models/
		move     bool
		noRename bool
		target   int // which hash is interrupted
	}{
		{name: "re-read of the copy", target: 1},
		{name: "re-read of the fallback copy", move: true, noRename: true, target: 1},
		{name: "existing file, source hash", existing: true, target: 1},
		{name: "existing file, destination hash", existing: true, target: 2},
		{name: "existing file with move", existing: true, move: true, target: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := newPack(t)
			src, sum := sourceFile(t, "m.gguf", ctxTestSize)
			if c.existing {
				data, err := os.ReadFile(src)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "models", "m.gguf"), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.noRename {
				old := renameFile
				renameFile = func(a, b string) error { return errors.New("cross-device") }
				t.Cleanup(func() { renameFile = old })
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			after := cancelOnHash(t, c.target, cancel)
			_, err := AddModel(AddModelOptions{Root: root, Source: src, Context: ctx, Move: c.move, KnownSHA256: sum})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			if *after != 0 {
				t.Fatalf("hashing went on after the cancel: %d more reads", *after)
			}
			if c.existing {
				assertNames(t, filepath.Join(root, "models"), "m.gguf")
				if got, _, e := hashFile(nil, filepath.Join(root, "models", "m.gguf")); e != nil || got != sum {
					t.Fatalf("the existing model file must be intact: %v", e)
				}
			} else {
				assertNames(t, filepath.Join(root, "models"))
			}
			if n := len(loadManifest(t, root).Models); n != 0 {
				t.Fatalf("pack.json has %d models, want 0", n)
			}
			if got, _, e := hashFile(nil, src); e != nil || got != sum {
				t.Fatalf("source must be intact: %v", e)
			}
		})
	}
}
