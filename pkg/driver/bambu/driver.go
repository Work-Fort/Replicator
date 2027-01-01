package bambu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

// Defaults of Config.
const (
	DefaultReconnectInterval = 5 * time.Second
	DefaultStatusRefresh     = 20 * time.Second
)

// maxReconnectInterval bounds the wait between attempts, which doubles with each
// one that fails.
const maxReconnectInterval = time.Minute

// Config is one paired printer. PinnedSerial and one of the fingerprints are
// required.
type Config struct {
	// Host is the last known address of the printer. Empty: it is looked for on the
	// network.
	Host string
	// PinnedSerial, PinnedCertSHA256 and PinnedSPKISHA256 are of the Pairing. Of the
	// fingerprints one is enough; if both are given, both have to match.
	PinnedSerial, PinnedCertSHA256, PinnedSPKISHA256 string
	// AccessCode is the printer's LAN access code. It is never logged, and only ever
	// sent to the pinned certificate.
	AccessCode string
	// AllowControl reports whether the user allows control of the printer now.
	// It is asked before every command, and again right before its first write, so
	// it must return at once. Nil: never.
	AllowControl func() bool

	// ClientID is this program's ID on the printer. Default: a random one.
	ClientID string
	// ReconnectInterval is the wait before the first new attempt, default
	// DefaultReconnectInterval. It doubles with each that fails, up to a minute.
	ReconnectInterval time.Duration
	// ConnectTimeout defaults to DefaultConnectTimeout.
	ConnectTimeout time.Duration
	// StatusRefresh is how long the printer may be silent before its status is
	// asked for again, default DefaultStatusRefresh. Negative: never.
	StatusRefresh time.Duration
	// Discovery is where the announcements of a printer that has moved are listened
	// for, and DiscoveryTimeout for how long, default DefaultDiscoveryTimeout.
	// Negative: it is not looked for.
	Discovery        DiscoverOptions
	DiscoveryTimeout time.Duration
	// MQTTPort and FTPSPort default to the printer's own, 8883 and 990.
	MQTTPort, FTPSPort int
	// Logger may get the printer's address, but never the access code. Default:
	// none.
	Logger *slog.Logger
}

// Handler receives what a Driver observes. Its functions are called one at a
// time and hold up the connection, so they must return soon.
type Handler struct {
	// OnLink gets every change of the link and of the control availability, and every
	// attempt that failed. cause is why it is down, nil otherwise. It is for this
	// machine only: its text can hold an address.
	OnLink func(u *replicatorv1.BridgeLinkUpdate, cause error)
	// OnTelemetry gets every status of the printer.
	OnTelemetry func(t *replicatorv1.BridgeTelemetry)
	// OnReport gets the same in the terms of Replicator's own daemon.
	OnReport func(localLinkGen uint64, r domain.BridgeReport)
}

// Driver is the connection to one paired printer. It is safe for concurrent use.
type Driver struct {
	cfg Config
	log *slog.Logger

	running atomic.Bool
	stops   atomic.Uint64 // emergency stops so far
	upload  chan struct{} // holds a value while an upload is under way
	retry   chan struct{} // ends a wait between attempts

	mu         sync.Mutex
	pin        pin
	accessCode string
	gen        uint64
	s          *session // nil: not up
	link       *replicatorv1.LinkState
	control    driver.Capability // on this connection
	host       string            // where the pinned certificate was last
	search     bool              // look for the printer before the next attempt
	peer       string            // the IP address of this connection
	asked      bool              // a pause of ours was accepted
	stood      bool              // and the print has stood still since
	end        context.CancelCauseFunc
}

