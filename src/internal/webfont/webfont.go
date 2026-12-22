// Package webfont holds the one typeface the wizard page and the launcher page
// use, Manrope, so that both pages look the same and need nothing from the
// network: the font files are embedded in the program and served from the
// page's own address.
//
// Manrope is licensed under the SIL Open Font License 1.1 (OFL.txt, also
// embedded). The two files are the "latin" and "latin-ext" subsets of the
// variable font, unchanged from Google Fonts, in WOFF2 format. Between them
// they cover English, Spanish and the other Western European languages; any
// other character falls back to the system font.
package webfont

import (
	"embed"
	"net/http"
	"strconv"
)

//go:embed manrope-latin.woff2 manrope-latin-ext.woff2 OFL.txt
var files embed.FS

// Paths are the addresses, relative to the page's own address, that Handler
// answers. The style sheets point to them.
var Paths = []string{"/fonts/manrope-latin.woff2", "/fonts/manrope-latin-ext.woff2"}

// Handler answers a GET for a path of Paths with the font file, and is meant
// to be registered once per path. It returns nil for any other path.
func Handler(path string) http.HandlerFunc {
	for _, p := range Paths {
		if p != path {
			continue
		}
		name := p[len("/fonts/"):]
		return func(w http.ResponseWriter, r *http.Request) {
			data, err := files.ReadFile(name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			h := w.Header()
			h.Set("Content-Type", "font/woff2")
			h.Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
		}
	}
	return nil
}

// License returns the text of the font's license.
func License() string {
	b, _ := files.ReadFile("OFL.txt")
	return string(b)
}
