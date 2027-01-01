package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"sort"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The statistics of one printer (workfort.replicator.v1, stats.proto). What is not
// known is left out, and never becomes 0.

const (
	// statsDays is how many calendar days the print time is given for.
	statsDays = 30
	// topUsers is how many people are listed at most.
	topUsers = 5
	// formerMember is the name of a person who has none.
	formerMember = "Former member"
	// DefaultFilamentInterval is how often the prints that ended are looked at for
	// where their filament went.
	DefaultFilamentInterval = 30 * time.Second
)

// StatsAccess decides what a caller gets.
type StatsAccess interface {
	domain.StatusReadAuthorizer
	domain.QueueAuthorizer
	domain.PrinterConfigureAuthorizer
}

// StatsConfig is what a StatsService works with. Objects and Records, Profiler,
// Interval, Now and Logger can be left out.
type StatsConfig struct {
	Store       domain.StatsStore
	Lifetime    domain.LifetimeStore
	Credentials domain.CredentialStore
	Auth        StatsAccess
	Printers    *PrinterRegistry
	// Records and Objects are the files that were printed. Without them or Profiler
	// it is not known where the filament went.
	Records  QueueRecords
	Objects  domain.ArtifactObjectReader
	Profiler domain.FilamentProfiler
	// Interval defaults to DefaultFilamentInterval.
	Interval time.Duration
	Now      func() time.Time
	Logger   *slog.Logger
}

// DirectStats is what the daemon knows beside the queue of a printer that it
// connects to itself.
type DirectStats struct {
	Lifetime    *LifetimeService
	Maintenance *MaintenanceService
	Spools      *SpoolService
}

// StatsService tells what a printer has done, and takes the word of a person that
// its maintenance is done. It never talks to a printer.
type StatsService struct {
	cfg    StatsConfig
	direct map[string]DirectStats
}

// NewStatsService returns the service.
func NewStatsService(cfg StatsConfig) *StatsService {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultFilamentInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &StatsService{cfg: cfg, direct: map[string]DirectStats{}}
}

// AddDirect makes the records of a printer known, before the service is used.
func (s *StatsService) AddDirect(printerID string, d DirectStats) { s.direct[printerID] = d }

// DayTime is the print time in one calendar day, 2006-01-02.
type DayTime struct {
	Date      string
	DurationS int64
}

// UserUsage is what one person has printed.
type UserUsage struct {
	DisplayName       string
	DurationS, Prints int64
}

// TopUsers are those who printed most, the longest first.
type TopUsers struct {
	Entries []UserUsage
	Since   time.Time
}

// PrinterStats are the statistics of a printer for one caller. Nil, and a zero
// time: not known, or not for this caller.
type PrinterStats struct {
	PrinterID                 string
	TotalS, Last30S           *int64
	TimeSince                 time.Time
	Prints, Finished, Stopped *int64
	PrintsSince               time.Time
	FilamentG                 *float64
	FilamentSince             time.Time
	Days                      []DayTime
	TopUsers                  *TopUsers
	Maintenance               []MaintenanceTask
	CanConfigure              bool
	CredentialsUpdatedAt      time.Time
	Efficiency                *domain.FilamentTotals
	Spools                    []SpoolTally
}

// statsZone finds a time zone by its IANA name, "" for UTC.
func statsZone(name string) (*time.Location, error) {
	loc, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		return nil, domain.BadRequestf("tz is not the name of a time zone")
	}
	return loc, nil
}

