package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/db"
	"github.com/Work-Fort/Replicator/internal/infra/elegooslicer"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
	"github.com/Work-Fort/Replicator/internal/service"
)

const queueOnly = "prt_queue"

// statsRig is the statistics over a database, with a clock that the test sets and
// a printer's history that it writes. prt_real has a history, prt_queue only its
// queue.
type statsRig struct {
	t        *testing.T
	store    domain.Store
	stats    *service.StatsService
	lifetime *service.LifetimeService
	tasks    []domain.HistoryTask
	now      time.Time
	gcode    map[string]string // the stored files by ID
	deny     map[string]bool   // permissions the caller does not have
	jobs     int
}

func (r *statsRig) History(context.Context) (*domain.History, error) {
	return &domain.History{Tasks: slices.Clone(r.tasks)}, nil
}

func (r *statsRig) MayReadStatus(context.Context, domain.Caller, string) bool {
	return !r.deny[domain.PermStatusRead]
}

func (r *statsRig) MayUseQueue(_ context.Context, _ domain.Caller, perm, _ string) bool {
	return !r.deny[perm]
}

func (r *statsRig) MayConfigurePrinter(context.Context, domain.Caller, string) bool {
	return !r.deny[domain.PermPrinterConfigure]
}

func (r *statsRig) GetArtifact(_ context.Context, id string) (*domain.Artifact, error) {
	if _, ok := r.gcode[id]; !ok {
		return nil, domain.ErrArtifactNotFound
	}
	return &domain.Artifact{ID: id, Kind: domain.ArtifactGCode, Version: id}, nil
}

func (r *statsRig) OpenObject(_ context.Context, _, version string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(r.gcode[version])), nil
}

func newStatsRig(t *testing.T, dsn string) *statsRig {
	t.Helper()
	store, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := &statsRig{t: t, store: store, gcode: map[string]string{}, deny: map[string]bool{}, now: time.Now()}
	clock := func() time.Time { return r.now }
	if _, err := store.ResolvePrimaryPrinter(t.Context(), domain.PrinterIdentityRequest{PrinterID: "prt_real", Driver: domain.DriverElegooCC2}); err != nil {
		t.Fatal(err)
	}
	printers := service.NewPrinterRegistry(r, 0)
	for _, p := range []domain.PrinterInfo{
		{ID: "prt_real", Driver: domain.DriverElegooCC2, Management: domain.ManagementDirect},
		{ID: queueOnly, Driver: domain.DriverElegooCC2, Management: domain.ManagementBridged},
	} {
		feed := service.NewStatusFeedAt(clock)
		if err := errors.Join(printers.Add(p, feed), store.RegisterPrinter(t.Context(), p)); err != nil {
			t.Fatal(err)
		}
		feed.SetLink(domain.LinkState{Gen: 1, Phase: domain.LinkUp})
	}
	r.lifetime = service.NewLifetimeService(service.LifetimeConfig{Store: store, Coverage: store, PrinterID: "prt_real", History: r, Now: clock})
	r.stats = service.NewStatsService(service.StatsConfig{
		Store: store, Lifetime: store, Credentials: store, Auth: r, Printers: printers, Records: r, Objects: r,
		Profiler: elegooslicer.FilamentProfiler{}, Now: clock,
	})
	r.stats.AddDirect("prt_real", service.DirectStats{Lifetime: r.lifetime})
	return r
}

func (r *statsRig) get(printerID, tz string) *service.PrinterStats {
	r.t.Helper()
	out, err := r.stats.Stats(r.t.Context(), domain.Caller{}, printerID, tz)
	if err != nil {
		r.t.Fatal(err)
	}
	if got := r.stats.PrintTime(r.t.Context(), printerID); (got == nil) != (out.TotalS == nil) || got != nil && *got != *out.TotalS {
		r.t.Errorf("%s: the list has another print time than the statistics", printerID)
	}
	return out
}

