// Package docs checks the repository's documentation: the required files
// exist, the README has its key sections, every relative link works, and
// everything in the repo is written in English.
package docs

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// requiredFiles must exist and carry real content. Later steps of the project
// extend this list as new documents are added.
var requiredFiles = []string{
	"README.md",
	"LICENSE",
	"NOTICE.md",
	"docs/usage.md",
	"docs/architecture.md",
	"docs/models-and-licenses.md",
	"docs/security-and-antivirus.md",
	"docs/decisions/0001-go-and-llama-cpp.md",
	"CONTRIBUTING.md",
	"SECURITY.md",
	"CODE_OF_CONDUCT.md",
	"CHANGELOG.md",
	".github/PULL_REQUEST_TEMPLATE.md",
	".github/ISSUE_TEMPLATE/bug_report.yml",
	".github/ISSUE_TEMPLATE/feature_request.yml",
	".github/ISSUE_TEMPLATE/config.yml",
	".github/workflows/ci.yml",
}

// privateFiles exist only in the full development repository. They are
// required there (it is recognised by AGENTS.md in the root) and are not
// required in the public copy, which is generated without them.
var privateFiles = []string{
	"AGENTS.md",
	"docs/release-checklist.md",
	"docs/release-process.md",
	"docs/vm-validation.md",
}

// plannedFiles are linked from the documents before they are written; a link to
// one of them is tolerated here, and requiredFiles guarantees they exist at the end.
var plannedFiles = map[string]bool{
	"CONTRIBUTING.md":    true,
	"SECURITY.md":        true,
	"CODE_OF_CONDUCT.md": true,
	"CHANGELOG.md":       true,
}

// readmeHeadings are the level-2 headings the README must contain.
var readmeHeadings = []string{
	"## What is portable-llm?",
	"## Who is it for?",
	"## Quick start",
	"## How a pack is laid out",
	"## FAQ",
	"## Troubleshooting",
	"## Status and limitations",
	"## License",
}

// minDocBytes is the least a real document can weigh: a stub is not enough.
const minDocBytes = 600

// spanishChars lists accented letters and Spanish punctuation (written as
// code points so this file itself stays plain ASCII).
var spanishChars = string([]rune{
	0xe1, 0xe9, 0xed, 0xf3, 0xfa, 0xf1, 0xfc, // a e i o u n u with accents
	0xc1, 0xc9, 0xcd, 0xd3, 0xda, 0xd1, 0xdc, // the same, uppercase
	0xbf, 0xa1, // inverted question and exclamation marks
})

var textExt = map[string]bool{
	".md": true, ".go": true, ".html": true, ".js": true, ".css": true,
	".ps1": true, ".json": true, ".yml": true, ".yaml": true, ".txt": true,
	".mod": true,
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("cannot read %s: %v", rel, err)
	}
	return string(b)
}

func TestRequiredFilesExist(t *testing.T) {
	root := repoRoot(t)
	all := append([]string{}, requiredFiles...)
	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); err == nil {
		all = append(all, privateFiles...) // private repository
	}
	for _, rel := range all {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("required file %s is missing: %v", rel, err)
			continue
		}
		if info.IsDir() {
			t.Errorf("%s is a folder, expected a file", rel)
			continue
		}
		if strings.HasSuffix(rel, ".md") && rel != "NOTICE.md" && rel != "AGENTS.md" &&
			!strings.HasPrefix(rel, ".github/") && info.Size() < minDocBytes {
			t.Errorf("%s is only %d bytes: it looks like a stub (minimum %d)", rel, info.Size(), minDocBytes)
		}
	}
}

func TestReadmeHasKeySections(t *testing.T) {
	readme := read(t, repoRoot(t), "README.md")
	last := -1
	for _, h := range readmeHeadings {
		idx := strings.Index(readme, "\n"+h+"\n")
		if idx < 0 {
			t.Errorf("README.md is missing the heading %q", h)
			continue
		}
		if idx < last {
			t.Errorf("README.md heading %q is out of order", h)
		}
		last = idx
	}
	if !strings.HasPrefix(readme, "# ") {
		t.Error("README.md must start with a level-1 title")
	}
}

