package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func loadSharkfin(t *testing.T) (SharkfinSettings, error) {
	t.Helper()
	mustLoad(t)
	return Sharkfin()
}

func TestSharkfinFromTheFiles(t *testing.T) {
	dir := isolate(t)
	if s, err := loadSharkfin(t); err != nil || s != (SharkfinSettings{}) || s.Enabled() {
		t.Errorf("without configuration: %+v, %v", s, err)
	}
	writeFile(t, filepath.Join(dir, "config.yaml"), `
sharkfin:
  url: https://chat.example/
  channel: replicator
  ca_cert: /etc/ca.crt
  client_cert: /etc/client.crt
  client_key: /etc/client.key
  scope_url: https://fort.example/replicator/
lifetime:
  milestone:
    channel: milestones
maintenance:
  channel: replicator
`, 0o644)
	writeFile(t, filepath.Join(dir, "secrets.yaml"), "sharkfin:\n  token: "+fakeSecret+"\n", 0o600)
	want := SharkfinSettings{
		URL: "https://chat.example", Channel: "replicator", Token: NewSecret(fakeSecret),
		CACert: "/etc/ca.crt", ClientCert: "/etc/client.crt", ClientKey: "/etc/client.key",
		ScopeURL: "https://fort.example/replicator", MilestoneChannel: "milestones",
	}
	s, err := loadSharkfin(t)
	if err != nil || s != want {
		t.Errorf("got  %+v, %v\nwant %+v", s, err, want)
	}
	if out := fmt.Sprintf("%v %+v %#v", s, s, s); strings.Contains(out, fakeSecret) {
		t.Errorf("printing the settings shows the token: %s", out)
	}

	// The environment beats the files, also for the keys with a "_".
	t.Setenv("SHARKFIN_CA_CERT", "/run/ca.crt")
	t.Setenv("SHARKFIN_CLIENT_CERT", "/run/client.crt")
	t.Setenv("SHARKFIN_CLIENT_KEY", "/run/client.key")
	t.Setenv("REPLICATOR_SHARKFIN_CLIENT_KEY", "/run/own.key")
	t.Setenv("REPLICATOR_SHARKFIN_SCOPE_URL", "https://other.example")
	t.Setenv("REPLICATOR_SHARKFIN_CHANNEL", "#printer")
	t.Setenv("REPLICATOR_SHARKFIN_TOKEN", "other")
	want = SharkfinSettings{
		URL: "https://chat.example", Channel: "printer", Token: NewSecret("other"),
		CACert: "/run/ca.crt", ClientCert: "/run/client.crt", ClientKey: "/run/own.key",
		ScopeURL: "https://other.example", MilestoneChannel: "milestones", MaintenanceChannel: "replicator",
	}
	if s, err := loadSharkfin(t); err != nil || s != want {
		t.Errorf("got  %+v, %v\nwant %+v", s, err, want)
	}
}

// TestSharkfinCertificatesAlone: a host that sets the certificates of the
// sharkfin command has no notifications for that.
func TestSharkfinCertificatesAlone(t *testing.T) {
	isolate(t)
	t.Setenv("SHARKFIN_CLIENT_CERT", "/run/client.crt")
	if s, err := loadSharkfin(t); err != nil || s.Enabled() {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestSharkfinTokenNeedsAPrivateFile(t *testing.T) {
	dir := isolate(t)
	path := filepath.Join(dir, "config.yaml")
	writeFile(t, path, "sharkfin:\n  token: "+fakeSecret+"\n", 0o644)
	if err := Load(); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "chmod 600") || strings.Contains(err.Error(), fakeSecret) {
		t.Errorf("Load: %v", err)
	}
	writeFile(t, path, "sharkfin:\n  token: "+fakeSecret+"\n", 0o600)
	mustLoad(t)
}

func TestSharkfinRefuses(t *testing.T) {
	for _, tc := range []struct{ name, env, value, key string }{
		{"no url", "URL", "", KeySharkfinURL},
		{"no channel", "CHANNEL", "", KeySharkfinChannel},
		{"a bare #", "CHANNEL", "#", KeySharkfinChannel},
		{"a path as channel", "CHANNEL", "a/b", KeySharkfinChannel},
		{"no scheme", "URL", "chat.example", KeySharkfinURL},
		{"another scheme", "URL", "ftp://chat.example", KeySharkfinURL},
		{"no host", "URL", "https:///x", KeySharkfinURL},
		{"a password", "URL", "https://u:" + fakeSecret + "@chat.example", KeySharkfinURL},
		{"a password in the link", "SCOPE_URL", "https://u:" + fakeSecret + "@fort.example", KeySharkfinScopeURL},
		{"a signed link", "SCOPE_URL", "https://fort.example/x?sig=" + fakeSecret, KeySharkfinScopeURL},
		{"a fragment", "SCOPE_URL", "https://fort.example/#" + fakeSecret, KeySharkfinScopeURL},
		{"a key without certificate", "CLIENT_KEY", "/x", KeySharkfinClientCert},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			t.Setenv("REPLICATOR_SHARKFIN_URL", "https://chat.example")
			t.Setenv("REPLICATOR_SHARKFIN_CHANNEL", "replicator")
			t.Setenv("REPLICATOR_SHARKFIN_"+tc.env, tc.value)
			_, err := loadSharkfin(t)
			if err == nil || !strings.Contains(err.Error(), tc.key) || strings.Contains(err.Error(), fakeSecret) {
				t.Errorf("%v, want an error that names %s", err, tc.key)
			}
		})
	}
	t.Run("the channel of the milestones", func(t *testing.T) {
		isolate(t)
		t.Setenv("REPLICATOR_SHARKFIN_URL", "https://chat.example")
		t.Setenv("REPLICATOR_SHARKFIN_CHANNEL", "replicator")
		t.Setenv("REPLICATOR_LIFETIME_MILESTONE_CHANNEL", "a b")
		if _, err := loadSharkfin(t); err == nil || !strings.Contains(err.Error(), KeyLifetimeMilestoneChannel) {
			t.Error(err)
		}
	})
}

func TestSharkfinPlaintext(t *testing.T) {
	for url, want := range map[string]bool{
		"https://chat.example": false, "http://127.0.0.1:1": false, "http://[::1]:1": false, "http://localhost:1": false,
		"http://chat.example": true, "http://192.0.2.1": true,
	} {
		if got := (SharkfinSettings{URL: url}).Plaintext(); got != want {
			t.Errorf("%s: %t", url, got)
		}
	}
}
