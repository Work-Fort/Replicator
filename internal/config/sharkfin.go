package config

import (
	"fmt"
	"net"
	neturl "net/url"
	"strings"
	"unicode"
)

// SharkfinSettings is where the notifications go.
type SharkfinSettings struct {
	// URL is the server's base URL, and Channel the channel. Both are empty
	// where no notifications are sent.
	URL, Channel string
	// Token is sent to the server. It may be empty: a client certificate can
	// stand in for it.
	Token Secret
	// CACert, ClientCert and ClientKey are the paths of PEM files, "" for none.
	CACert, ClientCert, ClientKey string
	// ScopeURL is the link at the end of a notification, "" for none.
	ScopeURL string
	// MilestoneChannel and MaintenanceChannel are the channels of the lifetime
	// milestones and the maintenance reminder where they are not Channel, else "".
	MilestoneChannel, MaintenanceChannel string
}

// Enabled reports whether notifications are sent.
func (s SharkfinSettings) Enabled() bool { return s.URL != "" }

// Plaintext reports whether the server is reached over the network without TLS.
func (s SharkfinSettings) Plaintext() bool {
	u, err := neturl.Parse(s.URL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())
}

// Sharkfin reads where the notifications go. Without sharkfin.url and
// sharkfin.channel that is nowhere, and the other keys are not looked at. It
// fails on a value that makes no sense, naming the key and not the value,
// which may hold a credential.
func Sharkfin() (SharkfinSettings, error) {
	text := func(key string) string { return strings.TrimSpace(K.String(key)) }
	rawURL, rawChannel := text(KeySharkfinURL), text(KeySharkfinChannel)
	switch {
	case rawURL == "" && rawChannel == "":
		return SharkfinSettings{}, nil
	case rawURL == "":
		return SharkfinSettings{}, fmt.Errorf("%s is set but %s is not: set both, or neither for no notifications", KeySharkfinChannel, KeySharkfinURL)
	case rawChannel == "":
		return SharkfinSettings{}, fmt.Errorf("%s is set but %s is not: set both, or neither for no notifications", KeySharkfinURL, KeySharkfinChannel)
	}
	var err error
	base := func(key string) string {
		raw := text(key)
		if raw == "" || err != nil {
			return ""
		}
		u, perr := neturl.Parse(raw)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			u.User != nil || strings.ContainsAny(raw, "?#") || strings.ContainsFunc(raw, unicode.IsSpace) {
			err = fmt.Errorf("%s is not a base URL: want http:// or https://, a host and at most a path", key)
		}
		return strings.TrimRight(raw, "/")
	}
	channel := func(key string) string {
		name := strings.TrimPrefix(text(key), "#")
		if err == nil && strings.ContainsFunc(name, func(r rune) bool { return r == '/' || r == '#' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
			err = fmt.Errorf("%s: %q is not the name of a channel", key, name)
		}
		return name
	}
	out := SharkfinSettings{
		URL: base(KeySharkfinURL), Channel: channel(KeySharkfinChannel), Token: NewSecret(text(KeySharkfinToken)),
		CACert: text(KeySharkfinCACert), ClientCert: text(KeySharkfinClientCert), ClientKey: text(KeySharkfinClientKey),
		ScopeURL:         base(KeySharkfinScopeURL),
		MilestoneChannel: channel(KeyLifetimeMilestoneChannel), MaintenanceChannel: channel(KeyMaintenanceChannel),
	}
	if err == nil && out.Channel == "" {
		err = fmt.Errorf("%s is not the name of a channel", KeySharkfinChannel)
	}
	if err == nil && (out.ClientCert == "") != (out.ClientKey == "") {
		err = fmt.Errorf("%s and %s go together: set both or neither", KeySharkfinClientCert, KeySharkfinClientKey)
	}
	if err != nil {
		return SharkfinSettings{}, err
	}
	// The same channel needs no notifier of its own.
	for _, c := range []*string{&out.MilestoneChannel, &out.MaintenanceChannel} {
		if *c == out.Channel {
			*c = ""
		}
	}
	return out, nil
}
