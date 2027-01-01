//go:build linux

package e2e_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // the driver freshDB provisions PostgreSQL with
)

// postgresEnv names the variable that runs the suite on PostgreSQL: the DSN
// of a server and a role that may create databases. Without it the suite
// runs on SQLite. It is the variable the store's own tests use.
const postgresEnv = "REPLICATOR_TEST_POSTGRES_DSN"

// freshDB returns the DSN of a database of its own, isolated from every
// other daemon's, on whichever backend the suite runs against.
//
// SQLite: the path of a new file in a temporary directory; the daemon
// creates it on start.
// PostgreSQL: a new database beside the one postgresEnv names, dropped when
// the test ends.
func freshDB(t *testing.T) string {
	t.Helper()
	admin := os.Getenv(postgresEnv)
	if admin == "" {
		return filepath.Join(t.TempDir(), "replicator.db")
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("%s: %v", postgresEnv, err)
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "replicator_e2e_" + hex.EncodeToString(suffix[:])
	db, err := sql.Open("pgx", admin)
	if err != nil {
		t.Fatalf("%s: %v", postgresEnv, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	// The name is made here, of hex digits: nothing to quote.
	if _, err := db.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		_ = db.Close()
		t.Fatalf("creating the database %s: %v", name, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
		defer cancel()
		if _, err := db.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("dropping the database %s: %v", name, err)
		}
		_ = db.Close()
	})
	u.Path = "/" + name
	return u.String()
}

// useFreshDB gives the sandbox's daemon its database, once: a daemon
// started again in the same sandbox finds its data. On SQLite that is the
// default file under the sandbox's own state directory, which no other
// sandbox shares; on PostgreSQL it is a database of its own, given as
// REPLICATOR_DB.
func (sb *sandbox) useFreshDB() {
	sb.t.Helper()
	if os.Getenv(postgresEnv) == "" {
		return
	}
	if _, ok := sb.env["REPLICATOR_DB"]; !ok {
		sb.env["REPLICATOR_DB"] = freshDB(sb.t)
	}
}

// TestFreshDB: two daemons with a database each do not see each other's
// tallies, on either backend, and a daemon given a database with --db keeps
// its data there across a restart.
func TestFreshDB(t *testing.T) {
	t.Parallel()
	start := func() (*daemon, *sandbox) {
		fp := newPrinter(t, spoolStatus(1, 0, 0, "", canvasOn2))
		fp.setCanvas(canvasOn2)
		sb := newSandbox(t).usePrinter(fp)
		d := startDaemon(t, sb, withArgs("--db", freshDB(t)))
		d.awaitConnected()
		return d, sb
	}
	a, sbA := start()
	b, _ := start()
	sbA.run("spools", "set", "1", "--used", "321", "--url", a.url).wantExit(t, 0)
	if got := a.spools().Spools[0].UsedG; got != 321 {
		t.Errorf("daemon A: Spool 1 at %g g, want 321", got)
	}
	if got := b.awaitSpools("daemon B's slots", func(s apiSpools) bool { return len(s.Spools) == 4 }).Spools[0].UsedG; got != 0 {
		t.Errorf("daemon B: Spool 1 at %g g, want 0: it has its own database", got)
	}
	a.down()
	a = a.up()
	if got := a.awaitSpools("daemon A's slots", func(s apiSpools) bool { return len(s.Spools) > 0 }).Spools[0].UsedG; got != 321 {
		t.Errorf("daemon A after a restart: Spool 1 at %g g, want 321", got)
	}
}
