package db

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/postgres"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
)

func TestOpenSelectsBackend(t *testing.T) {
	for _, tc := range []struct {
		name, dsn string
		want      string
	}{
		{"empty is SQLite in memory", "", "*sqlite.Store"},
		{"a path is SQLite", filepath.Join(t.TempDir(), "replicator.db"), "*sqlite.Store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Open(tc.dsn)
			if err != nil {
				t.Fatalf("Open(%q): %v", tc.dsn, err)
			}
			defer func() { _ = s.Close() }()
			if got := fmt.Sprintf("%T", s); got != tc.want {
				t.Errorf("Open(%q) is a %s, want %s", tc.dsn, got, tc.want)
			}
			if err := s.Ping(t.Context()); err != nil {
				t.Errorf("Ping: %v", err)
			}
		})
	}
}

// A postgres DSN goes to the PostgreSQL store: with nothing listening
// there, the error is its connection error, not SQLite making a file.
func TestOpenSelectsPostgres(t *testing.T) {
	for _, dsn := range []string{
		"postgres://user@127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
		"postgresql://user@127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
	} {
		if !IsPostgres(dsn) {
			t.Errorf("IsPostgres(%q) is false", dsn)
		}
		s, err := Open(dsn)
		if err == nil {
			_ = s.Close()
			t.Fatalf("Open(%q) succeeded with nothing listening", dsn)
		}
	}
	if IsPostgres("/var/lib/replicator/replicator.db") || IsPostgres("") {
		t.Error("IsPostgres takes a path for a PostgreSQL DSN")
	}
}

// Both backends implement the whole port.
var (
	_ domain.Store = (*sqlite.Store)(nil)
	_ domain.Store = (*postgres.Store)(nil)
)
