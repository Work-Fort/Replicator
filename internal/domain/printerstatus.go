package domain

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"strings"
	"time"
)

// The read-only status of a printer, in terms that all drivers share. It is
// separate from the camera, the stored files and the physical controls: a
// holder of a PrinterStatusPort can do nothing but follow the status.

// PrinterStatusPort is one printer as a source of its status. It has no
// method that commands the printer or writes to it.
type PrinterStatusPort interface {
	// Driver is the kind of adapter behind the port.
	Driver() PrinterDriver
	StatusStream
}

// PrinterDriver is a kind of printer adapter.
type PrinterDriver int

const (
	// DriverElegooCC2 is the Elegoo Centauri Carbon 2.
	DriverElegooCC2 PrinterDriver = iota + 1
	// DriverFake is a simulated printer, for tests.
	DriverFake
	// DriverBambuLAN is a Bambu Lab printer in LAN-Only Mode.
	DriverBambuLAN
)

// ParsePrinterDriver is the driver with that name, 0 for none.
func ParsePrinterDriver(name string) PrinterDriver {
	for _, d := range []PrinterDriver{DriverElegooCC2, DriverFake, DriverBambuLAN} {
		if d.String() == name {
			return d
		}
	}
	return 0
}

// String is the driver's name, as the store keeps it.
func (d PrinterDriver) String() string {
	switch d {
	case DriverElegooCC2:
		return "elegoo_cc2"
	case DriverFake:
		return "fake"
	case DriverBambuLAN:
		return "bambu_lan"
	}
	return "unknown"
}

// PrinterInfo identifies a printer to clients.
type PrinterInfo struct {
	// ID is Replicator's own ID, "prt_" and more. It is never made from a
	// serial number or an address.
	ID string
	// DisplayName is the name an administrator gave the printer.
	DisplayName string
	Driver      PrinterDriver
	// Management is who connects to the printer. It is not stored.
	Management ManagementMode
}

// ManagementMode is who connects to a printer and keeps its access code.
type ManagementMode int

const (
	// ManagementUnknown is also that of a simulated printer. It is never taken
	// for one of the others.
	ManagementUnknown ManagementMode = iota
	// ManagementDirect: Replicator itself.
	ManagementDirect
	// ManagementBridged: a bridge on its owner's machine.
	ManagementBridged
)

// ControlAvailability is whether a printer can be controlled, or only watched. It is
// about the printer and its configuration: it permits nothing by itself.
type ControlAvailability int

const (
	// ControlUnknown is never taken for ControlAvailable.
	ControlUnknown ControlAvailability = iota
	// ControlAvailable: control is allowed, and the printer accepts it.
	ControlAvailable
	// ControlWatchOnly: somebody set the printer up to be watched only.
	ControlWatchOnly
	// ControlDeveloperModeOff: control is allowed, and the printer's firmware does
	// not accept it.
	ControlDeveloperModeOff
	// ControlUnavailable: there is another reason.
	ControlUnavailable
)

// EffectiveControl is what is known of a printer, with what the configuration
// allows. What is not allowed is always ControlWatchOnly, and never a problem of the
// printer.
func EffectiveControl(allowed bool, reported ControlAvailability) ControlAvailability {
	switch {
	case !allowed:
		return ControlWatchOnly
	case reported == ControlWatchOnly: // it contradicts allowed
		return ControlUnknown
	}
	return reported
}

// PrinterIDPrefix starts every printer ID.
const PrinterIDPrefix = "prt_"

// CheckPrinterID fails with ErrInvalidInput unless id is "prt_" and 1 to 64
// lower-case letters, digits, "-" or "_". LegacyPrinterID is refused.
func CheckPrinterID(id string) error {
	rest, ok := strings.CutPrefix(id, PrinterIDPrefix)
	if !ok || rest == "" || len(rest) > 64 || strings.Trim(rest, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		return Invalidf("printer ID %q: want prt_ and 1 to 64 lower-case letters, digits, - or _", id)
	}
	if id == LegacyPrinterID {
		return Invalidf("printer ID %q is reserved", id)
	}
	return nil
}