// Stats returns the statistics of a printer, with the days of the time zone tz. It
// fails with domain.ErrPrinterNotFound, whether there is no such printer or c may
// not read its status.
func (s *StatsService) Stats(ctx context.Context, c domain.Caller, printerID, tz string) (*PrinterStats, error) {
	if !s.cfg.Auth.MayReadStatus(ctx, c, printerID) {
		return nil, domain.ErrPrinterNotFound
	}
	printer, ok := s.cfg.Printers.Lookup(printerID)
	if !ok {
		return nil, domain.ErrPrinterNotFound
	}
	loc, err := statsZone(tz)
	if err != nil {
		return nil, err
	}
	out := &PrinterStats{PrinterID: printerID, CanConfigure: s.cfg.Auth.MayConfigurePrinter(ctx, c, printerID)}
	h, err := s.history(ctx, printer)
	if err != nil {
		return nil, err
	}
	if out.TotalS, out.TimeSince, err = s.total(ctx, h); err != nil {
		return nil, err
	}
	out.Days = h.days(loc)
	if len(out.Days) > 0 {
		sum := int64(0)
		for _, d := range out.Days {
			sum += d.DurationS
		}
		out.Last30S = &sum
	}
	if !h.since.IsZero() {
		out.Prints, out.Finished, out.Stopped = h.counts()
		out.PrintsSince = h.since
	}
	if !h.cover.FilamentSince.IsZero() {
		out.FilamentG, out.FilamentSince = &h.cover.FilamentTotalG, h.cover.FilamentSince
	}
	if !h.cover.QueueSince.IsZero() && s.cfg.Auth.MayUseQueue(ctx, c, domain.PermQueueRead, printerID) {
		out.TopUsers = &TopUsers{Entries: h.people(), Since: h.cover.QueueSince}
	}
	if f, err := s.cfg.Store.FilamentTotals(ctx, printerID); err != nil {
		return nil, err
	} else if f.Prints > 0 {
		out.Efficiency = &f
	}
	if out.CanConfigure && printer.Management == domain.ManagementDirect {
		switch saved, err := s.cfg.Credentials.GetPrinterCredential(ctx, printerID); {
		case err == nil:
			out.CredentialsUpdatedAt = saved.UpdatedAt
		case !errors.Is(err, domain.ErrNotFound):
			return nil, err
		}
	}
	d := s.direct[printerID]
	if d.Maintenance != nil {
		if out.Maintenance, err = d.Maintenance.Tasks(ctx); err != nil {
			return nil, err
		}
	}
	if d.Spools != nil {
		if out.Spools, err = d.Spools.slots(ctx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PrintTime is how long a printer has printed in total, in seconds, nil where that
// is not known.
func (s *StatsService) PrintTime(ctx context.Context, printerID string) *int64 {
	printer, ok := s.cfg.Printers.Lookup(printerID)
	if !ok {
		return nil
	}
	h, err := s.history(ctx, printer)
	if err != nil {
		s.failed(ctx, printerID, err)
		return nil
	}
	total, _, err := s.total(ctx, h)
	if err != nil {
		s.failed(ctx, printerID, err)
		return nil
	}
	return total
}

func (s *StatsService) failed(ctx context.Context, printerID string, err error) {
	if ctx.Err() == nil {
		s.cfg.Logger.Warn("the print time of a printer could not be read", "printer_id", printerID, "error", err)
	}
}

// MaintenanceDone records that c did a maintenance task of a printer just now. It
// fails with domain.ErrPrinterNotFound, whether c may not do that, or there is no
// such printer or task. read gives the note, and is called only for a caller with
// access.
func (s *StatsService) MaintenanceDone(ctx context.Context, c domain.Caller, printerID, taskID string, read func() (string, error)) (MaintenanceTask, error) {
	none := MaintenanceTask{}
	if !c.InteractiveHuman() || !s.cfg.Auth.MayConfigurePrinter(ctx, c, printerID) {
		return none, domain.ErrPrinterNotFound
	}
	m := s.direct[printerID].Maintenance
	if _, ok := s.cfg.Printers.Lookup(printerID); !ok || m == nil {
		return none, domain.ErrPrinterNotFound
	}
	tasks, err := m.Tasks(ctx)
	if err != nil {
		return none, err
	}
	if _, err := findTask(tasks, taskID); err != nil {
		return none, err
	}
	note, err := read()
	if err != nil {
		return none, err
	}
	// A caller that hangs up now does not leave it unknown whether it is stored.
	ctx, cancel := lasting(ctx)
	defer cancel()
	return m.MarkDone(ctx, c.Actor(), taskID, note)
}

// outcome of a print.
type printEnd int

const (
	endUnknown printEnd = iota // it runs, or nobody knows
	endFinished
	endStopped
)

// onePrint is one print of a printer, whoever knew of it.
type onePrint struct {
	begin, end time.Time
	// known: end is, or is now for a print that runs. Otherwise nothing is known
	// between begin and end, or ever since where end is zero.
	known  bool
	how    printEnd
	person domain.Person
	jobID  string
	run    *domain.PrintRun // nil: not of the queue
}

// history is every print of a printer, each once.
type history struct {
	printerID string
	now       time.Time
	cover     domain.StatsCoverage
	// since: every print that began since is in prints. Zero: that is not known of
	// any time.
	since time.Time
	// full is when the days begin that are known: at the first midnight since.
	full   time.Time
	prints []onePrint
}

// history puts together what the printer's own history and its queue know. A print
// of both counts once, with the times of the printer.
func (s *StatsService) history(ctx context.Context, p PrinterSummary) (*history, error) {
	h := &history{printerID: p.ID, now: s.cfg.Now()}
	var err error
	if h.cover, err = s.cfg.Store.StatsCoverage(ctx, p.ID); err != nil {
		return nil, err
	}
	runs, err := s.cfg.Store.PrintRuns(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	d := s.direct[p.ID]
	// By the printer's ID of a print, and by the attempt its file is named after.
	byTask, byAttempt := map[string]int{}, map[string]int{}
	add := func(id, file string, p onePrint) {
		if id != "" {
			byTask[id] = len(h.prints)
		}
		if a := domain.AttemptOfFilename(path.Base(file)); a != "" {
			byAttempt[a] = len(h.prints)
		}
		h.prints = append(h.prints, p)
	}
	if d.Lifetime != nil {
		live := d.Lifetime.Live() // before the recorded ones: what is recorded meanwhile is in both
		jobs, err := s.cfg.Lifetime.LifetimeJobsEndedAfter(ctx, p.ID, 0)
		if err != nil {
			return nil, err
		}
		for _, j := range jobs {
			how := endStopped
			if j.Status == 1 {
				how = endFinished
			}
			add(j.TaskID, j.Name, onePrint{begin: time.Unix(j.BeginTime, 0), end: time.Unix(j.EndTime, 0), known: true, how: how})
		}
		for _, r := range live {
			if _, ok := byTask[r.TaskID]; ok && r.TaskID != "" {
				continue
			}
			add(r.TaskID, r.Name, onePrint{begin: r.Begin, end: r.End, known: true})
		}
	}
	seen := len(h.prints)
	taken := make([]bool, seen)
	var rest []onePrint
	for i := range runs {
		q := ofQueue(&runs[i], p.Link, h.now)
		at, ok := byTask[runs[i].PrinterJobUUID]
		if !ok {
			at, ok = byAttempt[runs[i].AttemptID]
		}
		if ok && !taken[at] {
			taken[at] = true
			h.prints[at].merge(q)
			continue
		}
		rest = append(rest, q)
	}
	for _, q := range rest {
		// The printer prints one thing at a time, so what overlaps is the same.
		at := -1
		for i := range seen {
			if !taken[i] && h.prints[i].same(q) {
				at = i
				break
			}
		}
		if at < 0 {
			h.prints = append(h.prints, q)
			continue
		}
		taken[at] = true
		h.prints[at].merge(q)
	}
	slices.SortStableFunc(h.prints, func(a, b onePrint) int { return a.begin.Compare(b.begin) })

	h.since, h.full = h.cover.PrintsSince, h.cover.PrintsSince
	if d.Lifetime == nil && len(runs) > 0 {
		// Only the queue knows of its prints. It counts since its first one, and on
		// that day nothing was before it if the queue was there already.
		h.since, h.full = runs[0].StartedAt, h.cover.QueueSince
	}
	return h, nil
}

// ofQueue is a print as the queue knows it.
func ofQueue(r *domain.PrintRun, link domain.PrinterLink, now time.Time) onePrint {
	p := onePrint{begin: r.StartedAt, end: r.EndedAt, known: !r.EndedAt.IsZero(), person: r.Person, jobID: r.JobID, run: r}
	switch r.Status {
	case domain.JobCompleted:
		p.how = endFinished
	case domain.JobFailed, domain.JobCancelled:
		p.how = endStopped
	}
	switch {
	case p.known:
	case r.Status.Ended():
		p.end = r.UpdatedAt // it was over by then
	case r.Status == domain.JobPrinting || r.Status == domain.JobPaused:
		// It runs as far as the printer could be seen.
		p.known, p.end = true, now
		if link.Phase != domain.LinkUp && !link.Since.IsZero() && link.Since.Before(now) {
			p.end = link.Since
		}
	}
	if !p.end.IsZero() && p.end.Before(p.begin) {
		p.end = p.begin
	}
	return p
}

// merge adds what the queue knows of the same print.
func (p *onePrint) merge(q onePrint) {
	p.person, p.jobID, p.run = q.person, q.jobID, q.run
	if p.how == endUnknown {
		p.how = q.how // the printer has not written it down yet
	}
}

// clockSlack is how far the times of one moment may be apart.
const clockSlack = 2 * time.Second

// same reports whether q, of the queue and without an ID that is known, is p: they
// overlap by most of the shorter one.
func (p *onePrint) same(q onePrint) bool {
	end := q.end
	if end.IsZero() {
		end = q.begin
	}
	from, to := p.begin, p.end
	if q.begin.After(from) {
		from = q.begin
	}
	if end.Before(to) {
		to = end
	}
	shorter := min(p.end.Sub(p.begin), end.Sub(q.begin))
	return to.Sub(from)+clockSlack >= shorter/2 && !to.Add(clockSlack).Before(from)
}

// total is how long the printer has printed, and since when that counts. With the
// reading of its own counter it is all of its life, which has no such time.
func (s *StatsService) total(ctx context.Context, h *history) (*int64, time.Time, error) {
	if l := s.direct[h.printerID].Lifetime; l != nil {
		r, err := l.Report(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		if r.Set {
			return &r.LiveS, time.Time{}, nil
		}
	}
	since := h.since
	if since.IsZero() {
		return nil, time.Time{}, nil
	}
	// A print whose time is not known has the counting begin anew after it.
	for _, p := range h.prints {
		if p.known || p.begin.Before(h.since) {
			continue
		}
		if p.end.IsZero() {
			return nil, time.Time{}, nil
		}
		if p.end.After(since) {
			since = p.end
		}
	}
	sum := time.Duration(0)
	for _, p := range h.prints {
		if p.known && !p.begin.Before(since) {
			sum += p.end.Sub(p.begin)
		}
	}
	out := int64(sum / time.Second)
	return &out, since, nil
}

func (h *history) counts() (all, finished, stopped *int64) {
	all, finished, stopped = new(int64), new(int64), new(int64)
	for _, p := range h.prints {
		if p.begin.Before(h.since) {
			continue
		}
		*all++
		switch p.how {
		case endFinished:
			*finished++
		case endStopped:
			*stopped++
		}
	}
	return all, finished, stopped
}

// dayStart is the first moment of a calendar day in loc. That is not always
// midnight: where the clocks change then, there can be none.
func dayStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	want := date.Format(time.DateOnly)
	from := date.Add(-26 * time.Hour) // no time zone is further from UTC
	n := sort.Search(52*3600, func(i int) bool {
		return from.Add(time.Duration(i)*time.Second).In(loc).Format(time.DateOnly) >= want
	})
	return from.Add(time.Duration(n) * time.Second)
}

// days are the last ones with today, as far as all that was printed in them is
// known.
func (h *history) days(loc *time.Location) []DayTime {
	if h.since.IsZero() || h.full.IsZero() {
		return nil
	}
	var out []DayTime
	year, month, today := h.now.In(loc).Date()
	from := dayStart(year, month, today-statsDays+1, loc)
	for i := range statsDays {
		to := dayStart(year, month, today-statsDays+2+i, loc)
		if sum, ok := h.between(from, to); ok {
			out = append(out, DayTime{
				Date:      time.Date(year, month, today-statsDays+1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly),
				DurationS: int64(sum / time.Second),
			})
		}
		from = to
	}
	return out
}

// between is the time that was printed from one moment to another, and whether that
// is known.
func (h *history) between(from, to time.Time) (time.Duration, bool) {
	if from.Before(h.full) || !to.After(h.since) {
		return 0, false
	}
	sum := time.Duration(0)
	for _, p := range h.prints {
		if !p.begin.Before(to) || !p.end.IsZero() && !p.end.After(from) {
			continue
		}
		if !p.known {
			return 0, false
		}
		begin, end := p.begin, p.end
		if begin.Before(from) {
			begin = from
		}
		if end.After(to) {
			end = to
		}
		sum += end.Sub(begin)
	}
	return sum, true
}

// people are those whom prints of the queue count for. Two with the same name are
// two people, and one with two names is one.
func (h *history) people() []UserUsage {
	type key struct{ issuer, subject string }
	type usage struct {
		key
		UserUsage
		time time.Duration
	}
	index, all := map[key]int{}, []usage{}
	for _, p := range h.prints { // oldest first, so the newest name stays
		k := key{p.person.Issuer, p.person.Subject}
		if k.issuer == "" || k.subject == "" {
			continue
		}
		i, ok := index[k]
		if !ok {
			i = len(all)
			index[k], all = i, append(all, usage{key: k})
		}
		all[i].Prints++
		if p.known {
			all[i].time += p.end.Sub(p.begin)
		}
		// What was stored is checked once more where it gets out.
		if name := domain.SafeDisplayName(p.person.Name, k.subject); name != "" {
			all[i].DisplayName = name
		}
	}
	slices.SortFunc(all, func(a, b usage) int {
		return cmp.Or(cmp.Compare(b.time, a.time), cmp.Compare(b.Prints, a.Prints), cmp.Compare(a.issuer, b.issuer), cmp.Compare(a.subject, b.subject))
	})
	out := make([]UserUsage, 0, topUsers)
	for _, u := range all[:min(len(all), topUsers)] {
		u.DurationS = int64(u.time / time.Second)
		if u.DisplayName == "" {
			u.DisplayName = formerMember
		}
		out = append(out, u.UserUsage)
	}
	return out
}

// slots are the slots of the printer's units. One of a unit that is not attached
// is none.
func (s *SpoolService) slots(ctx context.Context) ([]SpoolTally, error) {
	r, err := s.Report(ctx)
	if err != nil {
		return nil, err
	}
	cv := s.Canvas()
	return slices.DeleteFunc(r.Spools, func(t SpoolTally) bool {
		return cv != nil && !slices.ContainsFunc(cv.CanvasList, func(c domain.Canvas) bool { return c.CanvasID == t.CanvasID && c.Connected != 0 })
	}), nil
}

// Run finds out where the filament of the prints went that have ended, until ctx
// is done.
func (s *StatsService) Run(ctx context.Context) {
	if s.cfg.Records == nil || s.cfg.Objects == nil || s.cfg.Profiler == nil {
		return
	}
	tick := time.NewTicker(s.cfg.Interval)
	defer tick.Stop()
	for {
		for _, id := range s.cfg.Printers.all() {
			if err := s.ProfileFilament(ctx, id); err != nil && ctx.Err() == nil {
				s.cfg.Logger.Warn("finding out where the filament of a print went failed, to be tried again", "printer_id", id, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// ProfileFilament stores where the filament of a printer's prints went that have
// ended since it was last called.
func (s *StatsService) ProfileFilament(ctx context.Context, printerID string) error {
	p, ok := s.cfg.Printers.Lookup(printerID)
	if !ok {
		return domain.ErrPrinterNotFound
	}
	h, err := s.history(ctx, p)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range h.prints {
		if p.run == nil || p.run.Profiled || !p.run.Status.Ended() {
			continue
		}
		f, err := s.filamentOf(ctx, p)
		if err == nil {
			err = s.cfg.Store.SavePrintFilament(ctx, printerID, p.jobID, f)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("print job %s: %w", p.jobID, err))
		}
	}
	return errors.Join(errs...)
}

// filamentOf is where the filament of a print went, nil where that cannot be read.
func (s *StatsService) filamentOf(ctx context.Context, p onePrint) (*domain.PrintFilament, error) {
	if p.how != endFinished && p.run.LastLayer < 1 {
		return nil, nil // it is not known how far it got
	}
	file, err := s.cfg.Records.GetArtifact(ctx, p.run.PrintableArtifactID)
	if errors.Is(err, domain.ErrArtifactNotFound) || errors.Is(err, domain.ErrNotFound) {
		return nil, nil // it was deleted
	}
	if err != nil {
		return nil, err
	}
	body, err := s.cfg.Objects.OpenObject(ctx, file.Kind.Area(), file.Version)
	if errors.Is(err, domain.ErrArtifactNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	profile, err := s.cfg.Profiler.ProfileFilament(body)
	if errors.Is(err, domain.ErrNoFilamentProfile) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := profile.Finished()
	if p.how != endFinished {
		out = profile.Stopped(p.run.LastLayer)
	}
	return &out, nil
}
