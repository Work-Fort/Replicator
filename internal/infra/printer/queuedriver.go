package printer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// QueueDriver moves a live CC2 for the print queue, over the daemon's one Link.
// It does what the queue asks for, once, and nothing by itself: it never repeats
// a start, and never forces a bed leveling that was not confirmed.
type QueueDriver struct {
	link  *Link
	spool domain.Spooler
	log   *slog.Logger

	// mu is never held while anything waits.
	mu     sync.Mutex
	gen    uint64  // the connection client is, by the number the queue has for it
	client *Client // nil between connections
	pause  *pauseRequest
	upload uploadPhase
}

var _ domain.QueueDriver = (*QueueDriver)(nil)

// pauseRequest is a pause this driver asked for. The printer does not say why it
// is paused, so only one that it accepted, and that followed, is known to have
// been asked for.
type pauseRequest struct {
	asked          time.Time
	accepted, seen bool
}

type uploadPhase int

const (
	uploadNone uploadPhase = iota
	uploadRunning
	// uploadOver: the upload has ended, and the printer has not reported another
	// state since.
	uploadOver
)

// NewQueueDriver returns the driver over link. It keeps an upload in spool on
// its way to the printer. SetLink has to be told of every connection.
func NewQueueDriver(link *Link, spool domain.Spooler, log *slog.Logger) *QueueDriver {
	return &QueueDriver{link: link, spool: spool, log: log}
}

