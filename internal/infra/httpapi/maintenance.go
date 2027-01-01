package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// MaintenanceReminder is the printer's maintenance reminder as the API
// serves it.
type MaintenanceReminder interface {
	Report(ctx context.Context) (*service.MaintenanceReport, error)
	Done(ctx context.Context, at time.Time, figureS *int64, note string) (*service.MaintenanceDone, error)
	SetInterval(ctx context.Context, hours int) (*service.MaintenanceReport, error)
	LogEntry(ctx context.Context, at time.Time, figureS *int64, task, note string) (*domain.MaintenanceLogEntry, error)
	Log(ctx context.Context, task string, limit int) ([]domain.MaintenanceLogEntry, error)
	DeleteLogEntry(ctx context.Context, id int64) (*domain.MaintenanceLogEntry, error)
}

// MaintenanceRecord is one service of the printer.
type MaintenanceRecord struct {
	ID         int64  `json:"id"`
	DoneAt     string `json:"done_at" doc:"RFC 3339: when the service was done"`
	LifetimeS  int64  `json:"lifetime_s" doc:"the live lifetime print time at done_at"`
	Lifetime   string `json:"lifetime" doc:"the same, e.g. 230 h 10 min"`
	Basis      string `json:"basis" enum:"live,prints,given" doc:"live: recorded as done now, at the live figure; prints: done earlier, the figure worked out from the lifetime baseline and the recorded prints; given: the figure was given"`
	Note       string `json:"note,omitempty"`
	RecordedAt string `json:"recorded_at" doc:"RFC 3339: when it was recorded"`
}

// MaintenanceReminderPost is the highest mark whose crossing was handled.
type MaintenanceReminderPost struct {
	MarkH     int    `json:"mark_h" doc:"the mark: a multiple of the interval, in hours of lifetime print time"`
	LifetimeS int64  `json:"lifetime_s" doc:"the live figure then"`
	Notified  bool   `json:"notified" doc:"it was posted (false for the mark the reminder started from before the first service, and without a notifier)"`
	At        string `json:"at" doc:"RFC 3339"`
}

// Maintenance is the maintenance reminder: the interval, the last service,
// the printing since, and the mark due next.
type Maintenance struct {
	IntervalH     int                      `json:"interval_h" doc:"hours of lifetime print time between the marks the printer is serviced at (replicator maintenance interval); 0: the reminder is off"`
	IntervalSetAt string                   `json:"interval_set_at,omitempty" doc:"RFC 3339: when the interval was set; absent if it never was"`
	LifetimeSet   bool                     `json:"lifetime_set" doc:"false before the lifetime counter's first baseline (replicator lifetime set): nothing is due or posted then"`
	LiveS         int64                    `json:"live_s" doc:"the live lifetime print time"`
	Live          string                   `json:"live,omitempty"`
	Recorded      bool                     `json:"recorded" doc:"false before the first service is recorded (replicator maintenance done)"`
	Last          *MaintenanceRecord       `json:"last,omitempty" doc:"the service in use: the newest recorded"`
	SinceS        int64                    `json:"since_s" doc:"printing since the last service: live_s minus its lifetime_s"`
	Since         string                   `json:"since,omitempty"`
	DueAtH        int                      `json:"due_at_h,omitempty" doc:"the mark due next: the lowest multiple of the interval above the last service's figure (before any service, above the live figure the reminder started at)"`
	LeftS         int64                    `json:"left_s" doc:"due_at_h in seconds minus live_s; 0 or negative: due (overdue by its absolute value)"`
	Due           bool                     `json:"due" doc:"the mark is reached and no service covers it"`
	LastReminder  *MaintenanceReminderPost `json:"last_reminder,omitempty"`
	Services      []MaintenanceRecord      `json:"services" doc:"every service recorded, newest first"`
	Routine       []MaintenanceRoutine     `json:"routine" doc:"the most recent routine entry of each task (the routine log is separate from the services and never moves the reminder), newest first"`
}

// MaintenanceLogEntry is one routine maintenance entry (greasing the rods,
// tensioning the belts, ...).
type MaintenanceLogEntry struct {
	ID         int64  `json:"id"`
	At         string `json:"at" doc:"RFC 3339: when the task was done"`
	LifetimeS  int64  `json:"lifetime_s" doc:"the live lifetime print time at at"`
	Lifetime   string `json:"lifetime" doc:"the same, e.g. 230 h 10 min"`
	Basis      string `json:"basis" enum:"live,prints,given" doc:"how lifetime_s was found, as for a service"`
	Task       string `json:"task" doc:"what was done: free text, e.g. grease rods"`
	Note       string `json:"note,omitempty"`
	RecordedAt string `json:"recorded_at" doc:"RFC 3339: when it was recorded"`
}

