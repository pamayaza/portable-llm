package wizard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
	"github.com/pamayaza/portable-llm/src/internal/pack"
)

// A cancel that arrives while the last chunk is written (or right after it)
// still stops the copy and leaves nothing behind.
func TestAddModelCtxCancelAfterTheLastChunk(t *testing.T) {
	root := t.TempDir()
	if err := pack.Init(root); err != nil {
		t.Fatal(err)
	}
	src := localModel(t, t.TempDir(), "m.gguf", 3<<20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := addModelCtx(ctx, pack.AddModelOptions{Root: root, Source: src, Progress: func(done, total int64) {
		if done >= total {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a cancel", err)
	}
	if names := dirNames(t, filepath.Join(root, "models")); len(names) != 0 {
		t.Errorf("models = %v", names)
	}
	if m, err := manifest.Load(root); err != nil || len(m.Models) != 0 {
		t.Errorf("manifest = %+v (%v)", m, err)
	}
	if !exists(src) {
		t.Error("the source model was removed")
	}
}

// The wizard source passes the context on and registers a Hugging Face model
// once, with its origin.
func TestJobPassesContextsAndOriginOnce(t *testing.T) {
	b, err := os.ReadFile("job.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{"Context: r.ctx,", "opts.Context = ctx", `Origin: "hf:" + pm.repo`} {
		if !strings.Contains(src, want) {
			t.Errorf("job.go lacks %q", want)
		}
	}
	if strings.Contains(src, "manifest.Save(") {
		t.Error("job.go saves the manifest again after AddModel")
	}
}

func TestShutdownMessageNamesTheFoldersThatCanBeLeft(t *testing.T) {
	b, err := os.ReadFile("wizard.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"does not clear data/tmp", ".runtime-add-*", ".part files in models/", "bin/<os>/<backend>"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("wizard.go lacks %q in the shutdown message", want)
		}
	}
}
