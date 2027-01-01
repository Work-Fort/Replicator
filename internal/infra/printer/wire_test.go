package printer

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The request parameters go on the wire byte for byte as below: key names,
// key order, nil fields left out. A Canvas start sends every start key; a
// single-material start (no slot map) leaves out slot_map, and
// bedlevel_force unless it is set, as the printer's web UI does.
func TestWireRequestParams(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire any
		want string
	}{
		{"start print", startPrintParamsToWire(domain.StartPrintParams{
			Filename: "a.gcode", Storage: domain.StorageLocal,
			Config: domain.PrintConfig{
				DelayVideo: true, PrinterCheck: true, PrintLayout: domain.PlateSmooth,
				SlotMap: []domain.SlotMapItem{{T: 0, CanvasID: 0, TrayID: 2}, {T: 1, CanvasID: 0, TrayID: 0}},
			},
		}), `{"filename":"a.gcode","storage_media":"local","config":{"delay_video":true,"printer_check":true,"bedlevel_force":false,"print_layout":"B","slot_map":[{"t":0,"canvas_id":0,"tray_id":2},{"t":1,"canvas_id":0,"tray_id":0}]}}`},
		{"start print, Canvas, nothing forced: bedlevel_force is sent false", startPrintParamsToWire(domain.StartPrintParams{
			Filename: "a.gcode", Storage: domain.StorageLocal,
			Config: domain.PrintConfig{PrintLayout: domain.PlateTextured, SlotMap: []domain.SlotMapItem{{T: 1, CanvasID: 0, TrayID: 3}}},
		}), `{"filename":"a.gcode","storage_media":"local","config":{"delay_video":false,"printer_check":false,"bedlevel_force":false,"print_layout":"A","slot_map":[{"t":1,"canvas_id":0,"tray_id":3}]}}`},
		{"start print, single-material: the web UI's payload", startPrintParamsToWire(domain.StartPrintParams{
			Filename: "tpu-sole-95a-small-hole-x4.gcode", Storage: domain.StorageLocal,
			Config: domain.PrintConfig{DelayVideo: true, PrintLayout: domain.PlateTextured},
		}), `{"filename":"tpu-sole-95a-small-hole-x4.gcode","storage_media":"local","config":{"delay_video":true,"printer_check":false,"print_layout":"A"}}`},
		{"start print, single-material, leveling forced", startPrintParamsToWire(domain.StartPrintParams{
			Filename: "/a.gcode", Storage: domain.StorageUDisk,
			Config: domain.PrintConfig{PrinterCheck: true, BedLevelForce: true, PrintLayout: domain.PlateTextured},
		}), `{"filename":"/a.gcode","storage_media":"u-disk","config":{"delay_video":false,"printer_check":true,"bedlevel_force":true,"print_layout":"A"}}`},
		{"start print, empty slot map: single-material", startPrintParamsToWire(domain.StartPrintParams{
			Config: domain.PrintConfig{SlotMap: []domain.SlotMapItem{}},
		}), `{"filename":"","storage_media":"","config":{"delay_video":false,"printer_check":false,"print_layout":""}}`},
		{"temperature, both", temperatureParamsToWire(domain.TemperatureParams{Extruder: ptr(210.0), HeaterBed: ptr(60.5)}),
			`{"extruder":210,"heater_bed":60.5}`},
		{"temperature, bed only", temperatureParamsToWire(domain.TemperatureParams{HeaterBed: ptr(0.0)}),
			`{"heater_bed":0}`},
		{"temperature, none", temperatureParamsToWire(domain.TemperatureParams{}), `{}`},
		{"fans, all", fanParamsToWire(domain.FanParams{Fan: ptr(100), BoxFan: ptr(0), AuxFan: ptr(50)}),
			`{"fan":100,"box_fan":0,"aux_fan":50}`},
		{"fans, one", fanParamsToWire(domain.FanParams{AuxFan: ptr(30)}), `{"aux_fan":30}`},
		{"file list", fileListParamsToWire(domain.FileListParams{Storage: domain.StorageLocal, Limit: 50}),
			`{"storage_media":"local","offset":0,"limit":50}`},
		{"file list, dir", fileListParamsToWire(domain.FileListParams{Storage: domain.StorageUDisk, Dir: "/", Offset: 20, Limit: 10}),
			`{"storage_media":"u-disk","dir":"/","offset":20,"limit":10}`},
	} {
		b, err := json.Marshal(tc.wire)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if string(b) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, b, tc.want)
		}
	}
}

