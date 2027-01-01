package domain

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// The printer ports. The protocol client in infra/printer implements all of
// them; each consumer takes only the ones it calls.

// StatusReader reads the printer's status.
type StatusReader interface {
	// Status fetches the full status from the printer.
	Status(ctx context.Context) (*Status, error)
	// LatestStatus returns the most recent pushed, merged status without a
	// round trip, or nil if none has arrived on the current connection.
	LatestStatus(ctx context.Context) *Status
}

// StatusFollower follows the live status without sending a command.
type StatusFollower interface {
	LatestStatus(ctx context.Context) *Status
	// Connected reports whether the printer connection is up.
	Connected(ctx context.Context) bool
}

// AttributesReader reads the printer's attributes: its model, its name and
// its versions.
type AttributesReader interface {
	Attributes(ctx context.Context) (*Attributes, error)
}

// PrinterInfoReader reads what the printer says about itself.
type PrinterInfoReader interface {
	AttributesReader
	DiskInfo(ctx context.Context) (*DiskInfo, error)
	History(ctx context.Context) (*History, error)
}

// CanvasReader reads the Canvas: its spools, the active one and auto-refill.
type CanvasReader interface {
	CanvasStatus(ctx context.Context) (*CanvasInfo, error)
}

// FileLister lists the print files on the printer.
type FileLister interface {
	ListFiles(ctx context.Context, p FileListParams) (*FileList, error)
}

// FileReader reads the print files on the printer.
type FileReader interface {
	FileLister
	// FileDetail fails with ErrFileNotFound for a file that is not there.
	FileDetail(ctx context.Context, storage Storage, filename, dir string) (*FileDetail, error)
	// FileThumbnail returns the preview as the printer sends it (base64). It
	// fails with ErrNoThumbnail for a file that has none.
	FileThumbnail(ctx context.Context, storage Storage, filename string) (string, error)
}

// FileWriter changes the print files on the printer.
type FileWriter interface {
	// UploadFile sends a local file to the printer's internal storage as name.
	UploadFile(ctx context.Context, path, name string, opts *UploadOptions) error
	DeleteFiles(ctx context.Context, storage Storage, paths []string) error
}

// PrintController starts and controls a print.
type PrintController interface {
	// StartPrint fails with ErrBedMeshMissing when the printer has no bed
	// mesh and was not told to level.
	StartPrint(ctx context.Context, p StartPrintParams) error
	PausePrint(ctx context.Context) error
	ResumePrint(ctx context.Context) error
	StopPrint(ctx context.Context) error
	EmergencyStop(ctx context.Context) error
}

// MachineController sets the heaters, fans, light and speed, and moves the axes.
type MachineController interface {
	SetTemperature(ctx context.Context, p TemperatureParams) error
	SetFans(ctx context.Context, p FanParams) error
	SetLight(ctx context.Context, on bool) error
	SetSpeedMode(ctx context.Context, mode SpeedMode) error
	HomeAxes(ctx context.Context, axes string) error
	MoveAxis(ctx context.Context, axis string, distance float64) error
}

// FilamentController drives the Canvas. trayID is 0-based: 0 is Spool 1.
type FilamentController interface {
	SetAutoRefill(ctx context.Context, enable bool) error
	LoadFilament(ctx context.Context, canvasID, trayID int) error
	UnloadFilament(ctx context.Context, canvasID, trayID int) error
}

// Camera takes a picture with the chamber camera.
type Camera interface {
	Snapshot(ctx context.Context) ([]byte, error)
}

// PrinterConnector opens the printer connection.
type PrinterConnector interface {
	// Connect dials the printer unless the connection is already open. It
	// fails with ErrTooManyClients when the printer's client limit is
	// reached and ErrUnauthorized for a wrong access code.
	Connect(ctx context.Context) error
}

// PrinterReader is what only reads from the printer: no method of it
// commands the printer or writes to it. The status-only daemon hands its
// services and its API nothing wider.
type PrinterReader interface {
	StatusReader
	PrinterInfoReader
	CanvasReader
	FileReader
	FileDownloader
}

