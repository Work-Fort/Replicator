package printer

import (
	"encoding/json"
	"strconv"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// This file holds the printer's wire format: the JSON objects of the MQTT
// protocol as unexported structs, and the conversions between them and the
// domain's plain types. Nothing else in the adapter marshals or unmarshals a
// domain type.
//
// A wire struct with no nested objects has the same fields as its domain
// type, so the two convert directly (the compiler checks they stay in step).

// ---- status (method 1002, 6000 pushes) ----

type wireStatus struct {
	MachineStatus      wireMachineStatus     `json:"machine_status"`
	PrintStatus        wirePrintStatus       `json:"print_status"`
	Extruder           wireHeater            `json:"extruder"`
	HeaterBed          wireHeater            `json:"heater_bed"`
	ZTemperatureSensor wireTemperatureSensor `json:"ztemperature_sensor"`
	Fans               map[string]wireFan    `json:"fans"`
	LED                wireLED               `json:"led"`
	GCodeMove          wireGCodeMove         `json:"gcode_move"`
	ToolHead           wireToolHead          `json:"tool_head"`
	ExternalDevice     wireExternalDevice    `json:"external_device"`
	CanvasInfo         *wireCanvasInfo       `json:"canvas_info,omitempty"`
	Exception          *wireException        `json:"exception,omitempty"`
	DeviceAssistant    *wireDeviceAssistant  `json:"device_assistant,omitempty"`
}

type wireMachineStatus struct {
	Status              domain.MachineState `json:"status"`
	SubStatus           int                 `json:"sub_status"`
	SubStatusReasonCode int                 `json:"sub_status_reason_code"`
	Progress            int                 `json:"progress"`
	ExceptionStatus     []int               `json:"exception_status"`
}

type wirePrintStatus struct {
	Filename         string `json:"filename"`
	UUID             string `json:"uuid"`
	State            string `json:"state"`
	TotalDuration    int64  `json:"total_duration"`
	PrintDuration    int64  `json:"print_duration"`
	RemainingTimeSec int64  `json:"remaining_time_sec"`
	CurrentLayer     int    `json:"current_layer"`
	TotalLayer       int    `json:"total_layer"`
	BedMeshDetect    bool   `json:"bed_mesh_detect"`
	Enable           bool   `json:"enable"`
	FilamentDetect   bool   `json:"filament_detect"`
}

type wireHeater struct {
	Temperature          float64 `json:"temperature"`
	Target               float64 `json:"target"`
	FilamentDetected     *int    `json:"filament_detected,omitempty"`
	FilamentDetectEnable *int    `json:"filament_detect_enable,omitempty"`
}

type wireTemperatureSensor struct {
	Temperature            float64 `json:"temperature"`
	MeasuredMaxTemperature float64 `json:"measured_max_temperature"`
	MeasuredMinTemperature float64 `json:"measured_min_temperature"`
}

type wireFan struct {
	Speed float64 `json:"speed"`
	RPM   int     `json:"rpm"`
}

type wireLED struct {
	Status int `json:"status"`
}

type wireGCodeMove struct {
	X         float64          `json:"x"`
	Y         float64          `json:"y"`
	Z         float64          `json:"z"`
	Extruder  float64          `json:"extruder"`
	Speed     float64          `json:"speed"`
	SpeedMode domain.SpeedMode `json:"speed_mode"`
}

type wireToolHead struct {
	HomedAxes string `json:"homed_axes"`
}

type wireExternalDevice struct {
	UDisk  bool `json:"u_disk"`
	Camera bool `json:"camera"`
	// Type is the Canvas type; the printer sends a string or a number.
	Type          json.RawMessage    `json:"type,omitempty"`
	ChassisCamera *wireChassisCamera `json:"chassis_camera,omitempty"`
}

type wireChassisCamera struct {
	Configured int `json:"configured"`
}

type wireException struct {
	// ExceptionCode maps an exception code to {"time": unix}.
	ExceptionCode map[string]wireExceptionInfo `json:"exception_code"`
}

type wireExceptionInfo struct {
	Time int64 `json:"time"`
}

type wireDeviceAssistant struct {
	Status int `json:"status"`
}

// ---- attributes (method 1001, 6008 pushes) ----

type wireAttributes struct {
	MachineModel    string              `json:"machine_model"`
	SerialNumber    string              `json:"sn"`
	Hostname        string              `json:"hostname"`
	ProtocolVersion string              `json:"protocol_version"`
	HardwareVersion string              `json:"hardware_version"`
	IP              string              `json:"ip"`
	SoftwareVersion wireSoftwareVersion `json:"software_version"`
}

type wireSoftwareVersion struct {
	OTAVersion string `json:"ota_version"`
	MCUVersion string `json:"mcu_version"`
	SOCVersion string `json:"soc_version"`
}

// ---- Canvas (method 2005 "canvas_info", also embedded in status) ----

type wireCanvasInfo struct {
	ActiveCanvasID int `json:"active_canvas_id"`
	// ActiveTrayID is nil when the Canvas was pushed without it (a delta
	// merged into a status that had no canvas_info).
	ActiveTrayID *int         `json:"active_tray_id"`
	AutoRefill   bool         `json:"auto_refill"`
	CanvasList   []wireCanvas `json:"canvas_list"`
}

type wireCanvas struct {
	CanvasID  int        `json:"canvas_id"`
	Connected int        `json:"connected"`
	TrayList  []wireTray `json:"tray_list"`
}

type wireTray struct {
	TrayID        int    `json:"tray_id"`
	Brand         string `json:"brand"`
	FilamentType  string `json:"filament_type"`
	FilamentName  string `json:"filament_name"`
	FilamentCode  string `json:"filament_code"`
	FilamentColor string `json:"filament_color"`
	MinNozzleTemp int    `json:"min_nozzle_temp"`
	MaxNozzleTemp int    `json:"max_nozzle_temp"`
	Status        int    `json:"status"`
}

// ---- request parameters ----

type wireSlotMapItem struct {
	T        int `json:"t"`
	CanvasID int `json:"canvas_id"`
	TrayID   int `json:"tray_id"`
}

// wirePrintConfig is the "config" object of start print (method 1020).
// A Canvas start (a slot map) sends every key, as elegoo-link does. A
// single-material start sends what the printer's web UI sends without a
// Canvas: no slot_map, and no bedlevel_force unless it is set.
type wirePrintConfig struct {
	DelayVideo    bool               `json:"delay_video"`
	PrinterCheck  bool               `json:"printer_check"`
	BedLevelForce *bool              `json:"bedlevel_force,omitempty"`
	PrintLayout   domain.PrintLayout `json:"print_layout"`
	SlotMap       []wireSlotMapItem  `json:"slot_map,omitempty"`
}

// wireStartPrintParams are the parameters of method 1020.
type wireStartPrintParams struct {
	Filename string          `json:"filename"`
	Storage  domain.Storage  `json:"storage_media"`
	Config   wirePrintConfig `json:"config"`
}

// wireTemperatureParams are the parameters of method 1028. Nil fields are
// not sent.
type wireTemperatureParams struct {
	Extruder  *float64 `json:"extruder,omitempty"`
	HeaterBed *float64 `json:"heater_bed,omitempty"`
}

// wireFanParams are the parameters of method 1030. Nil fields are not sent.
type wireFanParams struct {
	Fan    *int `json:"fan,omitempty"`
	BoxFan *int `json:"box_fan,omitempty"`
	AuxFan *int `json:"aux_fan,omitempty"`
}

// wireFileListParams are the parameters of method 1044.
type wireFileListParams struct {
	Storage domain.Storage `json:"storage_media"`
	Dir     string         `json:"dir,omitempty"`
	Offset  int            `json:"offset"`
	Limit   int            `json:"limit"`
}

// ---- files, storage and history ----

// wireFileList is the result of method 1044.
type wireFileList struct {
	Files  []wireFileInfo `json:"file_list"`
	Offset int            `json:"offset"`
	Total  int            `json:"total"`
}

type wireFileInfo struct {
	Filename          string              `json:"filename"`
	Type              string              `json:"type"`
	Size              int64               `json:"size"`
	CreateTime        int64               `json:"create_time"`
	Layer             int                 `json:"layer"`
	PrintTime         int64               `json:"print_time"`
	TotalFilamentUsed float64             `json:"total_filament_used"`
	LastPrintTime     int64               `json:"last_print_time"`
	TotalPrintTimes   int                 `json:"total_print_times"`
	ColorMap          []wireColorMapEntry `json:"color_map"`
}

type wireColorMapEntry struct {
	T     int    `json:"t"`
	Color string `json:"color"`
	Name  string `json:"name"`
}

// wireFileDetail is the result of method 1046.
type wireFileDetail struct {
	Filename          string              `json:"filename"`
	Layer             int                 `json:"layer"`
	PrintTime         int64               `json:"print_time"`
	TotalFilamentUsed float64             `json:"total_filament_used"`
	ColorMap          []wireColorMapEntry `json:"color_map"`
}

// wireDiskInfo is the result of method 1048.
type wireDiskInfo struct {
	Internal wireDiskUsage  `json:"internal"`
	USB      *wireDiskUsage `json:"usb,omitempty"`
}

type wireDiskUsage struct {
	TotalBytes int64 `json:"total_bytes"`
	UsedBytes  int64 `json:"used_bytes"`
}

// wireHistory is the result of method 1036.
type wireHistory struct {
	Tasks []wireHistoryTask `json:"history_task_list"`
}

type wireHistoryTask struct {
	TaskID                 string `json:"task_id"`
	TaskName               string `json:"task_name"`
	BeginTime              int64  `json:"begin_time"`
	EndTime                int64  `json:"end_time"`
	TaskStatus             int    `json:"task_status"`
	TimeLapseVideoStatus   int    `json:"time_lapse_video_status"`
	TimeLapseVideoURL      string `json:"time_lapse_video_url"`
	TimeLapseVideoSize     int64  `json:"time_lapse_video_size"`
	TimeLapseVideoDuration int64  `json:"time_lapse_video_duration"`
}

// ---- wire to domain ----

// DecodeStatus decodes a status as the printer sends it (a 1002 result, or
// the merged result of 6000 pushes) into the domain's status, with Reported
// holding everything in it.
func DecodeStatus(raw []byte) (*domain.Status, error) {
	var w wireStatus
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	s := w.toDomain()
	if err := json.Unmarshal(raw, &s.Reported); err != nil {
		return nil, err
	}
	return &s, nil
}

func decodeAttributes(raw json.RawMessage) (*domain.Attributes, error) {
	var w wireAttributes
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	a := w.toDomain()
	return &a, nil
}

func decodeFileList(raw json.RawMessage) (*domain.FileList, error) {
	var w wireFileList
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	fl := w.toDomain()
	return &fl, nil
}

func decodeFileDetail(raw json.RawMessage) (*domain.FileDetail, error) {
	var w wireFileDetail
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	fd := w.toDomain()
	if err := json.Unmarshal(raw, &fd.Reported); err != nil {
		return nil, err
	}
	return &fd, nil
}

func decodeDiskInfo(raw json.RawMessage) (*domain.DiskInfo, error) {
	var w wireDiskInfo
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	d := w.toDomain()
	return &d, nil
}

func decodeHistory(raw json.RawMessage) (*domain.History, error) {
	var w wireHistory
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	h := w.toDomain()
	return &h, nil
}

// convertSlice converts each element of s, keeping a nil slice nil.
func convertSlice[W, D any](s []W, f func(W) D) []D {
	if s == nil {
		return nil
	}
	out := make([]D, len(s))
	for i, v := range s {
		out[i] = f(v)
	}
	return out
}

func (w wireStatus) toDomain() domain.Status {
	s := domain.Status{
		MachineStatus:      domain.MachineStatus(w.MachineStatus),
		PrintStatus:        domain.PrintStatus(w.PrintStatus),
		Extruder:           domain.Heater(w.Extruder),
		HeaterBed:          domain.Heater(w.HeaterBed),
		ZTemperatureSensor: domain.TemperatureSensor(w.ZTemperatureSensor),
		LED:                domain.LED(w.LED),
		GCodeMove:          domain.GCodeMove(w.GCodeMove),
		ToolHead:           domain.ToolHead(w.ToolHead),
		ExternalDevice:     w.ExternalDevice.toDomain(),
		DeviceAssistant:    (*domain.DeviceAssistant)(w.DeviceAssistant),
	}
	if w.Fans != nil {
		s.Fans = make(map[string]domain.Fan, len(w.Fans))
		for name, f := range w.Fans {
			s.Fans[name] = domain.Fan(f)
		}
	}
	if w.CanvasInfo != nil {
		ci := w.CanvasInfo.toDomain()
		s.CanvasInfo = &ci
	}
	if w.Exception != nil {
		e := w.Exception.toDomain()
		s.Exception = &e
	}
	return s
}

func (w wireExternalDevice) toDomain() domain.ExternalDevice {
	return domain.ExternalDevice{
		UDisk:         w.UDisk,
		Camera:        w.Camera,
		CanvasType:    canvasType(w.Type),
		ChassisCamera: (*domain.ChassisCamera)(w.ChassisCamera),
	}
}

// canvasType normalises external_device.type, which the printer sends as a
// string or a number, to a string. Anything else (missing, null) is "".
func canvasType(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return strconv.Itoa(n)
	}
	return ""
}

