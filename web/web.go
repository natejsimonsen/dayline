// Package web is the interface: plain HTML, CSS and JavaScript, built into the
// binary. There is no build step; edit the files and restart.
package web

import "embed"

//go:embed *.html *.css *.js *.json *.svg *.png fonts js
var Files embed.FS
