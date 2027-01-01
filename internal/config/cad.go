// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"net"
	neturl "net/url"
	"strconv"
	"strings"
	"unicode"
)

// Defaults of the live CAD designs.
const (
	DefaultCADPylonSource = "replicator"
	DefaultCADPreviewBind = "127.0.0.1"
)

// CADSettings is how agents and people work on live CAD designs in Chat.
type CADSettings struct {
	// PylonURL is Pylon's base URL, which shows the designs to the viewers, and
	// SharkfinURL that of the server of Chat. Both are "" without live designs.
	PylonURL, SharkfinURL string
	// PylonSource is the endpoint source that Pylon has for the client certificate,
	// and PylonProject the project that the endpoints belong to.
	PylonSource, PylonProject string
	// PreviewBind is the address that the designs' listeners are bound to, and
	// PreviewHost the one that Pylon reaches them at. They have no authentication.
	PreviewBind, PreviewHost string
	// FirstPort and LastPort are their ports, 0 for any.
	FirstPort, LastPort int
	// Bundle is the path of the editor's release archive. "": it is downloaded.
	Bundle string
	// CACert, ClientCert and ClientKey are the paths of PEM files, "" for none.
	CACert, ClientCert, ClientKey string
}

// Enabled reports whether there are live designs.
func (s CADSettings) Enabled() bool { return s.PylonURL != "" }

// Plaintext reports whether Sharkfin is reached over the network without TLS.
func (s CADSettings) Plaintext() bool { return SharkfinSettings{URL: s.SharkfinURL}.Plaintext() }

// CAD reads the settings of the live designs. Without cad.pylon.url there are none,
// and the other keys are not looked at. It fails on a value that makes no sense, and
// names the key and not the value.
func CAD() (CADSettings, error) {
	text := func(key string, others ...string) string {
		for _, k := range append([]string{key}, others...) {
			if v := strings.TrimSpace(K.String(k)); v != "" {
				return v
			}
		}
		return ""
	}
	if text(KeyCADPylonURL) == "" {
		return CADSettings{}, nil
	}
	out := CADSettings{
		PylonURL: text(KeyCADPylonURL), SharkfinURL: text(KeyCADSharkfinURL, KeySharkfinURL),
		PylonSource: text(KeyCADPylonSource), PylonProject: text(KeyCADPylonProject),
		PreviewBind: text(KeyCADPreviewBind), PreviewHost: text(KeyCADPreviewHost), Bundle: text(KeyCADBundle),
		CACert: text(KeyCADCACert, KeySharkfinCACert), ClientCert: text(KeyCADClientCert), ClientKey: text(KeyCADClientKey),
	}
	if out.ClientCert == "" && out.ClientKey == "" {
		out.ClientCert, out.ClientKey = text(KeySharkfinClientCert), text(KeySharkfinClientKey)
	}
	if out.PylonSource == "" {
		out.PylonSource = DefaultCADPylonSource
	}
	if out.PreviewBind == "" {
		out.PreviewBind = DefaultCADPreviewBind
	}
	for key, raw := range map[string]string{KeyCADPylonURL: out.PylonURL, KeyCADSharkfinURL: out.SharkfinURL} {
		u, err := neturl.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			u.User != nil || strings.ContainsAny(raw, "?#") || strings.ContainsFunc(raw, unicode.IsSpace) {
			return CADSettings{}, fmt.Errorf("%s is not a base URL: want http:// or https://, a host and at most a path", key)
		}
	}
	bind := net.ParseIP(out.PreviewBind)
	switch {
	case out.PylonProject == "":
		return CADSettings{}, fmt.Errorf("%s is not set: Pylon needs the project that the previews belong to", KeyCADPylonProject)
	case (out.ClientCert == "") != (out.ClientKey == ""):
		return CADSettings{}, fmt.Errorf("%s and %s go together: set both or neither", KeyCADClientCert, KeyCADClientKey)
	case bind == nil:
		return CADSettings{}, fmt.Errorf("%s is not an IP address", KeyCADPreviewBind)
	case bind.IsUnspecified() && out.PreviewHost == "":
		return CADSettings{}, fmt.Errorf("%s is not set: with this %s Pylon has to be told an address", KeyCADPreviewHost, KeyCADPreviewBind)
	}
	if ports := text(KeyCADPreviewPorts); ports != "" {
		first, last, isRange := strings.Cut(ports, "-")
		if !isRange {
			last = first
		}
		a, err := strconv.ParseUint(strings.TrimSpace(first), 10, 16)
		b, err2 := strconv.ParseUint(strings.TrimSpace(last), 10, 16)
		if err != nil || err2 != nil || a == 0 || b < a {
			return CADSettings{}, fmt.Errorf("%s is not a range of ports: want for example 4300-4399", KeyCADPreviewPorts)
		}
		out.FirstPort, out.LastPort = int(a), int(b)
	}
	return out, nil
}
