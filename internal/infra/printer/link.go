package printer

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// DefaultLinkDialTimeout bounds one dial of a Link.
const DefaultLinkDialTimeout = 30 * time.Second

// Link is the daemon's one printer connection. It is three things at once:
//
//   - a domain.StatusStream: each Stream call is one connection, with the
//     Client's own reconnect turned off, so the caller (service.Watcher)
//     owns reconnection and backoff;
//   - a domain.Printer: while a Stream call holds a connection, every
//     command goes out over that same connection; between connections a
//     command fails with domain.ErrNotConnected and the reason;
//   - a domain.HealthChecker.
//
// So whatever the daemon serves (the REST API, the notifier),
// the printer sees exactly one client. It is safe for concurrent use.
type Link struct {
	resolve     func(context.Context) (Options, error)
	dialTimeout time.Duration

	mu     sync.Mutex
	client *Client // nil between connections
	err    error   // why there is no connection (nil before the first dial ends)
	serial string  // of the printer connected last

	// tried is closed when the first dial has succeeded or failed.
	tried     chan struct{}
	triedOnce sync.Once
}

// NewLink returns a Link that calls resolve for its dial options before
// every dial, so a printer added or an access code changed since start-up
// is picked up by the next attempt. It sets OnStatus, OnConnectionChange and
// DisableReconnect itself. dialTimeout bounds one dial (default 30s).
func NewLink(resolve func(context.Context) (Options, error), dialTimeout time.Duration) *Link {
	if dialTimeout <= 0 {
		dialTimeout = DefaultLinkDialTimeout
	}
	return &Link{resolve: resolve, dialTimeout: dialTimeout, tried: make(chan struct{})}
}

// Stream dials the printer and feeds h until the connection is lost or ctx
// is done. While it runs, the Link's commands use its connection. No status
// is delivered once it has returned.
func (l *Link) Stream(ctx context.Context, h domain.StreamHandler) error {
	// A status is handed to h only once the Link's commands use the
	// connection it came over: what h does with its first status (read the
	// Canvas, say) must not find the Link between connections. And
	// only once h knows of the connection: a status from before that would
	// not count as one of it.
	ready := make(chan struct{})
	c, opts, down, err := l.dial(ctx, h, ready)
	l.mu.Lock()
	l.client, l.err = c, err
	if c != nil {
		l.serial = c.SerialNumber()
	}
	l.mu.Unlock()
	l.triedOnce.Do(func() { close(l.tried) })
	if err != nil {
		close(ready)
		return err
	}
	// Close stops the dispatch goroutine, so no status arrives after it.
	defer func() { _ = c.Close() }()
	if h.OnConnected != nil {
		h.OnConnected(domain.Connection{Host: opts.Host, ClientID: c.ClientID()})
	}
	close(ready)

	select {
	case <-ctx.Done():
		err = ctx.Err()
		l.drop(domain.ErrClosed)
	case err = <-down:
		if err == nil {
			err = domain.ErrConnectionLost
		}
		l.drop(err)
	}
	return err
}

func (l *Link) dial(ctx context.Context, h domain.StreamHandler, ready <-chan struct{}) (*Client, Options, <-chan error, error) {
	opts, err := l.resolve(ctx)
	if err != nil {
		return nil, opts, nil, err
	}
	down := make(chan error, 1)
	opts.DisableReconnect = true
	if h.OnStatus != nil {
		opts.OnStatus = func(st *domain.Status) {
			<-ready
			h.OnStatus(st)
		}
	}
	opts.OnConnectionChange = func(up bool, err error) {
		if !up {
			select {
			case down <- err:
			default:
			}
		}
	}
	dctx, cancel := context.WithTimeout(ctx, l.dialTimeout)
	defer cancel()
	c, err := Dial(dctx, opts)
	if err != nil {
		return nil, opts, nil, err
	}
	return c, opts, down, nil
}

// drop forgets the connection.
func (l *Link) drop(err error) {
	l.mu.Lock()
	l.client, l.err = nil, err
	l.mu.Unlock()
}

// notConnected is the error of a command given between connections. Its
// cause is why there is none.
func notConnected(cause error) error {
	return &domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: cause}
}

// get returns the open connection.
func (l *Link) get(ctx context.Context) (*Client, error) {
	// A command that arrives while the very first dial is still under way
	// waits for it instead of failing.
	select {
	case <-l.tried:
	case <-ctx.Done():
		return nil, notConnected(ctx.Err())
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.client == nil {
		return nil, notConnected(l.err)
	}
	return l.client, nil
}

// current returns the open connection, nil without one. It waits for nothing.
func (l *Link) current() *Client {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.client
}

// KnownSerial is the serial number of the printer that was connected last, ""
// before the first connection.
func (l *Link) KnownSerial() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.serial
}

// Connect reports whether the connection is open. It never dials: the
// Stream caller does. It fails with domain.ErrNotConnected, wrapping the
// reason (domain.ErrTooManyClients, domain.ErrUnauthorized, ...).
func (l *Link) Connect(ctx context.Context) error {
	_, err := l.get(ctx)
	return err
}

// Ping fails while the printer connection is not up.
func (l *Link) Ping(ctx context.Context) error {
	l.mu.Lock()
	c, err := l.client, l.err
	l.mu.Unlock()
	if c == nil || !c.Connected(ctx) {
		return notConnected(err)
	}
	return nil
}

