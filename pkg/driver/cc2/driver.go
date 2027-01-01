package cc2

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

// Defaults of Config.
const (
	DefaultReconnectInterval = 5 * time.Second
	DefaultStatusRefresh     = 10 * time.Second
)

// maxReconnectInterval bounds the wait between attempts, which doubles with each
// one that fails.
const maxReconnectInterval = time.Minute

// Config is one paired printer. PinnedSerial is required.
type Config struct {
	// Host is the last known IPv4 address or name of the printer. Empty: it is
	// looked for on the network.
	Host string
	// PinnedSerial is the serial number that the printer was paired with. The
	// access code is sent to no other device.
	PinnedSerial string
	// AccessCode is the printer's LAN access code. It is never logged.
	AccessCode string
	// AllowControl reports whether the user allows control of the printer now.
	// It is asked before every command, and again right before its first write, so
	// it must return at once. Nil: never.
	AllowControl func() bool

	// ClientID is this program's ID on the printer, which accepts only a few. Two
	// programs with the same one disconnect each other. One that is kept between
	// runs takes up one place only. Default: a random one.
	ClientID string
	// ReconnectInterval is the wait before the first new attempt, default
	// DefaultReconnectInterval. It doubles with each that fails, up to a minute.
	ReconnectInterval time.Duration
	// ProbeTimeout is how long the printer has to say who it is, default
	// DefaultProbeTimeout.
	ProbeTimeout time.Duration
	// StatusRefresh is how long the printer may be silent before its status is
	// read again, default DefaultStatusRefresh. Negative: never.
	StatusRefresh time.Duration
	// Discovery is where printers are asked who they are.
	Discovery DiscoverOptions
	// MQTTPort and HTTPPort default to the printer's own, 1883 and 80.
	MQTTPort, HTTPPort int
	// Logger may get the printer's address, but never the access code. Default:
	// none.
	Logger *slog.Logger
}

// Handler receives what a Driver observes. Its functions are called one at a
// time and hold up the connection, so they must return soon.
type Handler struct {
	// OnLink gets every change of the link, and every attempt that failed. cause is why it is down, nil
	// otherwise. It is for this machine only: its text can hold an address.
	OnLink func(u *replicatorv1.BridgeLinkUpdate, cause error)
	// OnTelemetry gets every status of the printer.
	OnTelemetry func(t *replicatorv1.BridgeTelemetry)
}

// Driver is the connection to one paired printer. It is safe for concurrent use.
type Driver struct {
	cfg    Config
	log    *slog.Logger
	queue  *printer.QueueDriver
	status *printer.StatusAdapter

	running atomic.Bool
	stops   atomic.Uint64 // emergency stops so far
	upload  chan struct{} // holds a value while an upload is under way

	mu    sync.Mutex
	gen   uint64
	up    bool
	link  *replicatorv1.LinkState
	host  string
	moved bool                    // host was not the printer the last time
	end   context.CancelCauseFunc // ends the connection
}

// New returns the driver of a paired printer. Run connects it.
func New(cfg Config) (*Driver, error) {
	if cfg.PinnedSerial == "" {
		return nil, errors.New("cc2: Config.PinnedSerial is required")
	}
	// It becomes a part of MQTT topics, where some characters stand for more.
	if strings.ContainsFunc(cfg.PinnedSerial, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune("/+#", r) }) {
		return nil, errors.New("cc2: Config.PinnedSerial is not a serial number")
	}
	if cfg.ClientID == "" {
		cfg.ClientID = printer.NewClientID()
	}
	if cfg.ReconnectInterval <= 0 {
		cfg.ReconnectInterval = DefaultReconnectInterval
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = DefaultProbeTimeout
	}
	if cfg.StatusRefresh == 0 {
		cfg.StatusRefresh = DefaultStatusRefresh
	}
	if cfg.HTTPPort == 0 {
		cfg.HTTPPort = printer.DefaultHTTPPort
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	d := &Driver{
		cfg: cfg, log: cfg.Logger, upload: make(chan struct{}, 1), gen: 1, host: cfg.Host, moved: cfg.Host == "",
		link: &replicatorv1.LinkState{Phase: replicatorv1.LinkPhase_LINK_PHASE_CONNECTING, Since: timestamppb.Now()},
	}
	link := printer.NewLink(d.resolve, 0)
	d.queue = printer.NewQueueDriver(link, nil, cfg.Logger)
	d.status = printer.NewStatusAdapter(link, cfg.StatusRefresh)
	return d, nil
}

// Link is the state of the link now, as a BridgeHello or BridgeLinkUpdate needs it.
func (d *Driver) Link() *replicatorv1.BridgeLinkUpdate {
	allowed := d.controlAllowed()
	d.mu.Lock()
	defer d.mu.Unlock()
	return &replicatorv1.BridgeLinkUpdate{
		LocalLinkGen: d.gen, Link: proto.CloneOf(d.link), AllowControl: allowed, ControlAvailability: driver.Availability(allowed, d.up, driver.ControlAccepted),
	}
}

// Host is the address that the printer was last found at, to be kept for the
// next Config. It is for this machine only.
func (d *Driver) Host() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.host
}

func (d *Driver) controlAllowed() bool { return d.cfg.AllowControl != nil && d.cfg.AllowControl() }