// SetLink takes a change of the connection (service.WatchConfig.OnLink), before
// the queue does. What was known of the printer ends with the connection.
func (d *QueueDriver) SetLink(s domain.LinkState) {
	var c *Client
	if s.Up() {
		c = d.link.current()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if s.Gen < d.gen {
		return
	}
	d.gen, d.client, d.pause, d.upload = s.Gen, c, nil, uploadNone
}

// at returns connection conn, or domain.ErrNotSent if that is over.
func (d *QueueDriver) at(conn uint64) (*Client, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client == nil || d.gen != conn {
		return nil, fmt.Errorf("%w: that connection is over (%w)", domain.ErrNotSent, domain.ErrNotConnected)
	}
	return d.client, nil
}

// Observe implements domain.QueueDriver. The attempt is known by the name of its
// file, which no other start has (domain.AttemptFilename).
func (d *QueueDriver) Observe(st *domain.Status) domain.DriverObservation {
	o := domain.DriverObservation{
		State: int(st.MachineStatus.Status), SubStatus: st.MachineStatus.SubStatus,
		Condition: domain.ConditionOf(st, false), ExceptionCodes: st.ExceptionCodes(),
		AttemptID: domain.AttemptOfFilename(path.Base(st.PrintStatus.Filename)), PrinterJobUUID: st.PrintStatus.UUID,
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if o.Condition == domain.ConditionUploading {
		o.OwnUpload = d.upload != uploadNone
	} else if d.upload == uploadOver {
		d.upload = uploadNone
	}
	o.PauseCause = d.pauseCause(o)
	return o
}

// pauseCause is why the print stands still. The caller holds mu.
func (d *QueueDriver) pauseCause(o domain.DriverObservation) domain.PauseCause {
	p := d.pause
	switch {
	case o.Condition == domain.ConditionInterrupted:
		d.pause = nil
		return domain.PauseCauseInterruption
	case p == nil:
	case o.Condition == domain.ConditionPaused:
		if len(o.ExceptionCodes) > 0 || !p.seen && time.Since(p.asked) > lifecycleTimeout {
			d.pause = nil // something else may have paused it
			break
		}
		if p.seen = true; p.accepted {
			return domain.PauseCauseRequested
		}
	case p.seen && p.accepted:
		d.pause = nil // that pause is over
	default:
		// A pause that ended before the printer accepted this one was another:
		// the one that was asked for is still to come.
		p.seen = false
	}
	return domain.PauseCauseUnknown
}

// Upload implements domain.QueueDriver. The printer wants the MD5 of the whole
// file first, so the file is spooled.
func (d *QueueDriver) Upload(ctx context.Context, conn uint64, f domain.PrintFile) error {
	file, size, remove, err := d.spool.Spool(ctx, f.Body)
	if err != nil {
		return err
	}
	defer remove()
	if size != f.Size {
		return fmt.Errorf("replicator: upload: the file has %d bytes, not %d", size, f.Size)
	}
	c, err := d.at(conn)
	if err != nil {
		return err
	}
	d.setUpload(conn, uploadRunning)
	defer d.setUpload(conn, uploadOver)
	return c.UploadFile(ctx, file, f.Name, &domain.UploadOptions{Progress: func(_, _ int64) bool {
		_, err := d.at(conn)
		return err == nil
	}})
}

// UploadVia stores a file on the printer over hc. It goes on from one part of
// the file to the next only while the connection is the same and proceed, asked
// each time, has no error. Once the printer has all of it, neither matters.
func (d *QueueDriver) UploadVia(ctx context.Context, conn uint64, hc *http.Client, r io.ReadSeeker, name string, proceed func() error) error {
	c, err := d.at(conn)
	if err != nil {
		return err
	}
	d.setUpload(conn, uploadRunning)
	defer d.setUpload(conn, uploadOver)
	return c.uploadVia(ctx, hc, r, name, &domain.UploadOptions{Progress: func(sent, total int64) bool {
		if sent == total {
			return true
		}
		_, err := d.at(conn)
		return err == nil && proceed() == nil
	}})
}

func (d *QueueDriver) setUpload(conn uint64, phase uploadPhase) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gen == conn {
		d.upload = phase
	}
}

// SetAutoRefill implements domain.QueueDriver.
func (d *QueueDriver) SetAutoRefill(ctx context.Context, conn uint64, on bool) error {
	c, err := d.at(conn)
	if err != nil {
		return err
	}
	return c.SetAutoRefill(ctx, on)
}

// plates are the print layouts of the plates the contract names.
var plates = map[string]domain.PrintLayout{"Textured PEI Plate": domain.PlateTextured, "Smooth Plate": domain.PlateSmooth}

// startParams are the parameters of a start, with the options as confirmed.
func startParams(c domain.StartCommand) (domain.StartPrintParams, error) {
	plate, ok := plates[c.Options.BedType]
	if !ok {
		return domain.StartPrintParams{}, fmt.Errorf("%w: the printer has no plate %q", domain.ErrNotSent, c.Options.BedType)
	}
	p := domain.StartPrintParams{Filename: c.Filename, Storage: domain.StorageLocal, Config: domain.PrintConfig{
		DelayVideo: c.Options.Timelapse, PrinterCheck: c.Options.BedLeveling, BedLevelForce: c.Options.BedLevelForce, PrintLayout: plate,
	}}
	for _, m := range c.Options.SlotMap {
		p.Config.SlotMap = append(p.Config.SlotMap, domain.SlotMapItem{T: int(m.Tool), CanvasID: int(m.UnitID), TrayID: int(m.SlotID)})
	}
	return p, nil
}

// Sent is a command that was handed to the connection.
type Sent struct {
	s    *sending
	done chan struct{}
	err  error // set before done is closed
}

// Done is closed once it is known what became of the command.
func (s *Sent) Done() <-chan struct{} { return s.done }

// Err is what became of the command, once Done is closed: nil if the printer
// took it, a *PrinterError with the printer's answer if not, domain.ErrNotSent
// if it never left. After any other error it may have been carried out.
func (s *Sent) Err() error { return s.err }

// Withdraw takes the command back if it has not left yet, which ends it with
// domain.ErrNotSent, and reports whether it did.
func (s *Sent) Withdraw() bool {
	if !s.s.cn.out.withdraw(s.s.id) {
		return false
	}
	s.s.c.fail(s.s.id, fmt.Errorf("%w: withdrawn", domain.ErrNotSent))
	return true
}

// begin hands a command to connection conn. gate is asked right before it
// leaves (nil: nothing is). apply is that of Client.call, then is called with
// the outcome before the command is done.
func (d *QueueDriver) begin(conn uint64, m Method, params any, gate func() error, apply func(json.RawMessage), then func(error)) (*Sent, error) {
	cl, err := d.at(conn)
	if err != nil {
		return nil, err
	}
	s, err := cl.send(m, params, m == MethodUrgentStop, gate, apply)
	if err != nil {
		return nil, err
	}
	out := &Sent{s: s, done: make(chan struct{})}
	go func() {
		if out.err = s.wait(); out.err != nil {
			d.log.Warn("the printer did not confirm a command", "method", m, "error", out.err)
		}
		if then != nil {
			then(out.err)
		}
		close(out.done)
	}()
	return out, nil
}

// BeginStart starts a print, with the options as they are.
func (d *QueueDriver) BeginStart(conn uint64, c domain.StartCommand, gate func() error) (*Sent, error) {
	p, err := startParams(c)
	if err != nil {
		return nil, err
	}
	s, err := d.begin(conn, MethodStartPrint, startPrintParamsToWire(p), gate, nil, nil)
	if err == nil {
		d.forgetPause()
	}
	return s, err
}

// BeginPause pauses the print.
func (d *QueueDriver) BeginPause(conn uint64, gate func() error) (*Sent, error) {
	cl, err := d.at(conn)
	if err != nil {
		return nil, err
	}
	p := &pauseRequest{asked: time.Now()}
	d.mu.Lock()
	d.pause = p
	d.mu.Unlock()
	s, err := d.begin(conn, MethodPausePrint, nil, gate, func(json.RawMessage) {
		d.mu.Lock()
		defer d.mu.Unlock()
		p.accepted = true
	}, func(err error) {
		if err != nil {
			return
		}
		// The pause may have been reported before it was confirmed. Asking for the
		// status shows it again, now with its cause.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), DefaultRequestTimeout)
			defer cancel()
			_, _ = cl.Status(ctx)
		}()
	})
	if err != nil {
		d.forgetPause()
	}
	return s, err
}

