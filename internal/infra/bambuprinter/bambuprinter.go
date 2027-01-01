// Package bambuprinter is a Bambu Lab printer that the daemon connects to itself, in
// the domain's terms. The protocol, and all that protects the access code, is in
// pkg/driver/bambu.
package bambuprinter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/pkg/driver"
	"github.com/Work-Fort/Replicator/pkg/driver/bambu"
)

// Printer is the one connection to the printer. It is its status stream, and the
// domain.QueueDriver of it: whether that can do anything is up to
// bambu.Config.AllowControl.
type Printer struct {
	options   func(context.Context) (bambu.Config, error)
	onControl func(domain.ControlAvailability)

	mu     sync.Mutex
	driver *bambu.Driver // kept between connections: it knows where the printer was last
	key    key           // what driver was made with
	local  uint64        // the driver's number of the connection, 0: none
	conn   uint64        // the queue's number of it, 0: none
	latest *domain.Status
}

// key is the part of the options that makes another driver necessary.
type key struct{ host, serial, cert, spki, code string }

var (
	_ domain.PrinterStatusPort = (*Printer)(nil)
	_ domain.QueueDriver       = (*Printer)(nil)
	_ domain.HealthChecker     = (*Printer)(nil)
	_ domain.PrinterReader     = (*Printer)(nil)
)

// New returns the printer. options is asked before every connection, and onControl is
// told what is known of whether the printer can be controlled.
func New(options func(context.Context) (bambu.Config, error), onControl func(domain.ControlAvailability)) *Printer {
	return &Printer{options: options, onControl: onControl}
}

// Driver implements domain.PrinterStatusPort.
func (p *Printer) Driver() domain.PrinterDriver { return domain.DriverBambuLAN }

// Ping implements domain.HealthChecker.
func (p *Printer) Ping(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.local == 0 {
		return domain.ErrNotConnected
	}
	return nil
}

func (p *Printer) open(ctx context.Context) (*bambu.Driver, error) {
	cfg, err := p.options(ctx)
	if err != nil {
		return nil, err
	}
	k := key{cfg.Host, cfg.PinnedSerial, cfg.PinnedCertSHA256, cfg.PinnedSPKISHA256, cfg.AccessCode}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.driver == nil || k != p.key {
		d, err := bambu.New(cfg)
		if err != nil {
			return nil, domain.Invalidf("the printer's configuration: %v", err)
		}
		p.driver, p.key = d, k
	}
	return p.driver, nil
}

var controls = map[replicatorv1.PrinterControlAvailability]domain.ControlAvailability{
	replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_AVAILABLE:          domain.ControlAvailable,
	replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_WATCH_ONLY:         domain.ControlWatchOnly,
	replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_DEVELOPER_MODE_OFF: domain.ControlDeveloperModeOff,
	replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNAVAILABLE:        domain.ControlUnavailable,
}

