package httpapi

import (
	"errors"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The API's own representation of the domain types. The domain types carry
// no JSON tags: what goes over HTTP is decided here, and the client converts
// it back.

// Link is the daemon's printer connection.
type Link struct {
	State     string `json:"state" enum:"connecting,up,down" doc:"connecting: not connected yet; up: connected; down: the last dial failed or the connection was lost, and is retried"`
	Connected bool   `json:"connected"`
	Host      string `json:"host,omitempty" doc:"printer address, while connected"`
	Reason    string `json:"reason,omitempty" enum:"too_many_clients,unauthorized,no_printer,unreachable" doc:"why the link is down"`
	Message   string `json:"message,omitempty" doc:"the reason in words"`
}

// Reasons a link is down, and the domain errors they stand for.
const (
	reasonTooManyClients = "too_many_clients"
	reasonUnauthorized   = "unauthorized"
	reasonNoPrinter      = "no_printer"
	reasonUnreachable    = "unreachable"
)

var reasonErrors = []struct {
	reason string
	err    error
}{
	{reasonTooManyClients, domain.ErrTooManyClients},
	{reasonUnauthorized, domain.ErrUnauthorized},
	{reasonNoPrinter, domain.ErrNoPrinter},
}

func linkOf(s domain.LinkState) Link {
	l := Link{State: s.Phase.String(), Connected: s.Up(), Host: s.Host}
	if s.Phase == domain.LinkDown {
		l.Reason = reasonUnreachable
		for _, re := range reasonErrors {
			if errors.Is(s.Err, re.err) {
				l.Reason = re.reason
			}
		}
		l.Message = domain.PublicMessage(s.Err)
		if s.Err == nil || !domain.IsPublic(s.Err) {
			l.Message = "the printer cannot be reached"
		}
	}
	return l
}

func (l Link) toDomain() domain.LinkState {
	s := domain.LinkState{Host: l.Host}
	switch l.State {
	case "up":
		s.Phase = domain.LinkUp
	case "down":
		s.Phase = domain.LinkDown
		// The daemon's own words, under the sentinel the reason stands for.
		kind := domain.ErrNotConnected
		for _, re := range reasonErrors {
			if l.Reason == re.reason {
				kind = re.err
			}
		}
		s.Err = &domain.Error{Kind: kind, Msg: l.Message}
	default:
		s.Phase = domain.LinkConnecting
	}
	return s
}

// Heater is a heater's current and target temperature in °C.
type Heater struct {
	Current float64 `json:"current"`
	Target  float64 `json:"target"`
}

// Status is the printer's merged status.
type Status struct {
	State          string  `json:"state" doc:"machine state, e.g. idle, printing"`
	StateCode      int     `json:"state_code"`
	SubState       string  `json:"sub_state,omitempty" doc:"e.g. paused, print completed"`
	SubStateCode   int     `json:"sub_state_code"`
	Progress       int     `json:"progress_pct"`
	ExceptionCodes []int   `json:"exception_codes" doc:"active exception codes"`
	File           string  `json:"file" doc:"file being printed"`
	JobID          string  `json:"job_id"`
	CurrentLayer   int     `json:"current_layer"`
	ElapsedS       int64   `json:"elapsed_s"`
	RemainingS     int64   `json:"remaining_s"`
	Nozzle         Heater  `json:"nozzle"`
	Bed            Heater  `json:"bed"`
	ChamberC       float64 `json:"chamber_c"`
	LightOn        bool    `json:"light_on"`
	SpeedMode      string  `json:"speed_mode"`
	SpeedModeCode  int     `json:"speed_mode_code"`
	HomedAxes      string  `json:"homed_axes"`
	USBDisk        bool    `json:"usb_disk"`
	Canvas         bool    `json:"canvas_connected"`
}

func statusOf(st *domain.Status) *Status {
	if st == nil {
		return nil
	}
	ms, ps := st.MachineStatus, st.PrintStatus
	codes := st.ExceptionCodes()
	if codes == nil {
		codes = []int{}
	}
	return &Status{
		State: ms.Status.String(), StateCode: int(ms.Status),
		SubState: domain.SubStateName(ms.Status, ms.SubStatus), SubStateCode: ms.SubStatus,
		Progress: ms.Progress, ExceptionCodes: codes,
		File: ps.Filename, JobID: ps.UUID, CurrentLayer: ps.CurrentLayer,
		ElapsedS: ps.PrintDuration, RemainingS: ps.RemainingTimeSec,
		Nozzle:    Heater{Current: st.Extruder.Temperature, Target: st.Extruder.Target},
		Bed:       Heater{Current: st.HeaterBed.Temperature, Target: st.HeaterBed.Target},
		ChamberC:  st.ZTemperatureSensor.Temperature,
		LightOn:   st.LED.Status != 0,
		SpeedMode: st.GCodeMove.SpeedMode.String(), SpeedModeCode: int(st.GCodeMove.SpeedMode),
		HomedAxes: st.ToolHead.HomedAxes,
		USBDisk:   st.ExternalDevice.UDisk, Canvas: st.ExternalDevice.CanvasConnected(),
	}
}

// toDomain rebuilds the domain status from what the API carries. The fields
// the API leaves out stay zero.
func (s *Status) toDomain() *domain.Status {
	if s == nil {
		return nil
	}
	st := &domain.Status{}
	st.MachineStatus.Status = domain.MachineState(s.StateCode)
	st.MachineStatus.SubStatus = s.SubStateCode
	st.MachineStatus.Progress = s.Progress
	st.MachineStatus.ExceptionStatus = s.ExceptionCodes
	st.PrintStatus.Filename = s.File
	st.PrintStatus.UUID = s.JobID
	st.PrintStatus.CurrentLayer = s.CurrentLayer
	st.PrintStatus.PrintDuration = s.ElapsedS
	st.PrintStatus.RemainingTimeSec = s.RemainingS
	st.Extruder.Temperature, st.Extruder.Target = s.Nozzle.Current, s.Nozzle.Target
	st.HeaterBed.Temperature, st.HeaterBed.Target = s.Bed.Current, s.Bed.Target
	st.ZTemperatureSensor.Temperature = s.ChamberC
	if s.LightOn {
		st.LED.Status = 1
	}
	st.GCodeMove.SpeedMode = domain.SpeedMode(s.SpeedModeCode)
	st.ToolHead.HomedAxes = s.HomedAxes
	st.ExternalDevice.UDisk = s.USBDisk
	if s.Canvas {
		st.ExternalDevice.CanvasType = "1"
	}
	return st
}

// StatusReading is one reading of the daemon's status feed.
type StatusReading struct {
	Seq    uint64  `json:"seq" doc:"changes whenever the status or the link does; pass it as after to be told about the next change"`
	Link   Link    `json:"link"`
	Status *Status `json:"status,omitempty" doc:"the latest merged status; absent until the printer sent one"`
}

// ReadingOf is a reading as the API represents it.
func ReadingOf(u service.StatusUpdate) StatusReading {
	return StatusReading{Seq: u.Seq, Link: linkOf(u.Link), Status: statusOf(u.Status)}
}

func (r StatusReading) toDomain() service.StatusUpdate {
	return service.StatusUpdate{Seq: r.Seq, Link: r.Link.toDomain(), Status: r.Status.toDomain()}
}

// File is one print file on the printer.
type File struct {
	Name       string `json:"name"`
	Type       string `json:"type" doc:"file, or a directory"`
	SizeBytes  int64  `json:"size_bytes"`
	Layers     int    `json:"layers"`
	PrintTimeS int64  `json:"print_time_s"`
	CreatedAt  int64  `json:"created_at" doc:"Unix seconds"`
}

// FileList is a page of the printer's files.
type FileList struct {
	Files  []File `json:"files"`
	Offset int    `json:"offset"`
	Total  int    `json:"total"`
}

func fileListOf(fl *domain.FileList) FileList {
	out := FileList{Files: make([]File, 0, len(fl.Files)), Offset: fl.Offset, Total: fl.Total}
	for _, f := range fl.Files {
		out.Files = append(out.Files, File{
			Name: f.Filename, Type: f.Type, SizeBytes: f.Size, Layers: f.Layer,
			PrintTimeS: f.PrintTime, CreatedAt: f.CreateTime,
		})
	}
	return out
}

func (l FileList) toDomain() *domain.FileList {
	out := &domain.FileList{Offset: l.Offset, Total: l.Total}
	for _, f := range l.Files {
		out.Files = append(out.Files, domain.FileInfo{
			Filename: f.Name, Type: f.Type, Size: f.SizeBytes, Layer: f.Layers,
			PrintTime: f.PrintTimeS, CreateTime: f.CreatedAt,
		})
	}
	return out
}

// Features says what the daemon does besides holding the printer.
type Features struct {
	Notifier bool `json:"notifier" doc:"a notifier is configured: print events are posted"`
}

// Info describes the running daemon. It holds no secret.
type Info struct {
	Version  string   `json:"version"`
	Printer  Link     `json:"printer"`
	Features Features `json:"features"`
}

// Tray is one Canvas position: a Spool.
type Tray struct {
	TrayID        int    `json:"tray_id" doc:"0-based: tray 0 is Spool 1"`
	Brand         string `json:"brand"`
	FilamentType  string `json:"filament_type"`
	FilamentName  string `json:"filament_name"`
	FilamentCode  string `json:"filament_code"`
	FilamentColor string `json:"filament_color"`
	MinNozzleTemp int    `json:"min_nozzle_temp"`
	MaxNozzleTemp int    `json:"max_nozzle_temp"`
	Status        int    `json:"status" doc:"0 empty, 1 ready, 2 loaded into the toolhead"`
}

// Canvas is one Canvas unit.
type Canvas struct {
	CanvasID  int    `json:"canvas_id"`
	Connected int    `json:"connected"`
	Trays     []Tray `json:"trays"`
}

// CanvasInfo is the Canvas: its spools, the active one and auto-refill.
type CanvasInfo struct {
	ActiveCanvasID int      `json:"active_canvas_id"`
	ActiveTrayID   int      `json:"active_tray_id" doc:"the active tray; -1 if none"`
	AutoRefill     bool     `json:"auto_refill"`
	Canvases       []Canvas `json:"canvases"`
}

func canvasInfoOf(cv *domain.CanvasInfo) CanvasInfo {
	out := CanvasInfo{ActiveCanvasID: cv.ActiveCanvasID, ActiveTrayID: cv.ActiveTrayID, AutoRefill: cv.AutoRefill, Canvases: []Canvas{}}
	for _, c := range cv.CanvasList {
		oc := Canvas{CanvasID: c.CanvasID, Connected: c.Connected, Trays: []Tray{}}
		for _, t := range c.TrayList {
			oc.Trays = append(oc.Trays, Tray(t))
		}
		out.Canvases = append(out.Canvases, oc)
	}
	return out
}

// ColorMapEntry is one filament a print file uses.
type ColorMapEntry struct {
	T     int    `json:"t" doc:"G-code tool index"`
	Color string `json:"color"`
	Name  string `json:"name"`
}

// FileDetail is one print file's details.
type FileDetail struct {
	Name         string          `json:"name"`
	Layers       int             `json:"layers"`
	PrintTimeS   int64           `json:"print_time_s"`
	FilamentUsed float64         `json:"filament_used"`
	ColorMap     []ColorMapEntry `json:"color_map" doc:"the filaments the file uses, by tool"`
}

func fileDetailOf(fd *domain.FileDetail) FileDetail {
	out := FileDetail{Name: fd.Filename, Layers: fd.Layer, PrintTimeS: fd.PrintTime, FilamentUsed: fd.TotalFilamentUsed, ColorMap: []ColorMapEntry{}}
	for _, c := range fd.ColorMap {
		out.ColorMap = append(out.ColorMap, ColorMapEntry(c))
	}
	return out
}
