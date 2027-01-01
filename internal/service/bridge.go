package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The bridges to printers on the users' own networks (workfort.replicator.v1,
// bridge.proto). This file has who may connect one and what it says of its
// printer, and bridgedriver.go the commands to it.

// bridgeAttachTimeout bounds what connecting a bridge stores.
const bridgeAttachTimeout = 10 * time.Second

// Why a session ended.
var (
	// ErrBridgeReplaced: its owner connected another one for the same printer.
	ErrBridgeReplaced = errors.New("another bridge was connected for the printer")
	// ErrBridgeShutdown: the daemon stops.
	ErrBridgeShutdown = errors.New("the daemon stops")
	// ErrBridgeProtocol: the bridge broke the contract.
	ErrBridgeProtocol = errors.New("the bridge broke the contract")
	// ErrBridgeClosed: the connection is over.
	ErrBridgeClosed = errors.New("the bridge is closed")
)

// BridgeConfig is what a BridgeService works with. All but AllowControl, LinkTTL,
// Now and Logger is required.
type BridgeConfig struct {
	Store domain.BridgeStore
	Auth  domain.BridgeAuthorizer
	// Links signs the links that the bridges fetch files with.
	Links    domain.DownloadSigner
	Printers *PrinterRegistry
	Queue    *QueueService
	// NewSessionID and NewCommandID give new IDs.
	NewSessionID, NewCommandID func() string
	// AllowControl lets the print queues move bridged printers, each as far as its
	// owner allows that, too. Without it every one is read-only.
	AllowControl bool
	// LinkTTL is how long a link works (default DefaultLinkTTL).
	LinkTTL time.Duration
	Now     func() time.Time
	Logger  *slog.Logger
}

// BridgeService keeps the bridged printers and the one connection that each can
// have.
type BridgeService struct {
	cfg BridgeConfig

	mu       sync.Mutex // also held while a printer is added
	printers map[string]*bridgedPrinter
	closed   bool
}

