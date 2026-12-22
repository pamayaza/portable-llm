package pack

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/pamayaza/portable-llm/src/internal/manifest"
)

// skillsReadme and modsReadme are written into the skills/ and mods/ folders
// of a new pack, unless a README.md is already there.
const skillsReadme = `# Skills

This folder is for skills: instructions the model can read.

A skill is one Markdown file (.md) with a short name and the steps to follow,
for example ` + "`translate-to-english.md`" + `:

    # Translate to English
    1. Read the text the user gives you.
    2. Answer only with the English translation.

Tick "Let the model read files" on the page llm-run opens (or start llm-run with
--skills) so the model can read these files, then ask for one in the chat:
"Read the file <this folder>/translate-to-english.md and follow it."

That box and --skills turn on llama-server's experimental read-only tools. They read any file
your user can read on this PC, not only the files in this folder. Use them only
with models you trust.
`

const modsReadme = `# Mods

This folder is reserved for extensions that may come in a future version.

Nothing in this folder is run today, and llm-run never starts a program from
it. A future version will not run anything from here by default either: it
would need an option you choose on purpose.

Do not put programs from people you do not trust on a USB stick you plug into
other computers.
`

// Init creates the pack folder layout under root: root itself, models/,
// licenses/, bin/, skills/ and mods/ (the last two with a README.md), plus an
// empty but valid pack.json when there is none.
//
// Init is idempotent and never overwrites an existing pack.json or README.md.
func Init(root string) error {
	if root == "" {
		return errors.New("pack folder is required: say where the pack should be created")
	}
	for _, dir := range []string{root, filepath.Join(root, "models"), filepath.Join(root, "licenses"), filepath.Join(root, "bin"),
		filepath.Join(root, "skills"), filepath.Join(root, "mods")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("cannot create folder %q: %w", dir, err)
		}
	}
	for name, text := range map[string]string{"skills": skillsReadme, "mods": modsReadme} {
		if err := writeReadme(filepath.Join(root, name), text); err != nil {
			return err
		}
	}
	_, err := os.Lstat(filepath.Join(root, manifest.FileName))
	switch {
	case err == nil:
		return nil // keep the existing manifest untouched
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("cannot check for an existing %s in %q: %w", manifest.FileName, root, err)
	}
	if err := manifest.Save(root, manifest.New()); err != nil {
		return fmt.Errorf("cannot write %s in %q: %w", manifest.FileName, root, err)
	}
	return nil
}

// writeReadme writes README.md into dir unless the file exists. A folder that
// is a link is refused, so nothing is written outside the pack.
func writeReadme(dir, text string) error {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		return fmt.Errorf("%s is not a normal folder; remove or rename it", dir)
	}
	path := filepath.Join(dir, "README.md")
	if _, err := os.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot check for %s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return fmt.Errorf("cannot write %s: %w", path, err)
	}
	return nil
}