func (w wireException) toDomain() domain.Exception {
	var e domain.Exception
	if w.ExceptionCode != nil {
		e.ExceptionCode = make(map[string]domain.ExceptionInfo, len(w.ExceptionCode))
		for code, info := range w.ExceptionCode {
			e.ExceptionCode[code] = domain.ExceptionInfo(info)
		}
	}
	return e
}

func (w wireAttributes) toDomain() domain.Attributes {
	return domain.Attributes{
		MachineModel:    w.MachineModel,
		SerialNumber:    w.SerialNumber,
		Hostname:        w.Hostname,
		ProtocolVersion: w.ProtocolVersion,
		HardwareVersion: w.HardwareVersion,
		IP:              w.IP,
		SoftwareVersion: domain.SoftwareVersion(w.SoftwareVersion),
	}
}

func (w wireCanvasInfo) toDomain() domain.CanvasInfo {
	ci := domain.CanvasInfo{
		ActiveCanvasID: w.ActiveCanvasID,
		AutoRefill:     w.AutoRefill,
		CanvasList:     convertSlice(w.CanvasList, wireCanvas.toDomain),
	}
	if w.ActiveTrayID != nil {
		ci.ActiveTrayID = *w.ActiveTrayID
	} else {
		ci.ActiveTrayMissing = true
	}
	return ci
}

