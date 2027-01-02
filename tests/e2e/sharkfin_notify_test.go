//go:build linux

package e2e_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// The notifications: the daemon posts what happens at the printer to a
// Sharkfin channel, as text and a card with a link, and reads nothing back.

const (
	sharkfinToken = "sfk-e2e-token"
	scopeURL      = "https://fort.example/replicator"
)

// post is one message the fake Sharkfin got.
// card is its service card, as "layout tone icon".
type post struct{ channel, body, key, card, link string }

// cards has the card of each title these tests see.
var cards = map[string]string{
	"Print started":        "slim info printer",
	"Print finished":       "slim success check_circle",
	"Print-time milestone": "slim accent clock",
	"Printer exception":    "full danger alert_triangle",
	"Maintenance due":      "full warning wrench",
}

// fakeSharkfin records the messages posted to it, and every other request.
type fakeSharkfin struct {
	t   *testing.T
	url string

	mu    sync.Mutex
	posts []post
	other []string
	// failures is how many posts are answered 503 before one is accepted.
	failures int
	status   int
}

func newSharkfin(t *testing.T) *fakeSharkfin {
	t.Helper()
	f := &fakeSharkfin{t: t, status: http.StatusCreated}
	var srv *httptest.Server
	listening(func() { srv = httptest.NewServer(f) })
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fakeSharkfin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	channel, ok := strings.CutPrefix(r.URL.Path, "/api/v1/channels/")
	channel, isPost := strings.CutSuffix(channel, "/messages")
	var m sharkfinv1.SendMessageRequest
	if err := protojson.Unmarshal(raw, &m); !ok || !isPost || r.Method != http.MethodPost || err != nil || r.Header.Get("Authorization") != "Bearer "+sharkfinToken {
		f.other = append(f.other, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c := m.GetServiceCard()
	f.posts = append(f.posts, post{
		channel, m.GetBody(), m.GetIdempotencyKey(),
		strings.Join([]string{c.GetLayout(), c.GetTone(), c.GetIcon()}, " "), c.GetAction().GetLabel() + " " + c.GetAction().GetUrl(),
	})
	if f.failures > 0 {
		f.failures--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(f.status)
	_, _ = io.WriteString(w, `{"id":1,"seq":1}`)
}

// use points the daemon of sb at the fake.
func (f *fakeSharkfin) use(sb *sandbox) {
	sb.writeConfig("sharkfin:\n  url: " + f.url + "\n  channel: replicator\n  scope_url: " + scopeURL + "\n")
	sb.writeSecrets("sharkfin:\n  token: " + sharkfinToken + "\n")
}

func (f *fakeSharkfin) got() []post {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]post(nil), f.posts...)
}

// await waits for a message that starts with text in channel.
func (f *fakeSharkfin) await(channel, text string) {
	f.t.Helper()
	eventually(f.t, "the message "+text+" in "+channel, func() bool {
		for _, p := range f.got() {
			if p.channel == channel && strings.HasPrefix(p.body, text) {
				return true
			}
		}
		return false
	})
}

// wantClean checks every message: it ends with the plain link, was posted
// once, and holds nothing of the printer's connection.
func (f *fakeSharkfin) wantClean(fp *fakePrinter) {
	f.t.Helper()
	seen := map[string]bool{}
	for _, p := range f.got() {
		title, _, _ := strings.Cut(strings.TrimPrefix(p.body, "**"), "**")
		if want := cards[title]; want == "" || p.card != want || p.link != "Open printer "+scopeURL {
			f.t.Errorf("the card of %q is %q with the link %q, want %q", p.body, p.card, p.link, want)
		}
		if !strings.HasSuffix(p.body, "\n\n"+scopeURL) || strings.Count(p.body, "://") != 1 {
			f.t.Errorf("the message %q, want it to end with the one link", p.body)
		}
		for _, secret := range []string{sharkfinToken, printertest.AccessCode, printertest.SerialNumber, fp.Host} {
			if strings.Contains(p.body, secret) {
				f.t.Errorf("the message %q holds %q", p.body, secret)
			}
		}
		if seen[p.body] {
			f.t.Errorf("the message %q was posted twice", p.body)
		}
		seen[p.body] = true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.other) != 0 {
		f.t.Errorf("Sharkfin got other requests, or without the token: %q", f.other)
	}
}

// wantNoToken checks that the token is neither logged nor served.
func wantNoToken(t *testing.T, d *daemon) {
	t.Helper()
	if out := d.stdoutText() + d.stderrText(); strings.Contains(out, sharkfinToken) {
		t.Errorf("the output holds the token:\n%s", out)
	}
}

// TestSharkfinNotifications: a print that starts, raises an exception and
// finishes, a milestone and the maintenance falling due are each posted, the
// last two to channels of their own, and the printer is sent nothing but reads.
func TestSharkfinNotifications(t *testing.T) {
	t.Parallel()
	n, web, chat := newRig(t, statusIdle), newPrinterHTTP(t), newSharkfin(t)
	hp := withHistory(n.fp)
	web.use(n.sb)
	chat.use(n.sb)
	n.sb.set("TZ", "UTC", "REPLICATOR_LOG_LEVEL", "debug",
		"REPLICATOR_LIFETIME_MILESTONE_CHANNEL", "milestones", "REPLICATOR_MAINTENANCE_CHANNEL", "upkeep")
	n.run()
	if !n.info().Features.Notifier {
		t.Error("/v1/info says there is no notifier")
	}
	n.sb.run("lifetime", "set", "149h30m", "--at", "2025-03-04 20:15", "--url", n.url).wantExit(t, 0)
	n.sb.run("maintenance", "done", "--url", n.url).wantExit(t, 0)
	n.sb.run("maintenance", "interval", "150", "--url", n.url).wantExit(t, 0)

	n.startJob()
	chat.await("replicator", "**Print started** - Printing bracket.gcode.")
	n.fp.push(`{"machine_status":{"exception_status":[206]}}`)
	chat.await("replicator", "**Printer exception** - Chamber temperature sensor shorted (code 206).")
	hp.set(ended("job-1", time.Hour, 45*time.Minute, 1))
	n.finishJob()
	chat.await("replicator", "**Print finished** - bracket.gcode is done.")
	chat.await("milestones", "**Print-time milestone** - The printer has passed 150 h of printing")
	chat.await("upkeep", "**Maintenance due** - Maintenance due: the printer has reached 150 h of printing")
	if l := n.lifetime(); l.LastMilestone == nil || !l.LastMilestone.Notified {
		t.Errorf("the milestone is not recorded as notified: %+v", l.LastMilestone)
	}
	if m := n.maintenance(); m.LastReminder == nil || !m.LastReminder.Notified {
		t.Errorf("the reminder is not recorded as notified: %+v", m.LastReminder)
	}
	wantNoSecrets(t, n.daemon, sharkfinToken)

	n.stopClean()
	chat.wantClean(n.fp)
	wantNoToken(t, n.daemon)
	n.fp.wantOnlyReads()
	web.wantNoWrites(t)
}

// TestSharkfinFailures: a message the server cannot take now is sent again,
// with the same idempotency key; one it refuses is dropped. Without channels
// of their own, everything goes to the one channel.
func TestSharkfinFailures(t *testing.T) {
	t.Parallel()
	t.Run("sent again", func(t *testing.T) {
		t.Parallel()
		n, chat := newRig(t, statusIdle), newSharkfin(t)
		chat.failures = 1
		chat.use(n.sb)
		n.run()
		n.startJob()
		eventually(t, "the message to be sent again", func() bool { return len(chat.got()) >= 2 })
		n.awaitLog("notification sent")
		n.stopClean()
		if p := chat.got(); len(p) != 2 || p[0] != p[1] || p[0].key == "" {
			t.Errorf("the posts: %+v, want the same one twice", p)
		}
		wantNoToken(t, n.daemon)
		n.fp.wantOnlyReads()
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		n, chat := newRig(t, statusIdle), newSharkfin(t)
		chat.status = http.StatusForbidden
		chat.use(n.sb)
		n.run()
		n.startJob()
		n.awaitLog("notification send failed; dropping")
		n.stopClean()
		if p := chat.got(); len(p) != 1 {
			t.Errorf("the posts: %+v, want one", p)
		}
		if out := n.stdoutText(); strings.Contains(out, chat.url) {
			t.Errorf("the log holds Sharkfin's address:\n%s", out)
		}
		wantNoToken(t, n.daemon)
		n.fp.wantOnlyReads()
	})
}

// TestSharkfinConfig: half a configuration stops the start and names the key.
func TestSharkfinConfig(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env  []string
		want string
	}{
		"no channel":     {[]string{"REPLICATOR_SHARKFIN_URL", "https://chat.example"}, "sharkfin.url is set but sharkfin.channel is not"},
		"no certificate": {[]string{"REPLICATOR_SHARKFIN_URL", "https://chat.example", "REPLICATOR_SHARKFIN_CHANNEL", "c", "SHARKFIN_CA_CERT", "/nonexistent/ca.crt"}, "the notifications (sharkfin.*): sharkfin: the CA certificate"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := runDaemon(t, newSandbox(t).set("REPLICATOR_SHARKFIN_TOKEN", sharkfinToken).set(tc.env...))
			r.wantExit(t, 1)
			if got := lines(r.stderr); len(got) != 1 || !strings.HasPrefix(got[0], "replicator daemon: "+tc.want) {
				t.Errorf("stderr:\n%s\nwant one line starting with %q", r.stderr, tc.want)
			}
			if strings.Contains(r.stderr, sharkfinToken) {
				t.Errorf("stderr holds the token:\n%s", r.stderr)
			}
		})
	}
}
