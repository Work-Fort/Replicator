package bambu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

// maxTools bounds the material mapping of a start.
const maxTools = 64

func disconnected() *driver.NotSentError {
	return driver.NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DISCONNECTED, driver.CodeDisconnected, nil)
}

// check returns the connection gen, if a command for it may be written now: the user
// allows it, the connection is that one, and the printer is known to take it.
func (d *Driver) check(gen uint64) (*session, error) {
	const other = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED
	if !d.controlAllowed() {
		return nil, driver.NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_READ_ONLY, driver.CodeReadOnly, nil)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case gen != d.gen:
		return nil, driver.NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_GENERATION_MISMATCH, driver.CodeGeneration, nil)
	case d.s == nil:
		return nil, disconnected()
	case d.control == driver.ControlDeveloperModeOff:
		return nil, driver.NotSent(other, driver.CodeDeveloperModeOff, nil)
	case d.control != driver.ControlAccepted:
		return nil, driver.NotSent(other, driver.CodeControlUnavailable, nil)
	}
	return d.s, nil
}

// send writes a command for connection gen. Without urgent, an emergency stop that
// comes before its write ends it.
func (d *Driver) send(gen uint64, v verb, params map[string]any, urgent bool) (*Pending, error) {
	s, err := d.check(gen)
	if err != nil {
		return nil, err
	}
	stops := d.stops.Load()
	return s.send(v, params, func() error {
		if !urgent && d.stops.Load() != stops {
			return driver.Preempted()
		}
		_, err := d.check(gen)
		return err
	})
}

// Start starts the print that a person has confirmed, of a file that Upload has
// stored. The caller makes sure of the confirmation: nothing here knows whether the
// bed is clear. An option that the printer has no counterpart for is refused, and
// none is changed. The build plate is part of the sliced file: the printer takes none.
func (d *Driver) Start(gen uint64, c *replicatorv1.BridgeStartCommand) (*Pending, error) {
	if _, err := d.check(gen); err != nil {
		return nil, err
	}
	if err := checkPrintName(c.GetFilename()); err != nil {
		return nil, err
	}
	o := c.GetOptions()
	if o.GetBedLevelForce() {
		return nil, driver.Invalid("the printer cannot be told to level a bed that it has a mesh of")
	}
	mapping, err := materials(o.GetSlotMap())
	if err != nil {
		return nil, err
	}
	name := printerName(c.GetFilename())
	return d.send(gen, verbStart, map[string]any{
		"param": plateFile, "url": "ftp:///" + name, "file": "", "md5": "",
		"subtask_name": strings.TrimSuffix(name, containerEnding), // the printer reports it
		"project_id":   "0", "profile_id": "0", "task_id": "0", "subtask_id": "0",
		"bed_type": "auto", "bed_levelling": o.GetBedLeveling(), "timelapse": o.GetTimelapse(),
		"flow_cali": false, "vibration_cali": false, "layer_inspect": false,
		"use_ams": len(mapping) > 0, "ams_mapping": mapping,
	}, false)
}

// materials is the printer's form of a slot map: for each tool the number of its slot,
// counted through all units of four, or -1.
func materials(slots []*replicatorv1.SlotMapping) ([]int32, error) {
	out := []int32{}
	for _, m := range slots {
		tool, unit, slot := m.GetTool(), m.GetUnitId(), m.GetSlotId()
		if tool < 0 || tool >= maxTools || unit < 0 || unit > 3 || slot < 0 || slot > 3 {
			return nil, driver.Invalid("the printer has no such tool or slot")
		}
		for int(tool) >= len(out) {
			out = append(out, -1)
		}
		out[tool] = unit*4 + slot
	}
	return out, nil
}

// Pause pauses the running print.
func (d *Driver) Pause(gen uint64) (*Pending, error) { return d.send(gen, verbPause, nil, false) }

// Resume resumes the paused print.
func (d *Driver) Resume(gen uint64) (*Pending, error) { return d.send(gen, verbResume, nil, false) }

// Cancel cancels the running print.
func (d *Driver) Cancel(gen uint64) (*Pending, error) { return d.send(gen, verbStop, nil, false) }

// EmergencyStop stops the print at once. It overtakes the commands and uploads of
// which no write has begun, which then end with driver.ErrNotSent, and never waits
// for an upload. While control is not allowed it is refused like every other verb.
func (d *Driver) EmergencyStop(gen uint64) (*Pending, error) {
	if _, err := d.check(gen); err != nil {
		return nil, err
	}
	d.stops.Add(1)
	return d.send(gen, verbStop, nil, true)
}

// SetAutoRefill is a verb of the bridge that this printer has nothing for. It is
// always refused, and nothing is sent.
func (d *Driver) SetAutoRefill(gen uint64, _ bool) (*Pending, error) {
	if _, err := d.check(gen); err != nil {
		return nil, err
	}
	return nil, driver.Invalid("the printer has no such setting here")
}

// Upload stores a file on the printer as filename, and returns once the printer
// has all of it or it is known that it does not. It starts nothing. The caller has
// verified the size bytes of r, which are copied to a temporary file first. When
// control is no longer allowed, or the connection ends, the upload stops with
// driver.ErrUnknown.
func (d *Driver) Upload(ctx context.Context, gen uint64, r io.Reader, filename string, size int64) error {
	stops := d.stops.Load()
	allowed := func() error {
		_, err := d.check(gen)
		return err
	}
	ready := func() error { // until the printer is told to make the file
		if err := allowed(); err != nil {
			return err
		}
		if d.stops.Load() != stops {
			return driver.Preempted()
		}
		return nil
	}
	if err := ready(); err != nil {
		return err
	}
	if err := checkPrintName(filename); err != nil {
		return err
	}
	if size <= 0 {
		return driver.Invalid("a file of %d bytes", size)
	}
	select {
	case d.upload <- struct{}{}:
		defer func() { <-d.upload }()
	case <-ctx.Done():
		return unsent(ctx.Err())
	}
	bad := func(err error) error {
		if errors.Is(err, driver.ErrNotSent) {
			return err
		}
		return driver.NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, driver.CodeBadFile, err)
	}
	file, err := driver.Spool(ctx, r, size)
	if err != nil {
		return bad(err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	send, remove, err := packed(file, size, filename)
	if err != nil {
		return bad(err)
	}
	defer remove()

	d.mu.Lock()
	p, code, peer := d.pin, d.accessCode, d.peer
	d.mu.Unlock()
	if err := ready(); err != nil { // the three are those of connection gen
		return err
	}
	var wrote atomic.Bool
	t := &transfer{
		pin: p, accessCode: code, host: peer, port: d.cfg.FTPSPort, timeout: d.cfg.ConnectTimeout,
		ready: ready, allowed: allowed, begun: func() { wrote.Store(true) },
	}
	err = t.run(ctx, send, printerName(filename))
	if errors.Is(err, ErrCertMismatch) {
		d.distrust(gen, err)
	}
	var said *reply
	switch {
	case err == nil:
		return nil
	case !wrote.Load():
		return unsent(err)
	case errors.As(err, &said):
		return driver.Refused(said.code, err)
	}
	return fmt.Errorf("%w: %w", driver.ErrUnknown, err)
}

// unsent is err, which ended a command before any write, as a *driver.NotSentError.
func unsent(err error) error {
	const gone = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DISCONNECTED
	var ns *driver.NotSentError
	switch {
	case errors.As(err, &ns):
		return ns
	case errors.Is(err, domain.ErrSerialMismatch):
		return driver.NotSent(gone, driver.CodeSerial, err)
	}
	return driver.NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, driver.CodeNotSent, err)
}
