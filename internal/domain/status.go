package domain

import (
	"strconv"
)

// Storage is a "storage_media" value.
type Storage string

const (
	StorageLocal  Storage = "local"
	StorageUDisk  Storage = "u-disk"
	StorageSDCard Storage = "sd-card"
)

// PrintLayout selects the build plate ("print_layout").
type PrintLayout string

const (
	PlateTextured PrintLayout = "A" // textured PEI plate (heatedBedType 0)
	PlateSmooth   PrintLayout = "B" // smooth plate (heatedBedType 1)
)

// SpeedMode is the print speed preset (method 1031 "mode").
type SpeedMode int

const (
	SpeedSilent    SpeedMode = 0
	SpeedBalanced  SpeedMode = 1
	SpeedSport     SpeedMode = 2
	SpeedLudicrous SpeedMode = 3 // "Frenzy" in Elegoo's web UI enum
)

func (m SpeedMode) String() string {
	switch m {
	case SpeedSilent:
		return "silent"
	case SpeedBalanced:
		return "balanced"
	case SpeedSport:
		return "sport"
	case SpeedLudicrous:
		return "ludicrous"
	}
	return "speed(" + strconv.Itoa(int(m)) + ")"
}

// MachineState is machine_status.status. Values from
// ElegooFdmCC2MessageAdapter::handlePrinterStatus.
type MachineState int

const (
	StateInitializing       MachineState = 0
	StateIdle               MachineState = 1
	StatePrinting           MachineState = 2
	StateFilamentOperating  MachineState = 3 // 3 and 4
	StateFilamentOperating2 MachineState = 4
	StateAutoLeveling       MachineState = 5
	StatePIDCalibrating     MachineState = 6
	StateResonanceTesting   MachineState = 7
	StateSelfChecking       MachineState = 8
	StateUpdating           MachineState = 9
	StateHoming             MachineState = 10
	StateFileTransferring   MachineState = 11
	StateVideoComposing     MachineState = 12
	StateExtruderOperating  MachineState = 13
	StateEmergencyStop      MachineState = 14
	StatePowerLossRecovery  MachineState = 15
)

var stateNames = map[MachineState]string{
	StateInitializing: "initializing", StateIdle: "idle", StatePrinting: "printing",
	StateFilamentOperating: "filament operating", StateFilamentOperating2: "filament operating",
	StateAutoLeveling: "auto leveling", StatePIDCalibrating: "PID calibrating",
	StateResonanceTesting: "resonance testing", StateSelfChecking: "self checking",
	StateUpdating: "updating", StateHoming: "homing", StateFileTransferring: "file transferring",
	StateVideoComposing: "video composing", StateExtruderOperating: "extruder operating",
	StateEmergencyStop: "emergency stop", StatePowerLossRecovery: "power loss recovery",
}

func (s MachineState) String() string {
	if n, ok := stateNames[s]; ok {
		return n
	}
	return "state(" + strconv.Itoa(int(s)) + ")"
}

// subStateNames maps machine_status.sub_status codes to the names elegoo-link
// gives them (PrinterSubState). Codes are only meaningful together with the
// main state, but these are unique enough to name on their own.
var subStateNames = map[int]string{
	1081: "downloading file", 1082: "downloading file", 1086: "downloading file",
	1045: "extruder preheating", 1096: "extruder preheating",
	1405: "bed preheating", 1906: "bed preheating",
	2801: "homing", 2802: "homing completed", 2803: "homing failed",
	2901: "auto leveling", 2902: "auto leveling completed",
	2501: "pausing", 2502: "paused", 2505: "paused",
	2401: "resuming", 2402: "resumed",
	2075: "printing", 2077: "print completed",
	2503: "stopping", 2504: "stopped",
	1133: "filament loading", 1134: "filament loading", 1135: "filament loading",
	1136: "filament loading completed", 1144: "filament unloading", 1145: "filament unloading completed",
	1503: "PID calibrating", 1504: "PID calibrating", 1505: "PID calibration completed", 1506: "PID calibration failed",
	5934: "resonance test", 5935: "resonance test completed", 5936: "resonance test failed",
	3000: "uploading file", 3001: "upload completed",
	3020: "video composing", 3021: "video composed", 3022: "video composing failed",
	1061: "extruder loading", 1063: "extruder loading completed",
	1062: "extruder unloading", 1064: "extruder unloading completed",
}

// SubStateName names a sub_status code, or "" if unknown. 2075 means
// "printing" while printing and "update failed" while updating.
func SubStateName(state MachineState, sub int) string {
	if state == StateUpdating {
		switch sub {
		case 2061, 2071, 2072, 2073:
			return "updating"
		case 2074:
			return "update completed"
		case 2075:
			return "update failed"
		}
	}
	return subStateNames[sub]
}

