package httpapi

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The frames of a bridge (workfort.replicator.v1, bridge.proto), from and to the
// domain's terms. What a frame says is checked here, before anything keeps, logs
// or shows it.

// errBadFrame is a frame that breaks the contract. It never says what was in it:
// that can be just what must not get here.
var errBadFrame = errors.New("the frame breaks the contract")

// maxDisplayName is the longest name of a printer, in bytes.
const maxDisplayName = 200

// decodeBridgeFrame reads a frame strictly: a field that the contract does not have
// is refused, and so is a frame without a payload.
func decodeBridgeFrame(b []byte) (*replicatorv1.BridgeClientFrame, error) {
	f := &replicatorv1.BridgeClientFrame{}
	if err := protojson.Unmarshal(b, f); err != nil || f.GetPayload() == nil {
		return nil, errBadFrame // the cause would quote the frame
	}
	return f, nil
}

func helloFromProto(h *replicatorv1.BridgeHello) (service.BridgeHello, error) {
	out := service.BridgeHello{
		PrinterInfo:  domain.PrinterInfo{ID: h.GetPrinterId(), DisplayName: h.GetDisplayName()},
		AllowControl: h.GetAllowControl(), LocalLinkGen: h.GetLocalLinkGen(),
	}
	switch h.GetDriver() {
	case replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2:
		out.Driver = domain.DriverElegooCC2
	case replicatorv1.PrinterDriver_PRINTER_DRIVER_FAKE:
		out.Driver = domain.DriverFake
	case replicatorv1.PrinterDriver_PRINTER_DRIVER_BAMBU_LAN:
		out.Driver = domain.DriverBambuLAN
	default:
		return out, errBadFrame
	}
	if domain.CheckPrinterID(out.ID) != nil || domain.HasAddress(out.ID) || len(out.DisplayName) > maxDisplayName ||
		strings.ContainsFunc(out.DisplayName, unicode.IsControl) || domain.IdentifiesDevice(out.DisplayName) {
		return out, errBadFrame
	}
	return out, nil
}

// bridgeLinkReasons are the codes that are passed on. Any other is left out.
var bridgeLinkReasons = []domain.LinkReason{
	domain.ReasonTimeout, domain.ReasonUnauthorized, domain.ReasonTooManyClients, domain.ReasonUnreachable, domain.ReasonDisconnected,
	domain.ReasonConfigError, domain.ReasonSerialMismatch, domain.ReasonEndpointUnverified,
}

func linkUpdateFromProto(u *replicatorv1.BridgeLinkUpdate) (service.BridgeLinkUpdate, error) {
	out := service.BridgeLinkUpdate{LocalLinkGen: u.GetLocalLinkGen(), AllowControl: u.GetAllowControl(), Control: bridgeControls[u.GetControlAvailability()]}
	switch u.GetLink().GetPhase() {
	case replicatorv1.LinkPhase_LINK_PHASE_UP:
		out.Phase = domain.LinkUp
	case replicatorv1.LinkPhase_LINK_PHASE_DOWN:
		out.Phase = domain.LinkDown
	case replicatorv1.LinkPhase_LINK_PHASE_CONNECTING:
		out.Phase = domain.LinkConnecting
	default:
		return out, errBadFrame
	}
	if r := domain.LinkReason(u.GetLink().GetReason()); slices.Contains(bridgeLinkReasons, r) {
		out.Reason = r
	}
	return out, nil
}