// Stream implements domain.StatusStream: one connection, or one attempt at it.
func (p *Printer) Stream(ctx context.Context, h domain.StreamHandler) error {
	d, err := p.open(ctx)
	if err != nil {
		return err
	}
	cctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	connected := false
	err = d.Run(cctx, bambu.Handler{
		OnLink: func(u *replicatorv1.BridgeLinkUpdate, cause error) {
			up := u.GetLink().GetPhase() == replicatorv1.LinkPhase_LINK_PHASE_UP
			if up && !connected {
				connected = true
				p.mu.Lock()
				p.local = u.GetLocalLinkGen()
				p.mu.Unlock()
				if h.OnConnected != nil {
					h.OnConnected(domain.Connection{Host: d.Host()})
				}
			}
			if !up {
				p.mu.Lock()
				p.local, p.conn, p.latest = 0, 0, nil
				p.mu.Unlock()
			}
			p.onControl(controls[u.GetControlAvailability()])
			if !up && cause != nil {
				end(cause) // the next connection is the caller's to make
			}
		},
		OnReport: func(_ uint64, r domain.BridgeReport) {
			st := statusOf(r)
			p.mu.Lock()
			p.latest = st
			p.mu.Unlock()
			if h.OnStatus != nil {
				h.OnStatus(st)
			}
		},
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if cause := context.Cause(cctx); cause != nil {
		return cause
	}
	return err
}

// machine is the nearest there is among the states that the older parts of the API
// know (GET /v1/status, replicator wait).
var machine = map[domain.Condition]domain.MachineStatus{
	domain.ConditionIdle:        {Status: domain.StateIdle},
	domain.ConditionCompleted:   {Status: domain.StatePrinting, SubStatus: domain.SubCompleted},
	domain.ConditionStopped:     {Status: domain.StatePrinting, SubStatus: domain.SubStopped},
	domain.ConditionPreparing:   {Status: domain.StatePrinting, SubStatus: 1405},
	domain.ConditionPrinting:    {Status: domain.StatePrinting, SubStatus: domain.SubPrinting},
	domain.ConditionPaused:      {Status: domain.StatePrinting, SubStatus: domain.SubPaused},
	domain.ConditionInterrupted: {Status: domain.StatePrinting, SubStatus: domain.SubInterruption},
	domain.ConditionError:       {Status: domain.StateEmergencyStop},
}

func statusOf(r domain.BridgeReport) *domain.Status {
	st := &domain.Status{Bridge: &r, MachineStatus: machine[r.Observation.Condition]}
	st.MachineStatus.ExceptionStatus = r.Observation.ExceptionCodes
	heater := func(t *domain.TemperatureReading) (h domain.Heater) {
		if t != nil && t.CurrentC != nil {
			h.Temperature = *t.CurrentC
		}
		if t != nil && t.TargetC != nil {
			h.Target = *t.TargetC
		}
		return h
	}
	st.HeaterBed, st.Extruder = heater(r.Telemetry.Bed), heater(r.Telemetry.Nozzle)
	st.ZTemperatureSensor.Temperature = heater(r.Telemetry.Chamber).Temperature
	if p := r.Telemetry.Progress; p != nil {
		st.PrintStatus.Filename = p.JobName
		if p.Percent != nil {
			st.MachineStatus.Progress = int(*p.Percent)
		}
		if p.CurrentLayer != nil {
			st.PrintStatus.CurrentLayer = int(*p.CurrentLayer)
		}
		if p.TotalLayer != nil {
			st.PrintStatus.TotalLayer = int(*p.TotalLayer)
		}
		if p.RemainingS != nil {
			st.PrintStatus.RemainingTimeSec = *p.RemainingS
		}
	}
	return st
}

// SetLink takes a change of the connection (service.WatchConfig.OnLink), before the
// queue does.
func (p *Printer) SetLink(s domain.LinkState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.conn = 0
	if s.Up() && p.local != 0 {
		p.conn = s.Gen
	}
}

// at returns the driver and its number of connection conn.
func (p *Printer) at(conn uint64) (*bambu.Driver, uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if conn == 0 || p.conn != conn {
		return nil, 0, fmt.Errorf("%w: that connection is over (%w)", domain.ErrNotSent, domain.ErrNotConnected)
	}
	return p.driver, p.local, nil
}

// failure is an error of the driver in the domain's terms.
func failure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, driver.ErrUnknown): // first: it wins over anything it wraps
		return err
	case errors.Is(err, driver.ErrNotSent):
		return fmt.Errorf("%w: %w", domain.ErrNotSent, err)
	case errors.Is(err, driver.ErrRefused):
		return fmt.Errorf("%w by the printer: %w", domain.ErrRejected, err)
	}
	return err
}

// Observe implements domain.QueueDriver. The driver has done it already.
func (p *Printer) Observe(st *domain.Status) domain.DriverObservation {
	if st.Bridge == nil {
		return domain.DriverObservation{Condition: domain.ConditionUnknown}
	}
	return st.Bridge.Observation
}

// Upload implements domain.QueueDriver.
func (p *Printer) Upload(ctx context.Context, conn uint64, f domain.PrintFile) error {
	d, local, err := p.at(conn)
	if err != nil {
		return err
	}
	return failure(d.Upload(ctx, local, f.Body, f.Name, f.Size))
}

// SetAutoRefill implements domain.QueueDriver. The printer has no such setting here.
func (p *Printer) SetAutoRefill(_ context.Context, conn uint64, on bool) error {
	return p.send(conn, func(d *bambu.Driver, local uint64) (*bambu.Pending, error) { return d.SetAutoRefill(local, on) })
}

// SendStart implements domain.QueueDriver.
func (p *Printer) SendStart(conn uint64, c domain.StartCommand) (<-chan domain.StartReply, error) {
	d, local, err := p.at(conn)
	if err != nil {
		return nil, err
	}
	o := &replicatorv1.PrintOptions{
		BedType: c.Options.BedType, BedLeveling: c.Options.BedLeveling, BedLevelForce: c.Options.BedLevelForce, Timelapse: c.Options.Timelapse, AutoRefill: c.Options.AutoRefill,
	}
	for _, m := range c.Options.SlotMap {
		o.SlotMap = append(o.SlotMap, &replicatorv1.SlotMapping{Tool: m.Tool, UnitId: m.UnitID, SlotId: m.SlotID})
	}
	sent, err := d.Start(local, &replicatorv1.BridgeStartCommand{AttemptId: c.AttemptID, Filename: c.Filename, Options: o})
	if err != nil {
		return nil, failure(err)
	}
	replies := make(chan domain.StartReply, 1)
	go func() { // it ends with the connection at the latest
		defer close(replies)
		err := sent.Wait(context.Background())
		replies <- domain.StartReply{Accepted: err == nil, Lost: err != nil && !errors.Is(err, driver.ErrRefused)}
	}()
	return replies, nil
}