// New returns the driver of a paired printer. Run connects it.
func New(cfg Config) (*Driver, error) {
	p, err := newPin(cfg.PinnedSerial, cfg.PinnedCertSHA256, cfg.PinnedSPKISHA256)
	if err != nil {
		return nil, err
	}
	if err := checkAccessCode(cfg.AccessCode); err != nil {
		return nil, err
	}
	if cfg.ClientID == "" {
		var b [8]byte
		_, _ = rand.Read(b[:])
		cfg.ClientID = "replicator-" + hex.EncodeToString(b[:])
	}
	if cfg.ReconnectInterval <= 0 {
		cfg.ReconnectInterval = DefaultReconnectInterval
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = DefaultConnectTimeout
	}
	if cfg.StatusRefresh == 0 {
		cfg.StatusRefresh = DefaultStatusRefresh
	}
	if cfg.DiscoveryTimeout == 0 {
		cfg.DiscoveryTimeout = DefaultDiscoveryTimeout
	}
	if cfg.MQTTPort == 0 {
		cfg.MQTTPort = DefaultMQTTPort
	}
	if cfg.FTPSPort == 0 {
		cfg.FTPSPort = DefaultFTPSPort
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &Driver{
		cfg: cfg, log: cfg.Logger, upload: make(chan struct{}, 1), retry: make(chan struct{}, 1), gen: 1,
		pin: p, accessCode: cfg.AccessCode, host: cfg.Host, search: cfg.Host == "",
		link: &replicatorv1.LinkState{Phase: replicatorv1.LinkPhase_LINK_PHASE_CONNECTING, Since: timestamppb.Now()},
	}, nil
}

// checkAccessCode fails for what would be more than one line of FTP.
func checkAccessCode(code string) error {
	if strings.ContainsFunc(code, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return errors.New("bambu: the access code is none")
	}
	return nil
}

// Probe signs in to a paired printer once, to try an access code, and ends the
// connection. It fails with ErrCertMismatch before it sends the code to anything but
// the pinned certificate, and with the domain's ErrUnauthorized for a wrong code.
func Probe(ctx context.Context, cfg Config) error {
	d, err := New(cfg)
	if err != nil {
		return err
	}
	s, _, err := d.open(ctx, d.pin, d.cfg.Host, d.accessCode)
	if err != nil {
		return err
	}
	s.close(context.Canceled)
	return nil
}

// Link is the state of the link now, as a BridgeLinkUpdate needs it.
func (d *Driver) Link() *replicatorv1.BridgeLinkUpdate {
	allowed := d.controlAllowed()
	d.mu.Lock()
	defer d.mu.Unlock()
	return &replicatorv1.BridgeLinkUpdate{
		LocalLinkGen: d.gen, Link: proto.CloneOf(d.link), AllowControl: allowed, ControlAvailability: driver.Availability(allowed, d.s != nil, d.control),
	}
}

// Host is the address that the printer was last found at, to be kept for the
// next Config. It is for this machine only.
func (d *Driver) Host() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.host
}

// Repair trusts another certificate from now on, in place of the pinned one. Only the
// printer's owner may ask for that, on purpose, after they reset or replaced it:
// nothing in this package calls it. p is a new Pairing that they confirmed, for the
// same serial number. accessCode is the new access code, or "" for the one there is.
// It is tried first: until the printer accepts it, the old certificate stays.
func (d *Driver) Repair(ctx context.Context, host string, p Pairing, accessCode string) error {
	next, err := newPin(p.SerialNumber, p.CertSHA256, p.SPKISHA256)
	if err != nil {
		return err
	}
	if err := checkAccessCode(accessCode); err != nil {
		return err
	}
	d.mu.Lock()
	serial := d.pin.serial
	if accessCode == "" {
		accessCode = d.accessCode
	}
	d.mu.Unlock()
	if next.serial != serial {
		return driver.ErrSerialMismatch // that is another printer, with an ID of its own
	}
	s, _, err := d.open(ctx, next, host, accessCode)
	if err != nil {
		return err
	}
	s.close(context.Canceled)
	d.mu.Lock()
	d.pin, d.accessCode, d.host, d.search = next, accessCode, host, false
	if d.s != nil {
		d.disconnected()
		d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_DOWN, string(domain.ReasonDisconnected))
		d.end(errRepaired)
	}
	d.mu.Unlock()
	select {
	case d.retry <- struct{}{}:
	default:
	}
	return nil
}

var errRepaired = fmt.Errorf("the printer was paired again: %w", domain.ErrConnectionLost)

func (d *Driver) controlAllowed() bool { return d.cfg.AllowControl != nil && d.cfg.AllowControl() }

