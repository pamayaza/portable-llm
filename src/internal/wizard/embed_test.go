package wizard

import (
	"regexp"
	"strings"
	"testing"
)

// allowedURLPrefix is the only http(s) URL the embedded files may hold: the
// link to a model page, written as an <a href> and never fetched.
const allowedURLPrefix = "https://huggingface.co/"

var urlRe = regexp.MustCompile(`(?i)https?://[^\s"'<>)]*`)

// disallowedURLs returns every http:// or https:// URL in text that does not
// start with allowedURLPrefix.
func disallowedURLs(text string) []string {
	var bad []string
	for _, u := range urlRe.FindAllString(text, -1) {
		if !strings.HasPrefix(u, allowedURLPrefix) {
			bad = append(bad, u)
		}
	}
	return bad
}

// TestDisallowedURLs shows that only the Hugging Face prefix passes.
func TestDisallowedURLs(t *testing.T) {
	ok := []string{
		`a.href = "https://huggingface.co/" + repo;`,
		`https://huggingface.co/org/model`,
		`no url here`,
	}
	for _, s := range ok {
		if got := disallowedURLs(s); len(got) != 0 {
			t.Errorf("%q should pass, got %v", s, got)
		}
	}
	bad := []string{
		`x = "https://example.com/a"`,
		`x = "http://huggingface.co/"`,
		`x = "https://huggingface.co.evil.net/"`,
		`x = "https://cdn.example.org/lib.js"`,
		`x = "HTTPS://example.com/"`,
	}
	for _, s := range bad {
		if len(disallowedURLs(s)) == 0 {
			t.Errorf("%q should be rejected", s)
		}
	}
}

// TestEmbeddedUI checks the three files of the page: they exist, they are
// plain ASCII, they load nothing from the network, they use no inline code or
// style (the Content-Security-Policy would block it), and the script only
// looks up ids that the page or the script itself defines.
func TestEmbeddedUI(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := assets.ReadFile(name)
		if err != nil {
			t.Fatalf("the embedded file %s cannot be read: %v", name, err)
		}
		return string(b)
	}
	files := map[string]string{}
	for _, name := range []string{"index.html", "app.js", "style.css"} {
		files[name] = read(name)
	}

	styleAttr := regexp.MustCompile(`(?i)\sstyle\s*=\s*["']`)
	inlineScript := regexp.MustCompile(`(?is)<script\b([^>]*)>`)
	for name, text := range files {
		if strings.TrimSpace(text) == "" {
			t.Errorf("%s is empty", name)
			continue
		}
		for i, r := range text {
			if r > 0x7e || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') {
				t.Errorf("%s has a character outside printable ASCII at byte %d (U+%04X)", name, i, r)
				break
			}
		}
		for _, bad := range []string{"eval(", "innerHTML"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
		for _, u := range disallowedURLs(text) {
			t.Errorf("%s contains the URL %q; only the prefix %s is allowed", name, u, allowedURLPrefix)
		}
		if styleAttr.MatchString(text) {
			t.Errorf("%s has a style= attribute", name)
		}
		if strings.Contains(strings.ToLower(text), "<style") {
			t.Errorf("%s has a <style element", name)
		}
		for _, m := range inlineScript.FindAllStringSubmatch(text, -1) {
			if !regexp.MustCompile(`(?i)\bsrc\s*=`).MatchString(m[1]) {
				t.Errorf("%s has an inline <script element: %s", name, m[0])
			}
		}
	}

	html, js := files["index.html"], files["app.js"]
	if !regexp.MustCompile(`(?i)<html[^>]*\slang="en"`).MatchString(html) {
		t.Error(`index.html lacks lang="en" on <html>`)
	}
	if !regexp.MustCompile(`(?i)<link[^>]*\bhref="/style\.css"`).MatchString(html) {
		t.Error("index.html does not link /style.css")
	}
	if !regexp.MustCompile(`(?i)<script[^>]*\bsrc="/app\.js"`).MatchString(html) {
		t.Error("index.html does not load /app.js")
	}

	// Ids defined by the page.
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?i)\sid="([^"]+)"`).FindAllStringSubmatch(html, -1) {
		if defined[m[1]] {
			t.Errorf("index.html defines the id %q twice", m[1])
		}
		defined[m[1]] = true
	}
	// Ids the script creates itself: `x.id = "name"` and setAttribute("id", "name").
	created := map[string]bool{}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`\.id\s*=\s*"([^"]+)"`),
		regexp.MustCompile(`setAttribute\(\s*"id"\s*,\s*"([^"]+)"`),
	} {
		for _, m := range re.FindAllStringSubmatch(js, -1) {
			created[m[1]] = true
		}
	}

	// Ids the script looks up: through document.getElementById directly, or
	// through the short helper that wraps it ($ and setText in app.js).
	if !strings.Contains(js, "document.getElementById") {
		t.Fatal("app.js never calls document.getElementById, so this test cannot find its lookups")
	}
	looked := map[string]bool{}
	prefixes := map[string]bool{}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`getElementById\(\s*"([^"]+)"\s*\)`),
		regexp.MustCompile(`\$\(\s*"([^"]+)"\s*\)`),
		regexp.MustCompile(`setText\(\s*"([^"]+)"\s*,`),
	} {
		for _, m := range re.FindAllStringSubmatch(js, -1) {
			looked[m[1]] = true
		}
	}
	// Ids built from a fixed start and a number, such as $("step-" + n).
	for _, m := range regexp.MustCompile(`(?:getElementById|\$|setText)\(\s*"([^"]+)"\s*\+`).FindAllStringSubmatch(js, -1) {
		prefixes[m[1]] = true
	}
	if len(looked) < 10 {
		t.Fatalf("only %d ids were found in app.js: the extraction does not match the script", len(looked))
	}
	for id := range looked {
		if !defined[id] && !created[id] {
			t.Errorf("app.js looks up the id %q, which neither index.html nor app.js defines", id)
		}
	}
	for prefix := range prefixes {
		found := false
		for id := range defined {
			found = found || strings.HasPrefix(id, prefix)
		}
		for id := range created {
			found = found || strings.HasPrefix(id, prefix)
		}
		if !found {
			t.Errorf("app.js looks up ids that start with %q, but no id of the page does", prefix)
		}
	}
}