// Status is the printer status: a full 1002 result, kept current by merging
// 6000 deltas. Reported holds the complete merged status, including fields
// not modelled here.
type Status struct {
	MachineStatus      MachineStatus
	PrintStatus        PrintStatus
	Extruder           Heater
	HeaterBed          Heater
	ZTemperatureSensor TemperatureSensor // chamber
	Fans               map[string]Fan    // fan, aux_fan, box_fan, heater_fan, controller_fan
	LED                LED
	GCodeMove          GCodeMove
	ToolHead           ToolHead
	ExternalDevice     ExternalDevice
	CanvasInfo         *CanvasInfo
	Exception          *Exception
	DeviceAssistant    *DeviceAssistant
	// Reported is everything the printer reported, under the printer's own
	// names; for diagnostics.
	Reported map[string]any
	// Bridge is set for a status that came through a bridge. It then has all
	// there is, and everything else here is empty.
	Bridge *BridgeReport
}

type MachineStatus struct {
	Status              MachineState
	SubStatus           int
	SubStatusReasonCode int
	Progress            int // percent
	ExceptionStatus     []int
}

type PrintStatus struct {
	Filename         string
	UUID             string
	State            string // e.g. "printing"
	TotalDuration    int64
	PrintDuration    int64
	RemainingTimeSec int64
	CurrentLayer     int
	// TotalLayer is read by elegoo-link but absent on firmware 02.01; the
	// total comes from the file list ("layer").
	TotalLayer     int
	BedMeshDetect  bool
	Enable         bool
	FilamentDetect bool
}

type Heater struct {
	Temperature          float64
	Target               float64
	FilamentDetected     *int
	FilamentDetectEnable *int
}

type TemperatureSensor struct {
	Temperature            float64
	MeasuredMaxTemperature float64
	MeasuredMinTemperature float64
}

// Fan speed in status is 0-255 (Elegoo's web UI shows speed*100/255);
// SetFans takes percent.
type Fan struct {
	Speed float64
	RPM   int
}

// Percent converts the 0-255 status speed to percent.
func (f Fan) Percent() int { return int(f.Speed*100/255 + 0.5) }

type LED struct {
	Status int // 0 off, 1 on
}

type GCodeMove struct {
	X         float64
	Y         float64
	Z         float64
	Extruder  float64 // E position
	Speed     float64
	SpeedMode SpeedMode
}

type ToolHead struct {
	HomedAxes string
}

type ExternalDevice struct {
	UDisk  bool
	Camera bool
	// CanvasType is the Canvas type the printer reports ("type"), as a
	// string: "" or "0" means none.
	CanvasType    string
	ChassisCamera *ChassisCamera
}

// ChassisCamera is external_device.chassis_camera.
type ChassisCamera struct {
	Configured int // 1 when a chassis camera is set up
}

// CanvasConnected applies elegoo-link's rule: type "" / "0" / 0 means no
// Canvas attached.
func (e ExternalDevice) CanvasConnected() bool {
	return e.CanvasType != "" && e.CanvasType != "0"
}

type Exception struct {
	// ExceptionCode maps an exception code to when it was raised.
	ExceptionCode map[string]ExceptionInfo
}

// ExceptionInfo is one exception.exception_code entry.
type ExceptionInfo struct {
	Time int64 // unix time
}

type DeviceAssistant struct {
	Status int
}

// Attributes is the result of method 1001 (and 6008 pushes).
type Attributes struct {
	MachineModel    string
	SerialNumber    string
	Hostname        string
	ProtocolVersion string
	HardwareVersion string
	IP              string
	SoftwareVersion SoftwareVersion
}

type SoftwareVersion struct {
	OTAVersion string // firmware version
	MCUVersion string
	SOCVersion string
}

// CanvasInfo is the Canvas multi-filament state (method 2005 "canvas_info",
// also embedded in status).
type CanvasInfo struct {
	ActiveCanvasID int
	ActiveTrayID   int // active Spool; -1 if none
	// ActiveTrayMissing says the printer's canvas_info did not carry
	// active_tray_id (a pushed delta merged into a status that had no
	// canvas_info); ActiveTrayID is then 0, which does not mean Spool 1.
	ActiveTrayMissing bool
	AutoRefill        bool
	CanvasList        []Canvas
}

type Canvas struct {
	CanvasID int
	// Connected is 1 when the Canvas is attached. A printer without one
	// still lists a Canvas, with Connected 0 and four empty trays.
	Connected int
	TrayList  []Tray
}

// ConnectedCanvas returns the first attached Canvas. The canvas list alone
// does not say one is attached: a printer without a Canvas still lists one,
// with connected 0. The printer's web UI counts only connected entries.
func (cv *CanvasInfo) ConnectedCanvas() (Canvas, bool) {
	if cv == nil {
		return Canvas{}, false
	}
	for _, c := range cv.CanvasList {
		if c.Connected != 0 {
			return c, true
		}
	}
	return Canvas{}, false
}

// Tray is one Canvas filament position, shown to users as a Spool:
// TrayID 0 is Spool 1.
type Tray struct {
	TrayID        int
	Brand         string
	FilamentType  string
	FilamentName  string
	FilamentCode  string
	FilamentColor string
	MinNozzleTemp int
	MaxNozzleTemp int
	Status        int // 0 empty, 1 ready (filament in the Canvas), 2 loaded into the toolhead
}

// SpoolNumber is the 1-based Spool number users see for this tray.
func (t Tray) SpoolNumber() int { return t.TrayID + 1 }
