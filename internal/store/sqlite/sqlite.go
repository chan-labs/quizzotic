// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/url"
	"strings"
	"time"

	"modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/store/migrate"
	"github.com/chan-labs/quizzotic/migrations"
)

func init() {
	// unicode_lower(text) is strings.ToLower: SQLite's built-in lower() folds
	// ASCII only. Problem search compares through it on both sides.
	if err := sqlite.RegisterDeterministicScalarFunction("unicode_lower", 1, unicodeLower); err != nil {
		panic(err)
	}
}

func unicodeLower(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	switch v := args[0].(type) {
	case string:
		return strings.ToLower(v), nil
	case []byte:
		return strings.ToLower(string(v)), nil
	default:
		return v, nil // NULL and non-text values pass through
	}
}

// execer is the part of *sql.DB and *sql.Tx that repositories use.
type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// Store is the SQLite implementation of store.Store.
type Store struct {
	db *sql.DB
	q  platform.TracedExecer // db, or the open transaction, traced
}

var _ store.Store = (*Store)(nil)

// DSN builds the connection string for a database file: WAL, a 5 s
// busy_timeout, foreign keys on, and write transactions taken immediately so
// concurrent writers queue on busy_timeout instead of failing mid-transaction.
func DSN(path string) string {
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Set("_txlock", "immediate")
	return "file:" + path + "?" + q.Encode()
}

// Open opens (creating if needed) the SQLite file at path.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// Gather query-planner statistics for tables that lack them, cheaply
	// (SQLite's recommended open-time call); Optimize refreshes them later.
	if _, err := db.ExecContext(ctx, `PRAGMA optimize=0x10002`); err != nil {
		db.Close()
		return nil, fmt.Errorf("optimize sqlite %s: %w", path, err)
	}
	return &Store{db: db, q: platform.NewTracedExecer(db, "sqlite")}, nil
}

// Optimize runs PRAGMA optimize so the query planner's statistics follow the
// data. The mastery snapshotter calls it after each pass.
func (s *Store) Optimize(ctx context.Context) error {
	_, err := s.q.ExecContext(ctx, `PRAGMA optimize`)
	return err
}

// DB exposes the pool for tests and the migration runner.
func (s *Store) DB() *sql.DB { return s.db }

// WithTx implements store.Store.
func (s *Store) WithTx(ctx context.Context, fn func(tx store.Store) error) error {
	return s.runTx(ctx, false, fn)
}

// WithReadTx implements store.Store. The transaction begins deferred (no
// RESERVED lock) on a connection with query_only set, so a write inside fails
// instead of upgrading the lock.
func (s *Store) WithReadTx(ctx context.Context, fn func(tx store.Store) error) error {
	return s.runTx(ctx, true, fn)
}

// WithSnapshotTx implements store.Store: in WAL mode a read transaction sees
// one state of the database from its first read on.
func (s *Store) WithSnapshotTx(ctx context.Context, fn func(tx store.Store) error) error {
	return s.runTx(ctx, true, fn)
}

func (s *Store) runTx(ctx context.Context, readOnly bool, fn func(tx store.Store) error) (err error) {
	if s.q.InTx() {
		return fn(s)
	}
	txCtx, span := s.q.TraceTx(ctx)
	var begin func() (*sql.Tx, error)
	if readOnly {
		conn, cerr := s.db.Conn(txCtx)
		if cerr != nil {
			platform.EndSpan(span, cerr)
			return cerr
		}
		if _, cerr := conn.ExecContext(txCtx, `PRAGMA query_only=1`); cerr != nil {
			_ = conn.Close()
			platform.EndSpan(span, cerr)
			return cerr
		}
		defer func() {
			// Leave the pooled connection writable for the next user, or
			// drop it if that cannot be done.
			if _, rerr := conn.ExecContext(context.Background(), `PRAGMA query_only=0`); rerr != nil {
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
			_ = conn.Close()
		}()
		begin = func() (*sql.Tx, error) { return conn.BeginTx(txCtx, &sql.TxOptions{ReadOnly: true}) }
	} else {
		begin = func() (*sql.Tx, error) { return s.db.BeginTx(txCtx, nil) }
	}
	tx, err := begin()
	if err != nil {
		platform.EndSpan(span, err)
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			span.End()
			panic(p)
		}
	}()
	if err := fn(&Store{db: s.db, q: s.q.Tx(ctx, tx, span)}); err != nil {
		tx.Rollback()
		platform.EndSpan(span, err)
		return err
	}
	err = tx.Commit()
	platform.EndSpan(span, err)
	return err
}

// Migrate implements store.Store.
func (s *Store) Migrate(ctx context.Context) ([]int64, error) {
	return migrate.Up(ctx, s.db, migrations.FS, "sqlite")
}

// Close implements store.Store.
func (s *Store) Close() error { return s.db.Close() }

// Millis converts a time to the Unix-millisecond integer stored in SQLite.
func Millis(t time.Time) int64 { return t.UnixMilli() }

// FromMillis is the inverse of Millis, returning UTC.
func FromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
