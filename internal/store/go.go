package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Go is the recorded go of a channel's thread (task #607): its members may
// work, not only read and discuss. Local to this computer, as the agents are.
type Go struct {
	TaskID    int64     `json:"task_id"`
	SessionID *int64    `json:"session_id"` // who gave it; nil: the app
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

// SetGo records the thread's go; a later one replaces it.
func (s *Store) SetGo(ctx context.Context, g Go) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO thread_gos (task_id, session_id, message, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(task_id) DO UPDATE SET session_id = excluded.session_id, message = excluded.message, created_at = excluded.created_at`,
		g.TaskID, g.SessionID, g.Message, s.ts())
	return err
}

// Go is the thread's go; ErrNotFound while it has none.
func (s *Store) Go(ctx context.Context, taskID int64) (Go, error) {
	g := Go{TaskID: taskID}
	var sess sql.NullInt64
	var created int64
	err := s.db.QueryRowContext(ctx, `SELECT session_id, message, created_at FROM thread_gos WHERE task_id = ?`, taskID).Scan(&sess, &g.Message, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return g, ErrNotFound
	}
	g.SessionID, g.CreatedAt = fromNullID(sess), fromMillis(created)
	return g, err
}

// ClearGo takes the thread's go back.
func (s *Store) ClearGo(ctx context.Context, taskID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM thread_gos WHERE task_id = ?`, taskID)
	return err
}

// Wait is a session that waits for the user to finish what he is writing on
// a channel or thread.
type Wait struct {
	SessionID int64
	TaskID    int64
	Since     time.Time
}

// SetWait has the session wait from now on.
func (s *Store) SetWait(ctx context.Context, sessionID, taskID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO session_waits (session_id, task_id, created_at) VALUES (?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET task_id = excluded.task_id, created_at = excluded.created_at`, sessionID, taskID, s.ts())
	return err
}

// ClearWait ends the session's wait, if it has one.
func (s *Store) ClearWait(ctx context.Context, sessionID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM session_waits WHERE session_id = ?`, sessionID)
	return err
}

// Waits are the sessions that wait.
func (s *Store) Waits(ctx context.Context) ([]Wait, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session_id, task_id, created_at FROM session_waits ORDER BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Wait
	for rows.Next() {
		var w Wait
		var since int64
		if err := rows.Scan(&w.SessionID, &w.TaskID, &since); err != nil {
			return nil, err
		}
		w.Since = fromMillis(since)
		out = append(out, w)
	}
	return out, rows.Err()
}

// LastUserMessageAt is when the user last wrote on the task or, for a
// channel, in one of its threads; zero if never.
func (s *Store) LastUserMessageAt(ctx context.Context, taskID int64) (time.Time, error) {
	var at sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM task_messages WHERE session_id IS NULL AND author = ''
		AND (task_id = ?1 OR task_id IN (SELECT id FROM tasks WHERE parent_id = ?1))`, taskID).Scan(&at)
	if err != nil || !at.Valid {
		return time.Time{}, err
	}
	return fromMillis(at.Int64), nil
}

// HoldMessage remembers that the user's message is not passed on yet, so a
// restart doesn't lose it.
func (s *Store) HoldMessage(ctx context.Context, messageID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO held_messages (message_id) VALUES (?)`, messageID)
	return err
}

// ReleaseMessage: the message was passed on, or is not to be.
func (s *Store) ReleaseMessage(ctx context.Context, messageID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM held_messages WHERE message_id = ?`, messageID)
	return err
}

// HeldMessages are the messages not passed on yet, oldest first.
func (s *Store) HeldMessages(ctx context.Context) ([]TaskMessage, error) {
	ids, err := s.heldIDs(ctx)
	if err != nil {
		return nil, err
	}
	var out []TaskMessage
	for _, id := range ids {
		m, err := s.TaskMessage(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (s *Store) heldIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT message_id FROM held_messages ORDER BY message_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
