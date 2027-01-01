package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestArtifactSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)
	load := func() (ArtifactSettings, error) {
		t.Helper()
		if err := Load(); err != nil {
			t.Fatal(err)
		}
		return Artifacts()
	}
	s, err := load()
	if err != nil || s.Dir != filepath.Join(home, "replicator", "artifacts") || s.MaxBytes != 1<<30 || s.LinkTTL != 0 || len(s.Limits) != 0 || len(s.Clients) != 0 {
		t.Errorf("defaults: %+v, %v", s, err)
	}
	for k, v := range map[string]string{
		"DIR": "/srv/files", "URL": "https://files.example/", "LINK_TTL": "60", "MAX_SIZE": "0",
		"TIMELAPSE_MAX_AGE": "30", "TIMELAPSE_MAX_SIZE": "2048", "SNAPSHOT_MAX_AGE": "0",
		"CLIENTS_WEB_TOKEN": "secret-token", "CLIENTS_WEB_PERMISSIONS": domain.PermArtifactsRead + "," + domain.PermArtifactsCreate,
		"CLIENTS_WEB_PRINTERS": "prt_a, unassigned",
	} {
		t.Setenv("REPLICATOR_ARTIFACT_"+k, v)
	}
	s, err = load()
	if err != nil || s.Dir != "/srv/files" || s.URL != "https://files.example" || s.LinkTTL != time.Minute || s.MaxBytes != 0 || len(s.Limits) != 1 ||
		s.Limits[domain.ArtifactTimelapse] != (domain.ArtifactLimit{MaxAge: 30 * 24 * time.Hour, MaxBytes: 2 << 30}) {
		t.Errorf("%+v, %v", s, err)
	}
	if len(s.Clients) != 1 || s.Clients[0].Name != "web" || s.Clients[0].Token.Reveal() != "secret-token" || len(s.Clients[0].Permissions) != 2 || len(s.Clients[0].Printers) != 2 {
		t.Errorf("clients %+v", s.Clients)
	}
	for k, v := range map[string]string{"LINK_TTL": "0", "MAX_SIZE": "-1", "TIMELAPSE_MAX_AGE": "soon", "SNAPSHOT_MAX_SIZE": "99999999999999"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv("REPLICATOR_ARTIFACT_"+k, v)
			if err := Load(); err != nil {
				t.Fatal(err)
			}
			key := "artifact." + strings.ReplaceAll(strings.ToLower(k), "_", ".")
			if _, err := Artifacts(); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("%s=%s: %v", k, v, err)
			}
		})
	}
}
