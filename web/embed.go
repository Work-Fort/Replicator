//go:build !ui

// Package web holds the web UI, a module that Scope loads.
package web

import "io/fs"

// Files is nil when built without the "ui" tag: the daemon then says that it
// has no UI, and building it needs no Node.
func Files() fs.FS { return nil }
