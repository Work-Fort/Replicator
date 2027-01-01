//go:build linux

package e2e_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The Canvas of these tests: Spool 1 red PLA, Spools 2 and 3 the same black
// PETG, Spool 4 empty. canvasOn2 has Spool 2 in the toolhead.
const (
	canvasOn2 = `{"active_canvas_id":0,"active_tray_id":1,"auto_refill":false,"canvas_list":[{"canvas_id":0,"connected":1,"tray_list":[
{"tray_id":0,"brand":"ELEGOO","filament_type":"PLA","filament_name":"PLA+","filament_color":"#FF0000","status":1},
{"tray_id":1,"brand":"ELEGOO","filament_type":"PETG","filament_name":"Rapid PETG","filament_color":"#000000","status":2},
{"tray_id":2,"brand":"ELEGOO","filament_type":"PETG","filament_name":"Rapid PETG","filament_color":"#000000","status":1},
{"tray_id":3,"status":0}]}]}`

	// bracket.gcode weighs 200 g, all of one filament.
	detail200g = `{"filename":"bracket.gcode","layer":50,"total_filament_used":200,"color_map":[{"t":0,"color":"#000000","name":"PETG"}]}`
)

// spoolStatus is the printer's full status: state and sub-status, the
// progress of bracket.gcode (job-1) if a print is on, the exceptions it
// lists and its Canvas.
func spoolStatus(state, sub, progress int, codes, canvas string) string {
	ps := `{"filename":"","uuid":"","current_layer":0}`
	if state == 2 {
		ps = `{"filename":"bracket.gcode","uuid":"job-1","current_layer":2,"state":"printing"}`
	}
	return fmt.Sprintf(`{"machine_status":{"status":%d,"sub_status":%d,"progress":%d,"exception_status":[%s]},
"print_status":%s,"canvas_info":%s,
"extruder":{"temperature":240,"target":240},"heater_bed":{"temperature":80,"target":80},
"led":{"status":1},"gcode_move":{"speed_mode":1},"tool_head":{"homed_axes":"xyz"},
"external_device":{"u_disk":false,"camera":true,"type":"1"}}`, state, sub, progress, codes, ps, canvas)
}

// apiSpools is GET /v1/spools.
type apiSpools struct {
	Spools []struct {
		Spool      int     `json:"spool"`
		State      string  `json:"state"`
		Active     bool    `json:"active"`
		Material   string  `json:"material"`
		CapacityG  float64 `json:"capacity_g"`
		UsedG      float64 `json:"used_g"`
		RemainingG float64 `json:"remaining_g"`
		EstimatedG float64 `json:"estimated_g"`
		Basis      string  `json:"basis"`
		Finished   bool    `json:"finished"`
	} `json:"spools"`
	ActiveSpool int `json:"active_spool"`
	Print       *struct {
		File     string  `json:"file"`
		Tracked  bool    `json:"tracked"`
		Progress float64 `json:"progress"`
	} `json:"print"`
	JamFallback struct {
		Enabled   bool   `json:"enabled"`
		Armed     bool   `json:"armed"`
		FromSpool int    `json:"from_spool"`
		ToSpool   int    `json:"to_spool"`
		Backups   []int  `json:"backups"`
		Reason    string `json:"reason"`
		Last      *struct {
			State     string `json:"state"`
			Reason    string `json:"reason"`
			FromSpool int    `json:"from_spool"`
			ToSpool   int    `json:"to_spool"`
		} `json:"last"`
	} `json:"jam_fallback"`
}

func (d *daemon) spools() apiSpools {
	d.t.Helper()
	var out apiSpools
	d.getJSON("/v1/spools", &out)
	return out
}

// awaitSpools polls the tallies until cond holds.
func (d *daemon) awaitSpools(what string, cond func(apiSpools) bool) apiSpools {
	d.t.Helper()
	var got apiSpools
	eventually(d.t, what, func() bool {
		got = d.spools()
		return cond(got)
	})
	return got
}

