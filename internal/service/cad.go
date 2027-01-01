// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	// cadStepTimeout bounds one step. An orbit takes up to 30 s, and a page may
	// have to open the design first.
	cadStepTimeout = 90 * time.Second
	// cadCleanTimeout bounds what has to be done even if the caller is gone.
	cadCleanTimeout = 15 * time.Second
	cadSweepEvery   = 5 * time.Second
	// cadTakeoverGrace is how long a person who took over has to open the page
	// before the agent may claim the design again.
	cadTakeoverGrace = time.Minute
	// cadBindWithin is how long an agent has to bind a design that it started.
	cadBindWithin = 10 * time.Minute
)

// CADConfig is what a CADService works with. Logger, SweepEvery and BindWithin may be
// left out.
type CADConfig struct {
	Store    domain.CADStore
	Chat     domain.LiveDesigns
	Previews domain.CADPreviews
	Pages    domain.CADPages
	Logger   *slog.Logger
	// SweepEvery is how often Run compares the designs with Chat. 0: every 5 s.
	SweepEvery time.Duration
	// BindWithin is how old a design gets that is not bound. 0: 10 minutes.
	BindWithin time.Duration
}

// CADService runs the live CAD designs. An agent that started one models in it step
// by step; whoever may read the channel watches; and a person who may write there can
// take over and save. Chat decides who may do what in a channel, each time anew.
//
// The design is what the store has. A browser page proposes what a step makes of it,
// and that counts only once it is checked and stored.
type CADService struct {
	cfg CADConfig

	mu sync.Mutex
	// open has the designs that this process listens for.
	open map[string]*openCAD
	// opening is held while a design gets its address, so that no two get the same.
	opening chan struct{}
}

// openCAD is what the process keeps of a design.
type openCAD struct {
	step   chan struct{} // holds a value during a step
	cancel context.CancelFunc
	// starting is set until Chat knows the design, or its agent can bind it.
	starting bool
}

// NewCADService returns the service. Restore has to be called before it is used.
func NewCADService(cfg CADConfig) *CADService {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.SweepEvery <= 0 {
		cfg.SweepEvery = cadSweepEvery
	}
	if cfg.BindWithin <= 0 {
		cfg.BindWithin = cadBindWithin
	}
	return &CADService{cfg: cfg, open: map[string]*openCAD{}, opening: make(chan struct{}, 1)}
}

// CADView is a design as its readers see it.
type CADView struct {
	Design *domain.CADDesign
	// Viewers is how many pages show it, and Editing whether a person's page is
	// connected after a takeover.
	Viewers int
	Editing bool
}

// Restore listens again for the designs that were live when the process ended.
func (s *CADService) Restore(ctx context.Context) error {
	designs, err := s.cfg.Store.ListOpenCADDesigns(ctx)
	if err != nil {
		return err
	}
	for _, d := range designs {
		if !d.Live || d.LiveDesignID == "" && !d.Unbound() {
			continue // Run cleans up
		}
		if err := s.listen(ctx, d, false); err != nil {
			s.cfg.Logger.Error("a live design cannot be shown again", "design", d.ID, "error", err)
		}
	}
	return nil
}

