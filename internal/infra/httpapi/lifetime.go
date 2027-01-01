package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// LifetimeCounter is the lifetime print time as the API serves it.
type LifetimeCounter interface {
	Report(ctx context.Context) (*service.LifetimeReport, error)
	Set(ctx context.Context, seconds int64, at time.Time) (*service.LifetimeSet, error)
}

// LifetimePrint is one job counted since the baseline.
type LifetimePrint struct {
	TaskID    string `json:"task_id"`
	File      string `json:"file"`
	Started   string `json:"started" doc:"RFC 3339"`
	Ended     string `json:"ended" doc:"RFC 3339"`
	DurationS int64  `json:"duration_s" doc:"end minus start, as the history has them"`
	Status    int    `json:"status" doc:"the history's task_status (1: ran to the end; failed and cancelled jobs count too)"`
}

// LifetimeMilestone is a multiple of the milestone step the total reached.
type LifetimeMilestone struct {
	Hours    int    `json:"hours"`
	TotalS   int64  `json:"total_s" doc:"the live figure when it was reached"`
	Notified bool   `json:"notified" doc:"it was posted; one the total was already past when the baseline was set is not"`
	At       string `json:"at" doc:"RFC 3339"`
}

// LifetimeCalibration is one baseline that was set.
type LifetimeCalibration struct {
	BaselineS  int64  `json:"baseline_s"`
	Baseline   string `json:"baseline" doc:"as the screen shows it, e.g. 120 h 40 min"`
	VerifiedAt string `json:"verified_at" doc:"RFC 3339: the time the reading covers"`
	SetAt      string `json:"set_at" doc:"RFC 3339: when it was recorded"`
}

// Lifetime is the printer's lifetime print time: the baseline read off its
// screen plus the jobs that ended after the reading (the total, as the screen
// shows it), and the live figure, which adds the print in progress.
type Lifetime struct {
	Set            bool                  `json:"set" doc:"false before the first baseline: there is no total yet"`
	Total          string                `json:"total,omitempty" doc:"as the screen shows it, e.g. 134 h 25 min: the screen adds a print when it ends"`
	TotalS         int64                 `json:"total_s"`
	Live           string                `json:"live,omitempty" doc:"the total plus the print in progress, growing during a print"`
	LiveS          int64                 `json:"live_s" doc:"total_s plus the elapsed time of the print in progress (from its start, as the history entry has it, else the status's elapsed time); total_s when none is"`
	Baseline       string                `json:"baseline,omitempty"`
	BaselineS      int64                 `json:"baseline_s"`
	VerifiedAt     string                `json:"verified_at,omitempty" doc:"RFC 3339: the time the baseline covers; prints that ended after it are added"`
	SetAt          string                `json:"set_at,omitempty" doc:"RFC 3339: when the baseline was set"`
	PrintsSince    int                   `json:"prints_since" doc:"how many jobs ended after verified_at"`
	PrintsSinceS   int64                 `json:"prints_since_s" doc:"their durations together"`
	Prints         []LifetimePrint       `json:"prints" doc:"those jobs, oldest first"`
	MilestoneStepH int                   `json:"milestone_step_h" doc:"hours between milestones; 0: none"`
	NextMilestoneH int                   `json:"next_milestone_h,omitempty" doc:"the next multiple of the step above live_s"`
	LastMilestone  *LifetimeMilestone    `json:"last_milestone,omitempty"`
	Calibrations   []LifetimeCalibration `json:"calibrations" doc:"every baseline set, newest first"`
}

// LifetimeSetRequest sets the baseline.
type LifetimeSetRequest struct {
	BaselineS  int64  `json:"baseline_s" minimum:"0" doc:"the counter as read off the printer's screen, in seconds"`
	VerifiedAt string `json:"verified_at,omitempty" doc:"RFC 3339: the time the reading covers (default: now)"`
}

