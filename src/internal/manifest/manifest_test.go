package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goodHash = "ac2d97712095a558e31573f62f466a3f9d93990898b0ec79d7c974c1780d524a"

func valid() *Manifest {
	m := New()
	m.Models = []Model{{ID: "qwen3-0.6b-q4", Path: "models/qwen3-0.6b-q4.gguf", Size: 396705472, SHA256: goodHash,
		LicenseFile: "licenses/qwen3.txt", Source: "local"}}
	m.Runtimes = []Runtime{{OS: "windows", Arch: "amd64", Backend: "cpu", Path: "bin/windows/cpu", Version: "b12839"}}
	return m
}

func TestValidManifestPasses(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	if err := New().Validate(); err != nil {
		t.Fatalf("empty manifest rejected: %v", err)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Manifest)
		want   string
	}{
		{"newer format", func(m *Manifest) { m.FormatVersion = FormatVersion + 1 }, "newer"},
		{"old format", func(m *Manifest) { m.FormatVersion = 0 }, "unsupported"},
		{"empty id", func(m *Manifest) { m.Models[0].ID = "" }, "id"},
		{"bad id chars", func(m *Manifest) { m.Models[0].ID = "a b" }, "id"},
		{"duplicate id", func(m *Manifest) { m.Models = append(m.Models, m.Models[0]) }, "duplicate model"},
		{"absolute path", func(m *Manifest) { m.Models[0].Path = "/etc/model.gguf" }, "relative"},
		{"parent path", func(m *Manifest) { m.Models[0].Path = "../model.gguf" }, "relative"},
		{"nested parent path", func(m *Manifest) { m.Models[0].Path = "models/../../x.gguf" }, "relative"},
		{"backslash path", func(m *Manifest) { m.Models[0].Path = `models\x.gguf` }, "forward slashes"},
		{"drive letter path", func(m *Manifest) { m.Models[0].Path = "C:/x.gguf" }, "':'"},
		{"empty path", func(m *Manifest) { m.Models[0].Path = "" }, "empty"},
		{"zero size", func(m *Manifest) { m.Models[0].Size = 0 }, "size"},
		{"short hash", func(m *Manifest) { m.Models[0].SHA256 = "abc" }, "sha256"},
		{"uppercase hash", func(m *Manifest) { m.Models[0].SHA256 = strings.ToUpper(goodHash) }, "sha256"},
		{"bad license path", func(m *Manifest) { m.Models[0].LicenseFile = "../l.txt" }, "license_file"},
		{"bad os", func(m *Manifest) { m.Runtimes[0].OS = "beos" }, "os"},
		{"bad arch", func(m *Manifest) { m.Runtimes[0].Arch = "mips" }, "arch"},
		{"bad backend", func(m *Manifest) { m.Runtimes[0].Backend = "metal2" }, "backend"},
		{"duplicate runtime", func(m *Manifest) { m.Runtimes = append(m.Runtimes, m.Runtimes[0]) }, "duplicate runtime"},
		{"bad runtime path", func(m *Manifest) { m.Runtimes[0].Path = "../bin" }, "relative"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := valid()
			c.mutate(m)
			err := m.Validate()
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

func TestFind(t *testing.T) {
	m := valid()
	if md, ok := m.FindModel("qwen3-0.6b-q4"); !ok || md.Size != 396705472 {
		t.Fatalf("FindModel failed: %v %v", md, ok)
	}
	if _, ok := m.FindModel("nope"); ok {
		t.Fatal("FindModel found a missing model")
	}
	if rt, ok := m.FindRuntime("windows", "amd64", "cpu"); !ok || rt.Path != "bin/windows/cpu" {
		t.Fatalf("FindRuntime failed: %v %v", rt, ok)
	}
	if _, ok := m.FindRuntime("windows", "amd64", "cuda"); ok {
		t.Fatal("FindRuntime found a missing runtime")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := valid()
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 1 || got.Models[0] != want.Models[0] || got.Runtimes[0] != want.Runtimes[0] {
		t.Fatalf("round trip changed the manifest: %+v", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != FileName {
		t.Fatalf("Save left stray files in the pack: %v", entries)
	}
}

func TestSaveRefusesInvalid(t *testing.T) {
	dir := t.TempDir()
	m := valid()
	m.Models[0].SHA256 = "bad"
	if err := Save(dir, m); err == nil {
		t.Fatal("Save accepted an invalid manifest")
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Fatal("Save wrote a file for an invalid manifest")
	}
}

func TestReadRejectsUnknownFieldsAndTrailingData(t *testing.T) {
	if _, err := Read(strings.NewReader(`{"format_version":1,"models":[],"runtimes":[],"surprise":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := Read(strings.NewReader(`{"format_version":1,"models":[],"runtimes":[]} {}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
	if _, err := Read(strings.NewReader(`not json`)); err == nil {
		t.Fatal("garbage accepted")
	}
	m, err := Read(strings.NewReader(`{"format_version":1}`))
	if err != nil || m.Models == nil || m.Runtimes == nil {
		t.Fatalf("minimal manifest should load with empty lists: %v %+v", err, m)
	}
}
