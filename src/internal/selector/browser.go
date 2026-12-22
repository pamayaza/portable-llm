package selector

import "github.com/pamayaza/portable-llm/src/internal/browser"

// DefaultOpenBrowser opens url in the user's default browser. The command is
// started without a shell, so the URL is never interpreted.
func DefaultOpenBrowser(url string) error { return browser.OpenSystem(url) }