// LifetimeSetResult is the counter after the baseline was set, and how the
// backfill from the history went.
type LifetimeSetResult struct {
	Lifetime
	Backfilled    int    `json:"backfilled" doc:"jobs of the history that were new to the daemon"`
	BackfillError string `json:"backfill_error,omitempty" doc:"why the history could not be read now; it is read when the printer is connected"`
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func unixRFC3339(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}

func lifetimeOf(r *service.LifetimeReport) Lifetime {
	out := Lifetime{
		Set: r.Set, TotalS: r.TotalS, LiveS: r.LiveS, BaselineS: r.BaselineS, MilestoneStepH: r.StepH, NextMilestoneH: r.NextMilestoneH,
		PrintsSince: len(r.Prints), PrintsSinceS: r.PrintsS,
		Prints: []LifetimePrint{}, Calibrations: []LifetimeCalibration{},
	}
	if r.Set {
		out.Total, out.Baseline = domain.FormatLifetime(r.TotalS), domain.FormatLifetime(r.BaselineS)
		out.Live = domain.FormatLifetime(r.LiveS)
		out.VerifiedAt, out.SetAt = rfc3339(r.VerifiedAt), rfc3339(r.SetAt)
	}
	for _, j := range r.Prints {
		out.Prints = append(out.Prints, LifetimePrint{
			TaskID: j.TaskID, File: j.Name, Started: unixRFC3339(j.BeginTime), Ended: unixRFC3339(j.EndTime),
			DurationS: j.DurationS, Status: j.Status,
		})
	}
	if m := r.LastMilestone; m != nil {
		out.LastMilestone = &LifetimeMilestone{Hours: m.Hours, TotalS: m.TotalS, Notified: m.Notified, At: rfc3339(m.ReachedAt)}
	}
	for _, c := range r.Calibrations {
		out.Calibrations = append(out.Calibrations, LifetimeCalibration{
			BaselineS: c.Seconds, Baseline: domain.FormatLifetime(c.Seconds),
			VerifiedAt: rfc3339(c.VerifiedAt), SetAt: rfc3339(c.CreatedAt),
		})
	}
	return out
}

// LifetimeOutput is the response of GET /v1/lifetime.
type LifetimeOutput struct {
	Body Lifetime
}

// LifetimeSetInput is the request of PUT /v1/lifetime.
type LifetimeSetInput struct {
	PrinterScope
	Body LifetimeSetRequest
}

// LifetimeSetOutput is the response of PUT /v1/lifetime.
type LifetimeSetOutput struct {
	Body LifetimeSetResult
}

func registerLifetimeRoutes(api huma.API, printerID string, lt LifetimeCounter) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/lifetime",
		OperationID: "get-lifetime",
		Summary:     "The printer's lifetime print time",
		Description: "The baseline read off the printer's screen plus the duration of every job of the history (finished, failed or cancelled) that ended after the time the reading covers (`total`, the figure the screen shows). The daemon records each job as it sees it, so jobs that dropped off the history still count. `live` adds the elapsed time of the print in progress.",
	}, func(ctx context.Context, in *PrinterScope) (*LifetimeOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		r, err := lt.Report(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &LifetimeOutput{Body: lifetimeOf(r)}, nil
	})
	huma.Register(api, huma.Operation{
		Method:      http.MethodPut,
		Path:        "/v1/lifetime",
		OperationID: "set-lifetime",
		Summary:     "Set the baseline: the lifetime counter as read off the printer's screen",
		Description: "Replaces the baseline in use (the earlier ones are kept as calibrations) and reads the history at once. The baseline holds every print that ended before verified_at and none that ended after. Nothing is sent to the printer but a history read.",
	}, func(ctx context.Context, in *LifetimeSetInput) (*LifetimeSetOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		var at time.Time
		if v := strings.TrimSpace(in.Body.VerifiedAt); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return nil, mapDomainErr(domain.Invalidf("verified_at %q is not an RFC 3339 time", v))
			}
			at = t
		}
		res, err := lt.Set(ctx, in.Body.BaselineS, at)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := LifetimeSetResult{Lifetime: lifetimeOf(res.Report), Backfilled: res.Backfilled}
		if res.BackfillErr != nil {
			out.BackfillError = domain.PublicMessage(res.BackfillErr)
		}
		return &LifetimeSetOutput{Body: out}, nil
	})
}

// Lifetime asks the daemon for the lifetime print time.
func (c *Client) Lifetime(ctx context.Context) (*Lifetime, error) {
	var out Lifetime
	if err := c.get(ctx, "/v1/lifetime", c.scoped(nil), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetLifetime sets the baseline of the lifetime print time.
func (c *Client) SetLifetime(ctx context.Context, req LifetimeSetRequest) (*LifetimeSetResult, error) {
	var out LifetimeSetResult
	if err := c.do(ctx, http.MethodPut, "/v1/lifetime", c.scoped(nil), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
