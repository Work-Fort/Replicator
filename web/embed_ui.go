//go:build ui

// Package web holds the web UI, a module that Scope loads.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Files are what `pnpm build` built in this directory, which has to come
// before a build with the "ui" tag.
func Files() fs.FS {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the name is a valid one
	}
	return files
}
