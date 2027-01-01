package domain

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
)

// Condition is what a driver knows a printer to be in, from the exact state
// and sub-status it reports. Unlike PrinterState, which is for display, it is
// what starts and resumes are decided by.
type Condition string

// The conditions. The printer accepts a start only when it is idle, or its
// last print completed or has finished stopping.
const (
	// ConditionUnknown: not reported in full, or not known to the driver.
	ConditionUnknown     Condition = "unknown"
	ConditionIdle        Condition = "idle"
	ConditionCompleted   Condition = "completed"
	ConditionStopped     Condition = "stopped"
	ConditionPreparing   Condition = "preparing"
	ConditionPrinting    Condition = "printing"
	ConditionPausing     Condition = "pausing"
	ConditionPaused      Condition = "paused"
	ConditionInterrupted Condition = "interrupted"
	ConditionStopping    Condition = "stopping"
	ConditionRecovering  Condition = "recovering"
	ConditionUploading   Condition = "uploading"
	ConditionError       Condition = "error"
)

// PauseCause is why a print is paused.
type PauseCause string

// The causes. A print can go on only from a pause that was asked for.
const (
	PauseCauseUnknown      PauseCause = ""
	PauseCauseRequested    PauseCause = "requested"
	PauseCauseInterruption PauseCause = "interruption"
)

// DriverObservation is one status as its driver understands it.
type DriverObservation struct {
	// State and SubStatus are what the printer reported, for telling one
	// observation from another.
	State, SubStatus int
	Condition        Condition
	PauseCause       PauseCause
	ExceptionCodes   []int
	// Fault is an unresolved fault the driver knows of.
	Fault bool
	// OwnUpload: the driver knows the condition to be only its own upload.
	OwnUpload bool
	// AttemptID and PrinterJobUUID are what the printer reports of its print,
	// "" for what it does not.
	AttemptID, PrinterJobUUID string
}

func (o DriverObservation) sound() bool { return len(o.ExceptionCodes) == 0 && !o.Fault }

// StartReady reports whether the printer is known to accept a start. It never
// says that the bed is clear.
func (o DriverObservation) StartReady() bool {
	return o.sound() && (o.Condition == ConditionIdle || o.Condition == ConditionCompleted || o.Condition == ConditionStopped)
}

// Resumable reports whether the print is known to be paused, and to be able
// to go on from it.
func (o DriverObservation) Resumable() bool {
	return o.sound() && o.Condition == ConditionPaused && o.PauseCause == PauseCauseRequested
}

// Running reports whether the printer is in the middle of a print.
func (o DriverObservation) Running() bool {
	return o.Condition == ConditionPreparing || o.Condition == ConditionPrinting || o.Paused() || o.Condition == ConditionPausing
}

// Paused reports whether the print stands still, for whatever cause.
func (o DriverObservation) Paused() bool {
	return o.Condition == ConditionPaused || o.Condition == ConditionInterrupted
}

// SameState reports whether two observations show the same state, sub-status
// and problems.
func (o DriverObservation) SameState(p DriverObservation) bool {
	return o.State == p.State && o.SubStatus == p.SubStatus && o.Condition == p.Condition && o.PauseCause == p.PauseCause &&
		o.Fault == p.Fault && slices.Equal(o.ExceptionCodes, p.ExceptionCodes)
}

// Same reports whether two observations are alike in everything.
func (o DriverObservation) Same(p DriverObservation) bool {
	return o.SameState(p) && o.OwnUpload == p.OwnUpload && o.AttemptID == p.AttemptID && o.PrinterJobUUID == p.PrinterJobUUID
}

// Correlation compares what the printer reports with the attempt of j. match:
// an identifier is that of this attempt. conflict: one is known to be of
// another, which vetoes any match. uuidOfOther says that the reported UUID is
// stored with another job. Names, sizes, times and progress are no
// identifiers.
func (o DriverObservation) Correlation(j *PrintJob, uuidOfOther bool) (match, conflict bool) {
	if o.AttemptID != "" {
		match = o.AttemptID == j.AttemptID
		conflict = !match
	}
	if o.PrinterJobUUID != "" {
		switch j.PrinterJobUUID {
		case "":
			conflict = conflict || uuidOfOther
		case o.PrinterJobUUID:
			match = true
		default:
			conflict = true
		}
	}
	return match && !conflict, conflict
}

