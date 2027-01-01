package domain

import "context"

// BuildInfo says which build of replicator a process is.
type BuildInfo struct {
	// Version is the build version (set when the binary is built; "dev"
	// otherwise).
	Version string
	// GoVersion is the Go toolchain the binary was built with.
	GoVersion string
	// Revision is the commit the binary was built from, and Modified whether
	// the tree had changes then. Empty where the build does not record it.
	Revision string
	Modified bool
	// OS and Arch are what the binary was built for.
	OS, Arch string
}

// PrinterVersions is what the printer says it is: its model and name, and
// the versions of its firmware and hardware. It holds nothing that names
// one machine among others of its kind (no serial number, no address).
type PrinterVersions struct {
	Model string
	Name  string
	// Firmware is the firmware version (the OTA version); MCUFirmware and
	// SOCFirmware are those of its two processors, where the printer tells.
	Firmware    string
	MCUFirmware string
	SOCFirmware string
	// HardwareVersion and ProtocolVersion as the printer reports them.
	HardwareVersion string
	ProtocolVersion string
}

// DaemonVersions is the daemon's side of a versions report: which build it
// is, where its printer connection stands, and what the printer says it is.
type DaemonVersions struct {
	Build BuildInfo
	Link  LinkState
	// Printer is nil while the daemon is not connected to the printer, or
	// the printer did not answer; PrinterErr is why, in the second case.
	Printer    *PrinterVersions
	PrinterErr error
}

// DaemonVersionReader reads the daemon's side of a versions report.
type DaemonVersionReader interface {
	// DaemonVersions fails only when the daemon cannot be asked. A printer
	// that is not connected is not a failure: it is in the answer.
	DaemonVersions(ctx context.Context) (*DaemonVersions, error)
}

// Versions is the versions report: this process (the client), the daemon it
// talks to and the printer behind the daemon.
type Versions struct {
	Client BuildInfo
	// DaemonURL is where the client reaches the daemon.
	DaemonURL string
	// Daemon is nil when the daemon could not be asked; DaemonErr is why.
	Daemon    *DaemonVersions
	DaemonErr error
}

// Mismatch reports whether the client and the daemon are different versions
// of replicator. They are one binary and are meant to be the same build on both
// machines.
func (v Versions) Mismatch() bool {
	return v.Daemon != nil && v.Daemon.Build.Version != v.Client.Version
}
