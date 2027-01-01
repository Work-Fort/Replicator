// Command replicator is the one binary of the Elegoo Centauri Carbon 2
// tooling:
//
//	replicator daemon    the long-running service: it holds the single printer
//	                     connection and serves the REST API (status-only)
//	replicator wait      block until the print reaches a layer or a state
//	replicator status    what the daemon and the printer are doing
//	replicator version   the build version; with --all, the daemon's and the
//	                     printer's too
package main

import "github.com/Work-Fort/Replicator/internal/cli"

// Version is set at build time via -ldflags.
var Version = "dev"

func main() {
	cli.Version = Version
	cli.Execute()
}
