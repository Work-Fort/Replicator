package cc2

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/Work-Fort/Replicator/internal/infra/printer"
)

// DiscoveryPort is the printer's UDP port for discovery.
const DiscoveryPort = printer.DiscoveryPort

// DefaultProbeTimeout bounds one probe of an address, and one search for a
// printer that has moved.
const DefaultProbeTimeout = 3 * time.Second

// DiscoveredPrinter is a printer's answer to a discovery message. Nothing in it
// is authenticated.
type DiscoveredPrinter struct {
	// Host is the IP address that the answer came from.
	Host         string
	Name         string
	Model        string
	SerialNumber string
	// AccessCodeRequired: the printer wants its access code.
	AccessCodeRequired bool
	// LANOnly: the printer is in LAN mode. In cloud mode its local HTTP API may
	// be closed.
	LANOnly bool
}

// DiscoverOptions tunes Discover and ProbeHost. The zero value is the usual.
type DiscoverOptions struct {
	// Port is the UDP port, default DiscoveryPort.
	Port int
	// Targets are the addresses that Discover asks, default the broadcast
	// address of every IPv4 network of this machine.
	Targets []string
}

// Discover asks the local network for printers, and collects the answers until
// ctx is done, or for 5 seconds if ctx has no deadline. It sends no credential.
func Discover(ctx context.Context, o DiscoverOptions) ([]DiscoveredPrinter, error) {
	found, err := printer.Discover(ctx, printer.DiscoverOptions{Port: o.Port, Targets: o.Targets, ResendInterval: time.Second})
	out := make([]DiscoveredPrinter, 0, len(found))
	for _, p := range found {
		out = append(out, DiscoveredPrinter(p))
	}
	return out, err
}

// ProbeHost asks the one printer at host, an IPv4 address or a name, who it is.
// It waits until ctx is done, or for DefaultProbeTimeout if ctx has no deadline,
// and fails with ErrEndpointUnverified without an answer from that address. It
// sends no credential.
func ProbeHost(ctx context.Context, host string, o DiscoverOptions) (DiscoveredPrinter, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultProbeTimeout)
		defer cancel()
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err == nil && len(ips) == 0 {
		err = errors.New("no IPv4 address")
	}
	if err != nil {
		return DiscoveredPrinter{}, fmt.Errorf("%w: %w", ErrEndpointUnverified, err)
	}
	p, err := printer.Probe(ctx, ips[0], o.Port)
	if err != nil {
		return DiscoveredPrinter{}, fmt.Errorf("%w: %w", ErrEndpointUnverified, err)
	}
	return DiscoveredPrinter(p), nil
}