var (
	bridgeStates     = invert(statesToProto)
	bridgeControls   = invert(controlsToProto) // a value that is not known is domain.ControlUnknown
	bridgeConditions = map[replicatorv1.BridgeDriverCondition]domain.Condition{
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_IDLE:        domain.ConditionIdle,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_COMPLETED:   domain.ConditionCompleted,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_STOPPED:     domain.ConditionStopped,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PREPARING:   domain.ConditionPreparing,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING:    domain.ConditionPrinting,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PAUSING:     domain.ConditionPausing,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PAUSED:      domain.ConditionPaused,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_INTERRUPTED: domain.ConditionInterrupted,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_STOPPING:    domain.ConditionStopping,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_RECOVERING:  domain.ConditionRecovering,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_UPLOADING:   domain.ConditionUploading,
		replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_ERROR:       domain.ConditionError,
	}
	bridgePauseCauses = map[replicatorv1.BridgePauseCause]domain.PauseCause{
		replicatorv1.BridgePauseCause_BRIDGE_PAUSE_CAUSE_REQUESTED:    domain.PauseCauseRequested,
		replicatorv1.BridgePauseCause_BRIDGE_PAUSE_CAUSE_INTERRUPTION: domain.PauseCauseInterruption,
	}
)

func invert[K, V comparable](m map[K]V) map[V]K {
	out := make(map[V]K, len(m))
	for k, v := range m {
		out[v] = k
	}
	return out
}

// uuidPattern is what an ID that a printer gave a print may look like.
var uuidPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func checkPrinterUUID(s string) bool {
	return s == "" || uuidPattern.MatchString(s) && !domain.HasAddress(s)
}

func reportFromProto(t *replicatorv1.BridgeTelemetry) (domain.BridgeReport, error) {
	none := domain.BridgeReport{}
	in, o := t.GetTelemetry(), t.GetObservation()
	if in.GetState() == replicatorv1.PrinterState_PRINTER_STATE_OFFLINE || o.GetAttemptId() != "" && !domain.CheckAttemptID(o.GetAttemptId()) || !checkPrinterUUID(o.GetPrinterJobUuid()) {
		return none, errBadFrame
	}
	out := domain.BridgeReport{Telemetry: domain.Telemetry{
		State: bridgeStates[in.GetState()],
		Bed:   temperatureFromProto(in.GetBedTemp()), Nozzle: temperatureFromProto(in.GetNozzleTemp()), Chamber: temperatureFromProto(in.GetChamberTemp()),
		ExceptionCodes: in.GetExceptionCodes(),
	}}
	if in != nil {
		out.Telemetry.SubStatus = in.SubStatus
	}
	if p := in.GetProgress(); p != nil {
		out.Telemetry.Progress = &domain.PrintProgress{
			JobName: jobName(p.GetJobName()), Percent: atLeast0(p.Percent), CurrentLayer: atLeast0(p.CurrentLayer), TotalLayer: atLeast0(p.TotalLayers),
			ElapsedS: atLeast0(p.ElapsedSeconds), RemainingS: atLeast0(p.RemainingSeconds),
		}
		if pc := out.Telemetry.Progress.Percent; pc != nil && *pc > 100 {
			out.Telemetry.Progress.Percent = nil
		}
	}
	condition, ok := bridgeConditions[o.GetCondition()]
	if !ok {
		condition = domain.ConditionUnknown
	}
	out.Observation = domain.DriverObservation{
		State: int(in.GetState()), SubStatus: int(in.GetSubStatus()), Condition: condition, PauseCause: bridgePauseCauses[o.GetPauseCause()],
		Fault: o.GetFault(), OwnUpload: o.GetOwnUpload(), AttemptID: o.GetAttemptId(), PrinterJobUUID: o.GetPrinterJobUuid(),
	}
	// They should be the same. A problem that only one of them has is still one.
	for _, c := range slices.Concat(o.GetExceptionCodes(), in.GetExceptionCodes()) {
		if !slices.Contains(out.Observation.ExceptionCodes, int(c)) {
			out.Observation.ExceptionCodes = append(out.Observation.ExceptionCodes, int(c))
		}
	}
	return out, nil
}

