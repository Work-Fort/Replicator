package service

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/qmuntal/stateless"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// testPrinter is the printer of these tests. The services must name it with
// every request to the store.
const testPrinter = "prt_test"

func checkTestPrinter(id string) error {
	if id != testPrinter {
		return fmt.Errorf("printer %q, want %q", id, testPrinter)
	}
	return nil
}

// memStore is a stub of the storage ports: everything in maps.
type memStore struct {
	ledger      float64 // the filament of all prints
	mu          sync.Mutex
	spools      map[[2]int]domain.SpoolUsage
	tally       *domain.PrintTally
	fallbacks   []*domain.JamFallback
	transitions []string
	// failCreate fails CreateJamFallback.
	failCreate error
	// onSave, if set, is told every saved tally (for tests of a worker).
	onSave func(domain.SpoolUsage)
}

func newMemStore() *memStore { return &memStore{spools: map[[2]int]domain.SpoolUsage{}} }

// The stub is used through the ports it implements.
var _ domain.SpoolStore = (*memStore)(nil)
var _ domain.JamFallbackStore = (*memStore)(nil)

func (m *memStore) ListSpools(_ context.Context, printerID string) ([]*domain.SpoolUsage, error) {
	if err := checkTestPrinter(printerID); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*domain.SpoolUsage
	for _, u := range m.spools {
		out = append(out, &u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CanvasID != out[j].CanvasID {
			return out[i].CanvasID < out[j].CanvasID
		}
		return out[i].TrayID < out[j].TrayID
	})
	return out, nil
}

func (m *memStore) GetSpool(_ context.Context, printerID string, canvasID, trayID int) (*domain.SpoolUsage, error) {
	if err := checkTestPrinter(printerID); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.spools[[2]int{canvasID, trayID}]
	if !ok {
		return nil, fmt.Errorf("get spool: %w", domain.ErrNotFound)
	}
	return &u, nil
}

func (m *memStore) SaveSpool(_ context.Context, printerID string, u *domain.SpoolUsage) error {
	if err := checkTestPrinter(printerID); err != nil {
		return err
	}
	m.mu.Lock()
	m.spools[[2]int{u.CanvasID, u.TrayID}] = *u
	onSave := m.onSave
	m.mu.Unlock()
	if onSave != nil {
		onSave(*u)
	}
	return nil
}

func (m *memStore) GetPrintTally(_ context.Context, printerID string) (*domain.PrintTally, error) {
	if err := checkTestPrinter(printerID); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tally == nil {
		return nil, fmt.Errorf("get print tally: %w", domain.ErrNotFound)
	}
	p := *m.tally
	return &p, nil
}