// sync reads the printer's history.
func (r *statsRig) sync() {
	r.t.Helper()
	if err := r.lifetime.Sync(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

// add stores a job of the queue as it is after its print.
func (r *statsRig) add(printerID string, who domain.Person, status domain.JobStatus, uuid string, start, end time.Time, mod func(*domain.PrintJob)) {
	r.t.Helper()
	r.jobs++
	off := false
	o := domain.PrintOptions{BedType: "Smooth Plate", AutoRefill: &off}
	j := &domain.PrintJob{
		ID: fmt.Sprintf("pjob_%d", r.jobs), PrinterID: printerID, PrintableArtifactID: "art_none", PrintableSHA256: strings.Repeat("a", 64),
		Options: o, OptionsHash: o.Hash(), CreatedBy: who.Subject, CreatedAt: r.now,
		JobState: domain.JobState{Status: status, PrinterJobUUID: uuid, Person: who, StartedAt: start, EndedAt: end, UpdatedAt: r.now},
	}
	if !status.Ended() {
		j.Position = 1
	}
	if status == domain.JobDispatchUnknown {
		j.FenceReason = "link_lost"
	}
	if mod != nil {
		mod(j)
	}
	if err := r.store.UpdateQueue(r.t.Context(), printerID, func(tx *domain.QueueTx) error {
		tx.Jobs = append(tx.Jobs, j)
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
}

func num(v *int64) string {
	if v == nil {
		return "absent"
	}
	return fmt.Sprint(*v)
}

func counts(s *service.PrinterStats) string {
	return fmt.Sprintf("%s prints, %s finished, %s stopped, %s s in total", num(s.Prints), num(s.Finished), num(s.Stopped), num(s.TotalS))
}

func (r *statsRig) wantCounts(what string, s *service.PrinterStats, want string) {
	r.t.Helper()
	if got := counts(s); got != want {
		r.t.Errorf("%s: %s; want %s", what, got, want)
	}
}

// TestPrinterStatsCoverageAndIsolation: what is counted is counted once, for the
// right days, people and printers, what is not known is absent, and each caller
// gets only what they may.
func TestPrinterStatsCoverageAndIsolation(t *testing.T) {
	t.Parallel()
	for name, dsn := range databases(t) {
		t.Run(name, func(t *testing.T) {
			t.Run("unknown is absent", func(t *testing.T) { testStatsUnknown(t, dsn) })
			for what, test := range map[string]func(*testing.T, string){
				"days":   testStatsDays,
				"dedup":  testStatsDedup,
				"people": testStatsPeople,
				"grams":  testStatsFilament,
				"access": testStatsAccess,
			} {
				t.Run(what, func(t *testing.T) { test(t, databases(t)[name]) })
			}
		})
	}
}

// Nothing was ever counted, and then the history is empty: the first is absent,
// and only the second is 0.
func testStatsUnknown(t *testing.T, dsn string) {
	r := newStatsRig(t, dsn)
	const absent = "absent prints, absent finished, absent stopped, absent s in total"
	for _, id := range []string{"prt_real", queueOnly} {
		s := r.get(id, "")
		r.wantCounts(id, s, absent)
		if s.Last30S != nil || len(s.Days) != 0 || s.FilamentG != nil || s.Efficiency != nil || !s.PrintsSince.IsZero() || !s.TimeSince.IsZero() || !s.CredentialsUpdatedAt.IsZero() || s.Maintenance != nil || s.Spools != nil {
			t.Errorf("%s: %+v, want nothing", id, s)
		}
		if s.TopUsers == nil || len(s.TopUsers.Entries) != 0 || s.TopUsers.Since.IsZero() {
			t.Errorf("%s: top users %+v, want none of them, counted", id, s.TopUsers)
		}
	}
	r.sync()
	r.wantCounts("an empty history", r.get("prt_real", ""), "0 prints, 0 finished, 0 stopped, 0 s in total")
	if s := r.get("prt_real", ""); len(s.Days) != 0 || s.Last30S != nil {
		t.Errorf("a day of which only a part is known is given: %+v", s.Days)
	}
	r.now = r.now.Add(48 * time.Hour)
	if s := r.get("prt_real", ""); len(s.Days) != 2 || s.Days[1].DurationS != 0 || num(s.Last30S) != "0" {
		t.Errorf("two days later: %+v, %s s", s.Days, num(s.Last30S))
	}
	r.wantCounts("the other printer", r.get(queueOnly, ""), absent)

	// The hours of the printer's own counter are all of its life.
	if _, err := r.lifetime.Set(t.Context(), 3600, r.now); err != nil {
		t.Fatal(err)
	}
	if s := r.get("prt_real", ""); num(s.TotalS) != "3600" || !s.TimeSince.IsZero() || num(s.Prints) != "0" {
		t.Errorf("with the printer's counter: %s, since %v", counts(s), s.TimeSince)
	}

	if err := r.store.SavePrintTally(t.Context(), "prt_real", &domain.PrintTally{Job: "a", AddedG: 7.5}); err != nil {
		t.Fatal(err)
	}
	if s := r.get("prt_real", ""); s.FilamentG == nil || *s.FilamentG != 7.5 || s.FilamentSince.IsZero() {
		t.Errorf("filament %v since %v", s.FilamentG, s.FilamentSince)
	}
	if s := r.get(queueOnly, ""); s.FilamentG != nil {
		t.Errorf("filament of another printer: %v", *s.FilamentG)
	}
}

// A print over midnight counts for each day, and a day has as many hours as it has
// there.
func testStatsDays(t *testing.T, dsn string) {
	r := newStatsRig(t, dsn)
	utc := func(s string) time.Time {
		t.Helper()
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	task := func(id, begin, end string) domain.HistoryTask {
		return domain.HistoryTask{TaskID: id, BeginTime: utc(begin).Unix(), EndTime: utc(end).Unix(), TaskStatus: 1}
	}
	r.now = utc("2026-11-02T18:00:00Z") // noon in Chicago, a day after the clocks went back
	r.tasks = []domain.HistoryTask{
		task("first", "2026-10-28T12:00:00Z", "2026-10-28T13:00:00Z"),
		task("long", "2026-11-01T03:00:00Z", "2026-11-02T07:00:00Z"), // 22:00 on the 31st to 01:00 on the 2nd
	}
	r.sync()
	days := func(tz string) map[string]int64 {
		t.Helper()
		s := r.get("prt_real", tz)
		out, sum := map[string]int64{}, int64(0)
		for i, d := range s.Days {
			if i > 0 && d.Date <= s.Days[i-1].Date {
				t.Errorf("%s after %s", d.Date, s.Days[i-1].Date)
			}
			out[d.Date] = d.DurationS
			sum += d.DurationS
		}
		if num(s.Last30S) != fmt.Sprint(sum) {
			t.Errorf("%s: %s s in 30 days, want %d", tz, num(s.Last30S), sum)
		}
		return out
	}
	// The 28th is known only since noon.
	for tz, want := range map[string]map[string]int64{
		"America/Chicago": {"2026-10-29": 0, "2026-10-30": 0, "2026-10-31": 2 * 3600, "2026-11-01": 25 * 3600, "2026-11-02": 3600},
		"":                {"2026-10-29": 0, "2026-10-30": 0, "2026-10-31": 0, "2026-11-01": 21 * 3600, "2026-11-02": 7 * 3600},
		"Asia/Tokyo":      {"2026-10-29": 0, "2026-10-30": 0, "2026-10-31": 0, "2026-11-01": 12 * 3600, "2026-11-02": 16 * 3600, "2026-11-03": 0},
	} {
		if got := days(tz); !maps.Equal(got, want) {
			t.Errorf("%q: %v, want %v", tz, got, want)
		}
	}
	r.now = utc("2026-12-20T00:00:00Z")
	if got := days(""); len(got) != 30 || got["2026-11-21"] != 0 || got["2026-12-20"] != 0 {
		t.Errorf("%d days, want 30: %v", len(got), got)
	}
	for _, tz := range []string{"Local", "Nowhere/Land", "../../etc/passwd"} {
		if _, err := r.stats.Stats(t.Context(), domain.Caller{}, "prt_real", tz); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("tz %q: %v", tz, err)
		}
	}
}

// A print that the queue and the printer both know of counts once, however often
// it is read.
func testStatsDedup(t *testing.T, dsn string) {
	r := newStatsRig(t, dsn)
	now := r.now.Add(72 * time.Hour).Truncate(time.Second)
	r.now = now
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	kim := domain.Person{Issuer: "https://id.example.com", Subject: "usr_kim", Name: "Kim"}
	const attempt = "attempt_01234567-89ab-cdef-0123-456789abcdef"
	r.tasks = []domain.HistoryTask{
		{TaskID: "u1", BeginTime: ago(600).Unix(), EndTime: ago(540).Unix(), TaskStatus: 1},
		{TaskID: "by-hand", BeginTime: ago(500).Unix(), EndTime: ago(490).Unix(), TaskStatus: 2},
		{TaskID: "renamed", TaskName: "/" + domain.AttemptFilename(attempt), BeginTime: ago(450).Unix(), EndTime: ago(440).Unix(), TaskStatus: 1},
		{TaskID: "no-uuid", BeginTime: ago(400).Unix(), EndTime: ago(370).Unix(), TaskStatus: 1},
	}
	r.add("prt_real", kim, domain.JobCompleted, "u1", ago(601), ago(530), nil)
	// The clocks are an hour apart, and the printer did not say which ID it gave it.
	r.add("prt_real", kim, domain.JobCompleted, "", ago(390), ago(380), func(j *domain.PrintJob) { j.AttemptID = attempt })
	r.add("prt_real", kim, domain.JobCompleted, "", ago(399), ago(370), nil)  // the same print as no-uuid
	r.add("prt_real", kim, domain.JobCancelled, "u9", ago(100), ago(80), nil) // the history does not have it yet
	r.add("prt_real", kim, domain.JobCancelled, "", time.Time{}, time.Time{}, nil)
	r.sync()
	const want = "5 prints, 3 finished, 2 stopped, 7800 s in total" // 60 + 10 + 10 + 30 + 20 min
	s := r.get("prt_real", "")
	r.wantCounts("both", s, want)
	if u := s.TopUsers.Entries; len(u) != 1 || u[0] != (service.UserUsage{DisplayName: "Kim", DurationS: 120 * 60, Prints: 4}) {
		t.Errorf("people %+v", u)
	}
	r.sync()
	r.tasks = append(r.tasks, domain.HistoryTask{TaskID: "u9", BeginTime: ago(100).Unix(), EndTime: ago(80).Unix(), TaskStatus: 3})
	r.sync()
	r.wantCounts("read again", r.get("prt_real", ""), want)

	// Only the queue knows of a bridged printer's prints. Where the end of one is not
	// known, the time counts anew after it.
	r.add(queueOnly, kim, domain.JobCompleted, "u1", ago(300), ago(290), nil)
	r.wantCounts("a bridged printer", r.get(queueOnly, ""), "1 prints, 1 finished, 0 stopped, 600 s in total")
	r.add(queueOnly, kim, domain.JobFailed, "u2", ago(200), time.Time{}, func(j *domain.PrintJob) { j.UpdatedAt = ago(150) })
	r.add(queueOnly, kim, domain.JobCompleted, "u3", ago(100), ago(95), nil)
	s = r.get(queueOnly, "")
	r.wantCounts("an end that is not known", s, "3 prints, 2 finished, 1 stopped, 300 s in total")
	if !s.PrintsSince.Equal(ago(300)) || !s.TimeSince.Equal(ago(150)) {
		t.Errorf("prints since %v, time since %v", s.PrintsSince, s.TimeSince)
	}
	for _, d := range s.Days {
		if d.Date == ago(200).UTC().Format(time.DateOnly) {
			t.Errorf("the day of a print whose time is not known is given: %+v", d)
		}
	}
	// One that runs is in neither, and one that may run makes the time unknown.
	r.add(queueOnly, kim, domain.JobDispatchUnknown, "u4", ago(5), time.Time{}, nil)
	r.wantCounts("it may run", r.get(queueOnly, ""), "4 prints, 2 finished, 1 stopped, absent s in total")
	r.wantCounts("the first printer", r.get("prt_real", ""), want)
}

// People are told apart by their issuer and subject, and nobody else is listed.
func testStatsPeople(t *testing.T, dsn string) {
	r := newStatsRig(t, dsn)
	r.now = r.now.Add(time.Hour)
	print := func(issuer, subject, name string, minutes int) {
		start := r.now.Add(-time.Duration(minutes) * time.Minute)
		r.add(queueOnly, domain.Person{Issuer: issuer, Subject: subject, Name: name}, domain.JobCompleted, "", start, r.now, nil)
	}
	const a, b = "https://a.example", "https://b.example"
	print(a, "usr_1", "Kim", 50) // the same subject, and the same name, of two issuers
	print(b, "usr_1", "Kim", 40)
	print(a, "usr_2", "", 30)
	print(a, "usr_3", "usr_3", 20)
	print(a, "usr_4", "lee@example.com", 10)
	print(a, "usr_5", "Sixth", 5)
	print("", "", "", 59)          // an agent's
	print("", "service-7", "", 58) // no issuer, no person
	r.add(queueOnly, domain.Person{Issuer: a, Subject: "usr_1", Name: "Kim Lee"}, domain.JobCancelled, "", r.now.Add(-time.Minute), r.now, nil)
	got := r.get(queueOnly, "").TopUsers.Entries
	want := []service.UserUsage{
		{DisplayName: "Kim Lee", DurationS: 51 * 60, Prints: 2}, {DisplayName: "Kim", DurationS: 40 * 60, Prints: 1},
		{DisplayName: "Former member", DurationS: 30 * 60, Prints: 1}, {DisplayName: "Former member", DurationS: 20 * 60, Prints: 1},
		{DisplayName: "Former member", DurationS: 10 * 60, Prints: 1},
	}
	if !slices.Equal(got, want) {
		t.Errorf("people %+v, want %+v", got, want)
	}
	if n := len(r.get("prt_real", "").TopUsers.Entries); n != 0 {
		t.Errorf("%d people of another printer", n)
	}
	r.deny[domain.PermQueueRead] = true
	if s := r.get(queueOnly, ""); s.TopUsers != nil || s.Prints == nil {
		t.Errorf("without queue:read: %+v", s)
	}
}

// The filament of a print counts once, by how the print ended, and that of a file
// that says too little not at all.
func testStatsFilament(t *testing.T, dsn string) {
	r := newStatsRig(t, dsn)
	r.gcode["art_good"] = "M83\n;LAYER_CHANGE\n;TYPE:Outer wall\nG1 X1 E10\n;TYPE:Support\nG1 X1 E4\n;LAYER_CHANGE\n;TYPE:Prime tower\nG1 X1 E1\n" +
		";TYPE:Outer wall\nG1 X1 E20\n; filament used [mm] = 35\n; filament used [g] = 35\n"
	r.gcode["art_bad"] = "G28\nG1 X1 Y1\n"
	start := r.now.Add(time.Hour)
	r.now = start.Add(5 * time.Hour)
	add := func(i int, status domain.JobStatus, file string, layer int) {
		at := start.Add(time.Duration(i) * time.Hour)
		r.add(queueOnly, domain.Person{}, status, "", at, at.Add(time.Minute), func(j *domain.PrintJob) { j.PrintableArtifactID, j.LastLayer = file, layer })
	}
	add(0, domain.JobCompleted, "art_bad", 2)
	add(1, domain.JobCompleted, "art_gone", 2)
	add(2, domain.JobCancelled, "art_good", 0) // nobody knows how far it got
	for range 2 {
		if err := r.stats.ProfileFilament(t.Context(), queueOnly); err != nil {
			t.Fatal(err)
		}
	}
	if f := r.get(queueOnly, "").Efficiency; f != nil {
		t.Errorf("filament %+v of prints that cannot be read", f)
	}
	add(3, domain.JobCompleted, "art_good", 0)
	add(4, domain.JobCancelled, "art_good", 1)
	for range 2 {
		if err := r.stats.ProfileFilament(t.Context(), queueOnly); err != nil {
			t.Fatal(err)
		}
	}
	want := domain.PrintFilament{PartG: 30, SupportsG: 4, FailedG: 14, PurgeG: 1}
	f := r.get(queueOnly, "").Efficiency
	if f == nil || f.PrintFilament != want || !f.Since.Equal(start.Add(3*time.Hour).Truncate(time.Microsecond)) {
		t.Errorf("filament %+v, want %+v", f, want)
	}
	if f := r.get("prt_real", "").Efficiency; f != nil {
		t.Errorf("filament of another printer: %+v", f)
	}
}

// send is a request as somebody, with the answer as it is.
func (r *credentialRig) send(method, path, token, body string) (int, []byte) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.url+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if got := resp.Header.Get("Cache-Control"); got != "private, no-store" && resp.StatusCode != 403 && strings.HasPrefix(path, "/v1/printers/") {
		r.t.Errorf("%s %s: Cache-Control %q", method, path, got)
	}
	r.mu.Lock()
	if strings.HasPrefix(path, "/v1/printers") {
		r.answers.Write(b)
	}
	r.mu.Unlock()
	return resp.StatusCode, b
}

func (r *credentialRig) stats(printerID, token string) *replicatorv1.PrinterStatsResponse {
	r.t.Helper()
	status, b := r.send(http.MethodGet, "/v1/printers/"+printerID+"/stats", token, "")
	out := &replicatorv1.PrinterStatsResponse{}
	if err := protojson.Unmarshal(b, out); status != 200 || err != nil {
		r.t.Fatalf("the statistics of %s: HTTP %d %s, %v\n%s", printerID, status, b, err, r.log)
	}
	return out
}

func (r *credentialRig) credentialAnswers() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.answers.String()
}

const operatorToken = "static-0123456789-0123456789-operator"

// testStatsAccess: each caller of the daemon gets only what they may, and nothing
// says who anybody or where a printer is.
func testStatsAccess(t *testing.T, dsn string) {
	iss := oidctest.New(t)
	seed := newStatsRig(t, dsn)
	// Everything is in the past of the daemon's clock.
	start := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	seed.add("prt_real", domain.Person{Issuer: iss.URL, Subject: "usr_secret_id", Name: "Kim"}, domain.JobCompleted, "u1", start, start.Add(time.Hour), nil)
	if err := seed.store.Close(); err != nil {
		t.Fatal(err)
	}
	r := startCredentials(t, iss, dsn, func(cfg *ServerConfig) {
		cfg.OperatorToken = config.NewSecret(operatorToken)
		cfg.FakePrinters = []string{"prt_fake"}
		one := []string{"prt_real"}
		cfg.OIDC.Grants = append(cfg.OIDC.Grants,
			config.OIDCGrant{Subject: "usr_reader", Printers: one, Permissions: []string{domain.PermStatusRead, domain.PermQueueRead}},
			config.OIDCGrant{Subject: "usr_keeper", Printers: one, Permissions: []string{domain.PermStatusRead, domain.PermPrinterConfigure}},
		)
	})
	r.testDaemon.mu.Lock()
	r.testDaemon.answers = map[int]string{int(printer.MethodGetHistoryTask): fmt.Sprintf(
		`{"history_task_list":[{"task_id":"u1","task_name":"secret-part.gcode","begin_time":%d,"end_time":%d,"task_status":1}]}`, start.Unix(), start.Add(time.Hour).Unix())}
	r.testDaemon.mu.Unlock()
	r.bridge(r.token("usr_kim", "user"), hello(false))
	changed := time.Now()
	r.saved(printertest.AccessCode, false, true)
	kim := r.token("usr_kim", "user")
	r.within("the history", func() bool { return r.stats("prt_real", kim).PrintsTotal != nil })

	type sees struct{ users, configure, credentials bool }
	for name, c := range map[string]struct {
		token string
		want  sees
	}{
		"everything":       {kim, sees{true, true, true}},
		"status":           {r.token("usr_status", "user"), sees{}},
		"queue":            {r.token("usr_reader", "user"), sees{users: true}},
		"configure":        {r.token("usr_keeper", "user"), sees{configure: true, credentials: true}},
		"operator":         {operatorToken, sees{users: true}},
		"an agent with *":  {r.token("flow-worker", "agent"), sees{users: true}},
		"a service with *": {r.token("flow-worker", "service"), sees{users: true}},
	} {
		s := r.stats("prt_real", c.token)
		if got := (sees{s.TopUsers != nil, s.CanConfigure, s.CredentialsUpdatedAt != nil}); got != c.want {
			t.Errorf("%s: sees %+v, want %+v", name, got, c.want)
		}
		if s.GetPrintsTotal() != 1 || s.GetPrintsFinished() != 1 || s.PrintsStoppedOrFailed == nil || s.GetPrintTimeTotalS() != 3600 || s.FilamentTotalG != nil {
			t.Errorf("%s: %v", name, s)
		}
		if u := s.GetTopUsers().GetEntries(); c.want.users && (len(u) != 1 || u[0].GetDisplayName() != "Kim" || u[0].GetDurationS() != 3600 || u[0].GetPrintCount() != 1) {
			t.Errorf("%s: people %v", name, u)
		}
		if at := s.GetCredentialsUpdatedAt().AsTime(); c.want.credentials && (at.Before(changed.Add(-time.Second)) || at.After(time.Now().Add(time.Second))) {
			t.Errorf("%s: the access code changed at %v", name, at)
		}
	}
	// A bridge keeps the access code of its printer, and nothing says when it changed.
	if s := r.stats(bridged, kim); !s.GetCanConfigure() || s.CredentialsUpdatedAt != nil || s.TopUsers == nil || len(s.GetTopUsers().GetEntries()) != 0 || s.PrintsTotal != nil || s.PrintTimeTotalS != nil {
		t.Errorf("a bridged printer: %v", s)
	}
	list := &replicatorv1.ListPrintersResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers", nil, list), 200)
	for _, p := range list.GetPrinters() {
		if want := p.GetPrinterId() == "prt_real"; (p.PrintTimeTotalS != nil) != want || want && p.GetPrintTimeTotalS() != 3600 {
			t.Errorf("the list has %v", p)
		}
	}

	// A printer that one may not read does not exist.
	_, want := r.send(http.MethodGet, "/v1/printers/prt_none/stats", kim, "")
	for name, c := range map[string][2]string{
		"no status:read":     {"prt_real", r.token("usr_queue", "user")},
		"only configure":     {"prt_real", r.token("usr_configure", "user")},
		"no grant":           {"prt_real", r.token("usr_nobody", "user")},
		"another printer":    {bridged, r.token("usr_reader", "user")},
		"none, a bad zone":   {"prt_none?tz=Nowhere", kim},
		"no grant, bad zone": {"prt_real?tz=Nowhere", r.token("usr_nobody", "user")},
		"not an ID":          {"not-an-id", kim},
	} {
		id, query, _ := strings.Cut(c[0], "?")
		if status, got := r.send(http.MethodGet, "/v1/printers/"+id+"/stats?"+query, c[1], ""); status != 404 || !bytes.Equal(got, want) {
			t.Errorf("%s: HTTP %d %s, want 404 %s", name, status, got, want)
		}
	}
	for path, status := range map[string]int{"?tz=Nowhere%2FLand": 400, "?tz=Local": 400, "?tz=America%2FChicago": 200} {
		if got, b := r.send(http.MethodGet, "/v1/printers/prt_real/stats"+path, kim, ""); got != status {
			t.Errorf("%s: HTTP %d %s, want %d", path, got, b, status)
		}
	}
	if status, _ := r.send(http.MethodGet, "/v1/printers/prt_real/stats", "", ""); status != 401 {
		t.Errorf("without a token: HTTP %d, want 401", status)
	}
	if status, _ := r.send(http.MethodPost, "/v1/printers/prt_real/stats", kim, "{}"); status != 403 {
		t.Errorf("a write: HTTP %d, want 403", status)
	}
	r.wantNoLeak()
	for _, private := range []string{iss.URL, "usr_secret_id", "secret-part", "pjob_"} {
		if strings.Contains(r.credentialAnswers(), private) {
			t.Errorf("an answer holds %q", private)
		}
	}
}

// TestMaintenanceDoneScopedHuman: only a person who is there in person and may
// configure this very printer says that its maintenance is done.
func TestMaintenanceDoneScopedHuman(t *testing.T) {
	t.Parallel()
	for name, dsn := range databases(t) {
		t.Run(name, func(t *testing.T) { testMaintenanceDone(t, dsn) })
	}
}

func testMaintenanceDone(t *testing.T, dsn string) {
	iss := oidctest.New(t)
	const static = "static-0123456789-0123456789-0123456789-"
	r := startCredentials(t, iss, dsn, func(cfg *ServerConfig) {
		both := []string{"prt_real", bridged}
		cfg.OperatorToken = config.NewSecret(operatorToken)
		cfg.StatusReaders = []config.StatusReader{{Name: "dash", Token: config.NewSecret(static + "reader"), Printers: both}}
		cfg.QueueClients = []config.QueueClient{{Name: "queue", Token: config.NewSecret(static + "queue"), Permissions: domain.QueuePermissions, Printers: both}}
		cfg.Clients = []config.Client{{Name: "svc", Token: config.NewSecret(static + "client"), Permissions: append([]string{domain.PermStatusRead}, domain.QueuePermissions...), Printers: both}}
	})
	r.bridge(r.token("usr_kim", "user"), hello(false))
	kim := r.token("usr_kim", "user")
	if got := r.stats("prt_real", kim).GetMaintenance(); len(got) != 0 {
		t.Errorf("maintenance without any: %v", got)
	}
	for path, body := range map[string]string{
		"PUT /v1/lifetime":             `{"baseline_s": 360000}`,
		"PUT /v1/maintenance/interval": `{"interval_h": 30}`,
	} {
		method, path, _ := strings.Cut(path, " ")
		if status, b := r.send(method, path, operatorToken, body); status != 200 {
			t.Fatalf("%s: HTTP %d %s", path, status, b)
		}
	}
	for _, task := range []string{"Grease the rods", "grease the rods ", "Check the belts"} {
		b, _ := json.Marshal(map[string]any{"task": task, "at": "2026-01-02T03:04:05Z", "lifetime_s": 1000})
		if status, out := r.send(http.MethodPost, "/v1/maintenance/log", operatorToken, string(b)); status != 200 {
			t.Fatalf("HTTP %d %s", status, out)
		}
	}
	items := func() map[string]*replicatorv1.MaintenanceItem {
		out := map[string]*replicatorv1.MaintenanceItem{}
		for _, i := range r.stats("prt_real", kim).GetMaintenance() {
			out[strings.ToLower(strings.TrimSpace(i.GetLabel()))] = i
		}
		return out
	}
	before := items()
	svc, rods := before["service the printer"], before["grease the rods"]
	if len(before) != 3 || svc.GetDueInHours() != 20 || svc.GetDueNow() || svc.LastDoneAt != nil || rods.DueInHours != nil || rods.GetLastDoneAt().AsTime().Year() != 2026 {
		t.Fatalf("maintenance %v", before)
	}
	done := func(id, task string) string { return "/v1/printers/" + id + "/maintenance/" + task + "/done" }

	stored := func() string {
		db := r.db()
		defer func() { _ = db.Close() }()
		var records, log, events int
		if err := db.QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM maintenance_records), (SELECT COUNT(*) FROM maintenance_log),
			(SELECT COUNT(*) FROM state_transitions WHERE trigger = 'maintenance_done')`).Scan(&records, &log, &events); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d services, %d entries, %d events", records, log, events)
	}
	const was = "0 services, 3 entries, 0 events"
	if got := stored(); got != was {
		t.Fatalf("%s, want %s", got, was)
	}
	_, want := r.send(http.MethodPost, done("prt_none", "service"), kim, "{}")
	for name, token := range map[string]string{
		"agent with *":     r.token("flow-worker", "agent"),
		"service with *":   r.token("flow-worker", "service"),
		"worker with *":    r.token("flow-worker", "worker"),
		"API key with *":   r.token("usr_kim", "api_key"),
		"on behalf with *": iss.Sign("ed", oidctest.Claims{"sub": "usr_kim", "type": "user", "act": map[string]any{"sub": "flow-worker"}}),
		"another printer":  r.token("usr_elsewhere", "user"),
		"status only":      r.token("usr_status", "user"),
		"queue only":       r.token("usr_queue", "user"),
		"bridge only":      r.token("usr_bridge", "user"),
		"no grant":         r.token("usr_nobody", "user"),
		"operator":         operatorToken, "status token": static + "reader", "queue token": static + "queue", "client token": static + "client",
	} {
		for _, id := range []string{"prt_real", bridged, "prt_none"} {
			for _, body := range []string{"{}", `{"note":`, `{"note":"` + strings.Repeat("x", 501) + `"}`} { // it is not looked at
				if status, got := r.send(http.MethodPost, done(id, svc.GetTaskId()), token, body); status != 404 || !bytes.Equal(got, want) {
					t.Errorf("%s at %s: HTTP %d %s, want 404 %s", name, id, status, got, want)
				}
			}
		}
	}
	// A person who may does not learn more of what there is not.
	for _, path := range []string{done("prt_real", "none"), done(bridged, "service"), done("not-an-id", "service")} {
		if status, got := r.send(http.MethodPost, path, kim, `{"note":`); status != 404 || !bytes.Equal(got, want) {
			t.Errorf("%s: HTTP %d %s, want 404", path, status, got)
		}
	}
	for _, token := range []string{"", "nonsense"} {
		if status, _ := r.send(http.MethodPost, done("prt_real", "service"), token, "{}"); status != 401 {
			t.Errorf("without a valid token: HTTP %d, want 401", status)
		}
	}
	for _, body := range []string{
		`{"note":"` + strings.Repeat("é", 501) + `"}`, `{"done_by":"usr_eve"}`, `{"last_done_at":"2026-01-01T00:00:00Z"}`, `{"note":"a\u0000b"}`, `{"note":5}`, `[`,
		`{"note":"` + strings.Repeat("x", 20000) + `"}`,
	} {
		if status, got := r.send(http.MethodPost, done("prt_real", "service"), kim, body); status != 400 {
			t.Errorf("%.40s: HTTP %d %s, want 400", body, status, got)
		}
	}
	if got := stored(); got != was {
		t.Errorf("after refusals only: %s, want %s", got, was)
	}

	// The explicit permission is enough, and "*" is too. A body is not needed.
	note := strings.Repeat("🛠", 500)
	for _, c := range []struct{ token, task, body string }{
		{r.token("usr_configure", "user"), svc.GetTaskId(), `{"note":"` + note + `"}`},
		{kim, rods.GetTaskId(), ""},
	} {
		start := time.Now().Add(-time.Second).Truncate(time.Second)
		status, b := r.send(http.MethodPost, done("prt_real", c.task), c.token, c.body)
		out := &replicatorv1.MarkMaintenanceDoneResponse{}
		if err := protojson.Unmarshal(b, out); status != 200 || err != nil {
			t.Fatalf("HTTP %d %s, %v\n%s", status, b, err, r.log)
		}
		if at := out.GetItem().GetLastDoneAt().AsTime(); out.GetItem().GetTaskId() != c.task || at.Before(start) || at.After(time.Now()) {
			t.Errorf("the answer is %v", out)
		}
	}
	after := items()
	if len(after) != 3 || after["service the printer"].LastDoneAt == nil || after["grease the rods"].GetLastDoneAt().AsTime().Equal(rods.GetLastDoneAt().AsTime()) ||
		after["check the belts"].GetLastDoneAt().AsTime() != before["check the belts"].GetLastDoneAt().AsTime() {
		t.Errorf("maintenance %v", after)
	}
	if got := stored(); got != "1 services, 4 entries, 2 events" {
		t.Errorf("after two tasks: %s", got)
	}
	db := r.db()
	var who, meta, kept string
	if err := db.QueryRowContext(t.Context(), `SELECT actor_issuer || ' ' || actor_subject || ' ' || actor_type, metadata_json FROM state_transitions
		WHERE trigger = 'maintenance_done' AND printer_id = 'prt_real' AND entity_type = 'printer' ORDER BY id LIMIT 1`).Scan(&who, &meta); err != nil {
		t.Fatal(err)
	}
	if who != iss.URL+" usr_configure human" || meta != `{"task_id":"service"}` {
		t.Errorf("the audit log has %q with %s", who, meta)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT note FROM maintenance_records`).Scan(&kept); err != nil || kept != note {
		t.Errorf("the note is %q, %v", kept, err)
	}
	r.wantNoLeak()
	if strings.Contains(r.credentialAnswers(), iss.URL) || strings.Contains(r.credentialAnswers(), "usr_") {
		t.Error("an answer says who did it")
	}
}

// A print from the queue counts for the person who added it, or has it started
// where an agent added it, with its time.
func TestPrintCountsForPerson(t *testing.T) {
	t.Parallel()
	iss := oidctest.New(t)
	r := startCC2At(t, iss, func(cfg *ServerConfig) {
		cfg.Actuation, cfg.SpoolDir, cfg.FilamentInterval = true, t.TempDir(), 50*time.Millisecond
		cfg.OIDC.Grants = append(cfg.OIDC.Grants, config.OIDCGrant{Subject: "agent-7", Printers: []string{"*", "unassigned"}, Permissions: []string{"*"}})
	})
	named := func(name string) string {
		return iss.Sign("ed", oidctest.Claims{"sub": "usr_kim", "type": "user", "name": name, "email": "kim@example.com"})
	}
	stats := func() *replicatorv1.PrinterStatsResponse {
		out := &replicatorv1.PrinterStatsResponse{}
		r.want(r.do(http.MethodGet, "/v1/printers/prt_real/stats", nil, out), 200)
		return out
	}
	r.person = named("Kim")
	first := r.enqueue()
	file := r.print(first)
	r.report(cc2State(domain.StatePrinting, domain.SubCompleted, file))
	r.awaitJob(first, "COMPLETED")
	if u := stats().GetTopUsers().GetEntries(); len(u) != 1 || u[0].GetDisplayName() != "Kim" || u[0].GetPrintCount() != 1 {
		t.Errorf("people %v", u)
	}

	var second string
	r.as(iss.Sign("ed", oidctest.Claims{"sub": "agent-7", "type": "agent", "name": "Robot"}), func() { second = r.enqueue() })
	r.person = named("Kim Lee")
	file = r.print(second)
	r.report(cc2State(domain.StatePrinting, domain.SubStopped, file))
	r.report(cc2State(domain.StateIdle, 0, "")) // which does not say what became of it
	r.awaitJob(second, "DISPATCH_UNKNOWN")
	if s := stats(); s.GetPrintsTotal() != 2 || s.GetPrintsFinished() != 1 || s.GetPrintsStoppedOrFailed() != 0 || s.PrintTimeTotalS == nil {
		t.Errorf("nobody knows yet how it ended: %v", s)
	}
	r.want(r.post(second, "reconcile-dispatch", map[string]any{"printer_id": "prt_real", "outcome": notRunning}), 200)
	if s := stats(); s.GetPrintsTotal() != 2 || s.GetPrintsStoppedOrFailed() != 1 {
		t.Errorf("after a person looked: %v", s)
	}
	third := r.enqueue() // it never starts
	r.want(r.post(third, "cancel", nil), 200)
	if u := stats().GetTopUsers().GetEntries(); len(u) != 1 || u[0].GetDisplayName() != "Kim Lee" || u[0].GetPrintCount() != 2 {
		t.Errorf("people %v", u)
	}
}