// NewBridgeService returns the service. Restore adds the printers it had before.
func NewBridgeService(cfg BridgeConfig) *BridgeService {
	if cfg.LinkTTL <= 0 {
		cfg.LinkTTL = DefaultLinkTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &BridgeService{cfg: cfg, printers: map[string]*bridgedPrinter{}}
}

// Restore adds the printers that were bridged before, without a connection. It
// runs before QueueService.Recover.
func (s *BridgeService) Restore(ctx context.Context) error {
	known, err := s.cfg.Store.ListBridgedPrinters(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range known {
		if _, err := s.add(ctx, p.PrinterInfo); err != nil {
			return err
		}
	}
	return nil
}

// add makes a printer known to the queue and the registry. The caller holds mu.
func (s *BridgeService) add(ctx context.Context, info domain.PrinterInfo) (*bridgedPrinter, error) {
	info.Management = domain.ManagementBridged
	p := &bridgedPrinter{svc: s, id: info.ID, feed: NewStatusFeed()}
	p.feed.SetLink(domain.LinkState{Phase: domain.LinkDown, Reason: domain.ReasonDisconnected})
	if err := s.cfg.Queue.RegisterBridged(ctx, info, p); err != nil {
		return nil, err
	}
	if err := s.cfg.Printers.Add(info, p.feed); err != nil {
		return nil, err
	}
	s.printers[info.ID] = p
	return p, nil
}

// BridgeHello registers a printer for one connection. It never says that the bed
// is clear.
type BridgeHello struct {
	domain.PrinterInfo
	// AllowControl: the owner lets the printer be moved.
	AllowControl bool
	// LocalLinkGen numbers the bridge's connection to the printer.
	LocalLinkGen uint64
	// Host is the host the bridge reached the daemon at (domain.DownloadGrant).
	Host string
}

// Check fails with domain.ErrAccessDenied unless c may bridge printers at all.
func (s *BridgeService) Check(ctx context.Context, c domain.Caller) error {
	if !s.cfg.Auth.MayBridge(ctx, c, "") {
		return domain.ErrAccessDenied
	}
	return nil
}

// Open takes a new connection of a bridge. The printer is c's from the first time
// on, and nobody else's: whose it is comes only from c. An earlier connection for
// the same printer ends. It fails with domain.ErrAccessDenied, whether c may not
// bridge that printer or it is somebody else's, and with domain.ErrInvalidInput.
func (s *BridgeService) Open(ctx context.Context, c domain.Caller, in BridgeHello) (*BridgeSession, error) {
	if err := domain.CheckPrinterID(in.ID); err != nil {
		return nil, err
	}
	if !s.cfg.Auth.MayBridge(ctx, c, in.ID) {
		return nil, domain.ErrAccessDenied
	}
	ctx, cancel := context.WithTimeout(ctx, bridgeAttachTimeout)
	defer cancel()
	p, err := s.claim(ctx, c, in.PrinterInfo)
	if errors.Is(err, domain.ErrPrinterTaken) {
		s.cfg.Logger.Warn("a bridge was refused: the printer is not the caller's", "printer_id", in.ID)
		return nil, domain.ErrAccessDenied
	}
	if err != nil {
		return nil, err
	}
	return p.attach(ctx, in)
}

func (s *BridgeService) claim(ctx context.Context, c domain.Caller, info domain.PrinterInfo) (*bridgedPrinter, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrBridgeShutdown
	}
	if err := s.cfg.Store.ClaimBridgedPrinter(ctx, domain.BridgedPrinter{
		PrinterInfo: info, Owner: domain.BridgeOwner{Issuer: c.Issuer, Subject: c.Subject},
	}); err != nil {
		return nil, err
	}
	if p := s.printers[info.ID]; p != nil {
		s.cfg.Printers.Rename(info.ID, info.DisplayName)
		return p, nil
	}
	return s.add(ctx, info)
}

// Close ends every connection, and takes no more.
func (s *BridgeService) Close() {
	s.mu.Lock()
	s.closed = true
	printers := make([]*bridgedPrinter, 0, len(s.printers))
	for _, p := range s.printers {
		printers = append(printers, p)
	}
	s.mu.Unlock()
	for _, p := range printers {
		p.mu.Lock()
		p.closed = true
		p.detach(ErrBridgeShutdown)
		p.mu.Unlock()
	}
}

// bridgedPrinter is one printer, and the domain.QueueDriver of it.
//
// mu keeps what the registry and the queue are told in order. cm guards the
// commands. The queue calls the driver's methods while it holds a lock of its own,
// and mu is held while the queue is told something: so those methods take only cm,
// and nothing calls the queue with cm held.
type bridgedPrinter struct {
	svc  *BridgeService
	id   string
	feed *StatusFeed

	mu      sync.Mutex
	session *BridgeSession // nil: no bridge is connected
	links   uint64         // the last number that a link to the printer got
	closed  bool

	cm  sync.Mutex
	now bridgeLine
}

// bridgeLine is where commands go now.
type bridgeLine struct {
	session *BridgeSession // nil: nowhere
	link    uint64         // 0: the bridge has no connection to the printer
	local   uint64         // the bridge's own number of that connection
	conn    uint64         // the stored connection_generation
	allow   bool
}

// BridgeSession is one connection of a bridge. Its methods are for the one
// goroutine that reads the connection, but Take, Wake, Done, Err and Close.
type BridgeSession struct {
	// ID is never used again, and ConnectionGeneration is the one of the welcome.
	ID                   string
	ConnectionGeneration uint64

	p    *bridgedPrinter
	host string
	done chan struct{}
	wake chan struct{}

	// Guarded by the printer's mu.
	local uint64
	link  uint64 // 0: not up
	err   error  // why it ended

	// Guarded by the printer's cm.
	waiting []*bridgeCall          // not written yet, in order
	calls   map[string]*bridgeCall // without an answer yet, those that wait included
}

func (p *bridgedPrinter) attach(ctx context.Context, in BridgeHello) (*BridgeSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrBridgeShutdown
	}
	p.detach(ErrBridgeReplaced)
	conn, err := p.svc.cfg.Queue.NewConnection(ctx, p.id)
	if err != nil {
		return nil, err
	}
	s := &BridgeSession{
		ID: p.svc.cfg.NewSessionID(), ConnectionGeneration: conn, p: p, host: in.Host, local: in.LocalLinkGen,
		done: make(chan struct{}), wake: make(chan struct{}, 1), calls: map[string]*bridgeCall{},
	}
	p.session = s
	p.cm.Lock()
	p.now = bridgeLine{session: s, local: in.LocalLinkGen, conn: conn}
	p.cm.Unlock()
	p.feed.SetLink(domain.LinkState{Phase: domain.LinkConnecting})
	p.setControl(in.AllowControl, domain.ControlUnknown)
	p.svc.cfg.Logger.Info("a bridge connected", "printer_id", p.id, "session_id", s.ID, "connection_generation", conn)
	return s, nil
}

// detach ends the session, if there is one. The caller holds mu.
func (p *bridgedPrinter) detach(why error) {
	s := p.session
	if s == nil {
		return
	}
	p.session, s.err = nil, why
	p.cm.Lock()
	p.now = bridgeLine{}
	s.drop(func(*bridgeCall) bool { return true })
	p.cm.Unlock()
	p.linkDown(s, domain.LinkDown, domain.ReasonDisconnected)
	p.setControl(false, domain.ControlUnknown)
	close(s.done)
	p.svc.cfg.Logger.Info("a bridge is gone", "printer_id", p.id, "session_id", s.ID, "reason", why)
}

