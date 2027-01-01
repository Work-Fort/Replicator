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
	// SharkfinMTLSURL is where Sharkfin takes the daemon's client certificate. It is
	// SharkfinURL where one listener is for everything.
	SharkfinMTLSURL string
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
	// MTLS is the listener for agents with a client certificate.
	MTLS CADAgentListener
}

// CADAgentListener is the listener for the agents that are known by a client certificate.
type CADAgentListener struct {
	// Bind is its IP address and port, "" for none.
	Bind string
	// CACert, Cert and Key are the paths of PEM files: the authority of the agents'
	// certificates, and the listener's own certificate.
	CACert, Cert, Key string
	// AgentSuffix is what follows the agent's name in a DNS name of its certificate.
	// "": the name is the certificate's common name.
	AgentSuffix string
}

// Enabled reports whether there is such a listener.
func (l CADAgentListener) Enabled() bool { return l.Bind != "" }

// Enabled reports whether there are live designs.
func (s CADSettings) Enabled() bool { return s.PylonURL != "" }

// Plaintext reports whether Sharkfin is reached over the network without TLS.
func (s CADSettings) Plaintext() bool { return SharkfinSettings{URL: s.SharkfinURL}.Plaintext() }

// cadText is the first of the keys that is set.
func cadText(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(K.String(k)); v != "" {
			return v
		}
	}
	return ""
}

// CADClientFiles are the PEM files that the client commands of the live designs reach an
// https daemon with: an authority to trust, and the agent's certificate. The flags come
// after the keys of the live designs, as everywhere, and before those of Sharkfin, whose
// server knows an agent by the same certificate.
func CADClientFiles(flagCA, flagCert, flagKey string) (ca, cert, key string, err error) {
	either := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	ca = either(either(cadText(KeyCADCACert), flagCA), cadText(KeySharkfinCACert))
	if cert, key = cadText(KeyCADClientCert), cadText(KeyCADClientKey); cert == "" && key == "" {
		cert, key = flagCert, flagKey
	}
	if cert == "" && key == "" {
		cert, key = cadText(KeySharkfinClientCert), cadText(KeySharkfinClientKey)
	}
	if (cert == "") != (key == "") {
		return "", "", "", fmt.Errorf("the client certificate and its key go together: set both or neither")
	}
	return ca, cert, key, nil
}

// CAD reads the settings of the live designs. Without cad.pylon.url there are none,
// and the other keys are not looked at. It fails on a value that makes no sense, and
// names the key and not the value.
func CAD() (CADSettings, error) {
	text := cadText
	if text(KeyCADPylonURL) == "" {
		return CADSettings{}, nil
	}
	out := CADSettings{
		PylonURL: text(KeyCADPylonURL), SharkfinURL: text(KeyCADSharkfinURL, KeySharkfinURL),
		PylonSource: text(KeyCADPylonSource), PylonProject: text(KeyCADPylonProject),
		PreviewBind: text(KeyCADPreviewBind), PreviewHost: text(KeyCADPreviewHost), Bundle: text(KeyCADBundle),
		CACert: text(KeyCADCACert, KeySharkfinCACert), ClientCert: text(KeyCADClientCert), ClientKey: text(KeyCADClientKey),
		SharkfinMTLSURL: text(KeyCADSharkfinMTLSURL),
	}
	if out.SharkfinMTLSURL == "" {
		out.SharkfinMTLSURL = out.SharkfinURL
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
	for key, raw := range map[string]string{KeyCADPylonURL: out.PylonURL, KeyCADSharkfinURL: out.SharkfinURL, KeyCADSharkfinMTLSURL: out.SharkfinMTLSURL} {
		if key == KeyCADSharkfinMTLSURL && raw == out.SharkfinURL {
			continue // checked by its own key
		}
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
	var err error
	out.MTLS, err = cadAgentListener()
	if err != nil {
		return CADSettings{}, err
	}
	return out, nil
}

// cadAgentListener reads the settings of the listener for agents. Without cad.mtls.bind
// there is none, and the other keys are not looked at.
func cadAgentListener() (CADAgentListener, error) {
	l := CADAgentListener{
		Bind: cadText(KeyCADMTLSBind), CACert: cadText(KeyCADMTLSCACert, KeyCADCACert), Cert: cadText(KeyCADMTLSCert), Key: cadText(KeyCADMTLSKey),
		// Also written as the DNS name of a wildcard.
		AgentSuffix: strings.TrimPrefix(strings.TrimPrefix(cadText(KeyCADMTLSAgentSuffix), "*"), "."),
	}
	if !l.Enabled() {
		return CADAgentListener{}, nil
	}
	host, port, err := net.SplitHostPort(l.Bind)
	if n, portErr := strconv.ParseUint(port, 10, 16); err != nil || portErr != nil || n == 0 || net.ParseIP(host) == nil {
		return CADAgentListener{}, fmt.Errorf("%s is not an IP address with a port: want for example 127.0.0.1:3267", KeyCADMTLSBind)
	}
	if l.Cert == "" || l.Key == "" {
		return CADAgentListener{}, fmt.Errorf("%s and %s are both needed with %s", KeyCADMTLSCert, KeyCADMTLSKey, KeyCADMTLSBind)
	}
	if l.CACert == "" {
		return CADAgentListener{}, fmt.Errorf("%s is not set: the listener needs the authority of the agents' certificates", KeyCADMTLSCACert)
	}
	return l, nil
}