// jobName is the name of a file for display, without its path. The user chose it,
// so one that cannot be shown is left out and does not end the connection.
func jobName(s string) string {
	s = s[strings.LastIndexAny(s, `/\`)+1:]
	if len(s) > 255 || strings.ContainsFunc(s, unicode.IsControl) || domain.IdentifiesDevice(s) {
		return ""
	}
	return s
}

func atLeast0[T int32 | int64](v *T) *T {
	if v == nil || *v < 0 {
		return nil
	}
	return v
}

func temperatureFromProto(t *replicatorv1.TemperatureReading) *domain.TemperatureReading {
	if t == nil {
		return nil
	}
	number := func(v *float64) *float64 {
		if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
			return nil
		}
		return v
	}
	out := domain.TemperatureReading{CurrentC: number(t.CurrentC), TargetC: number(t.TargetC)}
	if out == (domain.TemperatureReading{}) {
		return nil
	}
	return &out
}

func replyFromProto(r *replicatorv1.BridgeCommandReply) (domain.BridgeReply, error) {
	out := domain.BridgeReply{CommandID: r.GetCommandId(), Code: r.GetErrorCode(), PrinterJobUUID: r.GetPrinterJobUuid()}
	if out.Code != "" && !domain.CheckCode(out.Code) || !checkPrinterUUID(out.PrinterJobUUID) {
		return out, errBadFrame
	}
	switch r.GetOutcome() {
	case replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_ACCEPTED:
		out.Outcome = domain.BridgeAccepted
	case replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_REFUSED:
		out.Outcome = domain.BridgeRefused
	case replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_NOT_SENT:
		out.Outcome = domain.BridgeNotSent
		if name, ok := replicatorv1.BridgeNotSentReason_name[int32(r.GetNotSentReason())]; ok && r.GetNotSentReason() != 0 {
			out.Code = strings.ToLower(strings.TrimPrefix(name, "BRIDGE_NOT_SENT_REASON_"))
		}
	default:
		out.Outcome = domain.BridgeUnknown
	}
	return out, nil
}

func commandToProto(c *domain.BridgeCommand) *replicatorv1.BridgeServerFrame {
	out := &replicatorv1.BridgeCommand{
		CommandId: c.ID, WsSessionId: c.SessionID, LocalLinkGen: c.LocalLinkGen, ConnectionGeneration: c.ConnectionGeneration,
	}
	switch c.Verb {
	case domain.BridgeUpload:
		out.Verb = &replicatorv1.BridgeCommand_Upload{Upload: &replicatorv1.BridgeUploadCommand{
			AttemptId: c.File.AttemptID, Filename: c.File.Filename, PrintableSha256: c.File.SHA256, SizeBytes: c.File.SizeBytes, DownloadUrl: c.File.URL,
		}}
	case domain.BridgeSetAutoRefill:
		out.Verb = &replicatorv1.BridgeCommand_SetAutoRefill{SetAutoRefill: &replicatorv1.BridgeSetAutoRefillCommand{Enabled: c.Enabled}}
	case domain.BridgeStart:
		out.Verb = &replicatorv1.BridgeCommand_Start{Start: &replicatorv1.BridgeStartCommand{
			AttemptId: c.Start.AttemptID, Filename: c.Start.Filename, Options: optionsToProto(c.Start.Options),
		}}
	case domain.BridgePause:
		out.Verb = &replicatorv1.BridgeCommand_Pause{Pause: &replicatorv1.BridgePauseCommand{}}
	case domain.BridgeResume:
		out.Verb = &replicatorv1.BridgeCommand_Resume{Resume: &replicatorv1.BridgeResumeCommand{}}
	case domain.BridgeCancel:
		out.Verb = &replicatorv1.BridgeCommand_Cancel{Cancel: &replicatorv1.BridgeCancelCommand{}}
	case domain.BridgeEmergencyStop:
		out.Verb = &replicatorv1.BridgeCommand_EmergencyStop{EmergencyStop: &replicatorv1.BridgeEmergencyStopCommand{}}
	}
	return &replicatorv1.BridgeServerFrame{Payload: &replicatorv1.BridgeServerFrame_Command{Command: out}}
}
