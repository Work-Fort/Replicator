package printer

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"time"
)

// DiscoveryPort is the CC2's UDP discovery port
// (ElegooFdmCC2DiscoveryStrategy::getDefaultPort).
const DiscoveryPort = 52700

// discoveryMessage is sent byte-for-byte as elegoo-link sends it
// (ElegooFdmCC2DiscoveryStrategy::getDiscoveryMessage).
const discoveryMessage = `{
        "id": 0,
        "method": 7000
        }
    `

// DiscoveredPrinter is one discovery reply.
type DiscoveredPrinter struct {
	Host         string
	Name         string // host_name
	Model        string // machine_model
	SerialNumber string // sn
	// AccessCodeRequired is token_status == 1.
	AccessCodeRequired bool
	// LANOnly is lan_status == 1. In cloud mode (false) elegoo-link uses
	// pin-code cloud auth, and the local HTTP API may be closed.
	LANOnly bool
}

// DiscoverOptions tunes Discover. Zero values use elegoo-link's defaults.
type DiscoverOptions struct {
	// Port defaults to DiscoveryPort.
	Port int
	// Targets overrides the destination addresses (default: the broadcast
	// address of every up IPv4 interface).
	Targets []string
	// ResendInterval resends the probe periodically when > 0 (elegoo-link
	// default: off; 2s when enabled).
	ResendInterval time.Duration
}

// Discover broadcasts the CC2 discovery probe and collects replies until ctx
// is done (elegoo-link waits 5s). Duplicate replies are merged by serial
// number.
func Discover(ctx context.Context, opts DiscoverOptions) ([]DiscoveredPrinter, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	port := opts.Port
	if port == 0 {
		port = DiscoveryPort
	}
	targets := opts.Targets
	if len(targets) == 0 {
		var err error
		if targets, err = broadcastAddrs(); err != nil {
			return nil, err
		}
		if len(targets) == 0 {
			targets = []string{"255.255.255.255"}
		}
	}

	pc, err := listenBroadcastUDP(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = pc.Close() }()
	go func() {
		<-ctx.Done()
		_ = pc.SetReadDeadline(time.Now())
	}()

	send := func() {
		for _, t := range targets {
			addr, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(t, strconv.Itoa(port)))
			if err == nil {
				_, _ = pc.WriteTo([]byte(discoveryMessage), addr)
			}
		}
	}
	send()
	if opts.ResendInterval > 0 {
		go func() {
			t := time.NewTicker(opts.ResendInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					send()
				}
			}
		}()
	}

	var out []DiscoveredPrinter
	seen := map[string]int{}
	buf := make([]byte, 64<<10)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return out, nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return out, nil
			}
			return out, err
		}
		ua, ok := from.(*net.UDPAddr)
		if !ok {
			continue
		}
		p, ok := parseDiscovery(buf[:n], ua.IP.String())
		if !ok {
			continue
		}
		key := p.SerialNumber
		if key == "" {
			key = p.Host
		}
		if i, dup := seen[key]; dup {
			out[i] = p
			continue
		}
		seen[key] = len(out)
		out = append(out, p)
	}
}

// ProbeHost is Probe for an IPv4 address or a name.
func ProbeHost(ctx context.Context, host string, port int) (DiscoveredPrinter, error) {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil {
		return DiscoveredPrinter{}, err
	}
	if len(ips) == 0 {
		return DiscoveredPrinter{}, errors.New("no IPv4 address")
	}
	return Probe(ctx, ips[0], port)
}

// probeResend is how often Probe repeats its question: UDP can lose it.
const probeResend = 500 * time.Millisecond

// Probe asks the one printer at ip, an IPv4 address, who it is, until it
// answers or ctx is done. It sends no credential. An answer from any other
// address does not count.
func Probe(ctx context.Context, ip net.IP, port int) (DiscoveredPrinter, error) {
	if ip = ip.To4(); ip == nil {
		return DiscoveredPrinter{}, errors.New("replicator: probe: not an IPv4 address")
	}
	if port == 0 {
		port = DiscoveryPort
	}
	pc, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp4", ":0")
	if err != nil {
		return DiscoveredPrinter{}, err
	}
	defer func() { _ = pc.Close() }()
	buf := make([]byte, 64<<10)
	for {
		if ctx.Err() != nil {
			return DiscoveredPrinter{}, ctx.Err()
		}
		// A failed write is like a lost one: the network may come back.
		_, _ = pc.WriteTo([]byte(discoveryMessage), &net.UDPAddr{IP: ip, Port: port})
		until := time.Now().Add(probeResend)
		if d, ok := ctx.Deadline(); ok && d.Before(until) {
			until = d
		}
		if err := pc.SetReadDeadline(until); err != nil {
			return DiscoveredPrinter{}, err
		}
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					break
				}
				return DiscoveredPrinter{}, err
			}
			if ua, ok := from.(*net.UDPAddr); !ok || !ua.IP.Equal(ip) {
				continue
			}
			if p, ok := parseDiscovery(buf[:n], ip.String()); ok {
				return p, nil
			}
		}
	}
}

// parseDiscovery mirrors ElegooFdmCC2DiscoveryStrategy::parseResponse.
func parseDiscovery(b []byte, host string) (DiscoveredPrinter, bool) {
	var msg struct {
		ID     *json.RawMessage `json:"id"`
		Result *struct {
			HostName     string          `json:"host_name"`
			MachineModel string          `json:"machine_model"`
			SN           string          `json:"sn"`
			TokenStatus  json.RawMessage `json:"token_status"`
			LANStatus    json.RawMessage `json:"lan_status"`
		} `json:"result"`
	}
	if json.Unmarshal(b, &msg) != nil || msg.ID == nil || msg.Result == nil {
		return DiscoveredPrinter{}, false
	}
	r := msg.Result
	return DiscoveredPrinter{
		Host:               host,
		Name:               r.HostName,
		Model:              r.MachineModel,
		SerialNumber:       r.SN,
		AccessCodeRequired: intOrBool(r.TokenStatus) == 1,
		LANOnly:            intOrBool(r.LANStatus) == 1,
	}, true
}

func intOrBool(raw json.RawMessage) int {
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil && b {
		return 1
	}
	return 0
}

func broadcastAddrs() ([]string, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil || len(ipn.Mask) != net.IPv4len {
				continue
			}
			bc := make(net.IP, 4)
			for i := range 4 {
				bc[i] = ip4[i] | ^ipn.Mask[i]
			}
			out = append(out, bc.String())
		}
	}
	return out, nil
}