// MaintenanceRoutine is the latest entry of a task and the printing since.
type MaintenanceRoutine struct {
	MaintenanceLogEntry
	SinceS int64  `json:"since_s" doc:"printing since the entry: live_s minus its lifetime_s (0 while the lifetime print time is not set)"`
	Since  string `json:"since,omitempty"`
}

// MaintenanceLogRequest records a routine entry.
type MaintenanceLogRequest struct {
	Task      string `json:"task" minLength:"1" maxLength:"100" doc:"what was done: free text, e.g. grease rods or tension belts"`
	At        string `json:"at,omitempty" doc:"RFC 3339: when it was done (default: now)"`
	LifetimeS *int64 `json:"lifetime_s,omitempty" minimum:"0" doc:"the lifetime print time then, in seconds; default: the live figure for now, else worked out from the lifetime baseline and the recorded prints"`
	Note      string `json:"note,omitempty" maxLength:"1000" doc:"optional"`
}

// MaintenanceLogList is the routine log, newest first.
type MaintenanceLogList struct {
	Entries []MaintenanceLogEntry `json:"entries"`
}

func maintenanceLogEntryOf(e domain.MaintenanceLogEntry) MaintenanceLogEntry {
	return MaintenanceLogEntry{
		ID: e.ID, At: rfc3339(e.At), LifetimeS: e.LifetimeS, Lifetime: domain.FormatLifetime(e.LifetimeS),
		Basis: e.Basis, Task: e.Task, Note: e.Note, RecordedAt: rfc3339(e.CreatedAt),
	}
}

// MaintenanceDoneRequest records a service.
type MaintenanceDoneRequest struct {
	DoneAt    string `json:"done_at,omitempty" doc:"RFC 3339: when the service was done (default: now)"`
	LifetimeS *int64 `json:"lifetime_s,omitempty" minimum:"0" doc:"the lifetime print time at the service, in seconds; default: the live figure for now, else worked out from the lifetime baseline and the recorded prints"`
	Note      string `json:"note,omitempty" maxLength:"1000" doc:"what was done, optional"`
}

// MaintenanceDoneResult is the reminder after a service was recorded, and
// the service.
type MaintenanceDoneResult struct {
	Maintenance
	Service MaintenanceRecord `json:"service" doc:"the service just recorded"`
}

func maintenanceRecordOf(r domain.MaintenanceRecord) MaintenanceRecord {
	return MaintenanceRecord{
		ID: r.ID, DoneAt: rfc3339(r.DoneAt), LifetimeS: r.LifetimeS, Lifetime: domain.FormatLifetime(r.LifetimeS),
		Basis: r.Basis, Note: r.Note, RecordedAt: rfc3339(r.CreatedAt),
	}
}

func maintenanceOf(r *service.MaintenanceReport) Maintenance {
	out := Maintenance{
		IntervalH: r.IntervalH, IntervalSetAt: rfc3339(r.IntervalSetAt), LifetimeSet: r.LifetimeSet, LiveS: r.LiveS, Recorded: r.Last != nil,
		SinceS: r.SinceS, DueAtH: r.DueAtH, LeftS: r.LeftS, Due: r.Due, Services: []MaintenanceRecord{},
	}
	if r.LifetimeSet {
		out.Live = domain.FormatLifetime(r.LiveS)
	}
	if r.Last != nil {
		last := maintenanceRecordOf(*r.Last)
		out.Last = &last
		out.Since = domain.FormatLifetime(r.SinceS)
	}
	if m := r.LastReminder; m != nil {
		out.LastReminder = &MaintenanceReminderPost{MarkH: m.MarkH, LifetimeS: m.LifetimeS, Notified: m.Notified, At: rfc3339(m.PostedAt)}
	}
	for _, s := range r.Records {
		out.Services = append(out.Services, maintenanceRecordOf(s))
	}
	out.Routine = []MaintenanceRoutine{}
	for _, l := range r.Routine {
		rt := MaintenanceRoutine{MaintenanceLogEntry: maintenanceLogEntryOf(l.Entry), SinceS: l.SinceS}
		if r.LifetimeSet {
			rt.Since = domain.FormatLifetime(l.SinceS)
		}
		out.Routine = append(out.Routine, rt)
	}
	return out
}

// MaintenanceIntervalRequest sets the interval.
type MaintenanceIntervalRequest struct {
	IntervalH int `json:"interval_h" minimum:"0" doc:"hours of lifetime print time between the marks; 0 turns the reminder off"`
}

