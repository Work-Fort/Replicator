package httpapi

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// nth returns a hook that runs f the nth time it is called.
func nth(n int32, f func()) func() {
	var calls atomic.Int32
	return func() {
		if calls.Add(1) == n {
			f()
		}
	}
}

// stopNow is an emergency stop for a hook: it is called in the service, where
// the queue is locked, so it also shows that a stop does not wait for that.
func (r *queueRig) stopNow() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.srv.URL+"/v1/printers/"+qPrinter+"/emergency-stop", nil)
	if err != nil {
		r.t.Error(err)
		return
	}
	req.Header.Set("Authorization", "Bearer kim")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		r.t.Errorf("the stop had to wait: %v", err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		r.t.Errorf("stop: %d", resp.StatusCode)
	}
}

// pausedRig is a rig with a pause that can be resumed, and the request for it.
func pausedRig(t *testing.T) (r *queueRig, body map[string]any, before int) {
	t.Helper()
	r = running(t)
	r.observe(report(t, "paused", "", qUUID, "bracket.gcode"))
	r.settle()
	return r, resumeBody(r.get(qJob).Pause), len(r.machine.Sent())
}

// wantOnlyStop fails unless the stop was the only command, and the pause from
// before it is over for good.
func (r *queueRig) wantOnlyStop(body map[string]any, before int) {
	r.t.Helper()
	if sent := r.machine.Sent()[before:]; !slices.Equal(sent, []string{"emergency_stop"}) {
		r.t.Errorf("commands %v, want the stop only", sent)
	}
	r.want(r.control("kim", "resume", body), 409, "resume_stale")
	r.observe(report(r.t, "paused", "", qUUID, "bracket.gcode"))
	r.want(r.control("kim", "resume", body), 409, "resume_stale")
	if n := r.machine.Count("resume"); n != 0 {
		r.t.Errorf("%d resumes sent", n)
	}
}

// No resume follows an emergency stop, wherever in the request that comes. The
// service asks for the time just before it looks at the printer, so the first
// stop is between the storing of what happened and that look.
func TestQueueStopDuringResume(t *testing.T) {
	t.Parallel()
	t.Run("before the printer is looked at", func(t *testing.T) {
		t.Parallel()
		r, body, before := pausedRig(t)
		r.hook(&r.onNow, nth(1, r.stopNow))
		r.want(r.control("kim", "resume", body), 409, "resume_stale")
		r.hook(&r.onNow, nil)
		r.wantOnlyStop(body, before)
	})
	t.Run("in the transaction", func(t *testing.T) {
		t.Parallel()
		r, body, before := pausedRig(t)
		r.hook(&r.onTx, nth(1, r.stopNow))
		r.want(r.control("kim", "resume", body), 409, "resume_stale")
		r.hook(&r.onTx, nil)
		r.wantOnlyStop(body, before)
	})
	t.Run("any reading of the clock", func(t *testing.T) {
		t.Parallel()
		for n := int32(1); n <= 8; n++ {
			r, body, before := pausedRig(t)
			r.hook(&r.onNow, nth(n, r.stopNow))
			a := r.control("kim", "resume", body)
			r.hook(&r.onNow, nil)
			sent := r.machine.Sent()[before:]
			stop, resume := slices.Index(sent, "emergency_stop"), slices.Index(sent, "resume")
			if stop >= 0 && resume > stop {
				t.Errorf("reading %d: commands %v", n, sent)
			}
			if resume < 0 && (a.status != 409 || a.code != "resume_stale") {
				t.Errorf("reading %d: answer %d %q without a resume", n, a.status, a.code)
			}
		}
	})
}

// What was true when the request came is not enough: the transaction that uses
// up a confirmation checks the time and the printer itself.
func TestQueueConfirmChecksInTransaction(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		early time.Duration // before the challenge expires
		do    func(r *queueRig)
		code  string
		stops int
	}{
		"expired":             {time.Second, func(r *queueRig) { r.setClock(r.clock().Add(2 * time.Second)) }, "confirmation_invalid", 0},
		"observation too old": {time.Minute, func(r *queueRig) { r.setClock(r.clock().Add(31 * time.Second)) }, "printer_not_ready", 0},
		"expired and too old": {time.Second, func(r *queueRig) { r.setClock(r.clock().Add(time.Minute)) }, "confirmation_invalid", 0},
		"emergency stop":      {time.Minute, (*queueRig).stopNow, "confirmation_invalid", 1},
		"link lost":           {time.Minute, (*queueRig).drop, "printer_not_ready", 0},
		"no longer ready":     {time.Minute, func(r *queueRig) { r.observe(reports["error"]) }, "printer_not_ready", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := ready(t)
			ch := r.challenge(qJob)
			r.setClock(ch.ExpiresAt.AsTime().Add(-tc.early))
			r.observe(reports["idle"])
			r.settle()
			r.hook(&r.onTx, nth(1, func() { tc.do(r) }))
			r.want(r.control("kim", "confirm-start", confirmBody(ch)), 409, tc.code)
			r.hook(&r.onTx, nil)
			r.settle()
			time.Sleep(5 * time.Millisecond) // a start would be made by another goroutine
			for _, c := range []string{"upload", "auto_refill", "start"} {
				if n := r.machine.Count(c); n != 0 {
					t.Errorf("%d of %q sent", n, c)
				}
			}
			if n := r.machine.Count("emergency_stop"); n != tc.stops {
				t.Errorf("%d stops, want %d", n, tc.stops)
			}
			if s := r.get(qJob).Status.String(); s != "JOB_STATUS_QUEUED" && s != "JOB_STATUS_AWAITING_CONFIRMATION" {
				t.Errorf("job is %s", s)
			}
		})
	}
}

// The other changes that rest on what the printer shows check it there, too.
func TestQueueChangesCheckInTransaction(t *testing.T) {
	t.Parallel()
	events := map[string]func(r *queueRig){
		"stop":    (*queueRig).stopNow,
		"link":    (*queueRig).drop,
		"too old": func(r *queueRig) { r.setClock(r.clock().Add(31 * time.Second)) },
	}
	for call, tc := range map[string]struct {
		rig    func(t *testing.T, mods ...func(*queueRig)) *queueRig
		body   any
		status string // what the job stays
	}{
		"confirmation-challenge": {ready, nil, "JOB_STATUS_QUEUED"},
		"pause":                  {running, nil, stPrinting},
		"cancel":                 {running, nil, stPrinting},
		"reconcile-dispatch": {func(t *testing.T, _ ...func(*queueRig)) *queueRig {
			r := ready(t)
			r.start(qJob, 1)
			r.machine.Reply(domain.StartReply{Lost: true})
			r.within("the fence", func() bool { return r.get(qJob).Status.String() == stUnknown })
			r.observe(report(t, "printing", "", "", "bracket.gcode"))
			r.settle()
			return r
		}, flat{"printer_id": qPrinter, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_RUNNING_ON_PRINTER"}, stUnknown},
	} {
		for event, do := range events {
			t.Run(call+"/"+event, func(t *testing.T) {
				t.Parallel()
				r := tc.rig(t)
				r.settle()
				r.hook(&r.onTx, nth(1, func() { do(r) }))
				r.want(r.control("kim", call, tc.body), 409, "printer_not_ready")
				r.hook(&r.onTx, nil)
				r.wantStatus(qJob, tc.status)
				if r.machine.Count("pause")+r.machine.Count("cancel") != 0 {
					t.Errorf("commands %v", r.machine.Sent())
				}
			})
		}
	}
}
