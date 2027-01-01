package service

import (
	"context"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// versionsTimeout bounds how long a versions report waits for the daemon
// (and, through it, the printer). The report is for troubleshooting: a
// daemon that hangs is an answer too.
const versionsTimeout = 10 * time.Second

// LinkReader says where the daemon's printer connection stands.
type LinkReader interface {
	Latest() StatusUpdate
}

// DaemonVersionsConfig configures a DaemonVersionService. Every field is
// required.
type DaemonVersionsConfig struct {
	// Build is the daemon's own build.
	Build domain.BuildInfo
	// Link is the state of the printer connection.
	Link LinkReader
	// Printer asks the printer what it is.
	Printer domain.AttributesReader
}

// DaemonVersionService is the daemon's side of a versions report. It runs
// in the daemon, over the printer connection.
type DaemonVersionService struct {
	cfg DaemonVersionsConfig
}

// NewDaemonVersionService returns the service.
func NewDaemonVersionService(cfg DaemonVersionsConfig) *DaemonVersionService {
	return &DaemonVersionService{cfg: cfg}
}

var _ domain.DaemonVersionReader = (*DaemonVersionService)(nil)

// DaemonVersions never fails: the printer is asked only while the daemon is
// connected to it, and a printer that does not answer is reported in
// PrinterErr.
func (s *DaemonVersionService) DaemonVersions(ctx context.Context) (*domain.DaemonVersions, error) {
	out := &domain.DaemonVersions{Build: s.cfg.Build, Link: s.cfg.Link.Latest().Link}
	if !out.Link.Up() {
		return out, nil
	}
	a, err := s.cfg.Printer.Attributes(ctx)
	if err != nil {
		out.PrinterErr = err
		return out, nil
	}
	out.Printer = &domain.PrinterVersions{
		Model:           a.MachineModel,
		Name:            a.Hostname,
		Firmware:        a.SoftwareVersion.OTAVersion,
		MCUFirmware:     a.SoftwareVersion.MCUVersion,
		SOCFirmware:     a.SoftwareVersion.SOCVersion,
		HardwareVersion: a.HardwareVersion,
		ProtocolVersion: a.ProtocolVersion,
	}
	return out, nil
}

// VersionsConfig configures a VersionService. Every field is required.
type VersionsConfig struct {
	// Client is this process's build.
	Client domain.BuildInfo
	// DaemonURL is where this process reaches the daemon.
	DaemonURL string
	// Daemon asks the daemon for its side.
	Daemon domain.DaemonVersionReader
}

// VersionService puts the versions report together where a client runs (an
// admin command): its own build, and the daemon's side from the
// daemon.
type VersionService struct {
	cfg VersionsConfig
}

// NewVersionService returns the service.
func NewVersionService(cfg VersionsConfig) *VersionService {
	return &VersionService{cfg: cfg}
}

// Versions never fails: the client's part is always there, and a daemon
// that cannot be asked (in time) is reported in DaemonErr.
func (s *VersionService) Versions(ctx context.Context) domain.Versions {
	out := domain.Versions{Client: s.cfg.Client, DaemonURL: s.cfg.DaemonURL}
	ctx, cancel := context.WithTimeout(ctx, versionsTimeout)
	defer cancel()
	out.Daemon, out.DaemonErr = s.cfg.Daemon.DaemonVersions(ctx)
	if out.DaemonErr != nil {
		out.Daemon = nil
	}
	return out
}