// listen opens the design's pages, and sets its address if it has none.
func (s *CADService) listen(ctx context.Context, d *domain.CADDesign, starting bool) error {
	select {
	case s.opening <- struct{}{}:
		defer func() { <-s.opening }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if !starting {
		var err error
		if d, err = s.cfg.Store.GetCADDesign(ctx, d.ID); err != nil {
			return err
		}
		if !d.Live {
			return domain.ErrCADEnded
		}
	}
	others, err := s.cfg.Store.ListOpenCADDesigns(ctx)
	if err != nil {
		return err
	}
	var taken []int
	for _, o := range others {
		if o.ID != d.ID && o.Address.Port != 0 {
			taken = append(taken, o.Address.Port)
		}
	}
	at, err := s.cfg.Pages.Open(ctx, d.ID, d.State, d.Address.Port, taken)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.open[d.ID] = &openCAD{step: make(chan struct{}, 1), starting: starting}
	s.mu.Unlock()
	switch {
	case starting:
		d.Address = at
		err = s.cfg.Store.CreateCADDesign(ctx, d)
	case at != d.Address:
		// The store has the old address until Pylon has the new one.
		if err = s.cfg.Previews.Move(ctx, d.Preview, at); err == nil {
			_, err = s.change(ctx, d.ID, func(d *domain.CADDesign) error { d.Address = at; return nil })
		}
	}
	if err != nil {
		s.close(d.ID)
	}
	return err
}

// close cuts the viewers off at once.
func (s *CADService) close(id string) {
	s.stopStep(id)
	s.mu.Lock()
	delete(s.open, id)
	s.mu.Unlock()
	s.cfg.Pages.Close(id)
}

func (s *CADService) stopStep(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.open[id]; o != nil && o.cancel != nil {
		o.cancel()
	}
}

func (s *CADService) change(ctx context.Context, id string, change func(*domain.CADDesign) error) (*domain.CADDesign, error) {
	return s.cfg.Store.ChangeCADDesign(ctx, id, func(d *domain.CADDesign) (*domain.CADCheckpoint, error) { return nil, change(d) })
}

func liveDesign(d *domain.CADDesign) domain.LiveDesign {
	return domain.LiveDesign{ID: d.LiveDesignID, ChannelID: d.ChannelID, PreviewRef: d.Preview.Ref, MessageID: d.MessageID}
}

func newCADID(prefix string) string { return prefix + strings.ToLower(rand.Text()) }

// Start starts an empty design in a channel, as the calling agent's own. An agent that is
// known by its certificate names no channel: it starts the live design in Chat itself,
// with the preview's reference, and then calls Bind.
func (s *CADService) Start(ctx context.Context, c domain.Credential, channel, title string) (*CADView, error) {
	if c.Caller.Type != domain.ActorAgent || c.Caller.Issuer == "" || c.Caller.Subject == "" {
		return nil, domain.ErrAccessDenied
	}
	title = strings.TrimSpace(title)
	document := domain.EmptyCADDocument(title)
	if err := document.Check(); err != nil {
		return nil, domain.Invalidf("the title must be 1 to 128 bytes")
	}
	switch binds := c.Caller.MTLS(); {
	case !binds && channel == "":
		return nil, domain.Invalidf("the channel is missing")
	case binds && channel != "":
		return nil, domain.Invalidf("an agent with a client certificate starts the live design in Chat itself: leave out the channel, and bind the design to that one")
	}
	d := &domain.CADDesign{
		ID: newCADID("cad_"), Title: title, OwnerIssuer: c.Caller.Issuer, OwnerSubject: c.Caller.Subject, Live: true,
		Writer: domain.CADWriter{Generation: 1, Type: domain.ActorAgent, Issuer: c.Caller.Issuer, Subject: c.Caller.Subject, Since: time.Now()},
		State:  domain.CADState{Document: document},
	}
	if err := s.listen(ctx, d, true); err != nil {
		return nil, err
	}
	fail := func(err error) (*CADView, error) {
		s.end(ctx, d.ID)
		return nil, err
	}
	preview, err := s.cfg.Previews.Publish(ctx, d.ID, d.Address)
	if err != nil {
		return fail(err)
	}
	id := d.ID
	if d, err = s.change(ctx, id, func(d *domain.CADDesign) error { d.Preview = preview; return nil }); err != nil {
		s.end(ctx, id)
		return nil, err
	}
	if c.Caller.MTLS() {
		s.started(id)
		return s.view(d), nil
	}
	live, err := s.cfg.Chat.StartLiveDesign(ctx, c, channel, title, preview.Ref)
	if err != nil {
		return fail(err)
	}
	// Chat shows it now, so it is stored even if the caller has gone.
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), cadCleanTimeout)
	defer cancel()
	d, err = s.change(keep, id, func(d *domain.CADDesign) error {
		if !d.Live {
			return domain.ErrCADEnded
		}
		d.ChannelID, d.LiveDesignID, d.MessageID = live.ChannelID, live.ID, live.MessageID
		return nil
	})
	if err != nil {
		if endErr := s.cfg.Chat.EndLiveDesign(keep, c, live); endErr != nil {
			s.cfg.Logger.Warn("a live design that failed to start is still shown in the channel", "error", endErr)
		}
		s.end(ctx, id)
		return nil, err
	}
	s.started(id)
	return s.view(d), nil
}