// MaintenanceIntervalInput is the request of PUT /v1/maintenance/interval.
type MaintenanceIntervalInput struct {
	PrinterScope
	Body MaintenanceIntervalRequest
}

// MaintenanceOutput is the response of GET /v1/maintenance.
type MaintenanceOutput struct {
	Body Maintenance
}

// MaintenanceDoneInput is the request of POST /v1/maintenance/services.
type MaintenanceDoneInput struct {
	PrinterScope
	Body MaintenanceDoneRequest
}

// MaintenanceDoneOutput is the response of POST /v1/maintenance/services.
type MaintenanceDoneOutput struct {
	Body MaintenanceDoneResult
}

func registerMaintenanceRoutes(api huma.API, printerID string, m MaintenanceReminder) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/maintenance",
		OperationID: "get-maintenance",
		Summary:     "The printer's maintenance reminder",
		Description: "The interval, the last service of the printer, the printing since (by the live lifetime print time), the mark the next service is due at and how far off it is. The printer is serviced at every multiple of `interval_h`; a service covers the marks at or below its figure. The daemon posts \"Maintenance due\" once when the live figure reaches a mark no service covers.",
	}, func(ctx context.Context, in *PrinterScope) (*MaintenanceOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		r, err := m.Report(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MaintenanceOutput{Body: maintenanceOf(r)}, nil
	})
	huma.Register(api, huma.Operation{
		Method:        http.MethodPost,
		Path:          "/v1/maintenance/services",
		OperationID:   "record-maintenance",
		Summary:       "Record a service of the printer",
		Description:   "Records a service done at done_at (default: now), with the lifetime print time then: lifetime_s where given, else the live figure for now, or worked out from the lifetime baseline and the recorded prints for a time in the past (which needs the lifetime print time to be set). The newest service recorded is the one in use, so a correction is a new record; the earlier ones are kept. Nothing is sent to the printer.",
		DefaultStatus: http.StatusOK,
	}, func(ctx context.Context, in *MaintenanceDoneInput) (*MaintenanceDoneOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		var at time.Time
		if v := strings.TrimSpace(in.Body.DoneAt); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return nil, mapDomainErr(domain.Invalidf("done_at %q is not an RFC 3339 time", v))
			}
			at = t
		}
		res, err := m.Done(ctx, at, in.Body.LifetimeS, in.Body.Note)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MaintenanceDoneOutput{Body: MaintenanceDoneResult{Maintenance: maintenanceOf(res.Report), Service: maintenanceRecordOf(res.Record)}}, nil
	})
	registerMaintenanceIntervalRoute(api, printerID, m)
	registerMaintenanceLogRoutes(api, printerID, m)
}

// MaintenanceLogInput is the request of GET /v1/maintenance/log.
type MaintenanceLogInput struct {
	PrinterScope
	Task  string `query:"task" doc:"only the entries of this task (ignoring case)"`
	Limit int    `query:"limit" minimum:"0" default:"0" doc:"at most this many entries; 0: all"`
}

// MaintenanceLogPostInput is the request of POST /v1/maintenance/log.
type MaintenanceLogPostInput struct {
	PrinterScope
	Body MaintenanceLogRequest
}

// MaintenanceLogEntryOutput is the response of POST and DELETE
// /v1/maintenance/log.
type MaintenanceLogEntryOutput struct {
	Body MaintenanceLogEntry
}

// MaintenanceLogListOutput is the response of GET /v1/maintenance/log.
type MaintenanceLogListOutput struct {
	Body MaintenanceLogList
}

// MaintenanceLogDeleteInput is the request of DELETE /v1/maintenance/log/{id}.
type MaintenanceLogDeleteInput struct {
	PrinterScope
	ID int64 `path:"id" minimum:"1" doc:"the entry's id, as the log lists it"`
}

