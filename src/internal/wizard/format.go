package wizard

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/pamayaza/portable-llm/src/internal/diskformat"
	"github.com/pamayaza/portable-llm/src/internal/drives"
)

type formatRequest struct {
	Path       string `json:"path"`
	FileSystem string `json:"filesystem"`
	Label      string `json:"label"`
	Confirm    string `json:"confirm"`
	// Size, CurrentFS and CurrentLabel are the drive as the page showed it.
	Size         uint64 `json:"size"`
	CurrentFS    string `json:"currentFilesystem"`
	CurrentLabel string `json:"currentLabel"`
}

// canFormat reports whether the page may offer to format drive d: Windows
// only (see package diskformat), a removable drive, never the system drive.
func (a *app) canFormat(d drives.Drive) bool {
	return a.o.HostOS == "windows" && d.Removable && !d.System
}

// handleFormat erases a removable drive and creates a new file system on it.
// Every rule is checked again here, against a fresh list of the drives: what
// the page showed a moment ago does not count.
func (a *app) handleFormat(w http.ResponseWriter, r *http.Request) {
	var req formatRequest
	if status, msg := decodeBody(w, r, &req); msg != "" {
		writeError(w, status, msg)
		return
	}
	list, err := a.o.Drives()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "The wizard could not list the drives of this computer ("+a.say(err)+"), so it will not format anything.")
		return
	}
	busy := busyPaths(a.o.ExeDir, a.o.SystemRoot)
	d, label, err := diskformat.Check(a.o.HostOS, diskformat.Request{
		Path: req.Path, FS: diskformat.FS(req.FileSystem), Label: req.Label, Confirm: req.Confirm,
		Size: req.Size, CurrentFS: req.CurrentFS, CurrentLabel: req.CurrentLabel,
	}, list, a.o.SystemRoot, busy)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Nothing was formatted: "+err.Error()+".")
		return
	}

	a.mu.Lock()
	switch {
	case a.running != nil:
		a.mu.Unlock()
		writeError(w, http.StatusConflict, "A build is running. Wait for it to finish, or cancel it, before formatting a drive.")
		return
	case a.formatting:
		a.mu.Unlock()
		writeError(w, http.StatusConflict, "A drive is already being formatted.")
		return
	case a.ctx.Err() != nil:
		a.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "The wizard is shutting down.")
		return
	}
	a.formatting = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.formatting = false
		a.mu.Unlock()
	}()

	a.logf("Formatting drive %s as %s (name %q).\n", d.Path, req.FileSystem, label)
	format := a.o.Format
	if format == nil {
		format = diskformat.Run
	}
	// The format must not stop because the page was closed or reloaded: killing
	// the program that waits would leave the elevated one erasing the drive
	// while the wizard thinks it is free again. The request keeps its values.
	if err := format(context.WithoutCancel(r.Context()), d, diskformat.FS(req.FileSystem), label); err != nil {
		writeError(w, http.StatusInternalServerError, "The drive was not formatted: "+a.say(err)+".")
		return
	}
	a.forgetDrive(d.Path)
	a.logf("Drive %s formatted.\n", d.Path)
	writeJSON(w, http.StatusOK, map[string]string{"path": d.Path, "label": label})
}

// busyPaths lists the paths the wizard is using: the given ones, the folder it
// was started in, and where each of them really is once links are followed (a
// junction or a link can put the running program on another drive).
func busyPaths(paths ...string) []string {
	if wd, err := os.Getwd(); err == nil {
		paths = append(paths, wd)
	}
	out := append([]string(nil), paths...)
	for _, p := range paths {
		if p == "" {
			continue
		}
		if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
			out = append(out, real)
		}
	}
	return out
}

// forgetDrive drops what this session remembers about packs on a drive that
// has just been erased.
func (a *app) forgetDrive(root string) {
	prefix := strings.ToUpper(strings.TrimSuffix(strings.TrimSuffix(root, `\`), "/"))
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.owned {
		if strings.HasPrefix(strings.ToUpper(k), prefix) {
			delete(a.owned, k)
		}
	}
	for k := range a.installed {
		if strings.HasPrefix(strings.ToUpper(k), prefix) {
			delete(a.installed, k)
		}
	}
}

// formatFunc is the type of Options.Format.
type formatFunc = func(ctx context.Context, d drives.Drive, fs diskformat.FS, label string) error
