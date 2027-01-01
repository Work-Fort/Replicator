package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Build is which build of replicator a process is.
type Build struct {
	Version   string `json:"version"`
	GoVersion string `json:"go_version,omitempty" doc:"the Go toolchain the binary was built with"`
	Revision  string `json:"revision,omitempty" doc:"the commit the binary was built from, where the build recorded it"`
	Modified  bool   `json:"modified,omitempty" doc:"the tree had uncommitted changes when the binary was built"`
	OS        string `json:"os,omitempty"`
	Arch      string `json:"arch,omitempty"`
}

// BuildOf is the API's representation of a build.
func BuildOf(b domain.BuildInfo) Build {
	return Build{Version: b.Version, GoVersion: b.GoVersion, Revision: b.Revision, Modified: b.Modified, OS: b.OS, Arch: b.Arch}
}

func (b Build) toDomain() domain.BuildInfo {
	return domain.BuildInfo{Version: b.Version, GoVersion: b.GoVersion, Revision: b.Revision, Modified: b.Modified, OS: b.OS, Arch: b.Arch}
}

// PrinterVersions is what the printer says it is. It holds neither the
// serial number nor an address.
type PrinterVersions struct {
	Model           string `json:"model"`
	Name            string `json:"name"`
	Firmware        string `json:"firmware" doc:"the firmware (OTA) version"`
	MCUFirmware     string `json:"mcu_firmware,omitempty"`
	SOCFirmware     string `json:"soc_firmware,omitempty"`
	HardwareVersion string `json:"hardware_version,omitempty"`
	ProtocolVersion string `json:"protocol_version,omitempty"`
}

// Versions is the daemon's side of a versions report. It holds no secret.
type Versions struct {
	Daemon Build `json:"daemon"`
	Link   Link  `json:"link" doc:"the daemon's printer connection"`
	// Printer is absent while the daemon is not connected to the printer,
	// or the printer did not answer.
	Printer      *PrinterVersions `json:"printer,omitempty"`
	PrinterError string           `json:"printer_error,omitempty" doc:"why a connected printer's versions are missing"`
}

// VersionsOf is the API's representation of the daemon's side of a versions
// report.
func VersionsOf(v *domain.DaemonVersions) Versions {
	out := Versions{Daemon: BuildOf(v.Build), Link: linkOf(v.Link)}
	if p := v.Printer; p != nil {
		out.Printer = &PrinterVersions{
			Model: p.Model, Name: p.Name, Firmware: p.Firmware, MCUFirmware: p.MCUFirmware, SOCFirmware: p.SOCFirmware,
			HardwareVersion: p.HardwareVersion, ProtocolVersion: p.ProtocolVersion,
		}
	}
	if v.PrinterErr != nil {
		out.PrinterError = domain.PublicMessage(v.PrinterErr)
	}
	return out
}

func (v Versions) toDomain() *domain.DaemonVersions {
	out := &domain.DaemonVersions{Build: v.Daemon.toDomain(), Link: v.Link.toDomain()}
	if p := v.Printer; p != nil {
		out.Printer = &domain.PrinterVersions{
			Model: p.Model, Name: p.Name, Firmware: p.Firmware, MCUFirmware: p.MCUFirmware, SOCFirmware: p.SOCFirmware,
			HardwareVersion: p.HardwareVersion, ProtocolVersion: p.ProtocolVersion,
		}
	}
	if v.PrinterError != "" {
		out.PrinterErr = &domain.Error{Kind: domain.ErrUnavailable, Msg: v.PrinterError}
	}
	return out
}

// VersionsOutput is the response of GET /v1/versions.
type VersionsOutput struct {
	Body Versions
}

func registerVersionRoutes(api huma.API, versions domain.DaemonVersionReader) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/versions",
		OperationID: "get-versions",
		Summary:     "The daemon's build, its printer connection and the printer's model and firmware versions",
		Description: "For troubleshooting. It answers whether the printer is connected or not; the printer's part is there while it is.",
	}, func(ctx context.Context, _ *struct{}) (*VersionsOutput, error) {
		v, err := versions.DaemonVersions(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &VersionsOutput{Body: VersionsOf(v)}, nil
	})
}

var _ domain.DaemonVersionReader = (*Client)(nil)

// DaemonVersions asks the daemon for its side of a versions report. A
// daemon of a build that has no such route yet still says which version it
// is and where its printer connection stands (GET /v1/info), which is what
// a mismatch of versions is told by; the printer's versions are then
// missing, with the reason.
//
// It fails, in words for the user, when the daemon does not answer or
// answers with an error.
func (c *Client) DaemonVersions(ctx context.Context) (*domain.DaemonVersions, error) {
	var out Versions
	err := c.get(ctx, "/v1/versions", nil, &out)
	if err == nil {
		return out.toDomain(), nil
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		info, ierr := c.Info(ctx)
		if ierr != nil {
			return nil, c.explain(ierr)
		}
		v := &domain.DaemonVersions{Build: domain.BuildInfo{Version: info.Version}, Link: info.Printer.toDomain()}
		if v.Link.Up() {
			v.PrinterErr = &domain.Error{Kind: domain.ErrUnavailable, Msg: "this daemon's version does not report the printer's versions"}
		}
		return v, nil
	}
	return nil, c.explain(err)
}

// explain words a failure to ask the daemon for a user.
func (c *Client) explain(err error) error {
	var ae *APIError
	switch {
	case errors.Is(err, ErrUnreachable):
		return &domain.Error{Kind: domain.ErrNotConnected, Cause: err,
			Msg: "the replicator daemon is not reachable at " + c.base + "; start it with `replicator daemon` (or its systemd unit), or set url to where it runs"}
	case errors.Is(err, context.DeadlineExceeded):
		return &domain.Error{Kind: domain.ErrNotConnected, Cause: err, Msg: "the replicator daemon at " + c.base + " did not answer"}
	case errors.As(err, &ae):
		return &domain.Error{Kind: domain.ErrUnavailable, Cause: err,
			Msg: "the replicator daemon at " + c.base + " answered HTTP " + http.StatusText(ae.Status) + "; check that url points at a replicator daemon"}
	}
	return &domain.Error{Kind: domain.ErrUnavailable, Cause: err, Msg: "asking the replicator daemon at " + c.base + " failed"}
}