func (m *memStore) SavePrintTally(_ context.Context, printerID string, p *domain.PrintTally) error {
	if err := checkTestPrinter(printerID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ledger += p.AddedG
	p.AddedG = 0
	c := *p
	m.tally = &c
	return nil
}

func (m *memStore) CreateJamFallback(_ context.Context, printerID string, c *domain.JamFallback) error {
	if err := checkTestPrinter(printerID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failCreate != nil {
		return m.failCreate
	}
	c.ID = fmt.Sprintf("chg_%d", len(m.fallbacks)+1)
	c.CreatedAt, c.UpdatedAt = time.Unix(1, 0), time.Unix(1, 0)
	stored := *c
	m.fallbacks = append(m.fallbacks, &stored)
	return nil
}

func (m *memStore) find(id string) *domain.JamFallback {
	for _, c := range m.fallbacks {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func (m *memStore) UpdateJamFallback(_ context.Context, printerID string, c *domain.JamFallback) error {
	if err := checkTestPrinter(printerID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := m.find(c.ID)
	if stored == nil {
		return domain.ErrNotFound
	}
	state := stored.State
	*stored = *c
	stored.State = state
	return nil
}

func (m *memStore) LatestJamFallback(_ context.Context, printerID string) (*domain.JamFallback, error) {
	if err := checkTestPrinter(printerID); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.fallbacks) == 0 {
		return nil, fmt.Errorf("latest spool change: %w", domain.ErrNotFound)
	}
	c := *m.fallbacks[len(m.fallbacks)-1]
	return &c, nil
}

func (m *memStore) JamFallbackStateAccessor(printerID, id string) func(context.Context) (stateless.State, error) {
	return func(context.Context) (stateless.State, error) {
		if err := checkTestPrinter(printerID); err != nil {
			return nil, err
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		c := m.find(id)
		if c == nil {
			return nil, domain.ErrNotFound
		}
		return c.State, nil
	}
}

func (m *memStore) JamFallbackStateMutator(printerID, id string) func(context.Context, stateless.State) error {
	return func(_ context.Context, s stateless.State) error {
		if err := checkTestPrinter(printerID); err != nil {
			return err
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		c := m.find(id)
		if c == nil {
			return domain.ErrNotFound
		}
		c.State = s.(domain.FallbackState)
		return nil
	}
}

func (m *memStore) LogTransition(_ context.Context, printerID string, _, _ string, from, to domain.FallbackState, trigger domain.FallbackTrigger, _ domain.Actor) error {
	if err := checkTestPrinter(printerID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.transitions = append(m.transitions, from.String()+">"+to.String()+"("+trigger.String()+")")
	return nil
}

// used returns the grams used of a slot of Canvas 0, -1 without a tally.
func (m *memStore) used(trayID int) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.spools[[2]int{0, trayID}]
	if !ok {
		return -1
	}
	return u.UsedG
}

func (m *memStore) spool(trayID int) domain.SpoolUsage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.spools[[2]int{0, trayID}]
}

func (m *memStore) changeList() []domain.JamFallback {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.JamFallback
	for _, c := range m.fallbacks {
		out = append(out, *c)
	}
	return out
}

// stubFiles is a stub domain.FileDetailReader: the files' filament weights.
type stubFiles struct {
	mu      sync.Mutex
	details map[string]domain.FileDetail
	err     error
	asked   int
}

func (f *stubFiles) FileDetail(_ context.Context, storage domain.Storage, name, _ string) (*domain.FileDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.err != nil {
		return nil, f.err
	}
	fd, ok := f.details[string(storage)+":"+name]
	if !ok {
		return nil, domain.ErrFileNotFound
	}
	return &fd, nil
}

// grams is a file on the internal storage with n filaments weighing g.
func grams(g float64, filaments int) domain.FileDetail {
	fd := domain.FileDetail{TotalFilamentUsed: g}
	for i := range filaments {
		fd.ColorMap = append(fd.ColorMap, domain.ColorMapEntry{T: i})
	}
	return fd
}

// announcements records the notifications a service hands over.
type announcements struct {
	mu   sync.Mutex
	sent []domain.Notification
}

func (a *announcements) add(n domain.Notification) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, n)
}

func (a *announcements) titles() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, n := range a.sent {
		out = append(out, n.Title)
	}
	return out
}

func (a *announcements) last() domain.Notification {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.sent) == 0 {
		return domain.Notification{}
	}
	return a.sent[len(a.sent)-1]
}

// Trays of the test Canvas.
func petg(id, status int) domain.Tray {
	return domain.Tray{TrayID: id, Status: status, Brand: "ACME", FilamentType: "PETG", FilamentName: "PETG Basic", FilamentColor: "#000000"}
}

func pla(id, status int) domain.Tray {
	return domain.Tray{TrayID: id, Status: status, Brand: "ACME", FilamentType: "PLA", FilamentName: "PLA Basic", FilamentColor: "#FF0000"}
}

func emptyTray(id int) domain.Tray { return domain.Tray{TrayID: id, Status: domain.TrayEmpty} }

func canvasOf(active int, trays ...domain.Tray) *domain.CanvasInfo {
	return &domain.CanvasInfo{ActiveTrayID: active, CanvasList: []domain.Canvas{{CanvasID: 0, Connected: 1, TrayList: trays}}}
}

// spoolStatus is a status of a printer with a Canvas.
type spoolStatus struct {
	state    domain.MachineState
	sub      int
	progress int
	file     string
	uuid     string
	codes    []int
	canvas   *domain.CanvasInfo
}

func (s spoolStatus) status() *domain.Status {
	st := &domain.Status{CanvasInfo: s.canvas}
	st.MachineStatus = domain.MachineStatus{Status: s.state, SubStatus: s.sub, Progress: s.progress, ExceptionStatus: s.codes}
	st.PrintStatus = domain.PrintStatus{Filename: s.file, UUID: s.uuid}
	return st
}

// accountAll feeds statuses to the tracking, in order.
func accountAll(t *testing.T, s *SpoolService, statuses ...spoolStatus) {
	t.Helper()
	for i, st := range statuses {
		if err := s.Account(t.Context(), st.status()); err != nil {
			t.Fatalf("status %d: %v", i, err)
		}
	}
}

func near(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }
