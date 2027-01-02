package sharkfin

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const fort = "https://fort.example/replicator"

// TestCards: each kind of notification, as the server gets it.
func TestCards(t *testing.T) {
	full := func(tone, icon, title, summary string) *sharkfinv1.ServiceCard {
		return &sharkfinv1.ServiceCard{Layout: "full", Tone: tone, Icon: icon, Title: title, Subtitle: "3D Printers", Summary: summary}
	}
	slim := func(tone, icon, title string) *sharkfinv1.ServiceCard {
		return &sharkfinv1.ServiceCard{Layout: "slim", Tone: tone, Icon: icon, Title: title, ContextLabel: "3D Printers"}
	}
	seen := map[domain.NotificationKind]bool{}
	for _, tc := range []struct {
		kind           domain.NotificationKind
		title, message string
		priority       int
		want           *sharkfinv1.ServiceCard
	}{
		{domain.NotifyPrintPaused, "Print paused", "Paused a.gcode at 30%.", 4, full("warning", "pause_circle", "Print paused", "Paused a.gcode at 30%.")},
		{domain.NotifyPrintPaused, "Print paused", "Paused a.gcode at 30%. Reason: Filament runout (109).", 5, full("danger", "alert_triangle", "Print paused", "Paused a.gcode at 30%. Reason: Filament runout (109).")},
		{domain.NotifyPrintFailed, "Print failed", "a.gcode ended at 10%.", 5, full("danger", "x_circle", "Print failed", "a.gcode ended at 10%.")},
		{domain.NotifyEmergencyStop, "Emergency stop", "The printer is in emergency stop.", 5, full("danger", "alert_triangle", "Emergency stop", "The printer is in emergency stop.")},
		{domain.NotifyPrinterException, "Printer exception", "Sensor shorted (code 206).", 5, full("danger", "alert_triangle", "Printer exception", "Sensor shorted (code 206).")},
		{domain.NotifySpoolNearlyEmpty, "Spool nearly empty", "Spool 1 has about 5 g left.", 4, full("warning", "spool", "Spool nearly empty", "Spool 1 has about 5 g left.")},
		{domain.NotifyMaintenanceDue, "Maintenance due", "The printer has reached 300 h.", 4, full("warning", "wrench", "Maintenance due", "The printer has reached 300 h.")},
		{domain.NotifyPrintStarted, "Print started", "Printing a.gcode.", 3, slim("info", "printer", "Printing a.gcode.")},
		{domain.NotifyPrintFinished, "Print finished", "a.gcode is done.", 4, slim("success", "check_circle", "a.gcode is done.")},
		{domain.NotifyPrintStopped, "Print stopped", "a.gcode was stopped at 10%.", 3, slim("neutral", "printer", "a.gcode was stopped at 10%.")},
		{domain.NotifySpoolSwitched, "Spool switched", "Switched to Spool 2.", 3, slim("info", "spool", "Switched to Spool 2.")},
		{domain.NotifyPrintMilestone, "Print-time milestone", "The printer has passed 250 h.", 3, slim("accent", "clock", "The printer has passed 250 h.")},
	} {
		seen[tc.kind] = true
		t.Run(string(tc.kind), func(t *testing.T) {
			tc.want.Action = &sharkfinv1.ServiceCardLink{Label: "Open printer", Url: fort}
			s := newServer(t, http.StatusCreated)
			s.Start()
			n := newNotifier(t, Config{URL: s.URL, Channel: "c", ScopeURL: fort})
			if err := n.Notify(context.Background(), domain.Notification{Kind: tc.kind, Title: tc.title, Message: tc.message, Priority: tc.priority}); err != nil {
				t.Fatal(err)
			}
			raw := s.got()[0].body
			m := message(t, raw)
			// Equal covers the fields that stay empty: no rows, notice, actor or Markdown.
			if !proto.Equal(m.GetServiceCard(), tc.want) {
				t.Errorf("card %v\nwant %v", m.GetServiceCard(), tc.want)
			}
			if want := "**" + tc.title + "** - " + tc.message + "\n\n" + fort; m.GetBody() != want {
				t.Errorf("body %q, want %q", m.GetBody(), want)
			}
			if strings.Contains(string(raw), "—") {
				t.Errorf("an em dash: %s", raw)
			}
			if m.GetMentions() == nil || len(m.GetMentions().GetValues()) != 0 || m.GetIdempotencyKey() == "" || m.GetA2Ui() != nil || m.GetMetadata() != nil {
				t.Errorf("the message: %s", raw)
			}
		})
	}
	if len(seen) != 11 || len(cardStyles) != len(seen) {
		t.Errorf("%d kinds tested, %d have a card, want 11", len(seen), len(cardStyles))
	}
}

