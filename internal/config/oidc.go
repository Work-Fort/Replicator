package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// OIDCGrant is what a subject of the issuer may do.
type OIDCGrant struct {
	Subject     string    `json:"subject"`
	Printers    oneOrMore `json:"printers"`
	Permissions oneOrMore `json:"permissions"`
}

// oneOrMore is a list of strings that may be written as a single one.
type oneOrMore []string

func (l *oneOrMore) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil && !bytes.Equal(b, []byte("null")) {
		*l = oneOrMore{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(l))
}

// OIDCSettings is the issuer whose signed tokens the daemon accepts.
type OIDCSettings struct {
	Issuer, JWKSURL, Audience string
	Grants                    []OIDCGrant
}

// Enabled reports whether there is an issuer.
func (s OIDCSettings) Enabled() bool { return s.Issuer != "" }

// OIDC reads the configuration of the issuer. It fails on one that makes no
// sense, naming the key.
func OIDC() (OIDCSettings, error) {
	out := OIDCSettings{Issuer: K.String(KeyOIDCIssuer), JWKSURL: K.String(KeyOIDCJWKSURL), Audience: K.String(KeyOIDCAudience)}
	if raw := K.Get(KeyOIDCGrants); raw != nil && raw != "" {
		// A list in YAML, or JSON from the environment.
		var b []byte
		if s, ok := raw.(string); ok {
			b = []byte(s)
		} else {
			var err error
			if b, err = json.Marshal(raw); err != nil {
				return out, fmt.Errorf("%s: %w", KeyOIDCGrants, err)
			}
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		err := d.Decode(&out.Grants)
		if err == nil && !errors.Is(d.Decode(&struct{}{}), io.EOF) {
			err = errors.New("there is something after the list")
		}
		if err != nil {
			return out, fmt.Errorf("%s: want a list of subject, printers and permissions: %w", KeyOIDCGrants, err)
		}
	}
	if !out.Enabled() && (out.JWKSURL != "" || out.Audience != "" || len(out.Grants) > 0) {
		return out, fmt.Errorf("%s is not set, but other keys of auth.oidc are", KeyOIDCIssuer)
	}
	return out, nil
}
