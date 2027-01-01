package printer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestConnectHandshake(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)

	if !strings.HasPrefix(c.ClientID(), "1_PC_") || len(c.ClientID()) != len("1_PC_")+10 {
		t.Errorf("client id %q, want 1_PC_ + 10 digits", c.ClientID())
	}
	connects, registers := fp.Connects(), fp.Registers()
	if len(connects) != 1 {
		t.Fatalf("connects = %d", len(connects))
	}
	cn := connects[0]
	if cn.ClientID != c.ClientID() || cn.Username != "elegoo" || cn.Password != fakeCode ||
		!cn.Clean || cn.Keepalive != 60 || cn.ProtocolVersion != 4 {
		t.Errorf("CONNECT = %+v", cn)
	}
	if len(registers) != 1 {
		t.Fatalf("registers = %d", len(registers))
	}
	want := map[string]string{"client_id": c.ClientID(), "request_id": c.ClientID() + "_req"}
	if got := registers[0]; got["client_id"] != want["client_id"] || got["request_id"] != want["request_id"] || len(got) != 2 {
		t.Errorf("register = %v, want %v", got, want)
	}
}

func TestSubscriptionsAreOwnTopicsOnly(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)
	got, ok := fp.Subscriptions(c.ClientID())
	if !ok {
		t.Fatal("client not on broker")
	}
	want := map[string]byte{
		"elegoo/" + fakeSN + "/" + c.ClientID() + "/api_response":          1,
		"elegoo/" + fakeSN + "/api_status":                                 1,
		"elegoo/" + fakeSN + "/" + c.ClientID() + "_req/register_response": 1,
	}
	if len(got) != len(want) {
		t.Fatalf("subscriptions = %v, want %v", got, want)
	}
	for k, q := range want {
		if got[k] != q {
			t.Errorf("subscription %s qos %d, want %d (all: %v)", k, got[k], q, got)
		}
	}
}

func TestRegistrationResults(t *testing.T) {
	for _, tc := range []struct {
		reply string
		want  error
	}{
		{"ok", nil},
		{"already registered", nil},
		{"too many clients", domain.ErrTooManyClients},
		{"something else", nil}, // checked below as RegistrationError
	} {
		t.Run(tc.reply, func(t *testing.T) {
			fp := newFakePrinter(t)
			fp.SetRegisterReply(tc.reply)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c, err := Dial(ctx, fakeOptions(fp))
			if c != nil {
				defer func() { _ = c.Close() }()
			}
			switch tc.reply {
			case "ok", "already registered":
				if err != nil {
					t.Fatalf("Dial: %v", err)
				}
			case "too many clients":
				if !errors.Is(err, domain.ErrTooManyClients) {
					t.Fatalf("err = %v, want ErrTooManyClients", err)
				}
				// We must have left the broker, not lingered.
				eventually(t, "disconnect", func() bool {
					return fp.Gone(fp.Connects()[0].ClientID)
				})
			default:
				var re *RegistrationError
				if !errors.As(err, &re) || re.Reason != tc.reply || errors.Is(err, domain.ErrTooManyClients) {
					t.Fatalf("err = %v", err)
				}
			}
		})
	}
}

func TestRegistrationTimeout(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetRegisterReply("")
	o := fakeOptions(fp)
	o.RegistrationTimeout = 100 * time.Millisecond
	_, err := Dial(context.Background(), o)
	if !errors.Is(err, domain.ErrRegistrationTimeout) {
		t.Fatalf("err = %v", err)
	}
}

func TestBadAccessCode(t *testing.T) {
	fp := newFakePrinter(t)
	o := fakeOptions(fp)
	o.AccessCode = "wrong!"
	_, err := Dial(context.Background(), o)
	if !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
}

func TestRequestEnvelope(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)
	if err := c.PausePrint(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, ok := fp.LastRequest(int(MethodPausePrint))
	if !ok {
		t.Fatal("no request")
	}
	if r.ClientID != c.ClientID() {
		t.Errorf("published on %s's topic", r.ClientID)
	}
	if r.ID < firstRequestID {
		t.Errorf("id %d, want >= %d", r.ID, firstRequestID)
	}
	jsonEqual(t, r.Raw, `{"id":`+itoa(int(r.ID))+`,"method":1021,"params":{}}`)
}

