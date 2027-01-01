package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
)

// TestDSNEnv names the environment variable that holds the DSN of a
// PostgreSQL server and a role that may create databases. The tests are
// skipped without it: there is no in-memory PostgreSQL. Every test makes a
// database of its own beside the one the DSN names, and drops it.
const TestDSNEnv = "REPLICATOR_TEST_POSTGRES_DSN"

// newDatabase returns the DSN of a new, empty database.
func newDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv(TestDSNEnv)
	if dsn == "" {
		t.Skip(TestDSNEnv + " not set; skipping the PostgreSQL store tests")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("%s is not a URL", TestDSNEnv)
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Letters and digits only: nothing to quote.
	name := "replicator_store_" + strings.ToLower(rand.Text())
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
		_ = admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("dropping the database %s: %v", name, err)
		}
		_ = admin.Close()
	})
	u.Path = "/" + name
	return u.String()
}

// newTestStore returns a store on a new database as the port it implements.
func newTestStore(t *testing.T) domain.Store {
	t.Helper()
	s, err := Open(newDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStore(t *testing.T) { storetest.Run(t, newTestStore) }

func TestStorePrinters(t *testing.T) {
	storetest.RunBackend(t, storetest.Backend{
		New:  newDatabase,
		Open: func(dsn string) (domain.Store, error) { return Open(dsn) },
		// The tests change the schema under this connection, so it keeps no
		// prepared statements.
		Connect: func(dsn string) (*sql.DB, error) {
			u, err := url.Parse(dsn)
			if err != nil {
				return nil, err
			}
			q := u.Query()
			q.Set("default_query_exec_mode", "exec")
			u.RawQuery = q.Encode()
			return sql.Open("pgx", u.String())
		},
		Migrator: migrator,
	})
}

// The migrations run on every open and change nothing the second time.
func TestStoreReopen(t *testing.T) {
	dsn := newDatabase(t)
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := t.Context()
	storetest.Register(t, s, storetest.PrinterID)
	if err := s.SaveSpool(ctx, storetest.PrinterID, &domain.SpoolUsage{TrayID: 2, Present: true, UsedG: 640}); err != nil {
		t.Fatal(err)
	}
	again, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if u, err := again.GetSpool(ctx, storetest.PrinterID, 0, 2); err != nil || u.UsedG != 640 {
		t.Errorf("through a second connection: %+v, %v", u, err)
	}
}
