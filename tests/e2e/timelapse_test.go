package e2e_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Timelapse export: `replicator timelapse list` and `replicator timelapse get` on a client,
// the daemon streaming the videos the printer has built from its /download.
// Building one is a command to the printer (method 1051), and is denied. The client has neither the printer's address nor its
// access code.

const (
	methodHistory   = 1036
	methodTimelapse = 1051
)

// historyTask is one entry of the fake printer's history.
type historyTask struct {
	TaskID    string `json:"task_id"`
	TaskName  string `json:"task_name"`
	Begin     int64  `json:"begin_time"`
	End       int64  `json:"end_time"`
	Status    int    `json:"task_status"`
	TLStatus  int    `json:"time_lapse_video_status"`
	TLURL     string `json:"time_lapse_video_url"`
	TLSize    int64  `json:"time_lapse_video_size"`
	TLSeconds int64  `json:"time_lapse_video_duration"`
}

// timelapsePrinter is a fake printer with a history and the videos it has
// built.
type timelapsePrinter struct {
	fp *fakePrinter
	up *printerHTTP
}

// The fake prints, at fixed times (UTC): one with frames only, one with its
// video built, one without a timelapse and one whose video failed before.
func newTimelapsePrinter(t *testing.T, status string) (*timelapsePrinter, *printerHTTP) {
	t.Helper()
	tp := &timelapsePrinter{fp: newPrinter(t, status), up: newPrinterHTTP(t)}
	b, err := json.Marshal(map[string]any{"history_task_list": []historyTask{
		{"t-shelf", "shelf-a-silver-solid.gcode", 1795538650, 1795546920, 1, 1, "picture/shelf-a-silver-solid.gcode20261124164410", 0, 0},
		{"t-bracket", "bracket.gcode", 1795424700, 1795433400, 1, 2, "video/bracket.mp4", 5, 12},
		{"t-plain", "plain.gcode", 1795334400, 1795338000, 1, 0, "", 0, 0},
		{"t-broken", "broken.gcode", 1795245300, 1795248900, 1, 3, "picture/broken.gcode20261121071500", 0, 0},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var history map[string]any
	if err := json.Unmarshal(b, &history); err != nil {
		t.Fatal(err)
	}
	tp.up.videos["video/bracket.mp4"] = []byte("BRACKET-VIDEO")
	tp.fp.answer(methodHistory, func(json.RawMessage) map[string]any { return history })
	return tp, tp.up
}

func (tp *timelapsePrinter) downloads() []string {
	tp.up.mu.Lock()
	defer tp.up.mu.Unlock()
	return slices.Clone(tp.up.downloads)
}

// timelapseClient is a client machine in UTC with an empty directory to
// save videos in.
func timelapseClient(t *testing.T) (*sandbox, string) {
	t.Helper()
	sb := newSandbox(t).set("TZ", "UTC")
	dir := filepath.Join(sb.dir, "videos")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return sb, dir
}

func listDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, de := range des {
		b, _ := os.ReadFile(filepath.Join(dir, de.Name()))
		out[de.Name()] = string(b)
	}
	return out
}

func TestTimelapseList(t *testing.T) {
	t.Parallel()
	tp, up := newTimelapsePrinter(t, statusIdle)
	d := startDaemon(t, up.use(newSandbox(t).usePrinter(tp.fp)))
	d.awaitConnected()
	client, _ := timelapseClient(t)

	r := client.run("timelapse", "list", "--url", d.url)
	r.wantExit(t, 0)
	r.wantStdout(t,
		"TASK       FILE                        START             END               STATUS  OUTPUT",
		"t-shelf    shelf-a-silver-solid.gcode  2026-11-24 16:44  2026-11-24 19:02  frames  shelf-a-silver-solid-2026-11-24-1644.mp4",
		"t-bracket  bracket.gcode               2026-11-23 09:05  2026-11-23 11:30  video   bracket-2026-11-23-0905.mp4",
		"t-broken   broken.gcode                2026-11-21 07:15  2026-11-21 08:15  failed  broken-2026-11-21-0715.mp4",
	)

	r = client.run("timelapse", "list", "--json", "--url", d.url)
	r.wantExit(t, 0)
	var out []struct {
		TaskID string `json:"task_id"`
		Begin  string `json:"begin"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("%s: %v", r.stdout, err)
	}
	if len(out) != 3 || out[0].TaskID != "t-shelf" || out[0].Begin != "2026-11-24T16:44:10Z" || out[0].Status != "frames" {
		t.Errorf("--json: %+v", out)
	}
	if strings.Contains(r.stdout, "Ab3dEf") {
		t.Error("the access code reached the client")
	}

	// Elsewhere it is that zone's time.
	r = client.fork().set("TZ", "Asia/Tokyo").run("timelapse", "list", "--url", d.url)
	if !strings.Contains(r.stdout, "shelf-a-silver-solid-2026-11-25-0144.mp4") {
		t.Errorf("in Tokyo:\n%s", r.stdout)
	}
	if n := len(tp.fp.RequestsFor(methodTimelapse)); n != 0 {
		t.Errorf("listing sent %d generation(s)", n)
	}
}

// A direct download for the built video; the one with frames only is denied,
// since building it is a command to the printer; the failed one is reported;
// and a second run fetches nothing.
func TestTimelapseGet(t *testing.T) {
	t.Parallel()
	tp, up := newTimelapsePrinter(t, statusIdle)
	d := startDaemon(t, up.use(newSandbox(t).usePrinter(tp.fp)))
	d.awaitConnected()
	client, dir := timelapseClient(t)

	r := client.run("timelapse", "get", "--all", "--out", dir, "--url", d.url)
	r.wantExit(t, 1)
	saved := filepath.Join(dir, "bracket-2026-11-23-0905.mp4")
	r.wantStdout(t,
		"failed   broken-2026-11-21-0715.mp4: the printer failed to build this video before",
		"saved    "+saved+" (13 B)",
		"failed   shelf-a-silver-solid-2026-11-24-1644.mp4: "+errControlDenied,
	)
	if got, want := listDir(t, dir), map[string]string{"bracket-2026-11-23-0905.mp4": "BRACKET-VIDEO"}; !maps.Equal(got, want) {
		t.Errorf("saved %v, want %v", got, want)
	}

	// Again: it is there; nothing is fetched.
	r = client.run("timelapse", "get", "bracket", "--out", dir, "--url", d.url)
	r.wantExit(t, 0)
	r.wantStdout(t, "skipped  "+saved+" (already saved)")
	if got := tp.downloads(); !slices.Equal(got, []string{"video/bracket.mp4"}) {
		t.Errorf("downloads %q", got)
	}
	tp.fp.wantOnlyReads()

	// Bad usage.
	client.run("timelapse", "get", "--out", dir, "--url", d.url).wantExit(t, 2)
	client.run("timelapse", "get", "--all", "--url", d.url).wantExit(t, 2)
	r = client.run("timelapse", "get", "nope", "--out", dir, "--url", d.url)
	r.wantExit(t, 2)
	r.wantStderrLine(t, "replicator timelapse get: no timelapse matches \"nope\" (see `replicator timelapse list`)")
}

// While the printer prints: refused at once, nothing sent to the printer.
// With --wait-idle it waits, and goes on when the print is over.
func TestTimelapseNotIdle(t *testing.T) {
	t.Parallel()
	tp, up := newTimelapsePrinter(t, statusPrinting)
	d := startDaemon(t, up.use(newSandbox(t).usePrinter(tp.fp)))
	d.awaitConnected()
	client, dir := timelapseClient(t)

	r := client.run("timelapse", "get", "--all", "--out", dir, "--url", d.url)
	r.wantExit(t, 1)
	r.wantStderrLine(t, "replicator timelapse get: the printer is printing; timelapses are exported only while it is idle (--wait-idle waits for it)")
	if n := len(tp.fp.RequestsFor(methodTimelapse)); n != 0 || len(tp.downloads()) != 0 {
		t.Errorf("sent %d generation(s) and %d download(s) during a print", n, len(tp.downloads()))
	}
	if got := listDir(t, dir); len(got) != 0 {
		t.Errorf("saved %v", got)
	}

	// The daemon refuses on its own too, whoever asks.
	if resp := d.get("/v1/timelapses/t-bracket/video"); resp.status != 409 {
		t.Errorf("GET video while printing: %d %s", resp.status, resp.body)
	}

	p := client.start("timelapse", "get", "bracket", "--wait-idle", "--out", dir, "--url", d.url)
	eventually(t, "the wait for idle", func() bool { return strings.Contains(p.stderrText(), "waiting for the printer to be idle") })
	if len(tp.downloads()) != 0 {
		t.Fatal("it downloaded during the print")
	}
	tp.fp.become(statusIdle, `{"machine_status":{"status":1,"sub_status":0}}`)
	res := p.finish()
	res.wantExit(t, 0)
	res.wantStdout(t, "saved    "+filepath.Join(dir, "bracket-2026-11-23-0905.mp4")+" (13 B)")
}