// TestEmbeddedUIAccessibilityAndGuidance pins the fixes of the UI review: the
// progress box is not a live region (it changes every poll), the log does not
// speak, a model id message is rebuilt with its row, the Advanced box opens
// when it holds the way out of a plan error, and the page trades its one-time
// address key for the session key.
func TestEmbeddedUIAccessibilityAndGuidance(t *testing.T) {
	read := func(name string) string {
		b, err := assets.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	html, js := read("index.html"), read("app.js")

	if m := regexp.MustCompile(`<div id="run-status"[^>]*>`).FindString(html); m == "" || strings.Contains(m, "aria-live") || strings.Contains(m, "role=") {
		t.Errorf("the progress box must not be a live region: %q", m)
	}
	if m := regexp.MustCompile(`<div id="log"[^>]*>`).FindString(html); !strings.Contains(m, `aria-live="off"`) {
		t.Errorf("the log must not announce every line: %q", m)
	}
	for _, want := range []string{
		"idRows.push(",                // renderChosen shows the id messages of every row
		"if (p.needsReuse)",           // the plan error that needs the Advanced box opens it
		`"X-Wizard-Launch"`,           // the page trades the one-time key of the address
		"announce(title)",             // progress is spoken on a step change only
		"if (n.textContent !== text)", // setText does not rewrite an unchanged text
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
	// The way out of a plan error is where the message says it is.
	if !strings.Contains(html, `<details id="adv-4"`) || !strings.Contains(html, "Add to the pack already in this folder") {
		t.Error("the Advanced box with the reuse option is missing")
	}
}

// TestPageAddsNoSystemDriveWarning: the server already words the warning for
// the system drive (see TestDrives), so a second one from the page showed the
// same thing twice.
func TestPageAddsNoSystemDriveWarning(t *testing.T) {
	b, err := assets.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "This is your system drive") {
		t.Error("app.js adds its own system drive warning on top of the server's")
	}
}
