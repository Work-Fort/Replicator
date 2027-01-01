package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Limits of a command that is waited for.
const (
	bridgeUploadTimeout  = 30 * time.Minute
	bridgeSettingTimeout = 30 * time.Second
)

var (
	_ domain.QueueDriver        = (*bridgedPrinter)(nil)
	_ domain.ArtifactUploader   = (*bridgedPrinter)(nil)
	_ domain.ConnectionObserver = (*bridgedPrinter)(nil)
)

// bridgeCall is a command on its way.
type bridgeCall struct {
	cmd   domain.BridgeCommand
	begun bool // handed to the connection: from then on it may have got there
	// answer gets exactly one reply.
	answer chan domain.BridgeReply
}

// The methods from here to Reply are called with cm held.

// end answers a call for good.
func (s *BridgeSession) end(c *bridgeCall, outcome domain.BridgeOutcome, code string) {
	delete(s.calls, c.cmd.ID)
	c.answer <- domain.BridgeReply{CommandID: c.cmd.ID, Outcome: outcome, Code: code}
}

// withdraw takes back the calls that fit and were not written yet.
func (s *BridgeSession) withdraw(fits func(*bridgeCall) bool, code string) {
	s.waiting = slices.DeleteFunc(s.waiting, func(c *bridgeCall) bool {
		if !fits(c) {
			return false
		}
		s.end(c, domain.BridgeNotSent, code)
		return true
	})
}

// drop ends the calls for a connection that is over: those that were not written
// were certainly not sent, and of those that fit no more will be heard.
func (s *BridgeSession) drop(fits func(*bridgeCall) bool) {
	s.withdraw(func(*bridgeCall) bool { return true }, "disconnected")
	for _, c := range s.calls {
		if fits(c) {
			s.end(c, domain.BridgeUnknown, "disconnected")
		}
	}
}

// give hands a command for link over. The caller holds cm.
func (p *bridgedPrinter) give(link uint64, cmd domain.BridgeCommand) (*bridgeCall, error) {
	n := p.now
	switch {
	case n.session == nil || n.link == 0 || n.link != link:
		return nil, fmt.Errorf("%w: that connection to the printer is over", domain.ErrNotSent)
	case !n.allow:
		return nil, fmt.Errorf("%w: the printer is read-only", domain.ErrNotSent)
	}
	cmd.ID, cmd.SessionID = p.svc.cfg.NewCommandID(), n.session.ID
	cmd.LocalLinkGen, cmd.ConnectionGeneration = n.local, n.conn
	c := &bridgeCall{cmd: cmd, answer: make(chan domain.BridgeReply, 1)}
	n.session.calls[cmd.ID] = c
	if cmd.Verb == domain.BridgeEmergencyStop {
		n.session.waiting = slices.Insert(n.session.waiting, 0, c)
	} else {
		n.session.waiting = append(n.session.waiting, c)
	}
	select {
	case n.session.wake <- struct{}{}:
	default:
	}
	return c, nil
}

func (p *bridgedPrinter) send(link uint64, cmd domain.BridgeCommand) (*bridgeCall, error) {
	p.cm.Lock()
	defer p.cm.Unlock()
	return p.give(link, cmd)
}

// Wake gets a value when there may be a command to take.
func (s *BridgeSession) Wake() <-chan struct{} { return s.wake }

// Take returns the next command to write, or nil. Once it is taken, it counts as
// one that may have got to the printer until the bridge says otherwise.
func (s *BridgeSession) Take() *domain.BridgeCommand {
	s.p.cm.Lock()
	defer s.p.cm.Unlock()
	if len(s.waiting) == 0 {
		return nil
	}
	c := s.waiting[0]
	s.waiting = s.waiting[1:]
	c.begun = true
	cmd := c.cmd
	return &cmd
}

// Reply takes the bridge's answer to a command. One to a command that is not
// waited for, or was not written, changes nothing.
func (s *BridgeSession) Reply(r domain.BridgeReply) {
	s.p.cm.Lock()
	defer s.p.cm.Unlock()
	c := s.calls[r.CommandID]
	if c == nil || !c.begun {
		return
	}
	delete(s.calls, r.CommandID)
	if c.cmd.Verb != domain.BridgeStart {
		r.PrinterJobUUID = ""
	}
	if r.Outcome != domain.BridgeAccepted {
		s.p.svc.cfg.Logger.Warn("a bridge did not carry out a command", "printer_id", s.p.id, "verb", string(c.cmd.Verb), "outcome", string(r.Outcome), "code", r.Code)
	}
	c.answer <- r
}

// wait returns what became of a call, or takes it back when ctx is done first.
func (p *bridgedPrinter) wait(ctx context.Context, c *bridgeCall) domain.BridgeReply {
	select {
	case r := <-c.answer:
		return r
	case <-ctx.Done():
	}
	p.cm.Lock()
	defer p.cm.Unlock()
	if s := p.now.session; s != nil && s.ID == c.cmd.SessionID {
		s.withdraw(func(w *bridgeCall) bool { return w == c }, "withdrawn")
		delete(s.calls, c.cmd.ID)
	}
	select {
	case r := <-c.answer:
		return r
	default:
		return domain.BridgeReply{Outcome: domain.BridgeUnknown, Code: "timeout"}
	}
}

