package webfont

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandlerServesBothFiles(t *testing.T) {
	for _, p := range Paths {
		h := Handler(p)
		if h == nil {
			t.Fatalf("no handler for %s", p)
		}
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", p, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "font/woff2" {
			t.Errorf("%s: content type %q", p, ct)
		}
		if body := rec.Body.Bytes(); len(body) < 1000 || string(body[:4]) != "wOF2" {
			t.Errorf("%s: not a WOFF2 file (%d bytes)", p, len(body))
		}
	}
}

func TestHandlerRefusesOtherPaths(t *testing.T) {
	for _, p := range []string{"/fonts/../app.js", "/fonts/other.woff2", "/", ""} {
		if Handler(p) != nil {
			t.Errorf("Handler(%q) must be nil", p)
		}
	}
}

func TestLicenseIsTheOFL(t *testing.T) {
	l := License()
	if !strings.Contains(l, "SIL OPEN FONT LICENSE Version 1.1") || !strings.Contains(l, "Manrope") {
		t.Fatal("the embedded license is not the Manrope OFL")
	}
}