// TestSpoolUsageAPI: the tallies are set and read over REST and the CLI
// alike, the settings come from the configuration, and a set tally is
// the daemon's own record: nothing of it goes to the printer.
func TestSpoolUsageAPI(t *testing.T) {
	t.Parallel()
	fp := newPrinter(t, spoolStatus(1, 0, 0, "", canvasOn2))
	fp.setCanvas(canvasOn2)
	sb := newSandbox(t).usePrinter(fp).set("REPLICATOR_SPOOL_CAPACITY_3", "750").
		writeConfig("spool:\n  capacity:\n    default: 2000\njam:\n  fallback:\n    margin: 5\n")
	d := startDaemon(t, sb)
	d.awaitConnected()
	got := d.awaitSpools("the Canvas to be known", func(s apiSpools) bool { return len(s.Spools) == 4 && s.Spools[1].State == "loaded" })
	if got.Spools[0].CapacityG != 2000 || got.Spools[2].CapacityG != 750 || got.JamFallback.Enabled || got.JamFallback.Reason == "" {
		t.Errorf("the configured capacities and the automation: %+v", got)
	}

	// REST.
	resp := d.send(http.MethodPut, "/v1/spools/2", []byte(`{"used_g":640,"capacity_g":1000}`))
	if resp.status != http.StatusOK || !strings.Contains(resp.body, `"used_g":640`) || !strings.Contains(resp.body, `"basis":"set"`) {
		t.Errorf("PUT /v1/spools/2: %d %s", resp.status, resp.body)
	}
	for body, status := range map[string]int{`{}`: 422, `{"used_g":-1}`: 422} {
		if resp := d.send(http.MethodPut, "/v1/spools/2", []byte(body)); resp.status != status {
			t.Errorf("PUT /v1/spools/2 %s: %d, want %d: %s", body, resp.status, status, resp.body)
		}
	}
	if resp := d.send(http.MethodPut, "/v1/spools/7", []byte(`{"reset":true}`)); resp.status != 422 {
		t.Errorf("PUT /v1/spools/7: %d, want 422", resp.status)
	}

	// The CLI.
	r := sb.run("spools", "--url", d.url)
	r.wantExit(t, 0)
	if !strings.Contains(r.stdout, "spool 2       640 of 1000 g used, 360 g left (set), PETG #000000, loaded, active\n") || !strings.Contains(r.stdout, "jam fallback  off\n") {
		t.Errorf("replicator spools:\n%s", r.stdout)
	}
	r = sb.run("spools", "set", "3", "--used", "100", "--url", d.url)
	r.wantExit(t, 0)
	r.wantStdout(t, "spool 3       100 of 750 g used, 650 g left (set), PETG #000000, ready")
	r = sb.run("spools", "set", "2", "--url", d.url)
	r.wantExit(t, 2)

	// A new spool in a slot starts its tally over: Spool 2 is taken out and
	// another put in.
	emptied := strings.Replace(canvasOn2, `{"tray_id":1,"brand":"ELEGOO","filament_type":"PETG","filament_name":"Rapid PETG","filament_color":"#000000","status":2}`, `{"tray_id":1,"status":0}`, 1)
	emptied = strings.Replace(emptied, `"active_tray_id":1`, `"active_tray_id":-1`, 1)
	fp.setCanvas(emptied)
	fp.pushUntil("Spool 2 to show empty", `{"canvas_info":`+emptied+`}`, func() bool { return d.spools().Spools[1].State == "empty" })
	if s := d.spools().Spools[1]; s.UsedG != 640 {
		t.Errorf("the emptied Spool 2 lost its tally: %+v", s)
	}
	refilled := strings.Replace(canvasOn2, `"active_tray_id":1`, `"active_tray_id":-1`, 1)
	refilled = strings.Replace(refilled, `"filament_color":"#000000","status":2}`, `"filament_color":"#000000","status":1}`, 1)
	fp.setCanvas(refilled)
	fp.push(`{"canvas_info":` + refilled + `}`)
	d.awaitSpools("the new spool's tally", func(s apiSpools) bool { return s.Spools[1].State == "ready" && s.Spools[1].UsedG == 0 })

	fp.wantOnlyReads()
}