// ConditionOf is the condition a status of the CC2's kind shows. The state and
// the sub-status count only as far as the printer reported them on this
// connection: a field that is left out reads as 0 in the typed status, and one
// that was merged from before differs from the report. SubStopped is taken for
// ready to start only where stoppedReady says so: that is a property of the
// fixture, not known of a real CC2.
func ConditionOf(st *Status, stoppedReady bool) Condition {
	ms := st.MachineStatus
	if !st.reportedAs("machine_status", "status", int(ms.Status)) || !st.reportedAs("machine_status", "sub_status", ms.SubStatus) {
		return ConditionUnknown
	}
	stopped := ConditionUnknown
	if stoppedReady {
		stopped = ConditionStopped
	}
	switch ms.Status {
	case StateIdle:
		switch ms.SubStatus {
		case 0:
			return ConditionIdle
		case SubCompleted:
			return ConditionCompleted
		case SubStopped:
			return stopped
		}
	case StatePrinting:
		switch ms.SubStatus {
		case SubCompleted:
			return ConditionCompleted
		case SubStopped:
			return stopped
		case SubStopping:
			return ConditionStopping
		case SubPaused:
			return ConditionPaused
		case SubInterruption:
			return ConditionInterrupted
		case 2501:
			return ConditionPausing
		case 2075, 2401, 2402:
			return ConditionPrinting
		case 1045, 1096, 1405, 1906, 2801, 2802, 2901, 2902:
			return ConditionPreparing
		}
	case StateFileTransferring:
		return ConditionUploading
	case StateEmergencyStop:
		return ConditionError
	case StatePowerLossRecovery:
		return ConditionRecovering
	}
	return ConditionUnknown
}

// reportedAs reports whether the printer sent section.key with the value want.
func (s *Status) reportedAs(section, key string, want int) bool {
	m, _ := s.Reported[section].(map[string]any)
	switch v := m[key].(type) {
	case float64:
		return v == float64(want)
	case int:
		return v == want
	}
	return false
}

// PrintFile is a file on its way to the printer.
type PrintFile struct {
	// Name is the file's name on the printer.
	Name string
	Size int64
	Body io.Reader
}

// StartCommand is one start, exactly as a person confirmed it.
type StartCommand struct {
	AttemptID string
	Filename  string
	Options   PrintOptions
}

// StartReply is the printer's answer to a start.
type StartReply struct {
	// Lost: the answer was lost or cannot be understood. A late one can still
	// follow.
	Lost bool
	// NotSent: it has turned out for certain that no part of the start got to the
	// printer.
	NotSent bool
	// Accepted is false when the printer refused the start.
	Accepted bool
	// PrinterJobUUID is the printer's own ID of the print, "" if it gave none.
	PrinterJobUUID string
}

// ErrNotSent: it is certain that no part of a command was sent.
var ErrNotSent = errors.New("command not sent")

// AttemptFilename is the name on the printer of the file of one start. No two
// starts share one, so unlike any other name it identifies the attempt.
func AttemptFilename(attemptID string) string { return attemptID + ".gcode" }

// AttemptOfFilename is the attempt an AttemptFilename was made for, "" for any
// other name.
func AttemptOfFilename(name string) string {
	id, ok := strings.CutSuffix(name, ".gcode")
	uuid, prefixed := strings.CutPrefix(id, "attempt_")
	if !ok || !prefixed || len(uuid) != 36 || strings.Trim(uuid, "0123456789abcdef-") != "" {
		return ""
	}
	return id
}

// CheckAttemptID reports whether id is one that a start can have: "attempt_" and a
// UUID.
func CheckAttemptID(id string) bool { return id != "" && AttemptOfFilename(AttemptFilename(id)) == id }

// QueueDriver is what the print queue needs of a printer to move it. A live
// printer gets one only where the configuration asks for it.
//
// conn is the connection a command is for (LinkState.Gen). A driver whose
// connection is another by then sends nothing and fails with ErrNotSent.
//
// The Send methods hand a command to the connection and return: they never
// wait for the printer or for an upload, so an emergency stop never waits for
// them. None is ever repeated.
type QueueDriver interface {
	// Observe says what a status means.
	Observe(st *Status) DriverObservation
	// Upload stores a file on the printer.
	Upload(ctx context.Context, conn uint64, f PrintFile) error
	// SetAutoRefill changes the setting of the printer.
	SetAutoRefill(ctx context.Context, conn uint64, on bool) error
	// SendStart starts a print, with the options as they are. The channel gets
	// the printer's answer, and is closed when none can come any more.
	SendStart(conn uint64, c StartCommand) (<-chan StartReply, error)
	SendPause(conn uint64) error
	SendResume(conn uint64) error
	SendCancel(conn uint64) error
	// SendEmergencyStop uses whatever connection there is. It does not wait for
	// anything the other methods do.
	SendEmergencyStop(ctx context.Context) error
}
