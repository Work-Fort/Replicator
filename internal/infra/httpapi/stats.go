package httpapi

import (
	"context"
	"math"
	"net/http"
	"path"
	"strconv"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The statistics and the maintenance of a printer, in the contract
// workfort.replicator.v1 (stats.proto). What is not known is absent, and never 0.

// PrinterStats is the statistics and the maintenance of each printer. It decides
// what a caller gets, and asks for the body of a request only once the caller has
// access.
type PrinterStats interface {
	Stats(ctx context.Context, c domain.Caller, printerID, tz string) (*service.PrinterStats, error)
	MaintenanceDone(ctx context.Context, c domain.Caller, printerID, taskID string, read func() (string, error)) (service.MaintenanceTask, error)
}

// maxDoneBody has room for a note of 500 characters, each written as two escapes.
const maxDoneBody = 8 << 10

// isStatsRoute reports whether the request is for a route of this file, which
// decides itself who may use it.
func isStatsRoute(method, p string) bool {
	if path.Clean(p) != p {
		return false
	}
	if method == http.MethodPost {
		ok, _ := path.Match("/v1/printers/*/maintenance/*/done", p)
		return ok
	}
	ok, _ := path.Match("/v1/printers/*/stats", p)
	return ok && (method == http.MethodGet || method == http.MethodHead)
}

func registerStatsRoutes(mux *http.ServeMux, stats PrinterStats) {
	mux.HandleFunc("GET /v1/printers/{printer_id}/stats", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		out, err := stats.Stats(r.Context(), callerOf(r.Context()), r.PathValue("printer_id"), r.URL.Query().Get("tz"))
		if err != nil {
			writeQueueProblem(w, err)
			return
		}
		writeProto(w, http.StatusOK, statsToProto(out))
	})
	mux.HandleFunc("POST /v1/printers/{printer_id}/maintenance/{task_id}/done", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		task, err := stats.MaintenanceDone(r.Context(), callerOf(r.Context()), r.PathValue("printer_id"), r.PathValue("task_id"), func() (string, error) {
			r.Body = http.MaxBytesReader(w, r.Body, maxDoneBody)
			in := &replicatorv1.MarkMaintenanceDoneRequest{}
			err := readStrict(w, r, in, "", "", func() string { return "" })
			return in.GetNote(), err
		})
		if err != nil {
			writeQueueProblem(w, err)
			return
		}
		writeProto(w, http.StatusOK, &replicatorv1.MarkMaintenanceDoneResponse{Item: taskToProto(task)})
	})
}

func timeToProto(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func statsToProto(s *service.PrinterStats) *replicatorv1.PrinterStatsResponse {
	out := &replicatorv1.PrinterStatsResponse{
		PrinterId:       s.PrinterID,
		PrintTimeTotalS: s.TotalS, PrintTime_30DS: s.Last30S, PrintTimeCountedSince: timeToProto(s.TimeSince),
		PrintsTotal: s.Prints, PrintsFinished: s.Finished, PrintsStoppedOrFailed: s.Stopped, PrintsCountedSince: timeToProto(s.PrintsSince),
		FilamentTotalG: s.FilamentG, FilamentCountedSince: timeToProto(s.FilamentSince),
		CanConfigure: s.CanConfigure, CredentialsUpdatedAt: timeToProto(s.CredentialsUpdatedAt),
	}
	for _, d := range s.Days {
		out.DailyPrintTime = append(out.DailyPrintTime, &replicatorv1.DailyPrintTime{Date: d.Date, DurationS: d.DurationS})
	}
	if s.TopUsers != nil {
		out.TopUsers = &replicatorv1.PrinterTopUsers{CountedSince: timeToProto(s.TopUsers.Since)}
		for _, u := range s.TopUsers.Entries {
			out.TopUsers.Entries = append(out.TopUsers.Entries, &replicatorv1.UserPrintUsage{DisplayName: u.DisplayName, DurationS: u.DurationS, PrintCount: u.Prints})
		}
	}
	for _, t := range s.Maintenance {
		out.Maintenance = append(out.Maintenance, taskToProto(t))
	}
	if f := s.Efficiency; f != nil {
		out.FilamentEfficiency = &replicatorv1.FilamentEfficiency{
			PartG: f.PartG, SupportsG: f.SupportsG, FailedG: f.FailedG, PurgeG: f.PurgeG, CountedSince: timeToProto(f.Since),
		}
	}
	units := map[int]bool{}
	for _, t := range s.Spools {
		units[t.CanvasID] = true
	}
	for _, t := range s.Spools {
		out.Spools = append(out.Spools, spoolToProto(t, len(units) > 1))
	}
	return out
}

func taskToProto(t service.MaintenanceTask) *replicatorv1.MaintenanceItem {
	return &replicatorv1.MaintenanceItem{
		TaskId: t.ID, Label: t.Label, DueNow: t.DueNow, DueInHours: t.DueInH, LastDoneAt: timeToProto(t.LastDoneAt),
	}
}

// grams is finite, and 0 or more.
func grams(g float64) float64 {
	if math.IsNaN(g) || math.IsInf(g, 0) {
		return 0
	}
	return max(g, 0)
}

func spoolToProto(t service.SpoolTally, several bool) *replicatorv1.PrinterSpool {
	out := &replicatorv1.PrinterSpool{UnitId: int32(t.CanvasID), SlotNumber: int32(t.Spool)}
	if several {
		out.UnitName = "Canvas " + strconv.Itoa(t.CanvasID+1)
	}
	if !t.Present {
		return out // what was in the slot is not there any more
	}
	out.Present, out.InUse, out.Finished = true, t.Active, t.Finished
	out.Brand, out.Material, out.Name, out.Color = t.Brand, t.Material, t.Name, t.Color
	out.CapacityG, out.UsedG = grams(t.CapacityG), grams(t.UsedG)
	return out
}
