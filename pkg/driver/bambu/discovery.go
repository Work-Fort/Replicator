package bambu

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// DiscoveryPort is the UDP port that printers announce themselves on.
const DiscoveryPort = 2021

// DefaultDiscoveryTimeout is a little more than the time between two announcements
// of a printer.
const DefaultDiscoveryTimeout = 7 * time.Second

// DiscoveredPrinter is what a printer announces. Nothing in it is authenticated:
// anybody on the network can send the same.
type DiscoveredPrinter struct {
	// Host is the IP address that the announcement came from.
	Host         string
	Name         string
	Model        string
	SerialNumber string
}

// DiscoverOptions tunes Discover. The zero value is the usual.
type DiscoverOptions struct {
	// Address is the local address to listen on, default ":2021".
	Address string
}

// Discover collects what printers announce on the local network until ctx is done,
// or for DefaultDiscoveryTimeout if ctx has no deadline. It sends nothing. It is a
// hint where a printer may be, and never a reason to trust what is there: see Pair.
func Discover(ctx context.Context, o DiscoverOptions) ([]DiscoveredPrinter, error) {
	var out []DiscoveredPrinter
	err := discover(ctx, o, func(p DiscoveredPrinter) bool {
		for i := range out {
			if out[i].SerialNumber == p.SerialNumber && out[i].Host == p.Host {
				out[i] = p
				return true
			}
		}
		out = append(out, p)
		return true
	})
	return out, err
}

// discover calls found for every announcement until that returns false.
func discover(ctx context.Context, o DiscoverOptions, found func(DiscoveredPrinter) bool) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultDiscoveryTimeout)
		defer cancel()
	}
	if o.Address == "" {
		o.Address = ":" + strconv.Itoa(DiscoveryPort)
	}
	// The vendor's own programs listen there, too.
	pc, err := (&net.ListenConfig{Control: shareAddress}).ListenPacket(ctx, "udp4", o.Address)
	if err != nil {
		return err
	}
	defer func() { _ = pc.Close() }()
	defer context.AfterFunc(ctx, func() { _ = pc.SetReadDeadline(time.Now()) })()
	buf := make([]byte, 4<<10)
	for {
		n, from, err := pc.ReadFrom(buf)
		switch {
		case ctx.Err() != nil:
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil // that is how it ends
			}
			return ctx.Err()
		case err != nil:
			return err
		}
		p, ok := parseAnnouncement(buf[:n])
		if a, isUDP := from.(*net.UDPAddr); ok && isUDP {
			// Not the address that the message names: that could be anything.
			p.Host = a.IP.String()
			if !found(p) {
				return nil
			}
		}
	}
}

// parseAnnouncement reads an SSDP message of a printer.
func parseAnnouncement(b []byte) (DiscoveredPrinter, bool) {
	r := textproto.NewReader(bufio.NewReader(bytes.NewReader(append(bytes.TrimRight(b, "\r\n\x00"), "\r\n\r\n"...))))
	first, err := r.ReadLine()
	if err != nil || !strings.HasPrefix(first, "NOTIFY ") && !strings.HasPrefix(first, "HTTP/1.1 200") {
		return DiscoveredPrinter{}, false
	}
	h, err := r.ReadMIMEHeader()
	if err != nil || !strings.HasPrefix(h.Get("NT")+h.Get("ST"), "urn:bambulab-com:device:3dprinter:") {
		return DiscoveredPrinter{}, false
	}
	p := DiscoveredPrinter{Name: h.Get("DevName.bambu.com"), Model: h.Get("DevModel.bambu.com"), SerialNumber: h.Get("USN")}
	return p, serialForm.MatchString(p.SerialNumber)
}