// open connects to host, and returns the IP address of what has the pinned
// certificate there.
func (d *Driver) open(ctx context.Context, p pin, host, accessCode string) (*session, string, error) {
	if host == "" {
		return nil, "", fmt.Errorf("%w: the printer was not found", domain.ErrEndpointUnverified)
	}
	c, err := dialTLS(ctx, host, d.cfg.MQTTPort, d.cfg.ConnectTimeout, p.tls())
	if err != nil {
		return nil, "", err
	}
	ip, _, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		_ = c.Close()
		return nil, "", err
	}
	s, err := openSession(ctx, c, p.serial, d.cfg.ClientID, accessCode)
	return s, ip, err
}

// find returns where the printer announces that it is, "" if nowhere. Whatever is
// there still has to show the pinned certificate.
func (d *Driver) find(ctx context.Context, serial string) (host string) {
	if d.cfg.DiscoveryTimeout < 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, d.cfg.DiscoveryTimeout)
	defer cancel()
	if err := discover(ctx, d.cfg.Discovery, func(p DiscoveredPrinter) bool {
		if p.SerialNumber == serial {
			host = p.Host
		}
		return host == ""
	}); err != nil && ctx.Err() == nil {
		d.log.Warn("bambu: looking for the printer", "error", err)
	}
	return host
}

// Run keeps the printer connected until ctx is done, and returns ctx's error. It
// runs once at a time.
func (d *Driver) Run(ctx context.Context, h Handler) error {
	if !d.running.CompareAndSwap(false, true) {
		return errors.New("bambu: the driver is already running")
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
		d.log.Warn("bambu: no connection to the printer", "error", err)
		if wasUp {
			wait = d.cfg.ReconnectInterval
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-d.retry:
			wait = d.cfg.ReconnectInterval
			continue
		case <-time.After(wait):
		}
		wait = min(2*wait, max(maxReconnectInterval, d.cfg.ReconnectInterval))
	}
}

// connect is one connection, from the search for the printer to its end. It
// returns why there is none any more.
func (d *Driver) connect(ctx context.Context, h Handler, tell func(error)) (wasUp bool, err error) {
	d.mu.Lock()
	p, code, known, search := d.pin, d.accessCode, d.host, d.search
	d.mu.Unlock()
	host := known
	if search {
		if found := d.find(ctx, p.serial); found != "" {
			host = found
		}
	}
	cctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	s, ip, err := d.open(cctx, p, host, code)
	if err == nil {
		if gen, ok := d.connected(s, p, host, ip, end); ok {
			wasUp = true
			tell(nil)
			err = d.follow(cctx, s, gen, h, tell)
		} else {
			err = errRepaired
		}
		s.close(err)
	}
	if cause := context.Cause(cctx); cause != nil {
		err = cause
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.s != nil || !wasUp && errors.Is(err, domain.ErrSerialMismatch) {
		d.disconnected()
	}
	d.end = nil
	if !wasUp && d.pin == p {
		// Every other attempt is at the address known before, or one false
		// announcement after another could keep the printer away.
		d.search = !search || known == ""
	}
	d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_DOWN, string(domain.LinkReasonOf(err)))
	return wasUp, err
}

// connected starts a generation, which end ends, unless the pin is another by now.
func (d *Driver) connected(s *session, p pin, host, ip string, end context.CancelCauseFunc) (gen uint64, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pin != p {
		return 0, false
	}
	d.gen++
	d.s, d.end, d.host, d.peer, d.search = s, end, host, ip, false
	d.control, d.asked, d.stood = driver.ControlUnknown, false, false
	d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_UP, "")
	return d.gen, true
}

// disconnected ends the generation: no command for it is sent any more. The
// caller holds mu.
func (d *Driver) disconnected() {
	d.gen++
	d.s, d.control = nil, driver.ControlUnknown
}