// failure is an answer as an error, nil if the command was accepted.
func failure(r domain.BridgeReply) error {
	switch r.Outcome {
	case domain.BridgeAccepted:
		return nil
	case domain.BridgeNotSent:
		return fmt.Errorf("%w: %s", domain.ErrNotSent, r.Code)
	case domain.BridgeRefused:
		return fmt.Errorf("%w by the printer: %s", domain.ErrRejected, r.Code)
	}
	return fmt.Errorf("it is not known what became of the command: %s", r.Code)
}

// ConnectionStored implements domain.ConnectionObserver.
func (p *bridgedPrinter) ConnectionStored(link, generation uint64) {
	p.cm.Lock()
	defer p.cm.Unlock()
	if p.now.link == link {
		p.now.conn = generation
	}
}

// Observe implements domain.QueueDriver. The bridge's driver has done it already.
func (p *bridgedPrinter) Observe(st *domain.Status) domain.DriverObservation {
	if st.Bridge == nil {
		return domain.DriverObservation{Condition: domain.ConditionUnknown}
	}
	return st.Bridge.Observation
}

// Upload implements domain.QueueDriver. No file goes over a bridge: see
// UploadArtifact.
func (p *bridgedPrinter) Upload(context.Context, uint64, domain.PrintFile) error {
	return fmt.Errorf("%w: a bridge fetches files itself", domain.ErrNotSent)
}

// UploadArtifact implements domain.ArtifactUploader, with a link that is good for
// this attempt only.
func (p *bridgedPrinter) UploadArtifact(ctx context.Context, conn uint64, attemptID string, a domain.Artifact) error {
	p.cm.Lock()
	s := p.now.session
	p.cm.Unlock()
	if s == nil {
		return fmt.Errorf("%w: no bridge is connected", domain.ErrNotSent)
	}
	ctx, cancel := context.WithTimeout(ctx, bridgeUploadTimeout)
	defer cancel()
	link, _, err := p.svc.cfg.Links.SignDownload(ctx, domain.DownloadGrant{
		Artifact: a, Disposition: domain.Attachment, ExpiresAt: p.svc.cfg.Now().Add(p.svc.cfg.LinkTTL), Host: s.host, AttemptID: attemptID,
	})
	if err != nil {
		return err
	}
	c, err := p.send(conn, domain.BridgeCommand{Verb: domain.BridgeUpload, File: &domain.BridgeFile{
		AttemptID: attemptID, Filename: domain.AttemptFilename(attemptID), SHA256: a.SHA256, SizeBytes: a.SizeBytes, URL: link,
	}})
	if err != nil {
		return err
	}
	return failure(p.wait(ctx, c))
}

// SetAutoRefill implements domain.QueueDriver.
func (p *bridgedPrinter) SetAutoRefill(ctx context.Context, conn uint64, on bool) error {
	ctx, cancel := context.WithTimeout(ctx, bridgeSettingTimeout)
	defer cancel()
	c, err := p.send(conn, domain.BridgeCommand{Verb: domain.BridgeSetAutoRefill, Enabled: on})
	if err != nil {
		return err
	}
	return failure(p.wait(ctx, c))
}

// SendStart implements domain.QueueDriver.
func (p *bridgedPrinter) SendStart(conn uint64, start domain.StartCommand) (<-chan domain.StartReply, error) {
	c, err := p.send(conn, domain.BridgeCommand{Verb: domain.BridgeStart, Start: &start})
	if err != nil {
		return nil, err
	}
	replies := make(chan domain.StartReply, 1)
	go func() { // it ends with the session at the latest
		defer close(replies)
		r := <-c.answer
		replies <- domain.StartReply{
			Accepted: r.Outcome == domain.BridgeAccepted, NotSent: r.Outcome == domain.BridgeNotSent,
			Lost:           r.Outcome != domain.BridgeAccepted && r.Outcome != domain.BridgeNotSent && r.Outcome != domain.BridgeRefused,
			PrinterJobUUID: r.PrinterJobUUID,
		}
	}()
	return replies, nil
}

// SendPause implements domain.QueueDriver.
func (p *bridgedPrinter) SendPause(conn uint64) error {
	_, err := p.send(conn, domain.BridgeCommand{Verb: domain.BridgePause})
	return err
}

// SendResume implements domain.QueueDriver.
func (p *bridgedPrinter) SendResume(conn uint64) error {
	_, err := p.send(conn, domain.BridgeCommand{Verb: domain.BridgeResume})
	return err
}

// SendCancel implements domain.QueueDriver.
func (p *bridgedPrinter) SendCancel(conn uint64) error {
	_, err := p.send(conn, domain.BridgeCommand{Verb: domain.BridgeCancel})
	return err
}

// SendEmergencyStop implements domain.QueueDriver. It overtakes the commands that
// were not written yet, which are then never sent. It succeeds only once the
// printer has accepted the stop: after anything else a person has to use the
// printer's own switch.
func (p *bridgedPrinter) SendEmergencyStop(ctx context.Context) error {
	p.cm.Lock()
	if s := p.now.session; s != nil {
		s.withdraw(func(*bridgeCall) bool { return true }, "emergency_stop")
	}
	link := p.now.link
	c, err := p.give(link, domain.BridgeCommand{Verb: domain.BridgeEmergencyStop})
	p.cm.Unlock()
	if err != nil {
		return err
	}
	if err := failure(p.wait(ctx, c)); err != nil {
		return errors.Join(domain.ErrStopNotSent, err)
	}
	return nil
}
