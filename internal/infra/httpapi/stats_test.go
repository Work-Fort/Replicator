package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
	"github.com/Work-Fort/Replicator/internal/service"
)

type statsVector struct {
	ID   string
	Body json.RawMessage
}

// fixedStats answers with what a test gives it.
type fixedStats struct {
	out  *service.PrinterStats
	task service.MaintenanceTask
	tz   string
	note string
}

func (f *fixedStats) Stats(_ context.Context, _ domain.Caller, _, tz string) (*service.PrinterStats, error) {
	f.tz = tz
	return f.out, nil
}

func (f *fixedStats) MaintenanceDone(_ context.Context, _ domain.Caller, _, _ string, read func() (string, error)) (service.MaintenanceTask, error) {
	var err error
	f.note, err = read()
	return f.task, err
}

func timeFromProto(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

func taskFromProto(i *replicatorv1.MaintenanceItem) service.MaintenanceTask {
	return service.MaintenanceTask{ID: i.GetTaskId(), Label: i.GetLabel(), DueNow: i.GetDueNow(), DueInH: i.DueInHours, LastDoneAt: timeFromProto(i.GetLastDoneAt())}
}

// statsFromProto is the way back of statsToProto.
func statsFromProto(p *replicatorv1.PrinterStatsResponse) *service.PrinterStats {
	out := &service.PrinterStats{
		PrinterID: p.GetPrinterId(), TotalS: p.PrintTimeTotalS, Last30S: p.PrintTime_30DS, TimeSince: timeFromProto(p.GetPrintTimeCountedSince()),
		Prints: p.PrintsTotal, Finished: p.PrintsFinished, Stopped: p.PrintsStoppedOrFailed, PrintsSince: timeFromProto(p.GetPrintsCountedSince()),
		FilamentG: p.FilamentTotalG, FilamentSince: timeFromProto(p.GetFilamentCountedSince()),
		CanConfigure: p.GetCanConfigure(), CredentialsUpdatedAt: timeFromProto(p.GetCredentialsUpdatedAt()),
	}
	for _, d := range p.GetDailyPrintTime() {
		out.Days = append(out.Days, service.DayTime{Date: d.GetDate(), DurationS: d.GetDurationS()})
	}
	if u := p.GetTopUsers(); u != nil {
		out.TopUsers = &service.TopUsers{Since: timeFromProto(u.GetCountedSince())}
		for _, e := range u.GetEntries() {
			out.TopUsers.Entries = append(out.TopUsers.Entries, service.UserUsage{DisplayName: e.GetDisplayName(), DurationS: e.GetDurationS(), Prints: e.GetPrintCount()})
		}
	}
	for _, i := range p.GetMaintenance() {
		out.Maintenance = append(out.Maintenance, taskFromProto(i))
	}
	if f := p.GetFilamentEfficiency(); f != nil {
		out.Efficiency = &domain.FilamentTotals{
			PrintFilament: domain.PrintFilament{PartG: f.GetPartG(), SupportsG: f.GetSupportsG(), FailedG: f.GetFailedG(), PurgeG: f.GetPurgeG()},
			Since:         timeFromProto(f.GetCountedSince()),
		}
	}
	for _, s := range p.GetSpools() {
		out.Spools = append(out.Spools, service.SpoolTally{
			CanvasID: int(s.GetUnitId()), Spool: int(s.GetSlotNumber()), Present: s.GetPresent(), Active: s.GetInUse(), Brand: s.GetBrand(), Material: s.GetMaterial(),
			Name: s.GetName(), Color: s.GetColor(), CapacityG: s.GetCapacityG(), UsedG: s.GetUsedG(), Finished: s.GetFinished(),
		})
	}
	return out
}

// Every answer of the contract can be given, and is the same on the wire: above all
// what is absent, and what is 0.
func TestStatsVectors(t *testing.T) {
	var v struct {
		Stats               []statsVector
		DoneRequests        []statsVector `json:"done_requests"`
		InvalidDoneRequests []statsVector `json:"invalid_done_requests"`
		DoneResponses       []statsVector `json:"done_responses"`
	}
	linktest.Load(t, "replicator_stats_v1.json", &v)
	if len(v.Stats) == 0 || len(v.DoneRequests) == 0 || len(v.InvalidDoneRequests) == 0 || len(v.DoneResponses) == 0 {
		t.Fatal("the vectors are missing")
	}
	stats := &fixedStats{}
	mux := http.NewServeMux()
	registerStatsRoutes(mux, stats)
	call := func(method, path, body string) (int, []byte) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
		if got := w.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("Cache-Control %q", got)
		}
		b, _ := io.ReadAll(w.Body)
		return w.Code, b
	}
	for _, c := range v.Stats {
		want, got := &replicatorv1.PrinterStatsResponse{}, &replicatorv1.PrinterStatsResponse{}
		if err := protojson.Unmarshal(c.Body, want); err != nil {
			t.Fatal(err)
		}
		stats.out = statsFromProto(want)
		status, b := call(http.MethodGet, "/v1/printers/prt_a/stats?tz=America%2FChicago", "")
		if err := protojson.Unmarshal(b, got); status != 200 || err != nil {
			t.Fatalf("%s: HTTP %d %s, %v", c.ID, status, b, err)
		}
		for i, s := range want.GetSpools() { // our units have names of their own
			if s.GetUnitName() != "" {
				s.UnitName = []string{"Canvas 1", "Canvas 2"}[s.GetUnitId()]
			}
			if got.GetSpools()[i].GetUnitName() != s.GetUnitName() {
				t.Errorf("%s: unit %q, want %q", c.ID, got.GetSpools()[i].GetUnitName(), s.GetUnitName())
			}
		}
		if !proto.Equal(got, want) {
			t.Errorf("%s: %s\nwant %s", c.ID, b, c.Body)
		}
	}
	if stats.tz != "America/Chicago" {
		t.Errorf("tz %q", stats.tz)
	}

	const done = "/v1/printers/prt_a/maintenance/clean_bed/done"
	for _, c := range v.DoneResponses {
		want, got := &replicatorv1.MarkMaintenanceDoneResponse{}, &replicatorv1.MarkMaintenanceDoneResponse{}
		if err := protojson.Unmarshal(c.Body, want); err != nil {
			t.Fatal(err)
		}
		stats.task = taskFromProto(want.GetItem())
		status, b := call(http.MethodPost, done, "")
		if err := protojson.Unmarshal(b, got); status != 200 || err != nil || !proto.Equal(got, want) {
			t.Errorf("%s: HTTP %d %s, %v", c.ID, status, b, err)
		}
	}
	for _, c := range v.DoneRequests {
		want := &replicatorv1.MarkMaintenanceDoneRequest{}
		if err := protojson.Unmarshal(c.Body, want); err != nil {
			t.Fatal(err)
		}
		if status, b := call(http.MethodPost, done, string(c.Body)); status != 200 || stats.note != want.GetNote() {
			t.Errorf("%s: HTTP %d %s, note %q", c.ID, status, b, stats.note)
		}
	}
}

// Only these two calls are for the statistics to decide.
func TestIsStatsRoute(t *testing.T) {
	for path, want := range map[string]bool{
		"GET /v1/printers/prt_a/stats": true, "HEAD /v1/printers/prt_a/stats": true, "POST /v1/printers/prt_a/maintenance/x/done": true,
		"POST /v1/printers/prt_a/stats": false, "GET /v1/printers/prt_a/maintenance/x/done": false, "GET /v1/printers/prt_a/../stats": false,
		"GET /v1/printers/stats": false, "POST /v1/maintenance/log": false, "DELETE /v1/printers/prt_a/maintenance/x/done": false,
	} {
		method, p, _ := strings.Cut(path, " ")
		if got := isStatsRoute(method, p); got != want {
			t.Errorf("%s: %t", path, got)
		}
	}
}
