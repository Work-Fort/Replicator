package cc2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
)

// uploadAnswerTimeout is how long the printer has to answer one part of a file.
const uploadAnswerTimeout = 2 * time.Minute

// Pending is a command on its way. Commands leave in the order of the calls that
// gave them.
type Pending struct{ sent *printer.Sent }

// Wait returns what became of the command (see the package comment). The printer
// answers once it has done what it was asked, which can take a minute and more.
// When ctx is done first, a command that has not left is taken back, and for any
// other the outcome is ErrUnknown.
func (p *Pending) Wait(ctx context.Context) error {
	select {
	case <-p.sent.Done():
	case <-ctx.Done():
		if !p.sent.Withdraw() {
			select {
			case <-p.sent.Done(): // it ended just now
				return outcome(p.sent.Err())
			default:
				return fmt.Errorf("%w: %w", ErrUnknown, ctx.Err())
			}
		}
		<-p.sent.Done()
	}
	return outcome(p.sent.Err())
}

// check fails unless a command for connection gen may be written now.
func (d *Driver) check(gen uint64) error {
	if !d.controlAllowed() {
		return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_READ_ONLY, codeReadOnly, nil)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if gen != d.gen {
		return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_GENERATION_MISMATCH, codeGeneration, nil)
	}
	if !d.up {
		return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DISCONNECTED, codeDisconnected, nil)
	}
	return nil
}

// give hands a command for connection gen over with begin, which is given the
// check to repeat right before the write.
func (d *Driver) give(gen uint64, begin func(gate func() error) (*printer.Sent, error)) (*Pending, error) {
	if err := d.check(gen); err != nil {
		return nil, err
	}
	s, err := begin(func() error { return d.check(gen) })
	if err != nil {
		return nil, outcome(err)
	}
	return &Pending{sent: s}, nil
}

// SetAutoRefill changes the printer's setting to go on with another slot of the
// same material when one is empty.
func (d *Driver) SetAutoRefill(gen uint64, enabled bool) (*Pending, error) {
	return d.give(gen, func(gate func() error) (*printer.Sent, error) { return d.queue.BeginAutoRefill(gen, enabled, gate) })
}

// Start starts the print that a person has confirmed, with the options exactly as
// they are. auto_refill has its own verb. The caller makes sure of the
// confirmation: nothing here knows whether the bed is clear.
func (d *Driver) Start(gen uint64, c *replicatorv1.BridgeStartCommand) (*Pending, error) {
	return d.give(gen, func(gate func() error) (*printer.Sent, error) {
		if err := checkFilename(c.GetFilename()); err != nil {
			return nil, err
		}
		o := c.GetOptions()
		cmd := domain.StartCommand{AttemptID: c.GetAttemptId(), Filename: c.GetFilename(), Options: domain.PrintOptions{
			BedType: o.GetBedType(), BedLeveling: o.GetBedLeveling(), BedLevelForce: o.GetBedLevelForce(), Timelapse: o.GetTimelapse(),
		}}
		for _, m := range o.GetSlotMap() {
			cmd.Options.SlotMap = append(cmd.Options.SlotMap, domain.SlotMapping{Tool: m.GetTool(), UnitID: m.GetUnitId(), SlotID: m.GetSlotId()})
		}
		return d.queue.BeginStart(gen, cmd, gate)
	})
}

// Pause pauses the running print.
func (d *Driver) Pause(gen uint64) (*Pending, error) {
	return d.give(gen, func(gate func() error) (*printer.Sent, error) { return d.queue.BeginPause(gen, gate) })
}

// Resume resumes the paused print.
func (d *Driver) Resume(gen uint64) (*Pending, error) {
	return d.give(gen, func(gate func() error) (*printer.Sent, error) { return d.queue.BeginResume(gen, gate) })
}

// Cancel cancels the running print.
func (d *Driver) Cancel(gen uint64) (*Pending, error) {
	return d.give(gen, func(gate func() error) (*printer.Sent, error) { return d.queue.BeginCancel(gen, gate) })
}

