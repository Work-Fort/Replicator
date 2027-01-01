// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

func TestCAD(t *testing.T) {
	load := func(t *testing.T, env map[string]string) (CADSettings, error) {
		t.Helper()
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		for _, k := range []string{"SHARKFIN_CA_CERT", "SHARKFIN_CLIENT_CERT", "SHARKFIN_CLIENT_KEY"} {
			t.Setenv(k, "") // those of the machine that runs the tests
		}
		for k, v := range env {
			t.Setenv(k, v)
		}
		if err := Load(); err != nil {
			t.Fatal(err)
		}
		return CAD()
	}
	base := map[string]string{
		"REPLICATOR_CAD_PYLON_URL": "https://pylon.example", "REPLICATOR_CAD_PYLON_PROJECT": "proj",
		"REPLICATOR_SHARKFIN_URL": "https://chat.example", "REPLICATOR_SHARKFIN_CLIENT_CERT": "/c.pem", "REPLICATOR_SHARKFIN_CLIENT_KEY": "/k.pem",
	}
	with := func(more map[string]string) map[string]string {
		out := map[string]string{}
		for _, m := range []map[string]string{base, more} {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	t.Run("none", func(t *testing.T) {
		if s, err := load(t, map[string]string{"REPLICATOR_CAD_PREVIEW_PORTS": "x"}); err != nil || s.Enabled() {
			t.Errorf("%+v, %v", s, err)
		}
	})
	t.Run("defaults", func(t *testing.T) {
		s, err := load(t, base)
		want := CADSettings{
			PylonURL: "https://pylon.example", SharkfinURL: "https://chat.example", SharkfinMTLSURL: "https://chat.example", PylonSource: "replicator", PylonProject: "proj",
			PreviewBind: "127.0.0.1", ClientCert: "/c.pem", ClientKey: "/k.pem",
		}
		if err != nil || s != want || !s.Enabled() {
			t.Errorf("%+v, %v", s, err)
		}
	})
	t.Run("all", func(t *testing.T) {
		s, err := load(t, with(map[string]string{
			"REPLICATOR_CAD_SHARKFIN_URL": "http://10.0.0.1", "REPLICATOR_CAD_PYLON_SOURCE": "cad", "REPLICATOR_CAD_PREVIEW_BIND": "0.0.0.0",
			"REPLICATOR_CAD_PREVIEW_HOST": "10.0.0.2", "REPLICATOR_CAD_PREVIEW_PORTS": "4300-4310", "REPLICATOR_CAD_BUNDLE": "/web.zip",
			"REPLICATOR_CAD_CA_CERT": "/ca.pem", "REPLICATOR_CAD_CLIENT_CERT": "/c2.pem", "REPLICATOR_CAD_CLIENT_KEY": "/k2.pem",
			"REPLICATOR_CAD_SHARKFIN_MTLS_URL": "https://mtls.chat.example", "REPLICATOR_CAD_MTLS_BIND": "0.0.0.0:3267", "REPLICATOR_CAD_MTLS_CA_CERT": "/agents.pem",
			"REPLICATOR_CAD_MTLS_CERT": "/s.pem", "REPLICATOR_CAD_MTLS_KEY": "/sk.pem", "REPLICATOR_CAD_MTLS_AGENT_SUFFIX": "*.agents.example",
		}))
		want := CADSettings{
			PylonURL: "https://pylon.example", SharkfinURL: "http://10.0.0.1", PylonSource: "cad", PylonProject: "proj", PreviewBind: "0.0.0.0",
			PreviewHost: "10.0.0.2", FirstPort: 4300, LastPort: 4310, Bundle: "/web.zip", CACert: "/ca.pem", ClientCert: "/c2.pem", ClientKey: "/k2.pem",
			SharkfinMTLSURL: "https://mtls.chat.example",
			MTLS:            CADAgentListener{Bind: "0.0.0.0:3267", CACert: "/agents.pem", Cert: "/s.pem", Key: "/sk.pem", AgentSuffix: "agents.example"},
		}
		if err != nil || s != want || !s.Plaintext() {
			t.Errorf("%+v, %v", s, err)
		}
	})
	for key, value := range map[string]string{
		"REPLICATOR_CAD_PYLON_URL": "https://user:secret@pylon.example", "REPLICATOR_CAD_PYLON_PROJECT": "", "REPLICATOR_CAD_SHARKFIN_URL": "secret",
		"REPLICATOR_CAD_PREVIEW_BIND": "0.0.0.0", "REPLICATOR_CAD_PREVIEW_PORTS": "9-1", "REPLICATOR_CAD_CLIENT_KEY": "/secret.pem",
		"REPLICATOR_CAD_SHARKFIN_MTLS_URL": "secret", "REPLICATOR_CAD_MTLS_BIND": "127.0.0.1:3267",
	} {
		t.Run(key, func(t *testing.T) {
			if s, err := load(t, with(map[string]string{key: value})); err == nil || strings.Contains(err.Error(), "secret") {
				t.Errorf("%q: %+v, %v", value, s, err)
			}
		})
	}
	t.Run("the listener for agents", func(t *testing.T) {
		listener := map[string]string{
			"REPLICATOR_CAD_MTLS_BIND": "127.0.0.1:3267", "REPLICATOR_CAD_MTLS_CERT": "/s.pem", "REPLICATOR_CAD_MTLS_KEY": "/sk.pem", "REPLICATOR_CAD_CA_CERT": "/ca.pem",
		}
		s, err := load(t, with(listener))
		if want := (CADAgentListener{Bind: "127.0.0.1:3267", CACert: "/ca.pem", Cert: "/s.pem", Key: "/sk.pem"}); err != nil || s.MTLS != want {
			t.Errorf("%+v, %v", s.MTLS, err)
		}
		for key, value := range map[string]string{
			"REPLICATOR_CAD_MTLS_BIND": "secret:3267", "REPLICATOR_CAD_MTLS_CERT": "", "REPLICATOR_CAD_MTLS_KEY": "", "REPLICATOR_CAD_CA_CERT": "",
		} {
			bad := with(listener)
			bad[key] = value
			if s, err := load(t, bad); err == nil || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s=%q: %+v, %v", key, value, s, err)
			}
		}
	})
	t.Run("the files of a client", func(t *testing.T) {
		for _, c := range []struct {
			env, flags, want [3]string
		}{
			{[3]string{}, [3]string{}, [3]string{"", "/c.pem", "/k.pem"}},
			{[3]string{}, [3]string{"/fa", "/fc", "/fk"}, [3]string{"/fa", "/fc", "/fk"}},
			{[3]string{"/ea", "/ec", "/ek"}, [3]string{"/fa", "/fc", "/fk"}, [3]string{"/ea", "/ec", "/ek"}},
		} {
			if _, err := load(t, with(map[string]string{"REPLICATOR_CAD_CA_CERT": c.env[0], "REPLICATOR_CAD_CLIENT_CERT": c.env[1], "REPLICATOR_CAD_CLIENT_KEY": c.env[2]})); err != nil {
				t.Fatal(err)
			}
			ca, cert, key, err := CADClientFiles(c.flags[0], c.flags[1], c.flags[2])
			if got := [3]string{ca, cert, key}; err != nil || got != c.want {
				t.Errorf("%v with the flags %v: %v, %v", c.env, c.flags, got, err)
			}
		}
		if _, err := load(t, with(map[string]string{"REPLICATOR_CAD_CA_CERT": "", "REPLICATOR_CAD_CLIENT_CERT": "", "REPLICATOR_CAD_CLIENT_KEY": ""})); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := CADClientFiles("", "/fc", ""); err == nil {
			t.Error("a certificate without its key is taken")
		}
	})
}