// BeginResume resumes the print.
func (d *QueueDriver) BeginResume(conn uint64, gate func() error) (*Sent, error) {
	return d.beginLifecycle(conn, MethodResumePrint, gate)
}

// BeginCancel cancels the print.
func (d *QueueDriver) BeginCancel(conn uint64, gate func() error) (*Sent, error) {
	return d.beginLifecycle(conn, MethodCancelPrint, gate)
}

// BeginEmergencyStop stops the printer. It overtakes the commands that have not
// left yet, which are then never sent.
func (d *QueueDriver) BeginEmergencyStop(conn uint64, gate func() error) (*Sent, error) {
	return d.beginLifecycle(conn, MethodUrgentStop, gate)
}

func (d *QueueDriver) beginLifecycle(conn uint64, m Method, gate func() error) (*Sent, error) {
	s, err := d.begin(conn, m, nil, gate, nil, nil)
	if err == nil {
		d.forgetPause()
	}
	return s, err
}

// BeginAutoRefill changes the setting of the printer, in order with the other
// commands.
func (d *QueueDriver) BeginAutoRefill(conn uint64, on bool, gate func() error) (*Sent, error) {
	return d.begin(conn, MethodSetAutoRefill, map[string]bool{"auto_refill": on}, gate, nil, nil)
}

// SendStart implements domain.QueueDriver.
func (d *QueueDriver) SendStart(conn uint64, c domain.StartCommand) (<-chan domain.StartReply, error) {
	s, err := d.BeginStart(conn, c, nil)
	if err != nil {
		return nil, err
	}
	replies := make(chan domain.StartReply, 1)
	go func() {
		defer close(replies)
		<-s.Done()
		replies <- domain.StartReply{Accepted: s.Err() == nil, Lost: s.Err() != nil && !Refused(s.Err())}
	}()
	return replies, nil
}

// Refused reports whether err is the printer's answer that it did not take a
// command. What refuses one is an error the printer names. After an unknown
// one, or no answer, the command may have been carried out.
func Refused(err error) bool {
	var pe *PrinterError
	if errors.As(err, &pe) {
		return pe.Code != CodeUnknownError
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Code != CodeSuccess && he.Code != CodeUnknownError || he.StatusCode >= 400 && he.StatusCode < 500
	}
	return false
}

// SendPause implements domain.QueueDriver.
func (d *QueueDriver) SendPause(conn uint64) error {
	_, err := d.BeginPause(conn, nil)
	return err
}

// SendResume implements domain.QueueDriver.
func (d *QueueDriver) SendResume(conn uint64) error {
	_, err := d.BeginResume(conn, nil)
	return err
}

// SendCancel implements domain.QueueDriver.
func (d *QueueDriver) SendCancel(conn uint64) error {
	_, err := d.BeginCancel(conn, nil)
	return err
}

func (d *QueueDriver) forgetPause() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pause = nil
}

// SendEmergencyStop implements domain.QueueDriver. It overtakes the commands
// that have not left yet, which are then never sent, and returns once the
// printer's broker has it.
func (d *QueueDriver) SendEmergencyStop(ctx context.Context) error {
	cl := d.link.current()
	if cl == nil {
		return domain.ErrNotConnected
	}
	s, err := cl.send(MethodUrgentStop, nil, true, nil, nil)
	if err != nil {
		return err
	}
	d.forgetPause()
	go func() {
		if err := s.wait(); err != nil {
			d.log.Warn("the printer did not confirm a command", "method", MethodUrgentStop, "error", err)
		}
	}()
	select {
	case err := <-s.sent:
		return err
	case <-ctx.Done():
		s.cn.out.withdraw(s.id) // it is not kept for later
		return ctx.Err()
	}
}