// The verified working payload from the real printer (2026-11-06).
func TestStartPrintPayload(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)
	err := c.StartPrint(context.Background(), domain.StartPrintParams{
		Filename: "part.gcode",
		Config: domain.PrintConfig{
			DelayVideo:  true,
			PrintLayout: domain.PlateTextured,
			SlotMap:     []domain.SlotMapItem{{T: 0, CanvasID: 0, TrayID: 0}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := fp.LastRequest(int(MethodStartPrint))
	jsonEqual(t, r.Params, `{"filename":"part.gcode","storage_media":"local","config":{"delay_video":true,"printer_check":false,"bedlevel_force":false,"print_layout":"A","slot_map":[{"t":0,"canvas_id":0,"tray_id":0}]}}`)

	// No slot map: a single-material start, without slot_map; u-disk paths
	// get a leading "/".
	if err := c.StartPrint(context.Background(), domain.StartPrintParams{Filename: "x.gcode", Storage: domain.StorageUDisk,
		Config: domain.PrintConfig{PrintLayout: domain.PlateSmooth, PrinterCheck: true, BedLevelForce: true}}); err != nil {
		t.Fatal(err)
	}
	r, _ = fp.LastRequest(int(MethodStartPrint))
	jsonEqual(t, r.Params, `{"filename":"/x.gcode","storage_media":"u-disk","config":{"delay_video":false,"printer_check":true,"bedlevel_force":true,"print_layout":"B"}}`)

	// Nothing forced: bedlevel_force is left out too, as the printer's web
	// UI sends a start without a Canvas.
	if err := c.StartPrint(context.Background(), domain.StartPrintParams{Filename: "y.gcode",
		Config: domain.PrintConfig{DelayVideo: true}}); err != nil {
		t.Fatal(err)
	}
	r, _ = fp.LastRequest(int(MethodStartPrint))
	jsonEqual(t, r.Params, `{"filename":"y.gcode","storage_media":"local","config":{"delay_video":true,"printer_check":false,"print_layout":"A"}}`)
}

func ptr[T any](v T) *T { return &v }

// Each write command's method number and params, checked against Elegoo's
// sources (see PROTOCOL.md).
func TestWriteCommandPayloads(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)
	ctx := context.Background()
	cases := []struct {
		name   string
		call   func() error
		method Method
		params string
	}{
		{"resume", func() error { return c.ResumePrint(ctx) }, 1023, `{}`},
		{"stop", func() error { return c.StopPrint(ctx) }, 1022, `{}`},
		{"estop", func() error { return c.EmergencyStop(ctx) }, 1007, `{}`},
		{"nozzle", func() error { return c.SetTemperature(ctx, domain.TemperatureParams{Extruder: ptr(215.0)}) }, 1028, `{"extruder":215}`},
		{"bed", func() error { return c.SetTemperature(ctx, domain.TemperatureParams{HeaterBed: ptr(60.0)}) }, 1028, `{"heater_bed":60}`},
		{"fans", func() error { return c.SetFans(ctx, domain.FanParams{Fan: ptr(100), BoxFan: ptr(30), AuxFan: ptr(0)}) }, 1030, `{"fan":100,"box_fan":30,"aux_fan":0}`},
		{"fan one", func() error { return c.SetFans(ctx, domain.FanParams{AuxFan: ptr(50)}) }, 1030, `{"aux_fan":50}`},
		{"light on", func() error { return c.SetLight(ctx, true) }, 1029, `{"power":1}`},
		{"light off", func() error { return c.SetLight(ctx, false) }, 1029, `{"power":0}`},
		{"speed", func() error { return c.SetSpeedMode(ctx, domain.SpeedSport) }, 1031, `{"mode":2}`},
		{"home", func() error { return c.HomeAxes(ctx, "XYZ") }, 1026, `{"homed_axes":"xyz"}`},
		{"move", func() error { return c.MoveAxis(ctx, "Z", -1.5) }, 1027, `{"axes":"z","distance":-1.5}`},
		{"refill", func() error { return c.SetAutoRefill(ctx, true) }, 2004, `{"auto_refill":true}`},
		{"load", func() error { return c.LoadFilament(ctx, 0, 2) }, 2001, `{"canvas_id":0,"tray_id":2}`},
		{"unload", func() error { return c.UnloadFilament(ctx, 0, 1) }, 2002, `{"canvas_id":0,"tray_id":1}`},
		{"filament info", func() error {
			return c.SetFilamentInfo(ctx, FilamentInfo{TrayID: 1, Brand: "ELEGOO", FilamentType: "PLA", FilamentName: "PLA+",
				FilamentCode: "0x0001", FilamentColor: "#FFFFFF", FilamentMinTemp: 190, FilamentMaxTemp: 230})
		}, 2003, `{"canvas_id":0,"tray_id":1,"brand":"ELEGOO","filament_type":"PLA","filament_name":"PLA+","filament_code":"0x0001","filament_color":"#FFFFFF","filament_min_temp":190,"filament_max_temp":230}`},
		{"feed", func() error { return c.Feed(ctx) }, 1024, `{}`},
		{"retreat", func() error { return c.Retreat(ctx) }, 1025, `{}`},
		{"level", func() error { return c.AutoLevel(ctx) }, 1032, `{}`},
		{"vibration", func() error { return c.VibrationOptimize(ctx) }, 1033, `{}`},
		{"pid", func() error { return c.PIDDetect(ctx) }, 1034, `{}`},
		{"self check", func() error {
			return c.SelfCheck(ctx, SelfCheckParams{RingingOptimize: true, PIDCheck: true, AutoBedLeveling: true})
		}, 1035, `{"ringing_optimize":true,"pid_check":true,"auto_bed_leveling":true}`},
		{"rename", func() error { return c.SetPrinterName(ctx, "CC2") }, 1043, `{"hostname":"CC2"}`},
		{"delete files", func() error { return c.DeleteFiles(ctx, "", []string{"a.gcode", "b.gcode"}) }, 1047, `{"storage_media":"local","file_path":["a.gcode","b.gcode"]}`},
		{"delete history", func() error { return c.DeleteHistory(ctx, []string{"87ebec17"}) }, 1038, `{"list":["87ebec17"]}`},
		{"printer download", func() error { return c.RequestPrinterDownload(ctx, "f.gcode", "http://h/f", "abc", "t1") }, 1057, `{"filename":"f.gcode","url":"http://h/f","md5":"abc","taskID":"t1"}`},
		{"cancel download", func() error { return c.CancelPrinterDownload(ctx, "t1") }, 1058, `{"taskID":"t1"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); err != nil {
				t.Fatal(err)
			}
			r, ok := fp.LastRequest(int(tc.method))
			if !ok {
				t.Fatalf("no request with method %d", tc.method)
			}
			jsonEqual(t, r.Params, tc.params)
		})
	}
}

func TestValidation(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)
	ctx := context.Background()
	for name, err := range map[string]error{
		"no temp":   c.SetTemperature(ctx, domain.TemperatureParams{}),
		"hot":       c.SetTemperature(ctx, domain.TemperatureParams{Extruder: ptr(400.0)}),
		"no fan":    c.SetFans(ctx, domain.FanParams{}),
		"fan 101":   c.SetFans(ctx, domain.FanParams{Fan: ptr(101)}),
		"speed":     c.SetSpeedMode(ctx, 7),
		"no file":   c.StartPrint(ctx, domain.StartPrintParams{}),
		"no delete": c.DeleteFiles(ctx, domain.StorageLocal, nil),
	} {
		if err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	n := len(fp.Requests()) - len(fp.RequestsFor(int(MethodGetBasicInfo))) // minus the initial status poll
	if n != 0 {
		t.Errorf("invalid calls reached the printer: %d requests", n)
	}
}

func TestReadCommands(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetResponder(func(mi int, params json.RawMessage) map[string]any {
		m := Method(mi)
		var r map[string]any
		switch m {
		case MethodGetCanvasInfo:
			_ = json.Unmarshal([]byte(`{"canvas_info":{"active_canvas_id":0,"active_tray_id":1,"auto_refill":true,"canvas_list":[{"canvas_id":0,"connected":1,"tray_list":[{"tray_id":0,"filament_type":"PLA","filament_color":"#000000","status":1},{"tray_id":1,"filament_type":"PETG","status":2}]}]}}`), &r)
		case MethodGetFileList:
			_ = json.Unmarshal([]byte(`{"file_list":[{"filename":"a.gcode","size":10,"layer":150,"type":"file","color_map":[{"color":"#F2754E","name":"PLA","t":0}]}],"offset":0,"total":1}`), &r)
		case MethodGetCapacity:
			_ = json.Unmarshal([]byte(`{"internal":{"total_bytes":100,"used_bytes":5},"usb":{"total_bytes":200,"used_bytes":7}}`), &r)
		case MethodGetHistoryTask:
			_ = json.Unmarshal([]byte(`{"history_task_list":[{"task_id":"x","task_name":"a.gcode","task_status":1,"begin_time":1,"end_time":2}]}`), &r)
		case MethodGetLivingVideoURL:
			r = map[string]any{"url": "http://h:8080/?action=stream"}
		case MethodGetSystemInfo:
			_ = json.Unmarshal([]byte(`{"machine_model":"Centauri Carbon 2","sn":"`+fakeSN+`","hostname":"replicator","software_version":{"ota_version":"02.01.01.07"}}`), &r)
		case MethodGetFileThumbnail:
			r = map[string]any{"thumbnail": "iVBOR"}
		case MethodGetFileDetail:
			r = map[string]any{"filename": "a.gcode", "layer": 150, "print_time": 1794}
		}
		return r
	})
	c := dialFake(t, fp, nil)
	ctx := context.Background()

	cv, err := c.CanvasStatus(ctx)
	if err != nil || cv.ActiveTrayID != 1 || !cv.AutoRefill || len(cv.CanvasList[0].TrayList) != 2 ||
		cv.CanvasList[0].TrayList[1].SpoolNumber() != 2 {
		t.Errorf("canvas = %+v, %v", cv, err)
	}
	fl, err := c.ListFiles(ctx, domain.FileListParams{})
	if err != nil || fl.Total != 1 || fl.Files[0].Layer != 150 || fl.Files[0].ColorMap[0].Name != "PLA" {
		t.Errorf("files = %+v, %v", fl, err)
	}
	r, _ := fp.LastRequest(int(MethodGetFileList))
	jsonEqual(t, r.Params, `{"storage_media":"local","offset":0,"limit":50}`)
	if _, err := c.ListFiles(ctx, domain.FileListParams{Storage: domain.StorageUDisk, Dir: "/", Offset: 20, Limit: 10}); err != nil {
		t.Fatal(err)
	}
	r, _ = fp.LastRequest(int(MethodGetFileList))
	jsonEqual(t, r.Params, `{"storage_media":"u-disk","dir":"/","offset":20,"limit":10}`)

	di, err := c.DiskInfo(ctx)
	if err != nil || di.Internal.TotalBytes != 100 || di.USB == nil || di.USB.UsedBytes != 7 {
		t.Errorf("disk = %+v, %v", di, err)
	}
	h, err := c.History(ctx)
	if err != nil || len(h.Tasks) != 1 || h.Tasks[0].TaskID != "x" {
		t.Errorf("history = %+v, %v", h, err)
	}
	if u, err := c.LiveVideoURL(ctx); err != nil || u != "http://h:8080/?action=stream" {
		t.Errorf("video url = %q, %v", u, err)
	}
	a, err := c.Attributes(ctx)
	if err != nil || a.SoftwareVersion.OTAVersion != "02.01.01.07" || a.SerialNumber != fakeSN {
		t.Errorf("attributes = %+v, %v", a, err)
	}
	if th, err := c.FileThumbnail(ctx, "", "a.gcode"); err != nil || th != "iVBOR" {
		t.Errorf("thumbnail = %q, %v", th, err)
	}
	r, _ = fp.LastRequest(int(MethodGetFileThumbnail))
	jsonEqual(t, r.Params, `{"storage_media":"local","file_name":"a.gcode"}`)
	if fd, err := c.FileDetail(ctx, "", "a.gcode", ""); err != nil || fd.Layer != 150 {
		t.Errorf("detail = %+v, %v", fd, err)
	}
	r, _ = fp.LastRequest(int(MethodGetFileDetail))
	jsonEqual(t, r.Params, `{"storage_media":"local","filename":"a.gcode"}`)
}

func TestPrinterErrorCode(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetResponder(func(mi int, _ json.RawMessage) map[string]any {
		m := Method(mi)
		if m == MethodStartPrint {
			return map[string]any{"error_code": 1026}
		}
		return nil
	})
	c := dialFake(t, fp, nil)
	err := c.StartPrint(context.Background(), domain.StartPrintParams{Filename: "a.gcode"})
	var pe *PrinterError
	if !errors.As(err, &pe) || pe.Code != CodeBedMeshDataMissing || pe.Method != MethodStartPrint {
		t.Fatalf("err = %v", err)
	}
	if !IsCode(err, CodeBedMeshDataMissing) || !strings.Contains(err.Error(), "bed mesh") {
		t.Errorf("err = %v", err)
	}
}

func TestRequestTimeout(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetResponder(func(mi int, _ json.RawMessage) map[string]any {
		m := Method(mi)
		if m == MethodGetCapacity {
			return map[string]any{"_noreply": true}
		}
		return nil
	})
	c := dialFake(t, fp, nil)
	eventually(t, "initial status", func() bool { return c.LatestStatus(context.Background()) != nil })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.DiskInfo(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	c.mu.Lock()
	n := len(c.pending)
	c.mu.Unlock()
	if n != 0 {
		t.Errorf("%d pending requests leaked", n)
	}
}

const fullStatus = `{"machine_status":{"status":2,"sub_status":2075,"progress":10,"exception_status":[]},
"print_status":{"filename":"a.gcode","current_layer":3,"state":"printing"},
"extruder":{"temperature":219,"target":220},"heater_bed":{"temperature":60,"target":60},
"fans":{"fan":{"speed":255.0},"box_fan":{"speed":25.5}},"led":{"status":1},
"gcode_move":{"x":1,"y":2,"z":0.4,"extruder":0.5,"speed_mode":1},"tool_head":{"homed_axes":"xyz"},
"external_device":{"camera":true,"type":"0303","u_disk":false},
"exception":{"exception_code":{"803":{"time":1}}}}`

func TestStatusPushMerge(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetResponder(func(mi int, _ json.RawMessage) map[string]any {
		m := Method(mi)
		if m == MethodGetBasicInfo {
			var r map[string]any
			_ = json.Unmarshal([]byte(fullStatus), &r)
			return r
		}
		return nil
	})
	var mu sync.Mutex
	var last *domain.Status
	c := dialFake(t, fp, func(o *Options) {
		o.OnStatus = func(s *domain.Status) { mu.Lock(); last = s; mu.Unlock() }
	})
	eventually(t, "initial status", func() bool { return c.LatestStatus(context.Background()) != nil })

	st := c.LatestStatus(context.Background())
	if st.MachineStatus.Status != domain.StatePrinting || st.Fans["box_fan"].Percent() != 10 || st.GCodeMove.Extruder != 0.5 ||
		!st.ExternalDevice.CanvasConnected() || st.ToolHead.HomedAxes != "xyz" {
		t.Errorf("status = %+v", st)
	}

	fp.Push(1, `{"machine_status":{"progress":11},"extruder":{"temperature":221},"exception":{"exception_code":{}}}`)
	eventually(t, "merged push", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return last != nil && last.MachineStatus.Progress == 11
	})
	mu.Lock()
	s := last
	mu.Unlock()
	if s.MachineStatus.SubStatus != 2075 || s.Extruder.Temperature != 221 || s.Extruder.Target != 220 ||
		s.PrintStatus.Filename != "a.gcode" {
		t.Errorf("merge lost fields: %+v", s)
	}
	if s.Exception == nil || len(s.Exception.ExceptionCode) != 0 {
		t.Errorf("exception_code not replaced: %+v", s.Exception)
	}
}

func TestStatusSequenceRefresh(t *testing.T) {
	fp := newFakePrinter(t)
	var full atomic.Int32
	fp.SetResponder(func(mi int, _ json.RawMessage) map[string]any {
		m := Method(mi)
		if m == MethodGetBasicInfo {
			full.Add(1)
			var r map[string]any
			_ = json.Unmarshal([]byte(fullStatus), &r)
			return r
		}
		return nil
	})
	c := dialFake(t, fp, nil)
	eventually(t, "initial status", func() bool { return c.LatestStatus(context.Background()) != nil })
	before := full.Load()
	for _, id := range []int64{10, 20, 30, 40, 50, 60} { // first sets the base, then 5 gaps
		fp.Push(id, `{"machine_status":{"progress":12}}`)
	}
	eventually(t, "full refresh after 5 out-of-sequence pushes", func() bool { return full.Load() > before })
}

func TestStatusMergeUnit(t *testing.T) {
	dst := map[string]any{"a": map[string]any{"x": 1.0, "y": 2.0}, "list": []any{1.0}, "exception_code": map[string]any{"1": 1.0}}
	mergeStatus(dst, map[string]any{"a": map[string]any{"y": 3.0}, "list": []any{}, "exception_code": map[string]any{"2": 2.0}, "new": "v"})
	b, _ := json.Marshal(dst)
	jsonEqual(t, b, `{"a":{"x":1,"y":3},"list":[],"exception_code":{"2":2},"new":"v"}`)
}

func TestHeartbeatPong(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, func(o *Options) {
		o.HeartbeatInterval = 30 * time.Millisecond
		o.HeartbeatTimeout = 300 * time.Millisecond
	})
	start := currentConn(c).lastPong.Load()
	eventually(t, "PONG", func() bool { return currentConn(c) != nil && currentConn(c).lastPong.Load() > start })
	time.Sleep(500 * time.Millisecond) // past the timeout: PONGs keep us up
	if len(fp.Registers()) != 1 {
		t.Error("reconnected despite PONGs")
	}
	if fp.Pings() < 5 {
		t.Error("too few PINGs")
	}
}

func TestHeartbeatTimeoutReconnects(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetNoPong(true)
	var downs atomic.Int32
	c := dialFake(t, fp, func(o *Options) {
		o.HeartbeatInterval = 30 * time.Millisecond
		o.HeartbeatTimeout = 150 * time.Millisecond
		o.OnConnectionChange = func(up bool, _ error) {
			if !up {
				downs.Add(1)
			}
		}
	})
	eventually(t, "re-registration after heartbeat loss", func() bool {
		return len(fp.Registers()) >= 2
	})
	if downs.Load() == 0 {
		t.Error("no down notification")
	}
	fp.SetNoPong(false)
	eventually(t, "reconnected", func() bool { return c.Connected(context.Background()) })
}

func TestReconnectAfterDrop(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)
	fp.Kick(c.ClientID())
	eventually(t, "re-registration", func() bool { return len(fp.Registers()) == 2 })
	eventually(t, "connected", func() bool { return c.Connected(context.Background()) })
	connects := fp.Connects()
	ids := []string{connects[0].ClientID, connects[1].ClientID}
	if ids[0] != ids[1] {
		t.Errorf("client id changed across reconnect: %v", ids)
	}
	if err := c.PausePrint(context.Background()); err != nil {
		t.Fatalf("request after reconnect: %v", err)
	}
}

func TestRequestFailsWhileDown(t *testing.T) {
	fp := newFakePrinter(t)
	c := dialFake(t, fp, func(o *Options) { o.DisableReconnect = true })
	fp.Kick(c.ClientID())
	eventually(t, "down", func() bool { return !c.Connected(context.Background()) })
	if err := c.PausePrint(context.Background()); !errors.Is(err, domain.ErrNotConnected) {
		t.Fatalf("err = %v", err)
	}
	_ = c.Close()
	if err := c.PausePrint(context.Background()); !errors.Is(err, domain.ErrClosed) {
		t.Fatalf("err after close = %v", err)
	}
}

func TestNewClientID(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := NewClientID()
		if !strings.HasPrefix(id, "1_PC_") || len(id) != 15 {
			t.Fatalf("bad id %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}
