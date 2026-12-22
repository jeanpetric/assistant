// Package store persists everything in a single SQLite file.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db        *sql.DB
	now       func() time.Time
	leasedIDs bool // see SetLeasedIDs
	hub       bool // see SetHub
	// onMessage is told of each message added to a task's thread here (see
	// SetMessageHook); not of those sync brings.
	onMessage func(TaskMessage)
	// onAgents is told when an agent, team or skill is saved or deleted
	// here (see SetAgentsHook).
	onAgents func()
	defs     definitions // the agents', teams' and skills' files
}

// SetMessageHook makes fn hear of every message added to a task's thread on
// this node, after it is saved; fn must not block.
func (s *Store) SetMessageHook(fn func(TaskMessage)) { s.onMessage = fn }

// SetAgentsHook makes fn hear of every agent, team or skill created, saved
// or deleted on this node, after it is saved; not of those sync brings. fn
// must not block.
func (s *Store) SetAgentsHook(fn func()) { s.onAgents = fn }

func (s *Store) agentsChanged() {
	if s.onAgents != nil {
		s.onAgents()
	}
}

func (s *Store) messageAdded(m TaskMessage) {
	if s.onMessage != nil {
		s.onMessage(m)
	}
}

// Open opens (or creates) the database at path and applies migrations.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// A single connection serialises writes and keeps SQLite happy.
	// Never run a query while iterating rows of another one.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now, defs: definitions{dir: path + ".agents"}}
	if err := s.backupBeforeMigrating(context.Background(), path); err != nil {
		db.Close()
		return nil, fmt.Errorf("backup before migrating: %w", err)
	}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := s.installSyncTriggers(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("sync triggers: %w", err)
	}
	if err := s.installSearch(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("search index: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// SetClock overrides the time source (tests).
func (s *Store) SetClock(now func() time.Time) { s.now = now }

func (s *Store) ts() int64 { return s.now().UnixMilli() }

func fromMillis(ms int64) time.Time { return time.UnixMilli(ms) }

func fromNullMillis(ms sql.NullInt64) *time.Time {
	if !ms.Valid {
		return nil
	}
	t := time.UnixMilli(ms.Int64)
	return &t
}

func fromNullID(id sql.NullInt64) *int64 {
	if !id.Valid {
		return nil
	}
	return &id.Int64
}

func toNullMillis(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.UnixMilli(), Valid: true}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return channelNameErr(err)
	}
	return channelNameErr(tx.Commit())
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