func (w wireCanvas) toDomain() domain.Canvas {
	return domain.Canvas{
		CanvasID:  w.CanvasID,
		Connected: w.Connected,
		TrayList:  convertSlice(w.TrayList, func(t wireTray) domain.Tray { return domain.Tray(t) }),
	}
}

func colorMapToDomain(cm []wireColorMapEntry) []domain.ColorMapEntry {
	return convertSlice(cm, func(c wireColorMapEntry) domain.ColorMapEntry { return domain.ColorMapEntry(c) })
}

func (w wireFileList) toDomain() domain.FileList {
	return domain.FileList{
		Files:  convertSlice(w.Files, wireFileInfo.toDomain),
		Offset: w.Offset,
		Total:  w.Total,
	}
}

func (w wireFileInfo) toDomain() domain.FileInfo {
	return domain.FileInfo{
		Filename:          w.Filename,
		Type:              w.Type,
		Size:              w.Size,
		CreateTime:        w.CreateTime,
		Layer:             w.Layer,
		PrintTime:         w.PrintTime,
		TotalFilamentUsed: w.TotalFilamentUsed,
		LastPrintTime:     w.LastPrintTime,
		TotalPrintTimes:   w.TotalPrintTimes,
		ColorMap:          colorMapToDomain(w.ColorMap),
	}
}