const wireStatusJSON = `{
"machine_status":{"status":2,"sub_status":2075,"sub_status_reason_code":3,"progress":40,"exception_status":[109,1211]},
"print_status":{"filename":"a.gcode","uuid":"u-1","state":"printing","total_duration":100,"print_duration":90,
 "remaining_time_sec":900,"current_layer":12,"total_layer":150,"bed_mesh_detect":true,"enable":true,"filament_detect":true},
"extruder":{"temperature":219.5,"target":220,"filament_detected":1,"filament_detect_enable":0},
"heater_bed":{"temperature":60,"target":60},
"ztemperature_sensor":{"temperature":35.5,"measured_max_temperature":40,"measured_min_temperature":20},
"fans":{"fan":{"speed":255,"rpm":5000},"box_fan":{"speed":127.5}},
"led":{"status":1},
"gcode_move":{"x":1,"y":2,"z":3.5,"extruder":4,"speed":150,"speed_mode":2},
"tool_head":{"homed_axes":"xyz"},
"external_device":{"u_disk":true,"camera":true,"type":"1","chassis_camera":{"configured":1}},
"canvas_info":{"active_canvas_id":0,"active_tray_id":1,"auto_refill":true,"canvas_list":[
 {"canvas_id":0,"connected":1,"tray_list":[
  {"tray_id":0,"brand":"ELEGOO","filament_type":"PLA","filament_name":"PLA+","filament_code":"0x0000",
   "filament_color":"#FF0000","min_nozzle_temp":190,"max_nozzle_temp":230,"status":1},
  {"tray_id":1,"filament_type":"PETG","status":2}]}]},
"exception":{"exception_code":{"109":{"time":1700000000},"803":{"time":1700000001}}},
"device_assistant":{"status":1},
"not_modelled":{"a":[1,2]}
}`

func TestDecodeStatus(t *testing.T) {
	got, err := DecodeStatus([]byte(wireStatusJSON))
	if err != nil {
		t.Fatal(err)
	}
	var reported map[string]any
	if err := json.Unmarshal([]byte(wireStatusJSON), &reported); err != nil {
		t.Fatal(err)
	}
	want := &domain.Status{
		MachineStatus: domain.MachineStatus{Status: domain.StatePrinting, SubStatus: 2075, SubStatusReasonCode: 3,
			Progress: 40, ExceptionStatus: []int{109, 1211}},
		PrintStatus: domain.PrintStatus{Filename: "a.gcode", UUID: "u-1", State: "printing", TotalDuration: 100,
			PrintDuration: 90, RemainingTimeSec: 900, CurrentLayer: 12, TotalLayer: 150, BedMeshDetect: true,
			Enable: true, FilamentDetect: true},
		Extruder:           domain.Heater{Temperature: 219.5, Target: 220, FilamentDetected: ptr(1), FilamentDetectEnable: ptr(0)},
		HeaterBed:          domain.Heater{Temperature: 60, Target: 60},
		ZTemperatureSensor: domain.TemperatureSensor{Temperature: 35.5, MeasuredMaxTemperature: 40, MeasuredMinTemperature: 20},
		Fans:               map[string]domain.Fan{"fan": {Speed: 255, RPM: 5000}, "box_fan": {Speed: 127.5}},
		LED:                domain.LED{Status: 1},
		GCodeMove:          domain.GCodeMove{X: 1, Y: 2, Z: 3.5, Extruder: 4, Speed: 150, SpeedMode: domain.SpeedSport},
		ToolHead:           domain.ToolHead{HomedAxes: "xyz"},
		ExternalDevice: domain.ExternalDevice{UDisk: true, Camera: true, CanvasType: "1",
			ChassisCamera: &domain.ChassisCamera{Configured: 1}},
		CanvasInfo: &domain.CanvasInfo{ActiveCanvasID: 0, ActiveTrayID: 1, AutoRefill: true, CanvasList: []domain.Canvas{
			{CanvasID: 0, Connected: 1, TrayList: []domain.Tray{
				{TrayID: 0, Brand: "ELEGOO", FilamentType: "PLA", FilamentName: "PLA+", FilamentCode: "0x0000",
					FilamentColor: "#FF0000", MinNozzleTemp: 190, MaxNozzleTemp: 230, Status: 1},
				{TrayID: 1, FilamentType: "PETG", Status: 2},
			}},
		}},
		Exception: &domain.Exception{ExceptionCode: map[string]domain.ExceptionInfo{
			"109": {Time: 1700000000}, "803": {Time: 1700000001}}},
		DeviceAssistant: &domain.DeviceAssistant{Status: 1},
		Reported:        reported,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decoded status:\n got %+v\nwant %+v", got, want)
	}
	if !got.ExternalDevice.CanvasConnected() {
		t.Error("Canvas not connected")
	}
	if codes := got.ExceptionCodes(); !reflect.DeepEqual(codes, []int{109, 803, 1211}) {
		t.Errorf("exception codes = %v", codes)
	}
	if _, ok := got.Reported["not_modelled"]; !ok {
		t.Error("Reported lost a field that is not modelled")
	}
}