// Printer is every printer port, for the composition root. Consumers take
// the individual ports, not Printer.
type Printer interface {
	PrinterConnector
	StatusReader
	PrinterInfoReader
	CanvasReader
	FileReader
	FileWriter
	PrintController
	MachineController
	FilamentController
	Camera
	TimelapseGenerator
	FileDownloader
	io.Closer
}

// Connection describes an open printer connection.
type Connection struct {
	Host     string
	ClientID string
}

// StreamHandler receives the events of one StatusStream connection.
type StreamHandler struct {
	// OnConnected is called once, when the connection is up.
	OnConnected func(Connection)
	// OnStatus is called with the merged status after every full status and
	// every pushed change. Calls are serialized.
	OnStatus func(*Status)
}

// StatusStream delivers the printer's status over one connection.
type StatusStream interface {
	// Stream dials the printer and feeds h until the connection is lost or
	// ctx is done, then closes the connection. It returns the dial error
	// (OnConnected was never called), the reason the connection dropped, or
	// ctx's error.
	Stream(ctx context.Context, h StreamHandler) error
}

// PrinterEndpoint is what it takes to reach a printer.
type PrinterEndpoint struct {
	Host string
	// Port is the port of the printer's MQTT broker; 0 is the standard one.
	Port int
	// AccessCode is the printer's LAN access code. It is never logged.
	AccessCode string
	// SerialNumber is optional; the client fetches it when it is empty.
	SerialNumber string
}

// PrinterDirectory looks printers up in a list kept elsewhere (ElegooSlicer's
// printer list).
type PrinterDirectory interface {
	// Lookup returns the entry for host. It fails if the list has no such
	// printer. The entry's access code and serial number may be empty.
	Lookup(ctx context.Context, host string) (*SlicerPrinter, error)
	// Sole returns the list's only Centauri Carbon 2. It fails if there is
	// none or more than one. The entry's access code and serial number may be
	// empty.
	Sole(ctx context.Context) (*SlicerPrinter, error)
}

// SplitPrinterAddress splits a printer address into its host and the port
// of its MQTT broker: "printer.example", "192.0.2.10:1883", "[2001:db8::1]:1883".
// Without a port, port is 0 (the standard one).
func SplitPrinterAddress(addr string) (host string, port int, err error) {
	addr = strings.TrimSpace(addr)
	// No colon: a name or an IPv4 address. More than one and no bracket: a
	// bare IPv6 address.
	if n := strings.Count(addr, ":"); n == 0 || (n > 1 && !strings.HasPrefix(addr, "[")) {
		return addr, 0, nil
	}
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, Invalidf("printer address %q: want host or host:port", addr)
	}
	if p == "" {
		return h, 0, nil
	}
	port, err = strconv.Atoi(p)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, Invalidf("printer address %q: bad port", addr)
	}
	return h, port, nil
}

// Address is the endpoint as host or host:port.
func (e PrinterEndpoint) Address() string {
	if e.Port == 0 {
		return e.Host
	}
	return net.JoinHostPort(e.Host, fmt.Sprint(e.Port))
}

// The narrow ports of the job flow (slice here, upload, start). The printer
// connection implements them in the daemon, and the daemon's API client
// implements them on a client machine.

// FileDetailReader reads one print file's details.
type FileDetailReader interface {
	// FileDetail fails with ErrFileNotFound for a file that is not there.
	FileDetail(ctx context.Context, storage Storage, filename, dir string) (*FileDetail, error)
}

// FileUploader sends a file of this host to the printer.
type FileUploader interface {
	// UploadFile sends a local file to the printer's internal storage as name.
	UploadFile(ctx context.Context, path, name string, opts *UploadOptions) error
}

// FileDeleter deletes print files on the printer.
type FileDeleter interface {
	DeleteFiles(ctx context.Context, storage Storage, paths []string) error
}

// PrintStarter starts a print.
type PrintStarter interface {
	// StartPrint fails with ErrBedMeshMissing when the printer has no bed
	// mesh and was not told to level.
	StartPrint(ctx context.Context, p StartPrintParams) error
}

// AutoRefillSetter turns the Canvas's auto-refill on or off.
type AutoRefillSetter interface {
	SetAutoRefill(ctx context.Context, enable bool) error
}