func (p *Printer) send(conn uint64, give func(*bambu.Driver, uint64) (*bambu.Pending, error)) error {
	d, local, err := p.at(conn)
	if err != nil {
		return err
	}
	_, err = give(d, local)
	return failure(err)
}

// SendPause implements domain.QueueDriver.
func (p *Printer) SendPause(conn uint64) error { return p.send(conn, (*bambu.Driver).Pause) }

// SendResume implements domain.QueueDriver.
func (p *Printer) SendResume(conn uint64) error { return p.send(conn, (*bambu.Driver).Resume) }

// SendCancel implements domain.QueueDriver.
func (p *Printer) SendCancel(conn uint64) error { return p.send(conn, (*bambu.Driver).Cancel) }

// SendEmergencyStop implements domain.QueueDriver. It succeeds only once the printer
// has accepted the stop: after anything else a person has to use the printer's own
// switch.
func (p *Printer) SendEmergencyStop(ctx context.Context) error {
	p.mu.Lock()
	d, local := p.driver, p.local
	p.mu.Unlock()
	if d == nil || local == 0 {
		return fmt.Errorf("%w: %w", domain.ErrStopNotSent, domain.ErrNotConnected)
	}
	sent, err := d.EmergencyStop(local)
	if err == nil {
		err = sent.Wait(ctx)
	}
	if err != nil {
		return errors.Join(domain.ErrStopNotSent, failure(err))
	}
	return nil
}

// Prober implements domain.CredentialProber for the printer that Options names.
type Prober struct {
	Options func(ctx context.Context, c domain.PrinterCredential) (bambu.Config, error)
}

var _ domain.CredentialProber = Prober{}

// ProbeCredential implements domain.CredentialProber. Only the printer with the
// pinned certificate gets the access code.
func (p Prober) ProbeCredential(ctx context.Context, c domain.PrinterCredential) (string, error) {
	cfg, err := p.Options(ctx, c)
	if err == nil {
		err = bambu.Probe(ctx, cfg)
	}
	switch {
	case err == nil:
		return cfg.PinnedSerial, nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, domain.ErrSerialMismatch):
		return "", domain.ErrPrinterMismatch
	case errors.Is(err, domain.ErrUnauthorized):
		return "", domain.ErrCredentialRejected
	}
	return "", domain.ErrPrinterUnreachable
}

// The rest is domain.PrinterReader: what the daemon can read of an Elegoo printer, and
// this driver does not have.

func unsupported() error {
	return &domain.Error{Kind: domain.ErrUnavailable, Msg: "not available for this kind of printer"}
}

// LatestStatus implements domain.StatusReader.
func (p *Printer) LatestStatus(context.Context) *domain.Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.latest
}

// Status implements domain.StatusReader, with the last status that came.
func (p *Printer) Status(ctx context.Context) (*domain.Status, error) {
	if st := p.LatestStatus(ctx); st != nil {
		return st, nil
	}
	return nil, domain.ErrNotConnected
}

// Attributes implements domain.PrinterInfoReader.
func (p *Printer) Attributes(context.Context) (*domain.Attributes, error) { return nil, unsupported() }

// DiskInfo implements domain.PrinterInfoReader.
func (p *Printer) DiskInfo(context.Context) (*domain.DiskInfo, error) { return nil, unsupported() }

// History implements domain.PrinterInfoReader.
func (p *Printer) History(context.Context) (*domain.History, error) { return nil, unsupported() }

// CanvasStatus implements domain.CanvasReader.
func (p *Printer) CanvasStatus(context.Context) (*domain.CanvasInfo, error) {
	return nil, unsupported()
}

// ListFiles implements domain.FileReader.
func (p *Printer) ListFiles(context.Context, domain.FileListParams) (*domain.FileList, error) {
	return nil, unsupported()
}

// FileDetail implements domain.FileReader.
func (p *Printer) FileDetail(context.Context, domain.Storage, string, string) (*domain.FileDetail, error) {
	return nil, unsupported()
}

// FileThumbnail implements domain.FileReader.
func (p *Printer) FileThumbnail(context.Context, domain.Storage, string) (string, error) {
	return "", unsupported()
}

// Download implements domain.FileDownloader.
func (p *Printer) Download(context.Context, domain.Storage, string, io.Writer) (int64, error) {
	return 0, unsupported()
}
