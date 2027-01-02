package sharkfin

import (
	"net/url"
	"strings"
	"unicode"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	layoutFull = "full"
	layoutSlim = "slim"

	// cardSource is the name people know this service by.
	cardSource = "3D Printers"
	// cardAction is the label of the card's one link.
	cardAction = "Open printer"

	// urgent is the priority from which a pause has a cause to look into.
	urgent = 5
)

// cardStyle is how the card of one kind of notification looks.
type cardStyle struct{ layout, tone, icon string }

// cardStyles has a full card for what needs attention, and a slim line for
// what is good to know.
var cardStyles = map[domain.NotificationKind]cardStyle{
	domain.NotifyPrintPaused:      {layoutFull, "warning", "pause_circle"},
	domain.NotifyPrintFailed:      {layoutFull, "danger", "x_circle"},
	domain.NotifyEmergencyStop:    {layoutFull, "danger", "alert_triangle"},
	domain.NotifyPrinterException: {layoutFull, "danger", "alert_triangle"},
	domain.NotifySpoolNearlyEmpty: {layoutFull, "warning", "spool"},
	domain.NotifyMaintenanceDue:   {layoutFull, "warning", "wrench"},

	domain.NotifyPrintStarted:   {layoutSlim, "info", "printer"},
	domain.NotifyPrintFinished:  {layoutSlim, "success", "check_circle"},
	domain.NotifyPrintStopped:   {layoutSlim, "neutral", "printer"},
	domain.NotifySpoolSwitched:  {layoutSlim, "info", "spool"},
	domain.NotifyPrintMilestone: {layoutSlim, "accent", "clock"},
}

// card is the read-only card of note. It is nil, which leaves the text alone,
// for a kind without a style and for a notification that says nothing.
//
// The texts of a card are plain text: they are not escaped as the body is.
func (n *Notifier) card(note domain.Notification) *sharkfinv1.ServiceCard {
	style, ok := cardStyles[note.Kind]
	title, message := oneLine(note.Title), oneLine(note.Message)
	if !ok || (title == "" && message == "") {
		return nil
	}
	if note.Kind == domain.NotifyPrintPaused && note.Priority >= urgent {
		style.tone, style.icon = "danger", "alert_triangle"
	}
	c := &sharkfinv1.ServiceCard{Layout: style.layout, Tone: style.tone, Icon: style.icon}
	switch style.layout {
	case layoutFull:
		c.Title, c.Subtitle, c.Summary = title, cardSource, message
	case layoutSlim:
		// One line: the message says by itself what happened.
		c.Title, c.ContextLabel = message, cardSource
	}
	if c.Title == "" {
		c.Title = title + message // one of them is empty
	}
	if cardURL(n.scopeURL) {
		c.Action = &sharkfinv1.ServiceCardLink{Label: cardAction, Url: n.scopeURL}
	}
	return c
}

// cardURL reports whether a card may link to raw: https:// with a host, or a
// path on the Fort that starts with a single "/". Sharkfin refuses a message
// whose card has any other link.
func cardURL(raw string) bool {
	// Browsers take "\" for "/", and drop some control characters.
	if strings.ContainsFunc(raw, func(r rune) bool { return r == '\\' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	if strings.HasPrefix(raw, "https://") {
		return u.Hostname() != ""
	}
	return strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//")
}
