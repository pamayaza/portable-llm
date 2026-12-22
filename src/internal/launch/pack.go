package launch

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
	"sort"
	"strings"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// pickModel returns the model with the given id. An empty id is accepted only
// when the pack holds exactly one model.
func pickModel(m *manifest.Manifest, id string) (manifest.Model, error) {
	ids := make([]string, 0, len(m.Models))
	for _, md := range m.Models {
		ids = append(ids, md.ID)
	}
	if id == "" {
		if len(m.Models) == 1 {
			return m.Models[0], nil
		}
		return manifest.Model{}, fmt.Errorf("no model was chosen; this pack holds: %s", listOrNone(ids))
	}
	md, ok := m.FindModel(id)
	if !ok {
		return manifest.Model{}, fmt.Errorf("model %q is not in this pack; available models: %s", id, listOrNone(ids))
	}
	return md, nil
}

// pickRuntime returns the runtime for the given system, architecture and backend.
func pickRuntime(m *manifest.Manifest, osName, arch, backend string) (manifest.Runtime, error) {
	arch = m.ArchFor(osName, arch)
	if rt, ok := m.FindRuntime(osName, arch, backend); ok {
		return rt, nil
	}
	var backends, all []string
	for _, rt := range m.Runtimes {
		all = append(all, rt.OS+"/"+rt.Arch+"/"+rt.Backend)
		if rt.OS == osName && rt.Arch == arch {
			backends = append(backends, rt.Backend)
		}
	}
	if len(backends) > 0 {
		return manifest.Runtime{}, fmt.Errorf("backend %q is not in this pack for %s/%s; available backends: %s",
			backend, osName, arch, listOrNone(backends))
	}
	return manifest.Runtime{}, fmt.Errorf("this pack has no runtime for %s/%s; available runtimes: %s",
		osName, arch, listOrNone(all))
}

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "(none)"
	}
	sorted := append([]string(nil), items...)
	sort.Strings(sorted)
	return strings.Join(sorted, ", ")
}

// packPath joins a manifest-relative path to the pack root and refuses any
// result that, after following symbolic links, lies outside the pack.
func packPath(root, rel string) (string, error) {
	if err := manifest.ValidRelPath(rel); err != nil {
		return "", err
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	realFull, err := filepath.EvalSymlinks(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return full, nil // the caller reports the missing file
		}
		return "", err
	}
	back, err := filepath.Rel(realRoot, realFull)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%q resolves outside the pack folder; refusing to use it", rel)
	}
	return full, nil
}

// checkModelFile verifies that the model file exists and has the size recorded
// in the manifest, and, when verifyHash is set, the recorded SHA-256.
func checkModelFile(ctx context.Context, root string, md manifest.Model, verifyHash bool) (string, error) {
	path, err := packPath(root, md.Path)
	if err != nil {
		return "", fmt.Errorf("model %q: %w", md.ID, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("model file %s is missing (model %q). The pack is incomplete or damaged: copy it again or rebuild it", path, md.ID)
		}
		return "", fmt.Errorf("cannot read model file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("model path %s is not a regular file", path)
	}
	if info.Size() != md.Size {
		return "", fmt.Errorf("model file %s has %d bytes but pack.json says %d. The copy is probably incomplete (is the USB stick full?): copy it again", path, info.Size(), md.Size)
	}
	if verifyHash {
		got, err := fileSHA256(ctx, path)
		if err != nil {
			return "", fmt.Errorf("hashing model file %s: %w", path, err)
		}
		if got != strings.ToLower(md.SHA256) {
			return "", fmt.Errorf("model file %s is corrupted: SHA-256 is %s but pack.json says %s. Copy the pack again", path, got, md.SHA256)
		}
	}
	return path, nil
}

// checkRuntimeDir returns the runtime folder and the llama-server executable
// inside it, after checking that both exist.
func checkRuntimeDir(root string, rt manifest.Runtime) (dir, exe string, err error) {
	dir, err = packPath(root, rt.Path)
	if err != nil {
		return "", "", fmt.Errorf("runtime %s/%s/%s: %w", rt.OS, rt.Arch, rt.Backend, err)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("runtime folder %s is missing. The pack is incomplete or damaged: copy it again or rebuild it", dir)
	}
	name := "llama-server"
	if rt.OS == "windows" {
		name += ".exe"
	}
	exe = filepath.Join(dir, name)
	st, err := os.Stat(exe)
	if err != nil || !st.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s was not found in %s. The pack is incomplete or damaged: copy it again or rebuild it", name, dir)
	}
	return dir, exe, nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func fileSHA256(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, ctxReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
