// Package web embeds the browser frontend into the executable.
package web

import "embed"

//go:embed *.html css/*.css js/*.js
var FS embed.FS
