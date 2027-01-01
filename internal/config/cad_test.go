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
			PylonURL: "https://pylon.example", SharkfinURL: "https://chat.example", PylonSource: "replicator", PylonProject: "proj",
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
		}))
		want := CADSettings{
			PylonURL: "https://pylon.example", SharkfinURL: "http://10.0.0.1", PylonSource: "cad", PylonProject: "proj", PreviewBind: "0.0.0.0",
			PreviewHost: "10.0.0.2", FirstPort: 4300, LastPort: 4310, Bundle: "/web.zip", CACert: "/ca.pem", ClientCert: "/c2.pem", ClientKey: "/k2.pem",
		}
		if err != nil || s != want || !s.Plaintext() {
			t.Errorf("%+v, %v", s, err)
		}
	})
	for key, value := range map[string]string{
		"REPLICATOR_CAD_PYLON_URL": "https://user:secret@pylon.example", "REPLICATOR_CAD_PYLON_PROJECT": "", "REPLICATOR_CAD_SHARKFIN_URL": "secret",
		"REPLICATOR_CAD_PREVIEW_BIND": "0.0.0.0", "REPLICATOR_CAD_PREVIEW_PORTS": "9-1", "REPLICATOR_CAD_CLIENT_KEY": "/secret.pem",
	} {
		t.Run(key, func(t *testing.T) {
			if s, err := load(t, with(map[string]string{key: value})); err == nil || strings.Contains(err.Error(), "secret") {
				t.Errorf("%q: %+v, %v", value, s, err)
			}
		})
	}
}
