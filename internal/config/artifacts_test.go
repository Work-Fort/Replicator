package config

import (
	"fmt"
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

func TestArtifactS3Settings(t *testing.T) {
	dir := isolate(t)
	load := func() (ArtifactSettings, error) {
		t.Helper()
		if err := Load(); err != nil {
			t.Fatal(err)
		}
		return Artifacts()
	}
	for k, v := range map[string]string{
		"ENDPOINT": "https://s3.example/", "BUCKET": "files", "ACCESS_KEY_ID": "key-id", "SECRET_ACCESS_KEY": "hunter2secret",
	} {
		t.Setenv("REPLICATOR_ARTIFACT_S3_"+k, v)
	}
	s, err := load()
	want := S3Settings{Endpoint: "https://s3.example", Bucket: "files", Region: DefaultS3Region, PathStyle: true, AccessKeyID: NewSecret("key-id"), SecretAccessKey: NewSecret("hunter2secret")}
	if err != nil || s.S3 != want || s.Dir != "" {
		t.Errorf("%+v, %v; want %+v and no directory", s, err, want)
	}
	if shown := fmt.Sprintf("%v %+v %#v", s, s, s); strings.Contains(shown, "hunter2secret") || strings.Contains(shown, "key-id") {
		t.Errorf("a key is shown: %s", shown)
	}
	for k, v := range map[string]string{"DIR": "/srv/files", "S3_PUBLIC_ENDPOINT": "https://files.example", "S3_REGION": "auto", "S3_PREFIX": "fort", "S3_PATH_STYLE": "false"} {
		t.Setenv("REPLICATOR_ARTIFACT_"+k, v)
	}
	want.PublicEndpoint, want.Region, want.Prefix, want.PathStyle = "https://files.example", "auto", "fort", false
	if s, err = load(); err != nil || s.S3 != want || s.Dir != "" {
		t.Errorf("%+v, %v; want %+v and no directory", s, err, want)
	}
	for key, v := range map[string]string{KeyArtifactS3Bucket: "", KeyArtifactS3Endpoint: "", KeyArtifactS3AccessKeyID: "", KeyArtifactS3SecretAccessKey: "", KeyArtifactS3PathStyle: "sometimes"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("REPLICATOR_"+strings.ToUpper(strings.ReplaceAll(key, ".", "_")), v)
			if _, err := load(); err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "hunter2secret") {
				t.Errorf("%q: %v", v, err)
			}
		})
	}
	for _, key := range []string{"access_key_id", "secret_access_key"} {
		path := filepath.Join(dir, "config.yaml")
		writeFile(t, path, "artifact:\n  s3:\n    "+key+": hunter2secret\n", 0o644)
		if err := Load(); err == nil || !strings.Contains(err.Error(), "chmod 600") || strings.Contains(err.Error(), "hunter2secret") {
			t.Errorf("a file that others can read, with %s: %v", key, err)
		}
	}
}

func TestArtifactBackend(t *testing.T) {
	isolate(t)
	files := filepath.Join(StatePath(), "artifacts")
	bucket := map[string]string{"S3_ENDPOINT": "https://s3.example", "S3_BUCKET": "files", "S3_ACCESS_KEY_ID": "key-id", "S3_SECRET_ACCESS_KEY": "hunter2secret"}
	for name, tc := range map[string]struct {
		backend string
		s3      bool
		env     map[string]string
		dir     string
		db      bool
		maxMiB  int64
		fails   string
	}{
		"none":              {dir: files, maxMiB: 1024},
		"fs":                {backend: "fs", dir: files, maxMiB: 1024},
		"fs elsewhere":      {backend: "fs", env: map[string]string{"DIR": "/srv/files"}, dir: "/srv/files", maxMiB: 1024},
		"a bucket":          {s3: true, maxMiB: 1024},
		"s3":                {backend: "s3", s3: true, maxMiB: 1024},
		"db":                {backend: "db", db: true, maxMiB: 256},
		"db, a directory":   {backend: "db", env: map[string]string{"DIR": "/srv/files"}, db: true, maxMiB: 256},
		"db, larger":        {backend: "db", env: map[string]string{"MAX_SIZE": "4096"}, db: true, maxMiB: 4096},
		"db, any size":      {backend: "db", env: map[string]string{"MAX_SIZE": "0"}, db: true},
		"s3 without bucket": {backend: "s3", fails: KeyArtifactS3Bucket},
		"fs with a bucket":  {backend: "fs", s3: true, fails: KeyArtifactS3Bucket},
		"db with a bucket":  {backend: "db", s3: true, fails: KeyArtifactS3Bucket},
		"another":           {backend: "tape", fails: KeyArtifactBackend},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("REPLICATOR_ARTIFACT_BACKEND", tc.backend)
			for k, v := range tc.env {
				t.Setenv("REPLICATOR_ARTIFACT_"+k, v)
			}
			if tc.s3 {
				for k, v := range bucket {
					t.Setenv("REPLICATOR_ARTIFACT_"+k, v)
				}
			}
			if err := Load(); err != nil {
				t.Fatal(err)
			}
			s, err := Artifacts()
			if tc.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fails) {
					t.Errorf("%v, want an error about %s", err, tc.fails)
				}
				return
			}
			if err != nil || s.Dir != tc.dir || s.DB != tc.db || s.S3.Enabled() != tc.s3 || s.MaxBytes != tc.maxMiB<<20 {
				t.Errorf("%+v, %v; want %+v", s, err, tc)
			}
		})
	}
}