func (w wireFileDetail) toDomain() domain.FileDetail {
	return domain.FileDetail{
		Filename:          w.Filename,
		Layer:             w.Layer,
		PrintTime:         w.PrintTime,
		TotalFilamentUsed: w.TotalFilamentUsed,
		ColorMap:          colorMapToDomain(w.ColorMap),
	}
}

func (w wireDiskInfo) toDomain() domain.DiskInfo {
	return domain.DiskInfo{
		Internal: domain.DiskUsage(w.Internal),
		USB:      (*domain.DiskUsage)(w.USB),
	}
}

func (w wireHistory) toDomain() domain.History {
	return domain.History{
		Tasks: convertSlice(w.Tasks, func(t wireHistoryTask) domain.HistoryTask { return domain.HistoryTask(t) }),
	}
}

// ---- domain to wire ----

func startPrintParamsToWire(p domain.StartPrintParams) wireStartPrintParams {
	w := wireStartPrintParams{
		Filename: p.Filename,
		Storage:  p.Storage,
		Config: wirePrintConfig{
			DelayVideo:   p.Config.DelayVideo,
			PrinterCheck: p.Config.PrinterCheck,
			PrintLayout:  p.Config.PrintLayout,
		},
	}
	if p.Config.BedLevelForce || len(p.Config.SlotMap) > 0 {
		force := p.Config.BedLevelForce
		w.Config.BedLevelForce = &force
	}
	for _, m := range p.Config.SlotMap {
		w.Config.SlotMap = append(w.Config.SlotMap, wireSlotMapItem(m))
	}
	return w
}

func temperatureParamsToWire(p domain.TemperatureParams) wireTemperatureParams {
	return wireTemperatureParams(p)
}

func fanParamsToWire(p domain.FanParams) wireFanParams { return wireFanParams(p) }

func fileListParamsToWire(p domain.FileListParams) wireFileListParams {
	return wireFileListParams(p)
}
