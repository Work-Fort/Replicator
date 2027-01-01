// Package fakeprinter is the fake driver: a simulated printer behind
// domain.PrinterStatusPort, for tests. There is no hardware and no network
// behind it, and it takes no command.
package fakeprinter

import (
	"context"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Printer is a simulated printer. A test connects it, has it report, and
// drops the connection.
type Printer struct {
	mu       sync.Mutex
	refuse   error
	handlers []domain.StreamHandler // one per connection, in order
	drop     chan error             // ends the open connection
	changed  chan struct{}          // closed, and replaced, on a connect
}

var _ domain.PrinterStatusPort = (*Printer)(nil)

// New returns a printer that accepts connections.
func New() *Printer { return &Printer{changed: make(chan struct{})} }

// Driver implements domain.PrinterStatusPort.
func (p *Printer) Driver() domain.PrinterDriver { return domain.DriverFake }

// Stream implements domain.StatusStream.
func (p *Printer) Stream(ctx context.Context, h domain.StreamHandler) error {
	p.mu.Lock()
	if err := p.refuse; err != nil {
		p.mu.Unlock()
		return err
	}
	p.mu.Unlock()
	if h.OnConnected != nil {
		h.OnConnected(domain.Connection{})
	}
	drop := make(chan error, 1)
	p.mu.Lock()
	p.drop = drop
	p.handlers = append(p.handlers, h)
	close(p.changed)
	p.changed = make(chan struct{})
	p.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-drop:
		return err
	}
}

// Refuse makes every later connection attempt fail with err; nil accepts
// them again.
func (p *Printer) Refuse(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse = err
}

// Drop ends the open connection with err.
func (p *Printer) Drop(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.drop != nil {
		p.drop <- err
		p.drop = nil
	}
}

// AwaitConnection returns once the n-th connection (from 1) is up, or with
// ctx's error.
func (p *Printer) AwaitConnection(ctx context.Context, n int) error {
	for {
		p.mu.Lock()
		count, changed := len(p.handlers), p.changed
		p.mu.Unlock()
		if count >= n {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// Report delivers st over the n-th connection (from 1), also when that one
// is long over: the late callback of a connection before.
func (p *Printer) Report(n int, st *domain.Status) {
	p.mu.Lock()
	h := p.handlers[n-1]
	p.mu.Unlock()
	h.OnStatus(st)
}

// Idle is the status of a printer that stands still at room temperature.
func Idle() *domain.Status {
	st := &domain.Status{
		MachineStatus: domain.MachineStatus{Status: domain.StateIdle},
		Extruder:      domain.Heater{Temperature: 25},
		HeaterBed:     domain.Heater{Temperature: 24},
	}
	heater := map[string]any{"temperature": 0.0, "target": 0.0}
	st.Reported = map[string]any{
		"machine_status": map[string]any{"status": 1.0, "sub_status": 0.0, "progress": 0.0},
		"extruder":       heater, "heater_bed": heater,
	}
	return st
}

// Printing is the status of a printer at percent of file.
func Printing(file string, percent int) *domain.Status {
	st := Idle()
	st.MachineStatus = domain.MachineStatus{Status: domain.StatePrinting, SubStatus: 2075, Progress: percent}
	st.PrintStatus = domain.PrintStatus{Filename: file, UUID: "job-1", CurrentLayer: 2, PrintDuration: 600, RemainingTimeSec: 900}
	st.Extruder = domain.Heater{Temperature: 219.5, Target: 220}
	st.HeaterBed = domain.Heater{Temperature: 59.8, Target: 60}
	st.Reported["print_status"] = map[string]any{"current_layer": 2.0, "print_duration": 600.0, "remaining_time_sec": 900.0}
	return st
}

// Simulated is a printer that is always there and idle, and reports so every
// interval. The daemon runs one for each configured fake printer.
type Simulated struct{ Interval time.Duration }

var _ domain.PrinterStatusPort = Simulated{}

// Driver implements domain.PrinterStatusPort.
func (Simulated) Driver() domain.PrinterDriver { return domain.DriverFake }

// Stream implements domain.StatusStream.
func (s Simulated) Stream(ctx context.Context, h domain.StreamHandler) error {
	h.OnConnected(domain.Connection{})
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for {
		h.OnStatus(Idle())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}
