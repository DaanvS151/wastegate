// Package web holds Wastegate's interface: one HTML page, its stylesheet and
// script, and the logo. No build step and no dependencies: the app inlines
// them into a single page, which a static HTML report can carry offline too.
package web

import "embed"

// Files are the interface's files, by name: index.html, app.css, app.js and
// the images they use.
//
//go:embed index.html app.css app.js logo.webp logo-lg.webp mark.png
var Files embed.FS
