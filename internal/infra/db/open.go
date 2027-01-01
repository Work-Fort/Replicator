// Package db opens the daemon's store: SQLite or PostgreSQL, chosen by the
// DSN.
package db

import (
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/postgres"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
)

// IsPostgres reports whether dsn names a PostgreSQL database.
func IsPostgres(dsn string) bool { return strings.HasPrefix(dsn, "postgres") }

// Open selects the database backend by the DSN: one starting with
// "postgres" is PostgreSQL; anything else is SQLite, the path of the
// database file, or an in-memory database when empty.
func Open(dsn string) (domain.Store, error) {
	if IsPostgres(dsn) {
		return postgres.Open(dsn)
	}
	return sqlite.Open(dsn)
}
