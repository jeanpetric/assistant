package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// MessageReminder reminds the user of a message at RemindAt, as Slack's
// "Remind me about this" does (task #593). It fires once (FiredAt) on the
// node that made it, and stays listed until the user marks it done or
// cancels it.
type MessageReminder struct {
	ID        int64      `json:"id"`
	MessageID int64      `json:"message_id"`
	RemindAt  time.Time  `json:"remind_at"`
	FiredAt   *time.Time `json:"fired_at"`
	DoneAt    *time.Time `json:"done_at"`
	CreatedAt time.Time  `json:"created_at"`
	// The message and where it is, for the list and its link.
	TaskID       int64  `json:"task_id"`       // the task the message is in
	Title        string `json:"title"`         // that task's title
	Body         string `json:"body"`          // the message's
	Author       string `json:"author"`        // its Slack author or Workflow/Channels; "" the user or a session
	SessionID    *int64 `json:"session_id"`    // its session
	SessionTitle string `json:"session_title"` // that session's title
	ChannelID    *int64 `json:"channel_id"`    // its channel; null: #inbox
	Channel      string `json:"channel"`       // the channel's name, or "inbox"
	ThreadID     *int64 `json:"thread_id"`     // the thread it is in; null: a channel's own message
}

const reminderCols = `r.id, r.message_id, r.remind_at, r.fired_at, r.done_at, r.created_at,
	m.task_id, t.title, m.body, m.author, m.session_id, COALESCE(s.title, ''), c.id, COALESCE(c.title, ''), t.kind
	FROM message_reminders r
	JOIN task_messages m ON m.id = r.message_id
	JOIN tasks t ON t.id = m.task_id
	LEFT JOIN sessions s ON s.id = m.session_id
	LEFT JOIN tasks c ON c.id = CASE WHEN t.kind = 'channel' THEN t.id ELSE t.parent_id END`

func scanReminder(row interface{ Scan(...any) error }) (MessageReminder, error) {
	var x MessageReminder
	var remind, created int64
	var fired, done, sess, channel sql.NullInt64
	var kind string
	if err := row.Scan(&x.ID, &x.MessageID, &remind, &fired, &done, &created,
		&x.TaskID, &x.Title, &x.Body, &x.Author, &sess, &x.SessionTitle, &channel, &x.Channel, &kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return x, ErrNotFound
		}
		return x, err
	}
	x.RemindAt, x.CreatedAt = fromMillis(remind), fromMillis(created)
	x.FiredAt, x.DoneAt = fromNullMillis(fired), fromNullMillis(done)
	x.SessionID, x.ChannelID = fromNullID(sess), fromNullID(channel)
	if !channel.Valid {
		x.Channel = InboxChannel
	}
	if kind != KindChannel {
		x.ThreadID = &x.TaskID
	}
	return x, nil
}

// AddMessageReminder reminds the user of the message at at.
func (s *Store) AddMessageReminder(ctx context.Context, messageID int64, at time.Time) (MessageReminder, error) {
	if _, err := s.TaskMessage(ctx, messageID); err != nil {
		return MessageReminder{}, err
	}
	id, err := s.insert(ctx, "message_reminders", `INSERT INTO message_reminders (id, message_id, remind_at, node_id, created_at)
		VALUES (?, ?, ?, (SELECT node_id FROM sync_node WHERE id = 1), ?)`, messageID, at.UnixMilli(), s.ts())
	if err != nil {
		return MessageReminder{}, err
	}
	return s.MessageReminder(ctx, id)
}

func (s *Store) MessageReminder(ctx context.Context, id int64) (MessageReminder, error) {
	return scanReminder(s.db.QueryRowContext(ctx, `SELECT `+reminderCols+` WHERE r.id = ?`, id))
}

// MessageReminders lists the reminders not done yet: those that fired, then
// the pending ones, each by when they remind.
func (s *Store) MessageReminders(ctx context.Context) ([]MessageReminder, error) {
	return s.reminders(ctx, `WHERE r.done_at IS NULL ORDER BY r.fired_at IS NULL, r.remind_at, r.id`)
}

// DueMessageReminders are the reminders whose time has come and that have
// not fired, of those this node made: the node that made one fires it.
func (s *Store) DueMessageReminders(ctx context.Context, now time.Time) ([]MessageReminder, error) {
	return s.reminders(ctx, `WHERE r.fired_at IS NULL AND r.done_at IS NULL AND r.remind_at <= ?
		AND r.node_id = (SELECT node_id FROM sync_node WHERE id = 1) ORDER BY r.remind_at, r.id`, now.UnixMilli())
}

func (s *Store) reminders(ctx context.Context, where string, args ...any) ([]MessageReminder, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+reminderCols+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MessageReminder{}
	for rows.Next() {
		x, err := scanReminder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) MarkReminderFired(ctx context.Context, id int64, at time.Time) error {
	return affected(s.db.ExecContext(ctx, `UPDATE message_reminders SET fired_at = ? WHERE id = ?`, at.UnixMilli(), id))
}

// RescheduleMessageReminder moves the reminder to at (a snooze, or a new
// time for a pending one): it fires again, on this node.
func (s *Store) RescheduleMessageReminder(ctx context.Context, id int64, at time.Time) (MessageReminder, error) {
	err := affected(s.db.ExecContext(ctx, `UPDATE message_reminders SET remind_at = ?, fired_at = NULL, done_at = NULL,
		node_id = (SELECT node_id FROM sync_node WHERE id = 1) WHERE id = ?`, at.UnixMilli(), id))
	if err != nil {
		return MessageReminder{}, err
	}
	return s.MessageReminder(ctx, id)
}

// CompleteMessageReminder marks the reminder done: it leaves the list. One
// that has not fired yet never will.
func (s *Store) CompleteMessageReminder(ctx context.Context, id int64) error {
	return affected(s.db.ExecContext(ctx, `UPDATE message_reminders SET done_at = ? WHERE id = ? AND done_at IS NULL`, s.ts(), id))
}

// DeleteMessageReminder cancels the reminder.
func (s *Store) DeleteMessageReminder(ctx context.Context, id int64) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM message_reminders WHERE id = ?`, id))
}