// started has Run look after the design from now on.
func (s *CADService) started(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.open[id]; o != nil {
		o.starting = false
	}
}

// Bind connects a design to the live design that its agent started in Chat. Nothing that
// the agent says of that one is believed: Chat has to say that it is live in that channel,
// shows this design's preview and belongs to the agent, who may write there. The same bind
// can be sent again.
func (s *CADService) Bind(ctx context.Context, c domain.Credential, id, liveDesignID, channelID string) (*CADView, error) {
	d, err := s.owned(ctx, c.Caller, id)
	if err != nil {
		return nil, err
	}
	if liveDesignID == "" || channelID == "" {
		return nil, domain.Invalidf("live_design_id or channel_id is missing")
	}
	// bound reports whether there is nothing left to do.
	bound := func(d *domain.CADDesign) (bool, error) {
		switch {
		case !d.Live:
			return false, domain.ErrCADEnded
		case d.LiveDesignID == liveDesignID && d.ChannelID == channelID:
			return true, nil
		case d.LiveDesignID != "" || !d.Unbound():
			return false, domain.ErrCADBound
		}
		return false, nil
	}
	if done, err := bound(d); done || err != nil {
		return s.viewOr(d, err)
	}
	live := domain.LiveDesign{ID: liveDesignID, ChannelID: channelID, PreviewRef: d.Preview.Ref}
	if err := s.cfg.Chat.CheckOwnerMayWrite(ctx, live, c.Caller.Subject); err != nil {
		return nil, err
	}
	d, err = s.change(ctx, id, func(d *domain.CADDesign) error {
		if done, err := bound(d); done || err != nil {
			return err
		}
		d.ChannelID, d.LiveDesignID = channelID, liveDesignID
		return nil
	})
	return s.viewOr(d, err)
}

func (s *CADService) viewOr(d *domain.CADDesign, err error) (*CADView, error) {
	if err != nil {
		return nil, err
	}
	return s.view(d), nil
}

// ownerMayWrite fails unless the calling agent, whose design it is, may write in the
// design's channel now.
func (s *CADService) ownerMayWrite(ctx context.Context, c domain.Credential, d *domain.CADDesign) error {
	if d.Unbound() {
		return domain.Invalidf("the design is not bound yet: start a live design in Chat with its preview_ref, and bind it")
	}
	if c.Caller.MTLS() {
		return s.cfg.Chat.CheckOwnerMayWrite(ctx, liveDesign(d), c.Caller.Subject)
	}
	return s.cfg.Chat.CheckMayWrite(ctx, c, liveDesign(d))
}

func (s *CADService) view(d *domain.CADDesign) *CADView {
	return &CADView{Design: d, Viewers: s.cfg.Pages.Viewers(d.ID), Editing: s.cfg.Pages.Editing(d.ID)}
}

// Get returns a design to its owner, and while it is live to the people who may
// read its channel now. For everybody else it does not exist.
func (s *CADService) Get(ctx context.Context, c domain.Caller, id string) (*CADView, error) {
	d, err := s.cfg.Store.GetCADDesign(ctx, id)
	if err != nil {
		return nil, err
	}
	if d.Owner(c) {
		return s.view(d), nil
	}
	if c.Issuer == "" || c.Subject == "" || c.MTLS() || !d.Live || d.LiveDesignID == "" {
		return nil, domain.ErrCADNotFound // an agent with a certificate is no viewer
	}
	sees, err := s.cfg.Chat.MaySee(ctx, d.Preview.Ref, c.Issuer, c.Subject)
	if err != nil {
		return nil, err
	}
	if !sees {
		return nil, domain.ErrCADNotFound
	}
	return s.view(d), nil
}