// midPrintStatus is the full status of a printer in the middle of
// bracket.gcode (job-1), at 59 %, as the printer gives it while nothing
// about the Canvas changes: without the Canvas.
func midPrintStatus(sub, progress int, codes string) string {
	return fmt.Sprintf(`{"machine_status":{"status":2,"sub_status":%d,"progress":%d,"exception_status":[%s]},
"print_status":{"filename":"bracket.gcode","uuid":"job-1","current_layer":30,"state":"printing"},
"extruder":{"temperature":240,"target":240},"heater_bed":{"temperature":80,"target":80},
"led":{"status":1},"gcode_move":{"speed_mode":1},"tool_head":{"homed_axes":"xyz"},
"external_device":{"u_disk":false,"camera":true,"type":"1"}}`, sub, progress, codes)
}

// TestSpoolsDaemonStartedMidPrint: the daemon is started while a print
// runs, and the printer then sends nothing: no push, no change of state.
// The first status and the Canvas read with it are all the daemon has, and
// all it needs: every slot is listed with what the Canvas says of it, the
// print's use so far is on the active spool.
func TestSpoolsDaemonStartedMidPrint(t *testing.T) {
	t.Parallel()
	// Spools 1 and 4 hold red PLA, Spool 2 is empty, Spool 3 is printing.
	const canvas = `{"active_canvas_id":0,"active_tray_id":2,"auto_refill":false,"canvas_list":[{"canvas_id":0,"connected":1,"tray_list":[
{"tray_id":0,"brand":"ELEGOO","filament_type":"PLA","filament_name":"PLA+","filament_color":"#FF0000","status":1},
{"tray_id":1,"status":0},
{"tray_id":2,"brand":"ELEGOO","filament_type":"PETG","filament_name":"Rapid PETG","filament_color":"#000000","status":2},
{"tray_id":3,"brand":"ELEGOO","filament_type":"PLA","filament_name":"PLA+","filament_color":"#FF0000","status":1}]}]}`
	fp := newPrinter(t, midPrintStatus(2075, 59, ""))
	fp.setCanvas(canvas)
	fp.setDetail(detail200g)
	sb := newSandbox(t).usePrinter(fp).set("REPLICATOR_JAM_FALLBACK_ENABLE", "true")
	d := startDaemon(t, sb)
	d.awaitConnected()

	got := d.awaitSpools("the print to be accounted", func(s apiSpools) bool { return s.Print != nil && s.Print.Tracked })
	if len(got.Spools) != 4 || got.ActiveSpool != 3 {
		t.Fatalf("%d spools, active Spool %d; want 4 and 3: %+v", len(got.Spools), got.ActiveSpool, got)
	}
	for i, want := range []struct{ state, material string }{{"ready", "PLA"}, {"empty", ""}, {"loaded", "PETG"}, {"ready", "PLA"}} {
		if s := got.Spools[i]; s.Spool != i+1 || s.State != want.state || s.Material != want.material || s.Active != (i == 2) {
			t.Errorf("Spool %d: %+v, want %s %q", i+1, s, want.state, want.material)
		}
	}
	// 59 % of 200 g, all of it through the active spool.
	if s := got.Spools[2]; s.UsedG != 118 || s.Basis != "estimated" {
		t.Errorf("Spool 3: %+v, want 118 g used, estimated", s)
	}
	c := got.JamFallback
	if c.Enabled || c.Armed || c.FromSpool != 3 || c.ToSpool != 0 || c.Backups == nil || len(c.Backups) != 0 || c.Reason == "" {
		t.Errorf("the jam fallback: %+v, want off, for Spool 3, without a backup", c)
	}

	r := sb.run("spools", "--url", d.url)
	r.wantExit(t, 0)
	r.wantStdout(t,
		"spool 1       0 of 1000 g used, 1000 g left (none), PLA #FF0000, ready",
		"spool 2       0 of 1000 g used, 1000 g left (none), empty",
		"spool 3       118 of 1000 g used, 882 g left (estimated), PETG #000000, loaded, active",
		"spool 4       0 of 1000 g used, 1000 g left (none), PLA #FF0000, ready",
		"print         bracket.gcode, 59 % accounted, about 82 of 200 g still needed",
		"jam fallback  off")

	d.stopClean()
	if n := fp.pushCount(); n != 0 {
		t.Errorf("the test pushed %d statuses, want none: the first status must do", n)
	}
	fp.wantOnlyReads()
}