// distrust ends connection gen at once, because something else has shown up at its
// address.
func (d *Driver) distrust(gen uint64, cause error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.s == nil || d.gen != gen {
		return
	}
	d.disconnected()
	d.setPhase(replicatorv1.LinkPhase_LINK_PHASE_DOWN, string(domain.LinkReasonOf(cause)))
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

// follow reads what the printer says until the connection ends.
func (d *Driver) follow(ctx context.Context, s *session, gen uint64, h Handler, tell func(error)) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	defer context.AfterFunc(ctx, func() { _ = s.c.Close() })()
	var last atomic.Int64 // when the last status came, in unix nanoseconds
	last.Store(time.Now().UnixNano())
	wg.Go(func() { d.keepFresh(ctx, s, &last) })
	if err := s.pushAll(); err != nil {
		return err
	}
	var r report
	for {
		b, err := s.read()
		if err != nil {
			return err
		}
		observed := timestamppb.Now()
		status, answer := r.take(b)
		if answer != nil {
			if d.answered(s, gen, *answer) {
				r.Fun = nil // the refusal is newer
				tell(nil)
			}
			continue
		}
		if !status {
			continue
		}
		last.Store(time.Now().UnixNano())
		asked, changed, current := d.observed(gen, &r)
		if !current {
			continue
		}
		if changed {
			tell(nil)
		}
		out := r.read(asked)
		if h.OnReport != nil {
			h.OnReport(gen, out)
		}
		if h.OnTelemetry != nil {
			h.OnTelemetry(&replicatorv1.BridgeTelemetry{
				LocalLinkGen: gen, ObservedAt: observed, Telemetry: driver.TelemetryProto(out.Telemetry),
				Observation: driver.ObservationProto(out.Observation, out.Telemetry.ExceptionCodes),
			})
		}
	}
}

// keepFresh pings, and asks a printer that has been silent for its status.
func (d *Driver) keepFresh(ctx context.Context, s *session, last *atomic.Int64) {
	ping := time.NewTicker(mqttKeepalive)
	defer ping.Stop()
	var refresh <-chan time.Time
	if d.cfg.StatusRefresh > 0 {
		t := time.NewTicker(d.cfg.StatusRefresh)
		defer t.Stop()
		refresh = t.C
	}
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			err = s.ping()
		case <-refresh:
			if time.Since(time.Unix(0, last.Load())) >= d.cfg.StatusRefresh {
				err = s.pushAll()
			}
		}
		if err != nil {
			_ = s.c.Close() // the reader says why
			return
		}
	}
}

// observed takes what a status says of the driver's own state. asked: see
// report.read. changed: the control availability is another.
func (d *Driver) observed(gen uint64, r *report) (asked, changed, current bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.s == nil || d.gen != gen {
		return false, false, false
	}
	c := r.capability()
	if c == driver.ControlUnknown || c == driver.ControlUnconfirmable && d.control == driver.ControlDeveloperModeOff {
		c = d.control // a refused command has said more
	}
	changed = c != d.control
	d.control = c
	if d.asked {
		switch paused := strings.EqualFold(*r.State, "PAUSE"); {
		case paused:
			d.stood = true
		case d.stood:
			d.asked = false // that pause is over
		}
	}
	return d.asked, changed, true
}

// answered takes the printer's answer to a command. It reports whether the control
// availability is another because of it.
func (d *Driver) answered(s *session, gen uint64, a commandAnswer) (changed bool) {
	switch {
	case strings.EqualFold(a.Result, "success") && a.ErrCode == 0:
		if verb(a.Command) == verbPause && s.ours(a) {
			d.mu.Lock()
			if d.gen == gen {
				d.asked, d.stood = true, false
			}
			d.mu.Unlock()
		}
		s.answer(a, nil)
	case a.ErrCode == notVerified:
		if !s.ours(a) {
			return false
		}
		d.mu.Lock()
		if d.s != nil && d.gen == gen {
			changed = d.control != driver.ControlDeveloperModeOff
			d.control = driver.ControlDeveloperModeOff
		}
		d.mu.Unlock()
		s.answer(a, driver.RefusedAs(driver.CodeDeveloperModeOff, errors.New("the printer's Developer Mode is off")))
	case a.Result != "" || a.ErrCode != 0:
		s.answer(a, driver.Refused(int(max(0, a.ErrCode)), fmt.Errorf("error code %d", a.ErrCode)))
	}
	return changed
}
