// Package sqlite implements store.Store on SQLite (modernc.org/sqlite, no CGO).
// Nothing SQLite-specific leaks out of this package.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // driver

	"github.com/Bermos/upstreamr/internal/store"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// querier is shared by *sql.DB and *sql.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// DB is the SQLite store.
type DB struct {
	db *sql.DB
	q  querier
	tx bool
}

var _ store.Store = (*DB)(nil)

// Open opens (and migrates) a SQLite database at path. Use ":memory:" for tests.
func Open(ctx context.Context, path string) (*DB, error) {
	dsn := path
	if path == ":memory:" {
		dsn = "file::memory:"
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	dsn += sep + "_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection serialises writers and avoids SQLITE_BUSY in transactions.
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	s := &DB{db: db, q: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *DB) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return err
	}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, n := range names {
		var x string
		err := s.db.QueryRowContext(ctx, `SELECT name FROM schema_migrations WHERE name = ?`, n).Scan(&x)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		body, err := migrationsFS.ReadFile("migrations/" + n)
		if err != nil {
			return err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("%s: %w", n, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(name, applied_at) VALUES (?, ?)`, n, time.Now().UnixNano()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *DB) Close() error {
	if s.tx {
		return nil
	}
	return s.db.Close()
}

// Tx runs fn in a transaction.
func (s *DB) Tx(ctx context.Context, fn func(store.Store) error) error {
	if s.tx {
		return fn(s)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	inner := &DB{db: s.db, q: tx, tx: true}
	if err := fn(inner); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Backup writes a consistent copy of the database to path.
func (s *DB) Backup(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}

func (s *DB) Workspaces() store.Workspaces   { return workspaces{s.q} }
func (s *DB) Users() store.Users             { return users{s.q} }
func (s *DB) Repos() store.Repos             { return repos{s.q} }
func (s *DB) Targets() store.Targets         { return targets{s.q} }
func (s *DB) Items() store.Items             { return items{s.q} }
func (s *DB) Landings() store.Landings       { return landings{s.q} }
func (s *DB) Revisions() store.Revisions     { return revisions{s.q} }
func (s *DB) Commits() store.Commits         { return commits{s.q} }
func (s *DB) Feedback() store.FeedbackStore  { return feedback{s.q} }
func (s *DB) Actions() store.Actions         { return actions{s.q} }
func (s *DB) Approvals() store.Approvals     { return approvals{s.q} }
func (s *DB) Agents() store.Agents           { return agents{s.q} }
func (s *DB) Tokens() store.Tokens           { return tokens{s.q} }
func (s *DB) Work() store.Work               { return work{s.q} }
func (s *DB) Sessions() store.Sessions       { return sessions{s.q} }
func (s *DB) Notes() store.Notes             { return notes{s.q} }
func (s *DB) Deployments() store.Deployments { return deployments{s.q} }
func (s *DB) Builds() store.Builds           { return builds{s.q} }
func (s *DB) Events() store.EventLog         { return events{s.q} }
func (s *DB) Pauses() store.Pauses           { return pauses{s.q} }
func (s *DB) OAuth() store.OAuth             { return oauth{s.q} }
func (s *DB) Sync() store.Sync               { return syncs{s.q} }

// ---- helpers ----

func ts(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func tm(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(0, v).UTC()
}

func js(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func unjs(s string, v any) {
	if s == "" {
		return
	}
	_ = json.Unmarshal([]byte(s), v)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func mustAffect(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

type scanner interface{ Scan(dest ...any) error }
