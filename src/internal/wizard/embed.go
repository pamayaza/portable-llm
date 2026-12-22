package wizard

import "embed"

// assets holds the three files of the wizard page. They are embedded at build
// time, so the page needs nothing from the network.
//
//go:embed index.html app.js style.css
var assets embed.FS