// What the printer leaves out stays unset: no empty objects, maps or lists
// appear from nowhere.
func TestDecodeStatusSparse(t *testing.T) {
	got, err := DecodeStatus([]byte(`{"machine_status":{"status":1},"exception":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Fans != nil || got.CanvasInfo != nil || got.DeviceAssistant != nil || got.ExternalDevice.ChassisCamera != nil ||
		got.MachineStatus.ExceptionStatus != nil || got.Extruder.FilamentDetected != nil {
		t.Errorf("unset fields were filled: %+v", got)
	}
	if got.Exception == nil || got.Exception.ExceptionCode != nil {
		t.Errorf("exception = %+v, want present with no codes", got.Exception)
	}
	if got.ExternalDevice.CanvasConnected() {
		t.Error("Canvas connected without a type")
	}
	if len(got.ExceptionCodes()) != 0 {
		t.Errorf("exception codes = %v", got.ExceptionCodes())
	}

	if _, err := DecodeStatus([]byte(`{"machine_status":{"status":"idle"}}`)); err == nil {
		t.Error("a status of the wrong type decoded")
	}
	if _, err := DecodeStatus([]byte(`[1]`)); err == nil {
		t.Error("an array decoded as a status")
	}
}

// external_device.type arrives as a string or a number: "" / "0" / 0 /
// missing mean no Canvas (elegoo-link's rule).
func TestCanvasType(t *testing.T) {
	for _, tc := range []struct {
		wire      string
		want      string
		connected bool
	}{
		{`{}`, "", false},
		{`{"type":null}`, "", false},
		{`{"type":""}`, "", false},
		{`{"type":"0"}`, "0", false},
		{`{"type":0}`, "0", false},
		{`{"type":"1"}`, "1", true},
		{`{"type":1}`, "1", true},
		{`{"type":2}`, "2", true},
		{`{"type":"canvas"}`, "canvas", true},
		{`{"type":1.5}`, "", false},
		{`{"type":true}`, "", false},
		{`{"type":{"a":1}}`, "", false},
	} {
		st, err := DecodeStatus([]byte(`{"external_device":` + tc.wire + `}`))
		if err != nil {
			t.Fatalf("%s: %v", tc.wire, err)
		}
		if got := st.ExternalDevice.CanvasType; got != tc.want {
			t.Errorf("%s: CanvasType = %q, want %q", tc.wire, got, tc.want)
		}
		if got := st.ExternalDevice.CanvasConnected(); got != tc.connected {
			t.Errorf("%s: CanvasConnected = %v, want %v", tc.wire, got, tc.connected)
		}
	}
}

func TestDecodeResults(t *testing.T) {
	a, err := decodeAttributes([]byte(`{"machine_model":"Centauri Carbon 2","sn":"F01TESTSERIAL01","hostname":"replicator",
		"protocol_version":"1.0","hardware_version":"2","ip":"192.0.2.10",
		"software_version":{"ota_version":"02.01.01.07","mcu_version":"m","soc_version":"s"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (&domain.Attributes{MachineModel: "Centauri Carbon 2", SerialNumber: "F01TESTSERIAL01", Hostname: "replicator",
		ProtocolVersion: "1.0", HardwareVersion: "2", IP: "192.0.2.10",
		SoftwareVersion: domain.SoftwareVersion{OTAVersion: "02.01.01.07", MCUVersion: "m", SOCVersion: "s"}}); !reflect.DeepEqual(a, want) {
		t.Errorf("attributes = %+v", a)
	}

	fl, err := decodeFileList([]byte(`{"file_list":[{"filename":"a.gcode","type":"file","size":10,"create_time":5,"layer":150,
		"print_time":3600,"total_filament_used":12.5,"last_print_time":7,"total_print_times":2,
		"color_map":[{"color":"#F2754E","name":"PLA","t":0}]},{"filename":"b.gcode"}],"offset":3,"total":9}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (&domain.FileList{Offset: 3, Total: 9, Files: []domain.FileInfo{
		{Filename: "a.gcode", Type: "file", Size: 10, CreateTime: 5, Layer: 150, PrintTime: 3600, TotalFilamentUsed: 12.5,
			LastPrintTime: 7, TotalPrintTimes: 2, ColorMap: []domain.ColorMapEntry{{T: 0, Color: "#F2754E", Name: "PLA"}}},
		{Filename: "b.gcode"},
	}}); !reflect.DeepEqual(fl, want) {
		t.Errorf("file list = %+v", fl)
	}

	const detail = `{"filename":"a.gcode","layer":150,"print_time":3600,"total_filament_used":12.5,
		"color_map":[{"color":"#F2754E","name":"PLA","t":1}],"nozzle_temp":220}`
	fd, err := decodeFileDetail([]byte(detail))
	if err != nil {
		t.Fatal(err)
	}
	var reported map[string]any
	_ = json.Unmarshal([]byte(detail), &reported)
	if want := (&domain.FileDetail{Filename: "a.gcode", Layer: 150, PrintTime: 3600, TotalFilamentUsed: 12.5,
		ColorMap: []domain.ColorMapEntry{{T: 1, Color: "#F2754E", Name: "PLA"}}, Reported: reported}); !reflect.DeepEqual(fd, want) {
		t.Errorf("file detail = %+v", fd)
	}
	if fd.Reported["nozzle_temp"] != 220.0 {
		t.Errorf("Reported = %v", fd.Reported)
	}

	d, err := decodeDiskInfo([]byte(`{"internal":{"total_bytes":100,"used_bytes":5},"usb":{"total_bytes":200,"used_bytes":7}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (&domain.DiskInfo{Internal: domain.DiskUsage{TotalBytes: 100, UsedBytes: 5},
		USB: &domain.DiskUsage{TotalBytes: 200, UsedBytes: 7}}); !reflect.DeepEqual(d, want) {
		t.Errorf("disk info = %+v", d)
	}
	if d, err = decodeDiskInfo([]byte(`{"internal":{"total_bytes":100,"used_bytes":5}}`)); err != nil || d.USB != nil {
		t.Errorf("disk info without USB = %+v, %v", d, err)
	}

	h, err := decodeHistory([]byte(`{"history_task_list":[{"task_id":"x","task_name":"a.gcode","begin_time":1,"end_time":2,
		"task_status":1,"time_lapse_video_status":2,"time_lapse_video_url":"video/a.mp4","time_lapse_video_size":3,
		"time_lapse_video_duration":4}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (&domain.History{Tasks: []domain.HistoryTask{{TaskID: "x", TaskName: "a.gcode", BeginTime: 1, EndTime: 2,
		TaskStatus: 1, TimeLapseVideoStatus: 2, TimeLapseVideoURL: "video/a.mp4", TimeLapseVideoSize: 3,
		TimeLapseVideoDuration: 4}}}); !reflect.DeepEqual(h, want) {
		t.Errorf("history = %+v", h)
	}
}
