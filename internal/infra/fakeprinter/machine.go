package fakeprinter

import (
	"context"
	"io"
	"sync"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Machine is a simulated printer that the print queue can move, for tests. It
// does what a test tells it to and nothing by itself: the test connects it,
// answers its commands, and says what it reports.
type Machine struct {
	mu       sync.Mutex
	link     uint64 // the open connection, 0 for none
	upload   chan struct{}
	stopErr  error
	setErr   error
	sent     []string
	files    map[string][]byte
	starts   []domain.StartCommand
	replies  chan domain.StartReply
	sentNews chan struct{}
}

var _ domain.QueueDriver = (*Machine)(nil)

// NewMachine returns a machine without a connection.
func NewMachine() *Machine {
	return &Machine{files: map[string][]byte{}, sentNews: make(chan struct{})}
}

// Connect opens connection link, and Disconnect with 0 closes it.
func (m *Machine) Connect(link uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.link = link
}

// BlockUploads makes uploads wait until the returned function is called.
func (m *Machine) BlockUploads() (release func()) {
	c := make(chan struct{})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.upload = c
	return sync.OnceFunc(func() { close(c) })
}

// FailStops makes every emergency stop fail with err, nil for none.
func (m *Machine) FailStops(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopErr = err
}

// FailSettings makes every change of a setting fail with err.
func (m *Machine) FailSettings(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setErr = err
}

// Sent are the commands the machine got, in order.
func (m *Machine) Sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.sent...)
}

// Count is how often the machine got a command.
func (m *Machine) Count(command string) int {
	n := 0
	for _, c := range m.Sent() {
		if c == command {
			n++
		}
	}
	return n
}

// Await returns once the machine got a command n times, or with ctx's error.
func (m *Machine) Await(ctx context.Context, command string, n int) error {
	for {
		m.mu.Lock()
		news := m.sentNews
		m.mu.Unlock()
		if m.Count(command) >= n {
			return nil
		}
		select {
		case <-news:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// File returns the bytes of an uploaded file.
func (m *Machine) File(name string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.files[name]
}

// Starts are the starts the machine got.
func (m *Machine) Starts() []domain.StartCommand {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.StartCommand(nil), m.starts...)
}

// Reply answers the last start.
func (m *Machine) Reply(r domain.StartReply) {
	m.mu.Lock()
	c := m.replies
	m.mu.Unlock()
	c <- r
}

// note records a command. The caller holds mu.
func (m *Machine) note(command string) {
	m.sent = append(m.sent, command)
	close(m.sentNews)
	m.sentNews = make(chan struct{})
}

func (m *Machine) send(link uint64, command string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.link == 0 || link != m.link {
		return domain.ErrNotSent
	}
	m.note(command)
	return nil
}

// Upload implements domain.QueueDriver.
func (m *Machine) Upload(ctx context.Context, link uint64, f domain.PrintFile) error {
	if err := m.send(link, "upload"); err != nil {
		return err
	}
	m.mu.Lock()
	gate := m.upload
	m.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	b, err := io.ReadAll(f.Body)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[f.Name] = b
	m.note("uploaded")
	return nil
}

// SetAutoRefill implements domain.QueueDriver.
func (m *Machine) SetAutoRefill(_ context.Context, link uint64, _ bool) error {
	m.mu.Lock()
	err := m.setErr
	m.mu.Unlock()
	if err != nil {
		return err
	}
	return m.send(link, "auto_refill")
}

// SendStart implements domain.QueueDriver.
func (m *Machine) SendStart(link uint64, c domain.StartCommand) (<-chan domain.StartReply, error) {
	if err := m.send(link, "start"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.starts = append(m.starts, c)
	m.replies = make(chan domain.StartReply, 4)
	return m.replies, nil
}

// SendPause implements domain.QueueDriver.
func (m *Machine) SendPause(link uint64) error { return m.send(link, "pause") }

// SendResume implements domain.QueueDriver.
func (m *Machine) SendResume(link uint64) error { return m.send(link, "resume") }

// SendCancel implements domain.QueueDriver.
func (m *Machine) SendCancel(link uint64) error { return m.send(link, "cancel") }

// SendEmergencyStop implements domain.QueueDriver.
func (m *Machine) SendEmergencyStop(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopErr != nil {
		return m.stopErr
	}
	if m.link == 0 {
		return domain.ErrNotConnected
	}
	m.note("emergency_stop")
	return nil
}

// Report is what a Machine reports. The zero value is a printer that stands
// still.
type Report struct {
	State      domain.MachineState // 0: idle
	SubStatus  int
	Cause      domain.PauseCause
	Exceptions []int
	Fault      bool
	OwnUpload  bool
	File       string
	// AttemptID and UUID name the print, "" for what is not reported.
	AttemptID, UUID string
	// Omit leaves out fields of machine_status that the typed status has all
	// the same: how a field that was never sent, or is from before, looks.
	Omit []string
}

// Status is the report as a status.
func (r Report) Status() *domain.Status {
	if r.State == 0 {
		r.State = domain.StateIdle
	}
	st := &domain.Status{
		MachineStatus: domain.MachineStatus{Status: r.State, SubStatus: r.SubStatus, ExceptionStatus: r.Exceptions},
		PrintStatus:   domain.PrintStatus{Filename: r.File, UUID: r.UUID},
	}
	machine := map[string]any{
		"status": float64(r.State), "sub_status": float64(r.SubStatus),
		"pause_cause": string(r.Cause), "unresolved_fault": r.Fault, "own_upload": r.OwnUpload,
	}
	for _, key := range r.Omit {
		delete(machine, key)
	}
	st.Reported = map[string]any{"machine_status": machine, "print_status": map[string]any{"attempt_id": r.AttemptID}}
	return st
}

// Observe implements domain.QueueDriver. This printer takes a start once it
// has stopped (2504), and says why it paused: no real one is known to do
// either.
func (m *Machine) Observe(st *domain.Status) domain.DriverObservation {
	machine, _ := st.Reported["machine_status"].(map[string]any)
	print, _ := st.Reported["print_status"].(map[string]any)
	o := domain.DriverObservation{
		State: int(st.MachineStatus.Status), SubStatus: st.MachineStatus.SubStatus,
		Condition: domain.ConditionOf(st, true), ExceptionCodes: st.ExceptionCodes(), PrinterJobUUID: st.PrintStatus.UUID,
	}
	cause, _ := machine["pause_cause"].(string)
	o.PauseCause = domain.PauseCause(cause)
	o.Fault, _ = machine["unresolved_fault"].(bool)
	o.OwnUpload, _ = machine["own_upload"].(bool)
	o.AttemptID, _ = print["attempt_id"].(string)
	return o
}