// EmergencyStop stops the printer at once. It overtakes the commands and uploads
// of which no write has begun, which then end with ErrNotSent, and never waits for
// an upload. While control is not allowed it is refused like every other verb.
func (d *Driver) EmergencyStop(gen uint64) (*Pending, error) {
	return d.give(gen, func(gate func() error) (*printer.Sent, error) {
		d.stops.Add(1)
		return d.queue.BeginEmergencyStop(gen, gate)
	})
}

// Upload stores a file on the printer as filename, and returns once the printer
// has all of it or it is known that it does not. It starts nothing. The caller has
// verified the size bytes of r, which are copied to a temporary file first: the
// printer wants their digest before them. When control is no longer allowed, or the
// connection ends, the upload stops with ErrUnknown.
func (d *Driver) Upload(ctx context.Context, gen uint64, r io.Reader, filename string, size int64) error {
	stops := d.stops.Load()
	ready := func() error { // until the first write
		if err := d.check(gen); err != nil {
			return err
		}
		if d.stops.Load() != stops {
			return preempted()
		}
		return nil
	}
	if err := ready(); err != nil {
		return err
	}
	if err := checkFilename(filename); err != nil {
		return err
	}
	if size <= 0 {
		return invalid("a file of %d bytes", size)
	}
	select {
	case d.upload <- struct{}{}:
		defer func() { <-d.upload }()
	case <-ctx.Done():
		return unsent(ctx.Err())
	}
	file, err := spool(ctx, r, size)
	if err != nil {
		return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, codeBadFile, err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	if err := ready(); err != nil {
		return err
	}

	// Every connection of this upload, also one that replaces another half-way,
	// first makes sure that the printer is still at its address.
	var wrote atomic.Bool
	hc := printer.NewHTTPClient(func(dctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if _, err := d.verify(dctx, host); err != nil {
			if endpointError(err) && ctx.Err() == nil {
				d.distrust(gen, err)
			}
			return nil, err
		}
		c, err := (&net.Dialer{Timeout: printer.DefaultConnectTimeout}).DialContext(dctx, network, addr)
		if err != nil {
			return nil, err
		}
		proceed := ready
		if wrote.Load() {
			proceed = func() error { return d.check(gen) }
		}
		if err := proceed(); err != nil {
			_ = c.Close()
			return nil, err
		}
		return &markedConn{Conn: c, wrote: &wrote}, nil
	})
	hc.Transport.(*http.Transport).ResponseHeaderTimeout = uploadAnswerTimeout
	defer hc.CloseIdleConnections()
	err = d.queue.UploadVia(ctx, gen, hc, file, filename, func() error { return d.check(gen) })
	if err != nil && !wrote.Load() {
		return unsent(err)
	}
	return outcome(err)
}

// markedConn notes that a write to the printer has begun.
type markedConn struct {
	net.Conn
	wrote *atomic.Bool
}

func (c *markedConn) Write(b []byte) (int, error) {
	c.wrote.Store(true)
	return c.Conn.Write(b)
}

// spool copies r, which has to have exactly size bytes, to a temporary file.
func spool(ctx context.Context, r io.Reader, size int64) (_ *os.File, err error) {
	f, err := os.CreateTemp("", "cc2-upload-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	n, err := io.Copy(f, io.LimitReader(ctxReader{ctx, r}, size+1))
	if err != nil {
		return nil, err
	}
	if n != size {
		return nil, errors.New("the file is not of the size it should be")
	}
	_, err = f.Seek(0, io.SeekStart)
	return f, err
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

// checkFilename fails unless name is that of a file, without a path, that can
// stand in a header.
func checkFilename(name string) error {
	if name == "" || name == "." || name == ".." || len(name) > 255 ||
		strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f || r == '/' || r == '\\' }) {
		return invalid("not the name of a file")
	}
	return nil
}