// LinkReason is why a printer connection is down: one of a closed set of
// codes. It never holds the text of an error, which can contain an address.
type LinkReason string

const (
	// ReasonUnknown is left out of an answer.
	ReasonUnknown        LinkReason = ""
	ReasonTimeout        LinkReason = "timeout"
	ReasonUnauthorized   LinkReason = "unauthorized"
	ReasonTooManyClients LinkReason = "too_many_clients"
	ReasonUnreachable    LinkReason = "unreachable"
	ReasonDisconnected   LinkReason = "disconnected"
	ReasonConfigError    LinkReason = "config_error"
	// Another device answers in the printer's place, or nothing there says that
	// it is the printer.
	ReasonSerialMismatch     LinkReason = "serial_mismatch"
	ReasonEndpointUnverified LinkReason = "endpoint_unverified"
	// The saved access code cannot be decrypted.
	ReasonCredentialUnreadable LinkReason = "credential_unreadable"
)

// LinkReasonOf maps an error of the printer connection to its code, or to
// ReasonUnknown.
func LinkReasonOf(err error) LinkReason {
	var (
		netErr net.Error
		opErr  *net.OpError
		dnsErr *net.DNSError
	)
	switch {
	case err == nil:
		return ReasonUnknown
	case errors.Is(err, ErrCredentialUnreadable):
		return ReasonCredentialUnreadable
	case errors.Is(err, ErrSerialMismatch):
		return ReasonSerialMismatch
	case errors.Is(err, ErrEndpointUnverified):
		return ReasonEndpointUnverified
	case errors.Is(err, ErrTooManyClients):
		return ReasonTooManyClients
	case errors.Is(err, ErrUnauthorized):
		return ReasonUnauthorized
	case errors.Is(err, ErrNoPrinter), errors.Is(err, ErrInvalidInput):
		return ReasonConfigError
	case errors.Is(err, ErrConnectionLost), errors.Is(err, ErrClosed):
		return ReasonDisconnected
	case errors.Is(err, ErrRegistrationTimeout), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &netErr) && netErr.Timeout():
		return ReasonTimeout
	case errors.As(err, &dnsErr), errors.As(err, &opErr) && opErr.Op == "dial":
		return ReasonUnreachable
	case errors.Is(err, ErrNotConnected), errors.Is(err, io.EOF), errors.As(err, &opErr):
		return ReasonDisconnected
	}
	return ReasonUnknown
}

// PrinterLink is the connection to a printer as a client may see it: no
// host, no client ID, no error text.
type PrinterLink struct {
	Phase LinkPhase
	// Reason is empty while the link is up, or when it is not known.
	Reason LinkReason
	// Since is when the link entered this phase.
	Since time.Time
}

// Freshness says whether an observation can be taken as current.
type Freshness int

const (
	// FreshnessUnavailable: there is no observation.
	FreshnessUnavailable Freshness = iota
	// FreshnessStale: from earlier. The link is not up, the observation is of
	// a connection before this one, or it is too old.
	FreshnessStale
	// FreshnessFresh: current.
	FreshnessFresh
)

// PrinterState is what a printer does. No state says that the bed is clear:
// not PrinterIdle, and not PrinterCompleted (the Elegoo sub-status 2077).
type PrinterState int

const (
	// PrinterStateUnknown: nothing observed, or nothing there is a state for.
	PrinterStateUnknown PrinterState = iota
	PrinterIdle
	PrinterPreparing
	PrinterPrinting
	PrinterPaused
	PrinterCompleted
	PrinterStopped
	PrinterError
	// PrinterOffline: the link is not up, so what the printer does is not
	// known. A print may still be running.
	PrinterOffline
)

// TemperatureReading is one sensor in °C. Nil: not reported.
type TemperatureReading struct {
	CurrentC, TargetC *float64
}

// PrintProgress is the progress of a print. Nil numbers are not reported.
type PrintProgress struct {
	// JobName is the file's name without its path.
	JobName                           string
	Percent, CurrentLayer, TotalLayer *int32
	ElapsedS, RemainingS              *int64
}

