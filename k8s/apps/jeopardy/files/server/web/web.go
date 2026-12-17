// Package web holds the pages, scripts, styles and fonts, built into the
// binary.
package web

import "embed"

// Files are served as-is: no build step.
//
//go:embed *.html static
var Files embed.FS