// verify fails unless the paired printer answers at host, and returns its IP
// address. It sends no credential.
func (d *Driver) verify(ctx context.Context, host string) (string, error) {
	pctx, cancel := context.WithTimeout(ctx, d.cfg.ProbeTimeout)
	defer cancel()
	p, err := ProbeHost(pctx, host, d.cfg.Discovery)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", err
	case p.SerialNumber == "":
		return "", fmt.Errorf("%w: it has no serial number", ErrEndpointUnverified)
	case p.SerialNumber != d.cfg.PinnedSerial:
		return "", ErrSerialMismatch
	}
	return p.Host, nil
}

// resolve finds the address for one connection. When the last one was not the
// printer's, the printer is looked for by its serial number first.
func (d *Driver) resolve(ctx context.Context) (printer.Options, error) {
	d.mu.Lock()
	host, moved := d.host, d.moved
	d.mu.Unlock()
	if moved {
		sctx, cancel := context.WithTimeout(ctx, d.cfg.ProbeTimeout)
		found, err := Discover(sctx, d.cfg.Discovery)
		cancel()
		if err != nil {
			d.log.Warn("cc2: looking for the printer", "error", err)
		}
		for _, p := range found {
			if p.SerialNumber == d.cfg.PinnedSerial {
				host = p.Host
			}
		}
	}
	if host == "" {
		return printer.Options{}, fmt.Errorf("%w: the printer was not found", ErrEndpointUnverified)
	}
	ip, err := d.verify(ctx, host)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.moved = true
		return printer.Options{}, err
	}
	if moved {
		d.host = host
	}
	d.moved = false
	// The connection goes to the address that was verified, not to a name that
	// could lead to another one by then.
	return printer.Options{
		Host: ip, AccessCode: d.cfg.AccessCode, SerialNumber: d.cfg.PinnedSerial, ClientID: d.cfg.ClientID,
		MQTTPort: d.cfg.MQTTPort, HTTPPort: d.cfg.HTTPPort, Logger: d.log,
	}, nil
}

func endpointError(err error) bool {
	return errors.Is(err, ErrSerialMismatch) || errors.Is(err, ErrEndpointUnverified)
}

// Run keeps the printer connected until ctx is done, and returns ctx's error. It
// runs once at a time.
func (d *Driver) Run(ctx context.Context, h Handler) error {
	if !d.running.CompareAndSwap(false, true) {
		return errors.New("cc2: the driver is already running")
	}
	defer d.running.Store(false)
	tell := func(cause error) {
		if h.OnLink != nil {
			h.OnLink(d.Link(), cause)
		}
	}
	d.mu.Lock()
	d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_CONNECTING, "")
	d.mu.Unlock()
	tell(nil)
	wait := d.cfg.ReconnectInterval
	for {
		wasUp, err := d.connect(ctx, h, tell)
		tell(err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		d.log.Warn("cc2: no connection to the printer", "error", err)
		if wasUp {
			wait = d.cfg.ReconnectInterval
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, max(maxReconnectInterval, d.cfg.ReconnectInterval))
	}
}

// connect is one connection, from the search for the printer to its end. It
// returns why there is none any more.
func (d *Driver) connect(ctx context.Context, h Handler, tell func(error)) (wasUp bool, err error) {
	cctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	var gen uint64
	err = d.status.Stream(cctx, domain.StreamHandler{
		OnConnected: func(domain.Connection) {
			wasUp = true
			gen = d.connected(end)
			tell(nil)
		},
		OnStatus: func(st *domain.Status) {
			observed := timestamppb.Now()
			o := d.queue.Observe(st)
			if h.OnTelemetry == nil || !d.current(gen) {
				return
			}
			t := telemetryOf(st)
			h.OnTelemetry(&replicatorv1.BridgeTelemetry{
				LocalLinkGen: gen, ObservedAt: observed, Telemetry: t, Observation: driver.ObservationProto(o, t.ExceptionCodes),
			})
		},
	})
	if cause := context.Cause(cctx); cause != nil {
		err = cause
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.up || !wasUp && endpointError(err) {
		d.disconnected()
	}
	d.end = nil
	d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_DOWN, linkReason(err))
	return wasUp, err
}

// connected starts a generation, which end ends.
func (d *Driver) connected(end context.CancelCauseFunc) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.gen++
	d.up, d.end = true, end
	d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_UP, "")
	d.queue.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: d.gen})
	return d.gen
}

// disconnected ends the generation: no command for it is sent any more. The
// caller holds mu.
func (d *Driver) disconnected() {
	d.gen++
	d.up = false
	d.queue.SetLink(domain.LinkState{Phase: domain.LinkDown, Gen: d.gen})
}

// distrust ends connection gen at once, because its address is not known to be
// the printer's any more.
func (d *Driver) distrust(gen uint64, cause error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.up || d.gen != gen {
		return
	}
	d.disconnected()
	d.moved = true
	d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_DOWN, linkReason(cause))
	d.end(cause)
}

// setPhase changes the link's state. The caller holds mu.
func (d *Driver) setPhase(p replicatorv1.LinkPhase, reason string) {
	since := d.link.Since
	if p != d.link.Phase {
		since = timestamppb.Now()
	}
	d.link = &replicatorv1.LinkState{Phase: p, Reason: reason, Since: since}
}

func (d *Driver) current(gen uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.up && d.gen == gen
}
