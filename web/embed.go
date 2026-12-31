// Package web holds the static console files shipped in the executable.
package web

import "embed"

//go:embed index.html style.css theme.js icons.js app.js upload.js assistant.svg mark.svg
var Files embed.FS
