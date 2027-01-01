package bambu

import (
	"encoding/json"
	"math"
	"path"
	"strconv"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

// signatureRequired is the bit of the report's "fun" that is set while the firmware
// takes commands only from the vendor's own programs: Developer Mode is off.
const signatureRequired = 0x20000000

// notVerified is the err_code of a command that was refused for the same reason.
const notVerified = 84033543

// cancelled are the print_error codes that only say that a person cancelled the
// print. The printer keeps them until its next print.
var cancelled = map[int64]bool{0x0300400C: true, 0x0500400E: true}

// The stg_cur codes of a print that stands still. Any other says what it was doing.
const stagePausedByUser = 16

var stageInterrupted = map[int]bool{6: true, 17: true, 20: true, 21: true, 23: true, 26: true, 27: true, 28: true, 32: true, 33: true, 34: true, 35: true}

// commandAnswer is the printer's answer to a command.
type commandAnswer struct {
	Command    string `json:"command"`
	SequenceID string `json:"sequence_id"`
	Result     string `json:"result"`
	ErrCode    int64  `json:"err_code"`
}

// report is the status as the printer sends it. Some models send only what has
// changed, so each is read on top of the ones before. What was never sent is nil.
type report struct {
	State           *string  `json:"gcode_state"`
	Stage           *int     `json:"stg_cur"`
	SubtaskName     string   `json:"subtask_name"`
	GcodeFile       string   `json:"gcode_file"`
	Percent         *int32   `json:"mc_percent"`
	RemainingMin    *int64   `json:"mc_remaining_time"`
	Layer           *int32   `json:"layer_num"`
	TotalLayers     *int32   `json:"total_layer_num"`
	Bed             *float64 `json:"bed_temper"`
	BedTarget       *float64 `json:"bed_target_temper"`
	Nozzle          *float64 `json:"nozzle_temper"`
	NozzleTarget    *float64 `json:"nozzle_target_temper"`
	Chamber         *float64 `json:"chamber_temper"`
	PrintError      int64    `json:"print_error"`
	Health          []health `json:"hms"`
	Fun             *string  `json:"fun"`
	FullOrChange    *int     `json:"msg"` // 0: all there is
	everythingKnown bool
}

// health is one message of the printer's health system.
type health struct {
	Attr int64 `json:"attr"`
	Code int64 `json:"code"`
}

// serious: the two highest of the four severities. The others are notes.
func (h health) serious() bool { s := h.Code >> 16; return s == 1 || s == 2 }

// message is one report of the printer. Only the section "print" is read.
type message struct {
	Print json.RawMessage `json:"print"`
}

// take reads one message. It says whether it was a status, or the answer to a
// command. A field that cannot be read leaves what was known before.
func (r *report) take(b []byte) (status bool, answer *commandAnswer) {
	var m message
	if json.Unmarshal(b, &m) != nil || len(m.Print) == 0 {
		return false, nil
	}
	var a commandAnswer
	_ = json.Unmarshal(m.Print, &a)
	if a.Command != "push_status" {
		return false, &a
	}
	r.FullOrChange = nil
	var fields map[string]json.RawMessage
	if json.Unmarshal(m.Print, &fields) != nil {
		return false, nil
	}
	if _, ok := fields["hms"]; ok {
		r.Health = nil // the decoder would reuse the old entries
	}
	_ = json.Unmarshal(m.Print, r)
	r.everythingKnown = r.everythingKnown || r.FullOrChange == nil || *r.FullOrChange == 0
	return r.State != nil, nil
}

// capability is whether the printer says that it takes commands.
func (r *report) capability() driver.Capability {
	if r.Fun == nil {
		if r.everythingKnown {
			return driver.ControlUnconfirmable
		}
		return driver.ControlUnknown
	}
	bits, err := strconv.ParseUint(*r.Fun, 16, 64)
	switch {
	case err != nil:
		return driver.ControlUnconfirmable
	case bits&signatureRequired != 0:
		return driver.ControlDeveloperModeOff
	}
	return driver.ControlAccepted
}

// name is the print's name, without the path and the ending that the printer needs.
func (r *report) name() string {
	n := r.SubtaskName
	if n == "" {
		n = path.Base(r.GcodeFile)
	}
	if n == "." || n == "/" {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSuffix(n, containerEnding), ".3mf")
}

// attempt is the attempt that the print belongs to, "" for any other print.
func (r *report) attempt() string {
	if id := strings.TrimSuffix(r.name(), ".gcode"); domain.CheckAttemptID(id) {
		return id
	}
	return ""
}

// problems are the codes of what is wrong. fault: there is something, also where its
// code does not fit.
func (r *report) problems() (codes []int, fault bool) {
	add := func(c int64) {
		fault = true
		if c > 0 && c <= math.MaxInt32 {
			codes = append(codes, int(c))
		}
	}
	if r.PrintError != 0 && !cancelled[r.PrintError] {
		add(r.PrintError)
	}
	for _, h := range r.Health {
		if h.serious() {
			add(h.Attr)
		}
	}
	return codes, fault
}

var conditions = map[string]struct {
	condition domain.Condition
	state     domain.PrinterState
}{
	"IDLE":    {domain.ConditionIdle, domain.PrinterIdle},
	"INIT":    {domain.ConditionPreparing, domain.PrinterPreparing},
	"SLICING": {domain.ConditionPreparing, domain.PrinterPreparing},
	"PREPARE": {domain.ConditionPreparing, domain.PrinterPreparing},
	"RUNNING": {domain.ConditionPrinting, domain.PrinterPrinting},
	"PAUSE":   {domain.ConditionPaused, domain.PrinterPaused},
	"FINISH":  {domain.ConditionCompleted, domain.PrinterCompleted},
	"FAILED":  {domain.ConditionStopped, domain.PrinterStopped},
}

// read is the report in the shared terms. asked: a pause that this driver asked for
// was accepted, and the print has not gone on since. Nothing here says that the bed is
// clear.
func (r *report) read(asked bool) domain.BridgeReport {
	codes, fault := r.problems()
	c, ok := conditions[strings.ToUpper(*r.State)]
	if !ok {
		c.condition = domain.ConditionUnknown
	}
	stage := -1
	if r.Stage != nil {
		stage = *r.Stage
	}
	o := domain.DriverObservation{State: int(c.state), SubStatus: stage, Condition: c.condition, ExceptionCodes: codes, Fault: fault}
	switch {
	case c.condition == domain.ConditionStopped && fault:
		o.Condition, c.state = domain.ConditionError, domain.PrinterError
	case c.condition == domain.ConditionPaused && (fault || stageInterrupted[stage]):
		o.Condition, o.PauseCause = domain.ConditionInterrupted, domain.PauseCauseInterruption
	case c.condition == domain.ConditionPaused && (asked || stage == stagePausedByUser):
		o.PauseCause = domain.PauseCauseRequested
	}
	t := domain.Telemetry{
		State: c.state, Bed: temperature(r.Bed, r.BedTarget), Nozzle: temperature(r.Nozzle, r.NozzleTarget), Chamber: temperature(r.Chamber, nil),
	}
	if r.Stage != nil && stage >= math.MinInt32 && stage <= math.MaxInt32 {
		s := int32(stage)
		t.SubStatus = &s
	}
	for _, code := range codes {
		t.ExceptionCodes = append(t.ExceptionCodes, int32(code))
	}
	if c.condition != domain.ConditionIdle && ok {
		o.AttemptID = r.attempt()
		if name := r.name(); name != "" {
			t.Progress = &domain.PrintProgress{JobName: name, CurrentLayer: atLeast(0, r.Layer), TotalLayer: atLeast(1, r.TotalLayers)}
			if p := atLeast(0, r.Percent); p != nil && *p <= 100 {
				t.Progress.Percent = p
			}
			if m := atLeast(0, r.RemainingMin); m != nil && *m < math.MaxInt32 {
				s := *m * 60
				t.Progress.RemainingS = &s
			}
		}
	}
	return domain.BridgeReport{Telemetry: t, Observation: o}
}

// atLeast is a copy of v, nil where that is less than least.
func atLeast[T int32 | int64](least T, v *T) *T {
	if v == nil || *v < least {
		return nil
	}
	c := *v
	return &c
}

func temperature(current, target *float64) *domain.TemperatureReading {
	if current == nil && target == nil {
		return nil
	}
	r := &domain.TemperatureReading{}
	if current != nil {
		v := *current
		r.CurrentC = &v
	}
	if target != nil {
		v := *target
		r.TargetC = &v
	}
	return r
}