// TestCardTextIsPlain: what a file name holds is cleaned, and not escaped.
func TestCardTextIsPlain(t *testing.T) {
	const message, want = " [x](y)\n\n*a* _b_ <i>\x00\x1b @kim\r\n`c`\\\xff ", "[x](y) *a* _b_ <i> @kim `c`\\\uFFFD"
	n := &Notifier{}
	if got := n.card(domain.Notification{Kind: domain.NotifyPrintFailed, Title: "Print\nfailed", Message: message}); got.GetSummary() != want || got.GetTitle() != "Print failed" {
		t.Errorf("full: %q, %q, want %q", got.GetTitle(), got.GetSummary(), want)
	}
	if got := n.card(domain.Notification{Kind: domain.NotifyPrintStarted, Title: "Print started", Message: message}); got.GetTitle() != want {
		t.Errorf("slim: %q, want %q", got.GetTitle(), want)
	}
}

// TestCardFallback: a card always has a title, and a notification of no known
// kind is text alone, whatever its title.
func TestCardFallback(t *testing.T) {
	n := &Notifier{scopeURL: fort}
	for name, note := range map[string]domain.Notification{
		"no kind":      {Title: "Print paused", Message: "m"},
		"unknown kind": {Kind: "other", Title: "T", Message: "m"},
		"no text":      {Kind: domain.NotifyPrintPaused, Message: "\n"},
	} {
		if c := n.card(note); c != nil {
			t.Errorf("%s: %v, want no card", name, c)
		}
	}
	if c := n.card(domain.Notification{Kind: domain.NotifyPrintStarted, Title: "Print started"}); c.GetTitle() != "Print started" {
		t.Errorf("slim without a message: %v", c)
	}
	if c := n.card(domain.Notification{Kind: domain.NotifyPrintFailed, Message: "m"}); c.GetTitle() != "m" {
		t.Errorf("full without a title: %v", c)
	}
}

func TestCardLink(t *testing.T) {
	for raw, want := range map[string]bool{
		fort:                            true,
		"/replicator":                   true,
		"/":                             true,
		"":                              false,
		"http://localhost:5173":         false,
		"//host/replicator":             false,
		`/\host`:                        false,
		"/\t/host":                      false,
		"javascript:alert(1)":           false,
		"data:text/html,x":              false,
		"replicator":                    false,
		"https://":                      false,
		"https:///replicator":           false,
		"https:fort.example":            false,
		"https://user:pw@fort.example/": false,
		"https://fort.example/a b":      false,
	} {
		n := &Notifier{scopeURL: raw}
		c := n.card(finished)
		if got := c.GetAction() != nil; got != want {
			t.Errorf("%q: a link %v, want %v", raw, got, want)
		}
		if want && (c.GetAction().GetUrl() != raw || c.GetAction().GetLabel() != "Open printer") {
			t.Errorf("%q: %v", raw, c.GetAction())
		}
		// The text keeps the link that a card may not hold.
		if raw != "" && !strings.HasSuffix(n.format(finished), "\n\n"+raw) {
			t.Errorf("%q is not in the text", raw)
		}
	}
}