// Connected reports whether the printer connection is up.
func (l *Link) Connected(ctx context.Context) bool { return l.Ping(ctx) == nil }

// Close is a no-op: the connection belongs to the running Stream call and
// ends with its context.
func (l *Link) Close() error { return nil }

// LatestStatus returns the connection's latest pushed status, or nil when
// there is none (or no connection).
func (l *Link) LatestStatus(ctx context.Context) *domain.Status {
	l.mu.Lock()
	c := l.client
	l.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.LatestStatus(ctx)
}

// DaemonClientID derives the daemon's fixed MQTT client ID: "1_PC_" plus 10
// digits from a hash of the machine's host name. Every reconnect, and every
// restart, reuses the firmware's existing registration ("already
// registered") instead of piling up new ones. One daemon per machine: two
// with the same ID would kick each other off the broker.
//
// The hash input is the one the cc2-notify daemon used before the daemon
// took over its job, so a host that ran it keeps its registration.
func DaemonClientID(hostname string) string {
	h := sha256.Sum256([]byte(hostname + "|cc2-notify"))
	n := binary.BigEndian.Uint64(h[:8])%9_000_000_000 + 1_000_000_000
	return "1_PC_" + strconv.FormatUint(n, 10)
}

// OptionsFor returns Dial options for an endpoint.
func OptionsFor(ep domain.PrinterEndpoint) Options {
	return Options{Host: ep.Host, MQTTPort: ep.Port, AccessCode: ep.AccessCode, SerialNumber: ep.SerialNumber}
}

// The rest forward to the open connection.

func (l *Link) Status(ctx context.Context) (*domain.Status, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.Status(ctx)
}

func (l *Link) Attributes(ctx context.Context) (*domain.Attributes, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.Attributes(ctx)
}

func (l *Link) DiskInfo(ctx context.Context) (*domain.DiskInfo, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.DiskInfo(ctx)
}

func (l *Link) History(ctx context.Context) (*domain.History, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.History(ctx)
}

func (l *Link) GenerateTimelapse(ctx context.Context, url string) (string, error) {
	c, err := l.get(ctx)
	if err != nil {
		return "", err
	}
	return c.GenerateTimelapse(ctx, url)
}

func (l *Link) Download(ctx context.Context, storage domain.Storage, path string, w io.Writer) (int64, error) {
	c, err := l.get(ctx)
	if err != nil {
		return 0, err
	}
	return c.Download(ctx, storage, path, w)
}

func (l *Link) CanvasStatus(ctx context.Context) (*domain.CanvasInfo, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.CanvasStatus(ctx)
}

func (l *Link) ListFiles(ctx context.Context, p domain.FileListParams) (*domain.FileList, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.ListFiles(ctx, p)
}

func (l *Link) FileDetail(ctx context.Context, storage domain.Storage, filename, dir string) (*domain.FileDetail, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.FileDetail(ctx, storage, filename, dir)
}

func (l *Link) FileThumbnail(ctx context.Context, storage domain.Storage, filename string) (string, error) {
	c, err := l.get(ctx)
	if err != nil {
		return "", err
	}
	return c.FileThumbnail(ctx, storage, filename)
}

func (l *Link) UploadFile(ctx context.Context, path, name string, opts *domain.UploadOptions) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.UploadFile(ctx, path, name, opts)
}

func (l *Link) DeleteFiles(ctx context.Context, storage domain.Storage, paths []string) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.DeleteFiles(ctx, storage, paths)
}

func (l *Link) StartPrint(ctx context.Context, p domain.StartPrintParams) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.StartPrint(ctx, p)
}

func (l *Link) PausePrint(ctx context.Context) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.PausePrint(ctx)
}

func (l *Link) ResumePrint(ctx context.Context) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.ResumePrint(ctx)
}

func (l *Link) StopPrint(ctx context.Context) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.StopPrint(ctx)
}

func (l *Link) EmergencyStop(ctx context.Context) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.EmergencyStop(ctx)
}

func (l *Link) SetTemperature(ctx context.Context, p domain.TemperatureParams) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.SetTemperature(ctx, p)
}

func (l *Link) SetFans(ctx context.Context, p domain.FanParams) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.SetFans(ctx, p)
}

func (l *Link) SetLight(ctx context.Context, on bool) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.SetLight(ctx, on)
}

func (l *Link) SetSpeedMode(ctx context.Context, mode domain.SpeedMode) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.SetSpeedMode(ctx, mode)
}

func (l *Link) HomeAxes(ctx context.Context, axes string) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.HomeAxes(ctx, axes)
}

func (l *Link) MoveAxis(ctx context.Context, axis string, distance float64) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.MoveAxis(ctx, axis, distance)
}

func (l *Link) SetAutoRefill(ctx context.Context, enable bool) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.SetAutoRefill(ctx, enable)
}

func (l *Link) LoadFilament(ctx context.Context, canvasID, trayID int) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.LoadFilament(ctx, canvasID, trayID)
}

func (l *Link) UnloadFilament(ctx context.Context, canvasID, trayID int) error {
	c, err := l.get(ctx)
	if err != nil {
		return err
	}
	return c.UnloadFilament(ctx, canvasID, trayID)
}

func (l *Link) Snapshot(ctx context.Context) ([]byte, error) {
	c, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return c.Snapshot(ctx)
}