// linkDown says that the printer is not connected (any more). The caller holds mu.
func (p *bridgedPrinter) linkDown(s *BridgeSession, phase domain.LinkPhase, reason domain.LinkReason) {
	link := s.link
	s.link = 0
	p.cm.Lock()
	p.now.link = 0
	if link != 0 {
		s.drop(func(c *bridgeCall) bool { return c.cmd.Verb != domain.BridgeStart }) // a start can still get its answer
	}
	p.cm.Unlock()
	if link != 0 {
		p.svc.cfg.Queue.SetLink(p.id, domain.LinkState{Phase: domain.LinkDown, Gen: link})
		p.feed.SetLink(domain.LinkState{Phase: domain.LinkDown, Gen: link, Reason: reason})
	}
	if link == 0 || phase != domain.LinkDown {
		p.feed.SetLink(domain.LinkState{Phase: phase, Reason: reason})
	}
}

// setControl takes whether the owner allows control, and what the bridge knows of the
// printer itself. The printer is moved only where both say so, and the daemon's own
// configuration. The caller holds mu, and has told the link before.
func (p *bridgedPrinter) setControl(allow bool, reported domain.ControlAvailability) {
	control := domain.EffectiveControl(allow && p.svc.cfg.AllowControl, reported)
	p.feed.SetControl(control)
	allow = control == domain.ControlAvailable
	p.cm.Lock()
	p.now.allow = allow
	if s := p.now.session; s != nil && !allow {
		s.withdraw(func(*bridgeCall) bool { return true }, "read_only")
	}
	p.cm.Unlock()
	p.svc.cfg.Queue.SetControl(p.id, allow)
}

// BridgeLinkUpdate is news of the connection between a bridge and its printer.
type BridgeLinkUpdate struct {
	LocalLinkGen uint64
	Phase        domain.LinkPhase
	Reason       domain.LinkReason
	AllowControl bool
	// Control is what the bridge knows of the printer itself. Nothing but
	// ControlAvailable lets it be moved.
	Control domain.ControlAvailability
}

// Update takes news of the bridge's connection to the printer. It fails with
// ErrBridgeProtocol for one of an earlier connection, and ErrBridgeClosed.
func (s *BridgeSession) Update(u BridgeLinkUpdate) error {
	p := s.p
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.session != s:
		return ErrBridgeClosed
	case u.LocalLinkGen < s.local:
		return ErrBridgeProtocol
	}
	switch {
	case u.Phase != domain.LinkUp:
		p.linkDown(s, u.Phase, u.Reason)
	case s.link != 0 && u.LocalLinkGen != s.local: // the one before is over
		p.linkDown(s, domain.LinkDown, domain.ReasonDisconnected)
	}
	s.local = u.LocalLinkGen
	control := u.Control
	if u.Phase != domain.LinkUp {
		control = domain.ControlUnknown
	}
	p.setControl(u.AllowControl, control)
	if u.Phase != domain.LinkUp || s.link != 0 {
		p.cm.Lock()
		p.now.local = s.local
		p.cm.Unlock()
		return nil
	}
	p.links++
	s.link = p.links
	p.cm.Lock()
	p.now.local, p.now.link = s.local, s.link
	p.cm.Unlock()
	up := domain.LinkState{Phase: domain.LinkUp, Gen: s.link}
	p.feed.SetLink(up)
	p.svc.cfg.Queue.SetLink(p.id, up)
	return nil
}

// Observe takes an observation of the printer. One of another connection than the
// current one is dropped. It fails with ErrBridgeClosed.
func (s *BridgeSession) Observe(localLinkGen uint64, r domain.BridgeReport) error {
	p := s.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != s {
		return ErrBridgeClosed
	}
	if s.link == 0 || localLinkGen != s.local {
		return nil
	}
	st := &domain.Status{Bridge: &r}
	p.feed.ObserveFrom(s.link, st)
	p.svc.cfg.Queue.ObserveFrom(p.id, s.link, st)
	return nil
}

// Close ends the session, if it has not ended. What was written and not answered
// is from then on not known.
func (s *BridgeSession) Close(why error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.p.session == s {
		s.p.detach(why)
	}
}

// Done is closed once the session has ended, and Err is why.
func (s *BridgeSession) Done() <-chan struct{} { return s.done }

// Err is nil until Done is closed.
func (s *BridgeSession) Err() error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	return s.err
}
