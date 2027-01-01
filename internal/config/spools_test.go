package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSpoolsDefaults(t *testing.T) {
	isolate(t)
	mustLoad(t)
	got, err := Spools()
	if err != nil {
		t.Fatal(err)
	}
	// Off unless turned on; 1 kg spools; the margin and the exception of
	// the documented defaults.
	if got.JamFallbackEnabled || got.DefaultCapacityG != 1000 || len(got.SlotCapacityG) != 0 ||
		got.JamFallbackMarginPct != DefaultJamFallbackMargin || !slices.Equal(got.JamFallbackExceptions, []int{DefaultJamFallbackException}) {
		t.Errorf("defaults: %+v", got)
	}
	if got, want := DefaultDSN(), filepath.Join(os.Getenv("XDG_STATE_HOME"), "replicator", "replicator.db"); got != want {
		t.Errorf("DefaultDSN %q, want %q", got, want)
	}
}

func TestSpoolsSources(t *testing.T) {
	const file = `
spool:
  capacity:
    default: 750
    2: 250
    "4": 3000.5
jam:
  fallback:
    enable: true
    margin: 7.5
    exceptions: [1263, 1264]
db: /var/lib/example/replicator.db
`
	for _, tc := range []struct {
		name     string
		file     string
		env      map[string]string
		enabled  bool
		capacity float64
		slots    map[int]float64
		margin   float64
		codes    []int
	}{
		{"config file", file, nil, true, 750, map[int]float64{1: 250, 3: 3000.5}, 7.5, []int{1263, 1264}},
		{"environment", "", map[string]string{
			"REPLICATOR_JAM_FALLBACK_ENABLE": "true", "REPLICATOR_JAM_FALLBACK_MARGIN": "5", "REPLICATOR_JAM_FALLBACK_EXCEPTIONS": "1263, 1265",
			"REPLICATOR_SPOOL_CAPACITY_DEFAULT": "500", "REPLICATOR_SPOOL_CAPACITY_1": "1000", "REPLICATOR_SPOOL_CAPACITY_3": "2000",
		}, true, 500, map[int]float64{0: 1000, 2: 2000}, 5, []int{1263, 1265}},
		{"the environment beats the file", file, map[string]string{
			"REPLICATOR_JAM_FALLBACK_ENABLE": "false", "REPLICATOR_SPOOL_CAPACITY_2": "300", "REPLICATOR_JAM_FALLBACK_EXCEPTIONS": "1263",
		}, false, 750, map[int]float64{1: 300, 3: 3000.5}, 7.5, []int{1263}},
		{"margin 0", "", map[string]string{"REPLICATOR_JAM_FALLBACK_MARGIN": "0"}, false, 1000, map[int]float64{}, 0, []int{1263}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolate(t)
			if tc.file != "" {
				writeFile(t, filepath.Join(dir, "config.yaml"), tc.file, 0o644)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			mustLoad(t)
			got, err := Spools()
			if err != nil {
				t.Fatal(err)
			}
			if got.JamFallbackEnabled != tc.enabled || got.DefaultCapacityG != tc.capacity || got.JamFallbackMarginPct != tc.margin ||
				!maps.Equal(got.SlotCapacityG, tc.slots) || !slices.Equal(got.JamFallbackExceptions, tc.codes) {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestSpoolsRefusesNonsense(t *testing.T) {
	for _, tc := range []struct {
		env, value, key string
	}{
		{"REPLICATOR_SPOOL_CAPACITY_DEFAULT", "0", KeySpoolCapacityDefault},
		{"REPLICATOR_SPOOL_CAPACITY_DEFAULT", "a kilo", KeySpoolCapacityDefault},
		{"REPLICATOR_SPOOL_CAPACITY_2", "-5", "spool.capacity.2"},
		{"REPLICATOR_JAM_FALLBACK_ENABLE", "maybe", KeyJamFallbackEnable},
		{"REPLICATOR_JAM_FALLBACK_MARGIN", "-1", KeyJamFallbackMargin},
		{"REPLICATOR_JAM_FALLBACK_MARGIN", "101", KeyJamFallbackMargin},
		{"REPLICATOR_JAM_FALLBACK_MARGIN", "wide", KeyJamFallbackMargin},
		{"REPLICATOR_JAM_FALLBACK_EXCEPTIONS", "1263,jam", KeyJamFallbackExceptions},
		{"REPLICATOR_JAM_FALLBACK_EXCEPTIONS", "-3", KeyJamFallbackExceptions},
	} {
		t.Run(tc.env+"="+tc.value, func(t *testing.T) {
			isolate(t)
			t.Setenv(tc.env, tc.value)
			mustLoad(t)
			if _, err := Spools(); err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("error %v, want one naming %s", err, tc.key)
			}
		})
	}
}

// A PostgreSQL DSN holds the database's password: a file that sets one must
// be its owner's only, as for the other secrets, and the DSN is logged
// without the password. A SQLite path is no secret.
func TestDatabaseDSN(t *testing.T) {
	const pg = "db: postgres://replicator:" + fakeSecret + "@db.example:5432/replicator?sslmode=require\n"
	for _, tc := range []struct {
		name string
		body string
		mode os.FileMode
		ok   bool
	}{
		{"a SQLite path in a readable config.yaml", "db: /var/lib/example/replicator.db\n", 0o644, true},
		{"a PostgreSQL DSN in a readable config.yaml", pg, 0o644, false},
		{"a PostgreSQL DSN in config.yaml 0600", pg, 0o600, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolate(t)
			writeFile(t, filepath.Join(dir, "config.yaml"), tc.body, tc.mode)
			err := Load()
			if (err == nil) != tc.ok {
				t.Fatalf("Load: %v, want ok %v", err, tc.ok)
			}
			if err != nil && (strings.Contains(err.Error(), fakeSecret) || !strings.Contains(err.Error(), "chmod 600")) {
				t.Errorf("error %q", err)
			}
		})
	}
	for dsn, want := range map[string]string{
		"/var/lib/example/replicator.db": "/var/lib/example/replicator.db",
		"":                               "",
		"postgres://replicator:" + fakeSecret + "@db.example:5432/replicator?sslmode=require": "postgres://db.example:5432/replicator?sslmode=require",
	} {
		if got := RedactedDSN(dsn); got != want || strings.Contains(got, fakeSecret) {
			t.Errorf("RedactedDSN(%q) = %q, want %q", dsn, got, want)
		}
	}
	// The environment and the secrets file are where it belongs otherwise.
	isolate(t)
	t.Setenv("REPLICATOR_DB", "postgres://replicator@db.example/replicator")
	mustLoad(t)
	if got := K.String(KeyDB); got != "postgres://replicator@db.example/replicator" {
		t.Errorf("db from the environment: %q", got)
	}
}
