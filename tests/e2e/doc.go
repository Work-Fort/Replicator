// Package e2e holds the end-to-end tests of replicator: they build the real binary
// and run its commands (the daemon, wait, status and the others) as child
// processes against an in-process fake printer (its MQTT broker and a
// stand-in for its HTTP service). The daemon alone is pointed at the printer;
// the other commands run as a client machine does, in a sandbox of their own.
// The tests are Linux-only (see the README's Tests section).
package e2e