// owned is Get for what only the owner may do, as the agent that it is.
func (s *CADService) owned(ctx context.Context, c domain.Caller, id string) (*domain.CADDesign, error) {
	v, err := s.Get(ctx, c, id)
	if err != nil {
		return nil, err
	}
	if !v.Design.Owner(c) || c.Type != domain.ActorAgent {
		return nil, domain.ErrAccessDenied
	}
	return v.Design, nil
}

// Claim makes the owner the only one who may change the design: what was allowed to
// do so before, such as another process of the same agent, no longer is.
func (s *CADService) Claim(ctx context.Context, c domain.Credential, id string) (*CADView, error) {
	d, err := s.owned(ctx, c.Caller, id)
	if err != nil {
		return nil, err
	}
	if !d.Live {
		return nil, domain.ErrCADEnded
	}
	if err := s.ownerMayWrite(ctx, c, d); err != nil {
		return nil, err
	}
	d, err = s.change(ctx, id, func(d *domain.CADDesign) error {
		switch {
		case !d.Live:
			return domain.ErrCADEnded
		case d.Writer.Type == domain.ActorHuman && (s.cfg.Pages.Editing(id) || time.Since(d.Writer.Since) < cadTakeoverGrace):
			return domain.ErrCADHumanEdits
		}
		setCADWriter(d, domain.ActorAgent, c.Caller)
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.stopStep(id)
	s.cfg.Pages.Lock(id)
	s.cfg.Pages.Settle(id, d.State)
	return s.view(d), nil
}

func setCADWriter(d *domain.CADDesign, kind domain.ActorType, c domain.Caller) {
	d.Writer = domain.CADWriter{Generation: d.Writer.Generation + 1, Type: kind, Issuer: c.Issuer, Subject: c.Subject, Since: time.Now()}
}

// CADStep is a step that an agent asks for.
type CADStep struct {
	// Generation is that of the claim, and Number one more than the last step's. A
	// step that is sent again with the same number is not done again.
	Generation, Number int64
	Command            domain.CADCommand
}

// CADStepResult is the outcome of a step.
type CADStepResult struct {
	Number int64
	// Result is the editor's answer as domain.SafeCADResult leaves it.
	Result json.RawMessage
	// Repeated: the step was done before, and nothing was done now.
	Repeated bool
}

func (st CADStep) digest() (string, error) {
	args, err := json.Marshal(st.Command)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(st.Command.Op() + "\n" + string(args)))
	return hex.EncodeToString(sum[:]), nil
}

// fence fails unless the step may be the next one of the design.
func (st CADStep) fence(d *domain.CADDesign, c domain.Caller) error {
	switch {
	case !d.Live:
		return domain.ErrCADEnded
	case d.Writer.Type == domain.ActorHuman:
		return domain.ErrCADHumanEdits
	case !d.Writer.Is(c) || d.Writer.Generation != st.Generation:
		return domain.ErrCADStaleWriter
	case d.Step+1 != st.Number:
		return domain.ErrCADStaleStep
	}
	return nil
}

// Step has every viewer's editor do one step, and stores what it makes of the design.
func (s *CADService) Step(ctx context.Context, c domain.Credential, id string, st CADStep) (*CADStepResult, error) {
	if err := domain.CheckCADCommand(st.Command); err != nil {
		return nil, err
	}
	digest, err := st.digest()
	if err != nil {
		return nil, err
	}
	d, err := s.owned(ctx, c.Caller, id)
	if err != nil {
		return nil, err
	}
	if !d.Live {
		return nil, domain.ErrCADEnded
	}
	s.mu.Lock()
	o := s.open[id]
	s.mu.Unlock()
	if o == nil {
		return nil, domain.ErrCADNoViewer
	}
	select {
	case o.step <- struct{}{}:
		defer func() { <-o.step }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	run, cancel := context.WithTimeout(ctx, cadStepTimeout)
	defer cancel()
	// From here on a takeover, a claim and the end cancel the step. What they did
	// before is seen in the store.
	s.mu.Lock()
	o.cancel = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		o.cancel = nil
		s.mu.Unlock()
	}()
	if d, err = s.cfg.Store.GetCADDesign(ctx, id); err != nil {
		return nil, err
	}
	if d.Live && d.Writer.Is(c.Caller) && d.Writer.Generation == st.Generation && d.Step == st.Number && d.StepDigest == digest {
		return &CADStepResult{Number: d.Step, Result: d.StepResult, Repeated: true}, nil
	}
	if err := st.fence(d, c.Caller); err != nil {
		return nil, err
	}
	// Chat refuses this to an agent that may no longer write in the channel. One with a
	// certificate tells the channel of a revision itself, if it wants to.
	if c.Caller.MTLS() {
		err = s.ownerMayWrite(run, c, d)
	} else {
		err = s.cfg.Chat.PublishStep(run, c, liveDesign(d))
	}
	if err != nil {
		return nil, s.why(ctx, id, c.Caller, st, err)
	}
	after, raw, err := s.cfg.Pages.Run(run, id, st.Command, func(doc domain.CADDocument) error {
		return domain.CheckCADStep(d.State.Document, doc, st.Command)
	})
	if err == nil {
		state, result := d.State.After(st.Command, after), domain.SafeCADResult(raw)
		// Not run: what the viewers have seen is kept, if nobody took over.
		keep, cancelKeep := context.WithTimeout(context.WithoutCancel(ctx), cadCleanTimeout)
		defer cancelKeep()
		d, err = s.change(keep, id, func(d *domain.CADDesign) error {
			if err := st.fence(d, c.Caller); err != nil {
				return err
			}
			d.Step, d.StepDigest, d.StepResult, d.State = st.Number, digest, result, state
			return nil
		})
		if err == nil {
			s.cfg.Pages.Settle(id, d.State)
			return &CADStepResult{Number: d.Step, Result: d.StepResult}, nil
		}
	}
	err = s.why(ctx, id, c.Caller, st, err)
	s.settle(ctx, id)
	return nil, err
}

// why is the reason that a step failed for: if somebody else took over or ended the
// design meanwhile, that is it.
func (s *CADService) why(ctx context.Context, id string, c domain.Caller, st CADStep, err error) error {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), cadCleanTimeout)
	defer cancel()
	if d, getErr := s.cfg.Store.GetCADDesign(check, id); getErr == nil {
		if fenced := st.fence(d, c); fenced != nil {
			return fenced
		}
	}
	if ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return domain.ErrCADTimeout
	}
	return err
}

