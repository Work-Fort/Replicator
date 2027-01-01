package service

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// stubLink is the state of the daemon's printer connection.
type stubLink domain.LinkState

func (l stubLink) Latest() StatusUpdate { return StatusUpdate{Link: domain.LinkState(l)} }

// stubAttributes is a printer that answers with a, or fails with err. It
// counts how often it was asked.
type stubAttributes struct {
	a     domain.Attributes
	err   error
	asked int
}

func (s *stubAttributes) Attributes(context.Context) (*domain.Attributes, error) {
	s.asked++
	if s.err != nil {
		return nil, s.err
	}
	a := s.a
	return &a, nil
}

var testAttributes = domain.Attributes{
	MachineModel: "Centauri Carbon 2", SerialNumber: "SERIAL-NOT-TO-SHOW", Hostname: "CC2", ProtocolVersion: "1.0",
	HardwareVersion: "hw-2", IP: "192.0.2.7",
	SoftwareVersion: domain.SoftwareVersion{OTAVersion: "01.02.03", MCUVersion: "mcu-4", SOCVersion: "soc-5"},
}

func TestDaemonVersions(t *testing.T) {
	build := domain.BuildInfo{Version: "v-daemon", GoVersion: "go-test", Revision: "abc", Modified: true, OS: "linux", Arch: "arm64"}
	up := domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}
	down := domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrUnauthorized}
	refused := errors.New("the printer said no")

	t.Run("connected", func(t *testing.T) {
		p := &stubAttributes{a: testAttributes}
		got, err := NewDaemonVersionService(DaemonVersionsConfig{Build: build, Link: stubLink(up), Printer: p}).DaemonVersions(t.Context())
		want := &domain.DaemonVersions{Build: build, Link: up, Printer: &domain.PrinterVersions{
			Model: "Centauri Carbon 2", Name: "CC2", Firmware: "01.02.03", MCUFirmware: "mcu-4", SOCFirmware: "soc-5",
			HardwareVersion: "hw-2", ProtocolVersion: "1.0",
		}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, %v\nwant %+v", got, err, want)
		}
	})

	// Without a connection the printer is not asked: asking would wait for
	// a dial.
	for name, link := range map[string]domain.LinkState{"not connected": down, "still connecting": {}} {
		t.Run(name, func(t *testing.T) {
			p := &stubAttributes{a: testAttributes}
			got, err := NewDaemonVersionService(DaemonVersionsConfig{Build: build, Link: stubLink(link), Printer: p}).DaemonVersions(t.Context())
			if err != nil || got.Printer != nil || got.PrinterErr != nil || !reflect.DeepEqual(got.Link, link) || got.Build != build {
				t.Errorf("got %+v, %v, want the build and the link and no printer", got, err)
			}
			if p.asked != 0 {
				t.Errorf("the printer was asked %d time(s) without a connection", p.asked)
			}
		})
	}

	t.Run("connected, but the printer does not answer", func(t *testing.T) {
		p := &stubAttributes{err: refused}
		got, err := NewDaemonVersionService(DaemonVersionsConfig{Build: build, Link: stubLink(up), Printer: p}).DaemonVersions(t.Context())
		if err != nil || got.Printer != nil || !errors.Is(got.PrinterErr, refused) || !got.Link.Up() || got.Build != build {
			t.Errorf("got %+v, %v, want the build, the link and the printer's error", got, err)
		}
	})
}

// stubDaemon is the daemon as a client asks it.
type stubDaemon struct {
	v   *domain.DaemonVersions
	err error
	// deadline is whether the request was bounded.
	deadline bool
}

func (d *stubDaemon) DaemonVersions(ctx context.Context) (*domain.DaemonVersions, error) {
	_, d.deadline = ctx.Deadline()
	return d.v, d.err
}

func TestVersions(t *testing.T) {
	client := domain.BuildInfo{Version: "v1", GoVersion: "go-test"}
	const url = "http://daemon.example"
	gone := errors.New("no daemon")

	for _, tc := range []struct {
		name     string
		daemon   *stubDaemon
		mismatch bool
	}{
		{"the same version", &stubDaemon{v: &domain.DaemonVersions{Build: domain.BuildInfo{Version: "v1"}}}, false},
		{"another version", &stubDaemon{v: &domain.DaemonVersions{Build: domain.BuildInfo{Version: "v2"}}}, true},
		{"no daemon", &stubDaemon{err: gone}, false},
		// An answer beside an error is not an answer.
		{"an error with an answer", &stubDaemon{v: &domain.DaemonVersions{Build: domain.BuildInfo{Version: "v2"}}, err: gone}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NewVersionService(VersionsConfig{Client: client, DaemonURL: url, Daemon: tc.daemon}).Versions(t.Context())
			if got.Client != client || got.DaemonURL != url {
				t.Errorf("got %+v, want the client's build and the daemon's URL whatever the daemon says", got)
			}
			if tc.daemon.err != nil {
				if got.Daemon != nil || !errors.Is(got.DaemonErr, gone) {
					t.Errorf("got %+v, want no daemon and why", got)
				}
			} else if got.Daemon != tc.daemon.v || got.DaemonErr != nil {
				t.Errorf("got %+v, want the daemon's answer", got)
			}
			if got.Mismatch() != tc.mismatch {
				t.Errorf("Mismatch() = %v, want %v", got.Mismatch(), tc.mismatch)
			}
			if !tc.daemon.deadline {
				t.Error("the daemon was asked without a deadline")
			}
		})
	}
}
