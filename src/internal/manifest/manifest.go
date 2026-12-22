// Package manifest defines the pack.json format: which models and runtimes a
// pack contains, with sizes and hashes.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// FileName is the name of the manifest at the root of every pack.
const FileName = "pack.json"

// FormatVersion is the version of the pack.json format this code reads and writes.
const FormatVersion = 1

var (
	sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
	idRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

	validOS       = map[string]bool{"windows": true, "linux": true, "macos": true}
	validArch     = map[string]bool{"amd64": true, "arm64": true}
	validBackends = map[string]bool{"cpu": true, "cuda": true, "vulkan": true}
)

// Manifest describes everything a pack contains.
type Manifest struct {
	FormatVersion int       `json:"format_version"`
	Models        []Model   `json:"models"`
	Runtimes      []Runtime `json:"runtimes"`
}

// Model is one GGUF model file stored in the pack.
type Model struct {
	// ID is a short unique name, for example "qwen3-0.6b-q4".
	ID string `json:"id"`
	// Path is the model file, relative to the pack root, with forward slashes.
	Path string `json:"path"`
	// Size is the file size in bytes.
	Size int64 `json:"size"`
	// SHA256 is the lowercase hex SHA-256 of the file.
	SHA256 string `json:"sha256"`
	// LicenseFile is the model's license text inside the pack (optional).
	LicenseFile string `json:"license_file,omitempty"`
	// Source says where the model came from, for example "local" or "hf:user/repo/file.gguf".
	Source string `json:"source,omitempty"`
}

// Runtime is one llama.cpp build for a given system and backend.
type Runtime struct {
	// OS is "windows", "linux" or "macos".
	OS string `json:"os"`
	// Arch is "amd64" or "arm64".
	Arch string `json:"arch"`
	// Backend is "cpu", "cuda" or "vulkan".
	Backend string `json:"backend"`
	// Path is the folder holding llama-server, relative to the pack root.
	Path string `json:"path"`
	// Version is the llama.cpp release the build comes from, for example "b12839".
	Version string `json:"version,omitempty"`
	// LicenseFile is the runtime's license text inside the pack (optional).
	LicenseFile string `json:"license_file,omitempty"`
}

// New returns an empty manifest at the current format version.
func New() *Manifest {
	return &Manifest{FormatVersion: FormatVersion, Models: []Model{}, Runtimes: []Runtime{}}
}

// ValidRelPath reports whether p is a safe path inside a pack: relative, with
// forward slashes, no empty or ".." elements, no drive letters.
func ValidRelPath(p string) error {
	switch {
	case p == "":
		return errors.New("path is empty")
	case strings.Contains(p, `\`):
		return fmt.Errorf("path %q must use forward slashes", p)
	case strings.Contains(p, ":"):
		return fmt.Errorf("path %q must not contain ':'", p)
	case !fs.ValidPath(p) || p == ".":
		return fmt.Errorf("path %q must be relative and must not contain '..' or empty elements", p)
	}
	return nil
}

// Validate checks the manifest and returns the first problem found.
func (m *Manifest) Validate() error {
	if m.FormatVersion > FormatVersion {
		return fmt.Errorf("pack format version %d is newer than this tool understands (%d); update the tool",
			m.FormatVersion, FormatVersion)
	}
	if m.FormatVersion != FormatVersion {
		return fmt.Errorf("unsupported pack format version %d (expected %d)", m.FormatVersion, FormatVersion)
	}

	ids := map[string]bool{}
	for i, md := range m.Models {
		where := fmt.Sprintf("models[%d]", i)
		if !idRe.MatchString(md.ID) {
			return fmt.Errorf("%s: id %q must start with a letter or digit and use only letters, digits, '.', '_' or '-'", where, md.ID)
		}
		if ids[md.ID] {
			return fmt.Errorf("%s: duplicate model id %q", where, md.ID)
		}
		ids[md.ID] = true
		if err := ValidRelPath(md.Path); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if md.Size <= 0 {
			return fmt.Errorf("%s: size must be greater than zero", where)
		}
		if !sha256Re.MatchString(md.SHA256) {
			return fmt.Errorf("%s: sha256 must be 64 lowercase hex characters", where)
		}
		if md.LicenseFile != "" {
			if err := ValidRelPath(md.LicenseFile); err != nil {
				return fmt.Errorf("%s: license_file: %w", where, err)
			}
		}
	}

	seen := map[string]bool{}
	for i, rt := range m.Runtimes {
		where := fmt.Sprintf("runtimes[%d]", i)
		if !validOS[rt.OS] {
			return fmt.Errorf("%s: os %q must be windows, linux or macos", where, rt.OS)
		}
		if !validArch[rt.Arch] {
			return fmt.Errorf("%s: arch %q must be amd64 or arm64", where, rt.Arch)
		}
		if !validBackends[rt.Backend] {
			return fmt.Errorf("%s: backend %q must be cpu, cuda or vulkan", where, rt.Backend)
		}
		key := rt.OS + "/" + rt.Arch + "/" + rt.Backend
		if seen[key] {
			return fmt.Errorf("%s: duplicate runtime %s", where, key)
		}
		seen[key] = true
		if err := ValidRelPath(rt.Path); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if rt.LicenseFile != "" {
			if err := ValidRelPath(rt.LicenseFile); err != nil {
				return fmt.Errorf("%s: license_file: %w", where, err)
			}
		}
	}
	return nil
}

// FindModel returns the model with the given id.
func (m *Manifest) FindModel(id string) (Model, bool) {
	for _, md := range m.Models {
		if md.ID == id {
			return md, true
		}
	}
	return Model{}, false
}

// FindRuntime returns the runtime for the given system, architecture and backend.
func (m *Manifest) FindRuntime(os, arch, backend string) (Runtime, bool) {
	for _, rt := range m.Runtimes {
		if rt.OS == os && rt.Arch == arch && rt.Backend == backend {
			return rt, true
		}
	}
	return Runtime{}, false
}

// Read parses and validates a manifest. Unknown fields are rejected so that
// typos are caught instead of silently ignored.
func Read(r io.Reader) (*Manifest, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("reading %s: %w", FileName, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("reading %s: unexpected data after the JSON object", FileName)
	}
	if m.Models == nil {
		m.Models = []Model{}
	}
	if m.Runtimes == nil {
		m.Runtimes = []Runtime{}
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", FileName, err)
	}
	return &m, nil
}

// Load reads the manifest at the root of the pack folder.
func Load(packRoot string) (*Manifest, error) {
	f, err := os.Open(filepath.Join(packRoot, FileName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Read(f)
}

// Save validates the manifest and writes it to the root of the pack folder.
// The file is written to a temporary name first and then renamed, so a crash
// never leaves a half-written pack.json.
func Save(packRoot string, m *Manifest) error {
	if err := m.Validate(); err != nil {
		return fmt.Errorf("refusing to write invalid manifest: %w", err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(packRoot, FileName+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(packRoot, FileName)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}