// settle has the pages show the stored design again.
func (s *CADService) settle(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cadCleanTimeout)
	defer cancel()
	d, err := s.cfg.Store.GetCADDesign(ctx, id)
	if err != nil {
		s.cfg.Logger.Error("the viewers of a live design may see a step that failed", "design", id, "error", err)
		return
	}
	if d.Live {
		s.cfg.Pages.Settle(id, d.State)
	}
}

// person is Get for what only a person may do who is there and may write in the
// channel now.
func (s *CADService) person(ctx context.Context, c domain.Credential, id string) (*domain.CADDesign, error) {
	v, err := s.Get(ctx, c.Caller, id)
	if err != nil {
		return nil, err
	}
	if !c.Caller.InteractiveHuman() {
		return nil, domain.ErrAccessDenied
	}
	if !v.Design.Live {
		return nil, domain.ErrCADEnded
	}
	return v.Design, s.cfg.Chat.CheckMayWrite(ctx, c, liveDesign(v.Design))
}

// CADTakeover is what a person gets who takes over.
type CADTakeover struct {
	Generation int64
	// PageToken unlocks the editor in the one page that shows it, once.
	PageToken string
}

// Takeover stops the agent at once, and lets the person edit the design in their
// own page. Nobody else sees the changes before they are saved.
func (s *CADService) Takeover(ctx context.Context, c domain.Credential, id string) (*CADTakeover, error) {
	if _, err := s.person(ctx, c, id); err != nil {
		return nil, err
	}
	d, err := s.change(ctx, id, func(d *domain.CADDesign) error {
		if !d.Live {
			return domain.ErrCADEnded
		}
		if d.Writer.Type == domain.ActorHuman && !d.Writer.Is(c.Caller) && s.cfg.Pages.Editing(id) {
			return domain.ErrCADHumanEdits
		}
		setCADWriter(d, domain.ActorHuman, c.Caller)
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.stopStep(id)
	token := rand.Text()
	s.cfg.Pages.Settle(id, d.State)
	s.cfg.Pages.Invite(id, token)
	return &CADTakeover{Generation: d.Writer.Generation, PageToken: token}, nil
}

// heldBy fails unless the person took over with that generation.
func heldBy(d *domain.CADDesign, c domain.Caller, generation int64) error {
	switch {
	case !d.Live:
		return domain.ErrCADEnded
	case d.Writer.Type != domain.ActorHuman || !d.Writer.Is(c) || d.Writer.Generation != generation:
		return domain.ErrCADStaleWriter
	}
	return nil
}

// Save makes what the person has in their page the design, and keeps a checkpoint of
// it. Only this does: nothing that a person changes is stored otherwise.
func (s *CADService) Save(ctx context.Context, c domain.Credential, id string, generation int64) (*domain.CADCheckpoint, error) {
	d, err := s.person(ctx, c, id)
	if err != nil {
		return nil, err
	}
	if err := heldBy(d, c.Caller, generation); err != nil {
		return nil, err
	}
	doc, err := s.cfg.Pages.Edited(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := doc.Check(); err != nil {
		return nil, err
	}
	// The name is the design's, whatever the page calls it.
	var saved *domain.CADCheckpoint
	d, err = s.cfg.Store.ChangeCADDesign(ctx, id, func(d *domain.CADDesign) (*domain.CADCheckpoint, error) {
		if err := heldBy(d, c.Caller, generation); err != nil {
			return nil, err
		}
		d.Step++
		d.StepDigest, d.StepResult = "", nil
		d.State = domain.CADState{Document: doc, Resume: domain.CADResume{Cursor: d.State.Resume.Cursor}}
		saved = &domain.CADCheckpoint{ID: newCADID("cadcp_"), Step: d.Step, Document: doc, SavedBy: c.Caller.Actor()}
		return saved, nil
	})
	if err != nil {
		return nil, err
	}
	s.cfg.Pages.Settle(id, d.State)
	return saved, nil
}

// Release ends a takeover. What was not saved is dropped, and the agent has to claim
// the design to go on.
func (s *CADService) Release(ctx context.Context, c domain.Caller, id string, generation int64) error {
	if _, err := s.Get(ctx, c, id); err != nil {
		return err
	}
	if !c.InteractiveHuman() {
		return domain.ErrAccessDenied
	}
	d, err := s.change(ctx, id, func(d *domain.CADDesign) error {
		if err := heldBy(d, c, generation); err != nil {
			return err
		}
		setCADWriter(d, "", domain.Caller{})
		return nil
	})
	if err != nil {
		return err
	}
	s.cfg.Pages.Lock(id)
	s.cfg.Pages.Settle(id, d.State)
	return nil
}

// End ends the design for good. The owner may, and the operator, so that one whose
// owner is gone does not stay. It can be repeated if it fails.
func (s *CADService) End(ctx context.Context, c domain.Credential, id string) error {
	d, err := s.cfg.Store.GetCADDesign(ctx, id)
	if err != nil {
		return err
	}
	if !c.Caller.Operator {
		if d, err = s.owned(ctx, c.Caller, id); err != nil {
			return err
		}
	}
	s.end(ctx, id)
	if c.Caller.Operator || c.Caller.MTLS() || d.LiveDesignID == "" {
		return nil // Chat finds that the preview is gone, or the agent ends it there itself.
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), cadCleanTimeout)
	defer cancel()
	if err := s.cfg.Chat.EndLiveDesign(keep, c, liveDesign(d)); err != nil && !errors.Is(err, domain.ErrCADEnded) {
		return err
	}
	return nil
}

// end cuts the viewers off first. What fails of the rest is done again by Run.
func (s *CADService) end(ctx context.Context, id string) {
	s.close(id)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cadCleanTimeout)
	defer cancel()
	d, err := s.change(ctx, id, func(d *domain.CADDesign) error {
		if d.Live {
			d.Live = false
			setCADWriter(d, "", domain.Caller{})
		}
		return nil
	})
	if err != nil {
		s.cfg.Logger.Error("the end of a live design could not be stored", "design", id, "error", err)
		return
	}
	// Run may have opened it again before it was stored that it ended.
	s.close(id)
	s.clean(ctx, d)
}

// abandon ends a design that was not bound in time, unless it is bound by now.
func (s *CADService) abandon(ctx context.Context, id string) {
	_, err := s.change(ctx, id, func(d *domain.CADDesign) error {
		if !d.Unbound() {
			return domain.ErrCADBound
		}
		d.Live = false
		setCADWriter(d, "", domain.Caller{})
		return nil
	})
	switch {
	case err == nil:
		s.cfg.Logger.Info("a live design is ended: its agent did not bind it in time", "design", id)
		s.end(ctx, id)
	case !errors.Is(err, domain.ErrCADBound):
		s.cfg.Logger.Error("the end of a live design could not be stored", "design", id, "error", err)
	}
}

// clean has Pylon forget a design that ended.
func (s *CADService) clean(ctx context.Context, d *domain.CADDesign) {
	err := s.cfg.Previews.Unpublish(ctx, d.ID, d.Preview)
	if err == nil {
		_, err = s.change(ctx, d.ID, func(d *domain.CADDesign) error { d.Address = domain.CADAddress{}; return nil })
	}
	if err != nil {
		s.cfg.Logger.Warn("the preview of a live design that ended is still registered", "design", d.ID, "error", err)
	}
}

// Run ends the designs that Chat ended or whose owner may no longer read the channel,
// and cleans up, until ctx ends.
func (s *CADService) Run(ctx context.Context) {
	tick := time.NewTicker(s.cfg.SweepEvery)
	defer tick.Stop()
	for {
		s.sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *CADService) sweep(ctx context.Context) {
	designs, err := s.cfg.Store.ListOpenCADDesigns(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Logger.Error("the live designs cannot be read", "error", err)
		}
		return
	}
	var wait sync.WaitGroup
	defer wait.Wait()
	for _, d := range designs {
		wait.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, cadCleanTimeout)
			defer cancel()
			if !d.Live {
				s.clean(ctx, d)
				return
			}
			s.mu.Lock()
			o := s.open[d.ID]
			starting := o != nil && o.starting
			s.mu.Unlock()
			if starting {
				return
			}
			show := func() {
				if err := s.listen(ctx, d, false); err != nil && !errors.Is(err, domain.ErrCADEnded) {
					s.cfg.Logger.Warn("a live design cannot be shown again", "design", d.ID, "error", err)
				}
			}
			if d.Unbound() {
				if time.Since(d.CreatedAt) > s.cfg.BindWithin {
					s.abandon(ctx, d.ID)
				} else if o == nil {
					show()
				}
				return
			}
			if d.LiveDesignID == "" {
				// The process that started it ended before Chat knew of it.
				if o == nil {
					s.end(ctx, d.ID)
				}
				return
			}
			// Only a clear no ends a design.
			if stands, err := s.cfg.Chat.Stands(ctx, liveDesign(d)); err != nil {
				if ctx.Err() == nil {
					s.cfg.Logger.Warn("Chat does not say whether a live design goes on", "design", d.ID, "error", err)
				}
			} else if !stands {
				s.cfg.Logger.Info("a live design is ended: Chat ended it, or its owner may no longer read the channel", "design", d.ID)
				s.end(ctx, d.ID)
			} else if o == nil {
				show()
			}
		})
	}
}
