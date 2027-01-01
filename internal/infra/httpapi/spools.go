package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// SpoolTracker is the spool tracking as the API serves it.
type SpoolTracker interface {
	Report(ctx context.Context) (*service.SpoolReport, error)
	Set(ctx context.Context, spool int, upd service.SpoolUpdate) (*service.SpoolTally, error)
}

// JamFallbackReporter is the jam fallback as the API shows it.
type JamFallbackReporter interface {
	Outlook(ctx context.Context) (*service.FallbackOutlook, error)
}

// SpoolTally is the tally of the spool in one Canvas slot.
type SpoolTally struct {
	Spool       int     `json:"spool" doc:"1-4, as shown to users"`
	TrayID      int     `json:"tray_id" doc:"0-based: tray 0 is Spool 1"`
	CanvasID    int     `json:"canvas_id"`
	State       string  `json:"state,omitempty" doc:"the slot now: empty, ready or loaded; absent before the first status"`
	Active      bool    `json:"active"`
	Material    string  `json:"material,omitempty"`
	Color       string  `json:"color,omitempty"`
	Name        string  `json:"name,omitempty"`
	Brand       string  `json:"brand,omitempty"`
	CapacityG   float64 `json:"capacity_g" doc:"the spool's capacity in grams"`
	CapacitySet bool    `json:"capacity_set" doc:"the capacity was set by hand for this spool; otherwise it is the configured one"`
	UsedG       float64 `json:"used_g" doc:"grams used: what was set by hand plus what the prints are estimated to have used since"`
	RemainingG  float64 `json:"remaining_g"`
	EstimatedG  float64 `json:"estimated_g" doc:"the part of used_g that is estimated from prints (file weight x progress); the rest was set by hand"`
	Basis       string  `json:"basis" enum:"none,set,estimated" doc:"where used_g comes from: nothing counted yet, set by hand only, or (in part) estimated from prints"`
	Finished    bool    `json:"finished" doc:"the spool ran out: the jam fallback took it out of use"`
}

// PrintUsage is the running print as the tracking accounts it.
type PrintUsage struct {
	File       string  `json:"file"`
	Tracked    bool    `json:"tracked" doc:"false while the file's filament weight is unknown: the print is not accounted"`
	TotalG     float64 `json:"total_g" doc:"the file's filament weight, from the printer's file details"`
	Progress   int     `json:"progress_pct" doc:"the progress accounted so far"`
	RemainingG float64 `json:"remaining_g" doc:"what the print still needs, by the same estimate"`
}

// JamFallback is one jam fallback that was looked at.
type JamFallback struct {
	ID        string  `json:"id"`
	State     string  `json:"state" enum:"idle,paused,loading,resuming,done,failed"`
	Reason    string  `json:"reason,omitempty" doc:"why it was not attempted or failed"`
	Job       string  `json:"job,omitempty" doc:"the print's job ID, or its file name"`
	Exception int     `json:"exception" doc:"the exception code the print paused on"`
	FromSpool int     `json:"from_spool" doc:"1-4, 0 if unknown"`
	ToSpool   int     `json:"to_spool" doc:"1-4, 0 if none was chosen"`
	UsedG     float64 `json:"used_g" doc:"the old spool's tally at the time"`
	CapacityG float64 `json:"capacity_g"`
	At        string  `json:"at" doc:"RFC 3339"`
}

// JamFallbackOutlook is the jam fallback: its settings and what it
// would do now.
type JamFallbackOutlook struct {
	Enabled    bool         `json:"enabled"`
	MarginPct  float64      `json:"margin_pct" doc:"how close to its capacity a spool's tally must be, in percent of the capacity"`
	Exceptions []int        `json:"exceptions" doc:"the exception codes whose pause sets the fallback off"`
	Armed      bool         `json:"armed" doc:"a pause on one of the exceptions would now change the active spool for to_spool"`
	FromSpool  int          `json:"from_spool" doc:"the active spool, 0 if none"`
	ToSpool    int          `json:"to_spool" doc:"the spool it would change to, 0 if none"`
	Backups    []int        `json:"backups" doc:"the spools (1-4, lowest first) the fallback could load for the active spool, armed or not, by the rule that picks to_spool: same material and colour, ready, not finished, not used up; empty if none. Absent from daemons before it was added."`
	Reason     string       `json:"reason,omitempty" doc:"why it is not armed"`
	InProgress string       `json:"in_progress,omitempty" doc:"the state of a fallback that is running now"`
	Last       *JamFallback `json:"last,omitempty" doc:"the last fallback that was looked at"`
}

// SpoolUsage is every slot's tally, the running print and the automation.
type SpoolUsage struct {
	Spools      []SpoolTally       `json:"spools"`
	ActiveSpool int                `json:"active_spool" doc:"1-4, 0 if none"`
	Print       *PrintUsage        `json:"print,omitempty" doc:"the print being accounted"`
	JamFallback JamFallbackOutlook `json:"jam_fallback" doc:"the jam change fallback, for the end of a spool that jams (exception 1263) instead of running out cleanly: a report only, the daemon does not control the printer"`
}