// repoFiles walks the repository and returns the relative paths of its text
// files, skipping git data, build output and the private local/ folder.
func repoFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch rel {
			case ".git", ".workflow-gate", "local", "dist", "bin", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		base := filepath.Base(rel)
		if textExt[strings.ToLower(filepath.Ext(base))] || base == "LICENSE" || base == ".gitignore" ||
			base == ".gitattributes" || base == ".editorconfig" {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestEverythingIsEnglish(t *testing.T) {
	root := repoRoot(t)
	for _, rel := range repoFiles(t, root) {
		// docs/plan/ holds working notes that are not part of the public copy, so
		// it is the only path not checked.
		if strings.HasPrefix(rel, "docs/plan/") {
			continue
		}
		// These two files must hold Spanish graphics adapter names (the generic
		// Windows adapter on a Spanish system, and a decoding test with
		// accented names). They are data, not prose.
		if rel == "src/internal/hw/adapters.go" || rel == "src/internal/hw/adapters_test.go" {
			continue
		}
		for i, line := range strings.Split(read(t, root, rel), "\n") {
			if idx := strings.IndexAny(line, spanishChars); idx >= 0 {
				t.Errorf("%s:%d contains a non-English character (the repo is English only): %q", rel, i+1, line)
				break
			}
		}
	}
}

var linkRe = regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)

func TestRelativeLinksResolve(t *testing.T) {
	root := repoRoot(t)
	for _, rel := range repoFiles(t, root) {
		if !strings.HasSuffix(rel, ".md") {
			continue
		}
		dir := filepath.Dir(filepath.FromSlash(rel))
		inFence := false
		for i, line := range strings.Split(read(t, root, rel), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			for _, m := range linkRe.FindAllStringSubmatch(line, -1) {
				target := m[1]
				switch {
				case strings.HasPrefix(target, "http://"), strings.HasPrefix(target, "https://"),
					strings.HasPrefix(target, "mailto:"), strings.HasPrefix(target, "#"):
					continue
				}
				if hash := strings.Index(target, "#"); hash >= 0 {
					target = target[:hash]
				}
				if plannedFiles[filepath.Base(target)] {
					continue
				}
				if _, err := os.Stat(filepath.Join(root, dir, filepath.FromSlash(target))); err != nil {
					t.Errorf("%s:%d links to %q, which does not exist", rel, i+1, m[1])
				}
			}
		}
	}
}

func TestNoPersonalDataInDocs(t *testing.T) {
	root := repoRoot(t)
	email := regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	profile := regexp.MustCompile(`(?i)\b[A-Z]:[\\/]+Users[\\/]+`)
	for _, rel := range repoFiles(t, root) {
		if !strings.HasSuffix(rel, ".md") {
			continue
		}
		for i, line := range strings.Split(read(t, root, rel), "\n") {
			if email.MatchString(line) {
				t.Errorf("%s:%d contains an e-mail address", rel, i+1)
			}
			if profile.MatchString(line) {
				t.Errorf("%s:%d contains a user-profile path", rel, i+1)
			}
		}
	}
}

// TestPublicDocsDoNotMentionPrivateFiles keeps the documents readable in the
// public copy, which does not have the private files.
func TestPublicDocsDoNotMentionPrivateFiles(t *testing.T) {
	root := repoRoot(t)
	private := regexp.MustCompile(`AGENTS\.md|CLAUDE\.md|roadmap\.md|release-checklist\.md|release-process\.md|vm-validation\.md|docs/plan/|export-public\.sh`)
	for _, rel := range repoFiles(t, root) {
		if !strings.HasSuffix(rel, ".md") && !strings.HasSuffix(rel, ".yml") {
			continue
		}
		switch {
		case rel == "AGENTS.md", rel == "CLAUDE.md", rel == "docs/roadmap.md",
			rel == "docs/release-checklist.md", rel == "docs/release-process.md", rel == "docs/vm-validation.md",
			strings.HasPrefix(rel, "docs/plan/"), strings.HasPrefix(rel, ".claude/"):
			continue
		}
		for i, line := range strings.Split(read(t, root, rel), "\n") {
			if private.MatchString(line) {
				t.Errorf("%s:%d mentions a file that the public copy does not have: %q", rel, i+1, line)
			}
		}
	}
}
