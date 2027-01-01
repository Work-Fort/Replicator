package driver

import (
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// A state or condition that is missing here is the enum's 0, or UNKNOWN.
var (
	states = map[domain.PrinterState]replicatorv1.PrinterState{
		domain.PrinterIdle:      replicatorv1.PrinterState_PRINTER_STATE_IDLE,
		domain.PrinterPreparing: replicatorv1.PrinterState_PRINTER_STATE_PREPARING,
		domain.PrinterPrinting:  replicatorv1.PrinterState_PRINTER_STATE_PRINTING,
		domain.PrinterPaused:    replicatorv1.PrinterState_PRINTER_STATE_PAUSED,
		domain.PrinterCompleted: replicatorv1.PrinterState_PRINTER_STATE_COMPLETED,
		domain.PrinterStopped:   replicatorv1.PrinterState_PRINTER_STATE_STOPPED,
		domain.PrinterError:     replicatorv1.PrinterState_PRINTER_STATE_ERROR,
	}
	conditions = map[domain.Condition]replicatorv1.BridgeDriverCondition{
		domain.ConditionIdle:        replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_IDLE,
		domain.ConditionCompleted:   replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_COMPLETED,
		domain.ConditionStopped:     replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_STOPPED,
		domain.ConditionPreparing:   replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PREPARING,
		domain.ConditionPrinting:    replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING,
		domain.ConditionPausing:     replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PAUSING,
		domain.ConditionPaused:      replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PAUSED,
		domain.ConditionInterrupted: replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_INTERRUPTED,
		domain.ConditionStopping:    replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_STOPPING,
		domain.ConditionRecovering:  replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_RECOVERING,
		domain.ConditionUploading:   replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_UPLOADING,
		domain.ConditionError:       replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_ERROR,
	}
	pauseCauses = map[domain.PauseCause]replicatorv1.BridgePauseCause{
		domain.PauseCauseRequested:    replicatorv1.BridgePauseCause_BRIDGE_PAUSE_CAUSE_REQUESTED,
		domain.PauseCauseInterruption: replicatorv1.BridgePauseCause_BRIDGE_PAUSE_CAUSE_INTERRUPTION,
	}
)

// TelemetryProto is t as the bridge sends it.
func TelemetryProto(t domain.Telemetry) *replicatorv1.Telemetry {
	out := &replicatorv1.Telemetry{
		State: states[t.State], SubStatus: t.SubStatus,
		BedTemp: temperature(t.Bed), NozzleTemp: temperature(t.Nozzle), ChamberTemp: temperature(t.Chamber),
		ExceptionCodes: t.ExceptionCodes,
	}
	if p := t.Progress; p != nil {
		out.Progress = &replicatorv1.PrintProgress{
			JobName: p.JobName, Percent: p.Percent, CurrentLayer: p.CurrentLayer, TotalLayers: p.TotalLayer,
			ElapsedSeconds: p.ElapsedS, RemainingSeconds: p.RemainingS,
		}
	}
	return out
}

func temperature(t *domain.TemperatureReading) *replicatorv1.TemperatureReading {
	if t == nil {
		return nil
	}
	return &replicatorv1.TemperatureReading{CurrentC: t.CurrentC, TargetC: t.TargetC}
}

// ObservationProto is o as the bridge sends it, with codes, those of the telemetry
// it goes with.
func ObservationProto(o domain.DriverObservation, codes []int32) *replicatorv1.BridgeDriverObservation {
	c, ok := conditions[o.Condition]
	if !ok {
		c = replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_UNKNOWN
	}
	return &replicatorv1.BridgeDriverObservation{
		Condition: c, PauseCause: pauseCauses[o.PauseCause], ExceptionCodes: codes,
		// A code that the contract cannot carry is still a problem.
		Fault:     o.Fault || len(codes) != len(o.ExceptionCodes),
		OwnUpload: o.OwnUpload, AttemptId: o.AttemptID, PrinterJobUuid: o.PrinterJobUUID,
	}
}