// SpoolSet changes one slot's tally by hand.
type SpoolSet struct {
	UsedG     *float64 `json:"used_g,omitempty" minimum:"0" doc:"grams of the spool that are used"`
	CapacityG *float64 `json:"capacity_g,omitempty" minimum:"0" doc:"the spool's capacity in grams; 0 goes back to the configured capacity"`
	Reset     bool     `json:"reset,omitempty" doc:"start the tally over, as for a new spool"`
}

func spoolTallyOf(t service.SpoolTally) SpoolTally {
	out := SpoolTally{
		Spool: t.Spool, TrayID: t.TrayID, CanvasID: t.CanvasID, State: t.State, Active: t.Active,
		Material: t.Material, Color: t.Color, Name: t.Name, Brand: t.Brand,
		CapacityG: t.CapacityG, CapacitySet: t.CapacitySet, UsedG: t.UsedG, RemainingG: t.RemainingG,
		EstimatedG: t.EstimatedG, Basis: "none", Finished: t.Finished,
	}
	switch {
	case t.EstimatedG > 0:
		out.Basis = "estimated"
	case t.UsedG > 0:
		out.Basis = "set"
	}
	return out
}

func jamFallbackOf(c *domain.JamFallback) *JamFallback {
	if c == nil {
		return nil
	}
	return &JamFallback{
		ID: c.ID, State: c.State.String(), Reason: c.Reason, Job: c.Job, Exception: c.Exception,
		FromSpool: c.FromTray + 1, ToSpool: c.ToTray + 1, UsedG: c.UsedG, CapacityG: c.CapacityG,
		At: c.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func spoolUsageOf(r *service.SpoolReport, o *service.FallbackOutlook) SpoolUsage {
	out := SpoolUsage{Spools: make([]SpoolTally, 0, len(r.Spools)), ActiveSpool: r.ActiveSpool}
	for _, t := range r.Spools {
		out.Spools = append(out.Spools, spoolTallyOf(t))
	}
	if p := r.Print; p != nil {
		out.Print = &PrintUsage{File: p.File, Tracked: p.Tracked, TotalG: p.TotalG, Progress: p.Progress, RemainingG: p.RemainingG}
	}
	out.JamFallback = JamFallbackOutlook{
		Enabled: o.Enabled, MarginPct: o.MarginPct, Exceptions: o.Exceptions, Armed: o.Armed,
		FromSpool: o.FromSpool, ToSpool: o.ToSpool, Reason: o.Reason, InProgress: o.InProgress,
		Last: jamFallbackOf(o.Last),
	}
	if out.JamFallback.Exceptions == nil {
		out.JamFallback.Exceptions = []int{}
	}
	out.JamFallback.Backups = append([]int{}, o.Backups...)
	return out
}

// SpoolUsageOutput is the response of GET /v1/spools.
type SpoolUsageOutput struct {
	Body SpoolUsage
}

// SpoolSetInput is the request of PUT /v1/spools/{spool}.
type SpoolSetInput struct {
	PrinterScope
	Spool int `path:"spool" minimum:"1" maximum:"4" doc:"Canvas spool 1-4"`
	Body  SpoolSet
}

// SpoolTallyOutput is the response of PUT /v1/spools/{spool}.
type SpoolTallyOutput struct {
	Body SpoolTally
}

func registerSpoolRoutes(api huma.API, printerID string, spools SpoolTracker, fallback JamFallbackReporter) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/spools",
		OperationID: "get-spool-usage",
		Summary:     "How much filament each Canvas slot's spool has used, and the jam fallback",
		Description: "The tallies are estimates wherever they come from prints: the file's filament weight times the printer's progress, credited to the slot that was active. The jam fallback is for a spool's end whose kink jams in the PTFE tube (exception 1263) instead of being pulled through; a clean run-out is the printer's own switch.",
	}, func(ctx context.Context, in *PrinterScope) (*SpoolUsageOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		report, err := spools.Report(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		outlook, err := fallback.Outlook(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &SpoolUsageOutput{Body: spoolUsageOf(report, outlook)}, nil
	})
	huma.Register(api, huma.Operation{
		Method:      http.MethodPut,
		Path:        "/v1/spools/{spool}",
		OperationID: "set-spool-usage",
		Summary:     "Set or reset one slot's tally by hand",
		Description: "For a spool that was put in part-used, one swapped for the same filament while the daemon could not see it, or a tally that has drifted from the scale.",
	}, func(ctx context.Context, in *SpoolSetInput) (*SpoolTallyOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		t, err := spools.Set(ctx, in.Spool, service.SpoolUpdate{Reset: in.Body.Reset, UsedG: in.Body.UsedG, CapacityG: in.Body.CapacityG})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &SpoolTallyOutput{Body: spoolTallyOf(*t)}, nil
	})
}

// SpoolUsage asks the daemon for the spool tallies and the automation.
func (c *Client) SpoolUsage(ctx context.Context) (*SpoolUsage, error) {
	var out SpoolUsage
	if err := c.get(ctx, "/v1/spools", c.scoped(nil), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetSpool sets or resets one slot's tally.
func (c *Client) SetSpool(ctx context.Context, spool int, set SpoolSet) (*SpoolTally, error) {
	var out SpoolTally
	if err := c.do(ctx, http.MethodPut, "/v1/spools/"+url.PathEscape(strconv.Itoa(spool)), c.scoped(nil), set, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
