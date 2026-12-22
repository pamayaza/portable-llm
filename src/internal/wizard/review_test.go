package wizard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

func TestBodyWithTrailingDataIsRefused(t *testing.T) {
	h := newHarness(t, nil)
	for _, tail := range []string{"}", "]", "}x", " {}"} {
		code, body, _ := h.do(reqSpec{method: "POST", path: "/api/cancel", body: `{"job":"none"}` + tail, contentType: "application/json"})
		if code != 400 {
			t.Errorf("trailing %q: status %d, %v", tail, code, body)
		}
	}
}

func TestRebuildRefusesChangedLocalModelOfTheSameSize(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	local := filepath.Join(h.base, "mine.gguf")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(local, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("GGUF-first-version")
	req := h.request()
	req.Models = []modelRequest{{Kind: "file", Path: local, ID: "mine"}}
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("first build = %+v", v)
	}
	write("GGUF-other-version")
	v := h.waitJob(h.startBuild(req))
	if v.State == stateDone || !strings.Contains(v.Error, "different content") {
		t.Fatalf("a changed model was accepted as already in the pack: %+v", v)
	}
}

func TestPlanRefusesRegisteredModelWithoutItsFile(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	req := h.request()
	if v := h.waitJob(h.startBuild(req)); v.State != stateDone {
		t.Fatalf("first build = %+v", v)
	}
	if err := os.Remove(filepath.Join(h.packPath(), "models", modelFile)); err != nil {
		t.Fatal(err)
	}
	req.Reuse = true
	if p := h.plan(req); !containsAny(p.Errors, "is missing or incomplete") {
		t.Errorf("errors = %v, steps = %+v", p.Errors, p.Steps)
	}
}

func TestPlanRefusesLinkedFolderInsideThePack(t *testing.T) {
	h := newHarness(t, nil)
	h.loadReleases()
	if err := os.MkdirAll(h.packPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := manifest.Save(h.packPath(), manifest.New()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"models", "data"} {
		link := filepath.Join(h.packPath(), name)
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Skipf("cannot make links here: %v", err)
		}
		req := h.request()
		req.Reuse = true
		if p := h.plan(req); !containsAny(p.Errors, "is not a normal folder") {
			t.Errorf("%s as a link: errors = %v", name, p.Errors)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}