func registerMaintenanceLogRoutes(api huma.API, printerID string, m MaintenanceReminder) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/maintenance/log",
		OperationID: "list-maintenance-log",
		Summary:     "The routine maintenance log",
		Description: "The routine maintenance entries (greasing the rods, tensioning the belts, ...), newest done first; optionally only one task's, and at most `limit`. The log is separate from the services and does not affect the maintenance reminder.",
	}, func(ctx context.Context, in *MaintenanceLogInput) (*MaintenanceLogListOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		list, err := m.Log(ctx, in.Task, in.Limit)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &MaintenanceLogListOutput{Body: MaintenanceLogList{Entries: []MaintenanceLogEntry{}}}
		for _, e := range list {
			out.Body.Entries = append(out.Body.Entries, maintenanceLogEntryOf(e))
		}
		return out, nil
	})
	huma.Register(api, huma.Operation{
		Method:        http.MethodPost,
		Path:          "/v1/maintenance/log",
		OperationID:   "log-maintenance",
		Summary:       "Record a routine maintenance entry",
		Description:   "Records a routine task (free text, e.g. grease rods) done at `at` (default: now), with the lifetime print time then: `lifetime_s` where given, else the live figure for now, or worked out from the lifetime baseline and the recorded prints for a time in the past (which needs the lifetime print time to be set). It never resets or affects the service reminder. Nothing is sent to the printer.",
		DefaultStatus: http.StatusOK,
	}, func(ctx context.Context, in *MaintenanceLogPostInput) (*MaintenanceLogEntryOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		var at time.Time
		if v := strings.TrimSpace(in.Body.At); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return nil, mapDomainErr(domain.Invalidf("at %q is not an RFC 3339 time", v))
			}
			at = t
		}
		e, err := m.LogEntry(ctx, at, in.Body.LifetimeS, in.Body.Task, in.Body.Note)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MaintenanceLogEntryOutput{Body: maintenanceLogEntryOf(*e)}, nil
	})
	huma.Register(api, huma.Operation{
		Method:      http.MethodDelete,
		Path:        "/v1/maintenance/log/{id}",
		OperationID: "delete-maintenance-log-entry",
		Summary:     "Delete a routine maintenance entry",
		Description: "Deletes a wrong entry and answers with it. To correct one, delete it and record it again. The services and the reminder are not affected.",
	}, func(ctx context.Context, in *MaintenanceLogDeleteInput) (*MaintenanceLogEntryOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		e, err := m.DeleteLogEntry(ctx, in.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MaintenanceLogEntryOutput{Body: maintenanceLogEntryOf(*e)}, nil
	})
}

// MaintenanceLog asks the daemon for the routine log.
func (c *Client) MaintenanceLog(ctx context.Context, task string, limit int) (*MaintenanceLogList, error) {
	q := url.Values{}
	if task != "" {
		q.Set("task", task)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out MaintenanceLogList
	if err := c.get(ctx, "/v1/maintenance/log", c.scoped(q), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LogMaintenance records a routine maintenance entry.
func (c *Client) LogMaintenance(ctx context.Context, req MaintenanceLogRequest) (*MaintenanceLogEntry, error) {
	var out MaintenanceLogEntry
	if err := c.do(ctx, http.MethodPost, "/v1/maintenance/log", c.scoped(nil), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteMaintenanceLogEntry deletes a routine entry and returns it.
func (c *Client) DeleteMaintenanceLogEntry(ctx context.Context, id int64) (*MaintenanceLogEntry, error) {
	var out MaintenanceLogEntry
	if err := c.do(ctx, http.MethodDelete, "/v1/maintenance/log/"+strconv.FormatInt(id, 10), c.scoped(nil), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func registerMaintenanceIntervalRoute(api huma.API, printerID string, m MaintenanceReminder) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodPut,
		Path:        "/v1/maintenance/interval",
		OperationID: "set-maintenance-interval",
		Summary:     "Set the maintenance interval",
		Description: "Sets the hours of lifetime print time between the marks the printer is serviced at (0: off). The earlier settings are kept. A mark the live figure is past under the new interval that no service covers is posted at once.",
	}, func(ctx context.Context, in *MaintenanceIntervalInput) (*MaintenanceOutput, error) {
		if err := in.check(printerID); err != nil {
			return nil, mapDomainErr(err)
		}
		r, err := m.SetInterval(ctx, in.Body.IntervalH)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MaintenanceOutput{Body: maintenanceOf(r)}, nil
	})
}

// SetMaintenanceInterval sets the maintenance interval.
func (c *Client) SetMaintenanceInterval(ctx context.Context, hours int) (*Maintenance, error) {
	var out Maintenance
	if err := c.do(ctx, http.MethodPut, "/v1/maintenance/interval", c.scoped(nil), MaintenanceIntervalRequest{IntervalH: hours}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Maintenance asks the daemon for the maintenance reminder.
func (c *Client) Maintenance(ctx context.Context) (*Maintenance, error) {
	var out Maintenance
	if err := c.get(ctx, "/v1/maintenance", c.scoped(nil), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MaintenanceDone records a service of the printer.
func (c *Client) MaintenanceDone(ctx context.Context, req MaintenanceDoneRequest) (*MaintenanceDoneResult, error) {
	var out MaintenanceDoneResult
	if err := c.do(ctx, http.MethodPost, "/v1/maintenance/services", c.scoped(nil), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