// Telemetry is what one observation says. What the printer did not report is
// nil.
type Telemetry struct {
	State                PrinterState
	SubStatus            *int32
	Bed, Nozzle, Chamber *TemperatureReading
	Progress             *PrintProgress
	ExceptionCodes       []int32
}

// PrinterReading is a printer with its last observation.
type PrinterReading struct {
	PrinterInfo
	Link      PrinterLink
	Freshness Freshness
	// Control is whether the printer can be controlled. It is not part of the
	// observation.
	Control ControlAvailability
	// ObservedAt is when the observation was received. Zero without one.
	ObservedAt time.Time
	// Telemetry is the last observation, with State PrinterOffline while the
	// link is not up.
	Telemetry
}

// TelemetryOf reads the shared terms off a status. Status.Reported decides
// what the printer reported at all: a field that is missing there is nil,
// never 0.
func TelemetryOf(st *Status) Telemetry {
	if st.Bridge != nil {
		return st.Bridge.Telemetry
	}
	ms, ps := st.MachineStatus, st.PrintStatus
	t := Telemetry{
		State:   sharedState(ms),
		Bed:     st.temperature("heater_bed", st.HeaterBed.Temperature, st.HeaterBed.Target),
		Nozzle:  st.temperature("extruder", st.Extruder.Temperature, st.Extruder.Target),
		Chamber: st.temperature("ztemperature_sensor", st.ZTemperatureSensor.Temperature, 0),
	}
	if st.reported("machine_status", "sub_status") {
		t.SubStatus = int32Of(int64(ms.SubStatus))
	}
	for _, c := range st.ExceptionCodes() {
		if v := int32Of(int64(c)); v != nil {
			t.ExceptionCodes = append(t.ExceptionCodes, *v)
		}
	}
	if ps.Filename == "" && ps.UUID == "" {
		return t // the printer reports no print
	}
	p := &PrintProgress{JobName: ps.Filename[strings.LastIndexAny(ps.Filename, `/\`)+1:]}
	if st.reported("machine_status", "progress") && ms.Progress >= 0 {
		p.Percent = int32Of(int64(min(ms.Progress, 100)))
	}
	if st.reported("print_status", "current_layer") && ps.CurrentLayer >= 0 {
		p.CurrentLayer = int32Of(int64(ps.CurrentLayer))
	}
	if ps.TotalLayer > 0 {
		p.TotalLayer = int32Of(int64(ps.TotalLayer))
	}
	if st.reported("print_status", "print_duration") && ps.PrintDuration >= 0 {
		p.ElapsedS = &ps.PrintDuration
	}
	if st.reported("print_status", "remaining_time_sec") && ps.RemainingTimeSec >= 0 {
		p.RemainingS = &ps.RemainingTimeSec
	}
	t.Progress = p
	return t
}

// sharedState maps the machine's state to the shared one. A state that has
// no counterpart (updating, calibrating, handling filament) is unknown,
// never idle.
func sharedState(ms MachineStatus) PrinterState {
	switch ms.Status {
	case StateIdle:
		if ms.SubStatus == SubCompleted {
			return PrinterCompleted
		}
		return PrinterIdle
	case StateAutoLeveling, StateHoming:
		return PrinterPreparing
	case StateEmergencyStop:
		return PrinterError
	case StatePrinting:
		switch ms.SubStatus {
		case SubCompleted:
			return PrinterCompleted
		case 2501, SubPaused, SubInterruption:
			return PrinterPaused
		case SubStopping, SubStopped:
			return PrinterStopped
		case 1045, 1096, 1405, 1906, 2801, 2802, 2901, 2902: // heating, homing, leveling
			return PrinterPreparing
		}
		return PrinterPrinting
	}
	return PrinterStateUnknown
}

// reported reports whether the printer sent section.key.
func (s *Status) reported(section, key string) bool {
	m, _ := s.Reported[section].(map[string]any)
	return m[key] != nil
}

func (s *Status) temperature(section string, current, target float64) *TemperatureReading {
	value := func(key string, v float64) *float64 {
		if !s.reported(section, key) || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		return &v
	}
	r := TemperatureReading{CurrentC: value("temperature", current), TargetC: value("target", target)}
	if r == (TemperatureReading{}) {
		return nil
	}
	return &r
}

// int32Of is v, or nil when it does not fit.
func int32Of(v int64) *int32 {
	if v < math.MinInt32 || v > math.MaxInt32 {
		return nil
	}
	n := int32(v)
	return &n
}

// Caller is who sent a request.
type Caller struct {
	// Issuer is who vouches for Subject, "" for a token of the configuration.
	// A subject is unique only together with its issuer.
	Issuer string
	// Subject names the caller.
	Subject string
	// Type is the kind of the caller, "" where it is not known.
	Type ActorType
	// Operator may use the whole API and read every printer's status.
	Operator bool
	// DirectHumanSession is positive, verified evidence that a person makes the
	// call in an interactive session of their own. Only an authenticator that has
	// verified exactly that sets it: never for a token of the configuration, an
	// API key, an agent, a service or a token that acts on behalf of a person,
	// and never from anything the request says of itself.
	DirectHumanSession bool
	// Name is the person's, where it is safe to show (SafeDisplayName). It says
	// nothing about who they are.
	Name string
}

// MTLSIssuer is the Issuer of an agent that is known by its client certificate. An OIDC
// issuer is a URL, so none is the same.
const MTLSIssuer = "mtls"

// MTLSAgent is the agent that a verified client certificate names. Its Subject is what
// Sharkfin calls its auth ID, too.
func MTLSAgent(name string) Caller {
	return Caller{Issuer: MTLSIssuer, Subject: MTLSIssuer + ":" + name, Type: ActorAgent}
}

// MTLS reports whether the caller is known by its client certificate. Such a caller has
// no token that something could be done with in its name.
func (c Caller) MTLS() bool { return c.Issuer == MTLSIssuer }

// Person is the caller where InteractiveHuman holds, else nobody.
func (c Caller) Person() Person {
	if !c.InteractiveHuman() {
		return Person{}
	}
	return Person{Issuer: c.Issuer, Subject: c.Subject, Name: c.Name}
}

// InteractiveHuman reports whether the caller is known to be a person who is
// there in person, and who that is.
func (c Caller) InteractiveHuman() bool {
	return c.DirectHumanSession && c.Issuer != "" && c.Subject != ""
}

// Actor is the caller in the audit log. One whose kind is not known is a
// service: never a person.
func (c Caller) Actor() Actor {
	a := Actor{Issuer: c.Issuer, Subject: c.Subject, Type: c.Type}
	switch {
	case c.InteractiveHuman():
		a.Type = ActorHuman
	case a.Type != ActorAgent:
		a.Type = ActorService
	}
	if a.Subject == "" {
		a.Subject = "unknown"
	}
	return a
}

// TokenVerifier finds the caller of a token that somebody else issued.
type TokenVerifier interface {
	// VerifyToken fails with ErrUnauthenticated for a token that is not proven
	// to be the issuer's. No error holds the token. The caller has an Issuer and
	// a Subject, and is never the operator.
	VerifyToken(ctx context.Context, token string) (Caller, error)
}

// PermStatusRead is to read the status of a printer.
const PermStatusRead = "status:read"

// StatusReadAuthorizer decides who may read the status of a printer. That
// permission is given per printer and gives nothing else: no camera, no
// files and no control.
type StatusReadAuthorizer interface {
	MayReadStatus(ctx context.Context, c Caller, printerID string) bool
}

var (
	// ErrPrinterNotFound: there is no such printer, or the caller may not read
	// it. The two are never told apart.
	ErrPrinterNotFound = errors.New("printer not found")
	// ErrBadPage: a page size out of range, or a page token that is not one
	// of the caller's.
	ErrBadPage = errors.New("bad page request")
	// ErrUnauthenticated: the request has no valid token.
	ErrUnauthenticated = errors.New("not authenticated")
	// ErrAccessDenied: the caller has no permission for the request.
	ErrAccessDenied = errors.New("access denied")
)
