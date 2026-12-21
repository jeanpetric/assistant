package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrChannelTaken: the Slack channel, or the thread, is connected already.
var ErrChannelTaken = errors.New("the Slack channel or thread is connected already")

// ErrSessionConnected: the session is another Slack connection's.
var ErrSessionConnected = errors.New("the session is another Slack connection's")

// The scopes of a Slack connection.
const (
	// SlackThread: one thread of the channel; its session takes all of the
	// thread's messages and only those.
	SlackThread = "thread"
	// SlackChannel: the whole channel, but for the threads connected on
	// their own; its session takes all of its messages.
	SlackChannel = "channel"
)

// SlackConnection is a task's connection to a Slack channel or one thread of
// it: the messages come to the task's thread and go to the connection's
// session. It is this computer's (never synced).
type SlackConnection struct {
	ID          int64  `json:"id"`
	TaskID      int64  `json:"task_id"`
	ChannelID   string `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	Scope       string `json:"scope"`     // SlackThread or SlackChannel
	ThreadTS    string `json:"thread_ts"` // the thread's root; "" for a channel
	SessionID   *int64 `json:"session_id"`
	// Cursor is the ts of the latest top-level message seen (a channel's).
	Cursor      string    `json:"cursor"`
	ConnectedAt time.Time `json:"connected_at"`
}

// SlackMessage is a message of a connected channel already taken in: on a
// task's thread as TaskMessageID (nil: deleted there, or never there, like
// the bot's own). A top-level message has no ThreadTS and LastReplyTS is its
// thread's latest reply seen; a reply's ThreadTS is its thread's root.
type SlackMessage struct {
	ChannelID     string `json:"channel_id"`
	TS            string `json:"ts"`
	ThreadTS      string `json:"thread_ts"`
	TaskMessageID *int64 `json:"task_message_id"`
	LastReplyTS   string `json:"last_reply_ts"`
}

const slackConnCols = `id, task_id, channel_id, channel_name, scope, thread_ts, session_id, cursor, connected_at FROM slack_connections`

func scanSlackConn(sc interface{ Scan(...any) error }) (SlackConnection, error) {
	var c SlackConnection
	var sess sql.NullInt64
	var at int64
	err := sc.Scan(&c.ID, &c.TaskID, &c.ChannelID, &c.ChannelName, &c.Scope, &c.ThreadTS, &sess, &c.Cursor, &at)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	c.SessionID, c.ConnectedAt = fromNullID(sess), fromMillis(at)
	return c, err
}

// AddSlackConnection connects c.TaskID to the channel, or the thread of it
// c.ThreadTS for SlackThread. Connected to it already, the task only takes
// c's name and session: polling goes on from where it was. Another task's
// connection to it is ErrChannelTaken; a session another connection has,
// ErrSessionConnected.
func (s *Store) AddSlackConnection(ctx context.Context, c SlackConnection) (SlackConnection, error) {
	switch {
	case c.Scope == SlackChannel && c.ThreadTS == "", c.Scope == SlackThread && c.ThreadTS != "":
	default:
		return c, fmt.Errorf("a Slack connection is to a channel, or a thread of it with its ts: scope %q, thread %q", c.Scope, c.ThreadTS)
	}
	if _, err := s.Task(ctx, c.TaskID); err != nil {
		return c, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if c.SessionID != nil {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM slack_connections WHERE session_id = ? AND NOT (channel_id = ? AND thread_ts = ?)`,
				*c.SessionID, c.ChannelID, c.ThreadTS).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return ErrSessionConnected
			}
		}
		var task int64
		err := tx.QueryRowContext(ctx, `SELECT id, task_id FROM slack_connections WHERE channel_id = ? AND thread_ts = ?`,
			c.ChannelID, c.ThreadTS).Scan(&id, &task)
		switch {
		case err == nil && task != c.TaskID:
			return ErrChannelTaken
		case err == nil:
			_, err = tx.ExecContext(ctx, `UPDATE slack_connections SET channel_name = ?, session_id = ? WHERE id = ?`, c.ChannelName, c.SessionID, id)
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO slack_connections (task_id, channel_id, channel_name, scope, thread_ts, session_id, cursor, connected_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, c.TaskID, c.ChannelID, c.ChannelName, c.Scope, c.ThreadTS, c.SessionID, c.Cursor, s.ts())
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return c, err
	}
	return s.SlackConnection(ctx, id)
}

// SetSlackSession gives the connection the session (nil: none).
func (s *Store) SetSlackSession(ctx context.Context, id int64, sessionID *int64) error {
	if sessionID != nil {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM slack_connections WHERE session_id = ? AND id != ?`, *sessionID, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrSessionConnected
		}
	}
	return affected(s.db.ExecContext(ctx, `UPDATE slack_connections SET session_id = ? WHERE id = ?`, sessionID, id))
}

// DeleteSlackConnection ends the connection; ErrNotFound if there is none.
// The task's thread keeps the messages taken in; the channel's messages
// seen go with its last connection.
func (s *Store) DeleteSlackConnection(ctx context.Context, id int64) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM slack_connections WHERE id = ?`, id))
}

// SlackConnection is the connection id; ErrNotFound if there is none.
func (s *Store) SlackConnection(ctx context.Context, id int64) (SlackConnection, error) {
	return scanSlackConn(s.db.QueryRowContext(ctx, `SELECT `+slackConnCols+` WHERE id = ?`, id))
}

// SlackConnectionOf is the connection whose session sessionID is;
// ErrNotFound if none.
func (s *Store) SlackConnectionOf(ctx context.Context, sessionID int64) (SlackConnection, error) {
	return scanSlackConn(s.db.QueryRowContext(ctx, `SELECT `+slackConnCols+` WHERE session_id = ? ORDER BY id LIMIT 1`, sessionID))
}

// SlackConnections lists the connections in the order they were made, all
// of them for taskID 0, else the task's.
func (s *Store) SlackConnections(ctx context.Context, taskID int64) ([]SlackConnection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+slackConnCols+` WHERE ? = 0 OR task_id = ? ORDER BY id`, taskID, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SlackConnection{}
	for rows.Next() {
		c, err := scanSlackConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetSlackCursor moves the connection past the top-level messages up to ts.
func (s *Store) SetSlackCursor(ctx context.Context, id int64, ts string) error {
	return affected(s.db.ExecContext(ctx, `UPDATE slack_connections SET cursor = ? WHERE id = ?`, ts, id))
}

// SlackThreads gives the channel's top-level messages seen, by ts.
func (s *Store) SlackThreads(ctx context.Context, channelID string) (map[string]SlackMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id, ts, thread_ts, task_message_id, last_reply_ts
		FROM slack_messages WHERE channel_id = ? AND thread_ts = ''`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]SlackMessage{}
	for rows.Next() {
		var m SlackMessage
		var tm sql.NullInt64
		if err := rows.Scan(&m.ChannelID, &m.TS, &m.ThreadTS, &tm, &m.LastReplyTS); err != nil {
			return nil, err
		}
		m.TaskMessageID = fromNullID(tm)
		out[m.TS] = m
	}
	return out, rows.Err()
}

// AddSlackMessage records m as seen and, with x, adds x to its task's thread
// as m's message. It returns the message added, or nil when m was seen
// already (x is not added then) or there is no x.
func (s *Store) AddSlackMessage(ctx context.Context, m SlackMessage, x *TaskMessage) (*TaskMessage, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM slack_messages WHERE channel_id = ? AND ts = ?`,
			m.ChannelID, m.TS).Scan(&n); err != nil || n > 0 {
			return err
		}
		var tm *int64
		if x != nil {
			var err error
			id, err = s.insertTx(ctx, tx, "task_messages", `INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, x.TaskID, x.SessionID, x.Author, x.Body, boolInt(x.Question), s.ts())
			if err != nil {
				return err
			}
			tm = &id
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO slack_messages (channel_id, ts, thread_ts, task_message_id, last_reply_ts) VALUES (?, ?, ?, ?, ?)`,
			m.ChannelID, m.TS, m.ThreadTS, tm, m.LastReplyTS)
		return err
	})
	if err != nil || id == 0 {
		return nil, err
	}
	added, err := s.TaskMessage(ctx, id)
	if err == nil {
		s.messageAdded(added)
	}
	return &added, err
}

// SetSlackLastReply records the replies of the channel's thread rooted at ts
// seen up to lastReply, the root seen too if it was not.
func (s *Store) SetSlackLastReply(ctx context.Context, channelID, ts, lastReply string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO slack_messages (channel_id, ts, last_reply_ts) VALUES (?, ?, ?)
		ON CONFLICT (channel_id, ts) DO UPDATE SET last_reply_ts = excluded.last_reply_ts`, channelID, ts, lastReply)
	return err
}

// AddSlackSent records a message posted to Slack for the task message
// m.TaskMessageID, so polling follows its replies and doesn't take it in.
// Polling may have recorded it already, as the bot's own message.
func (s *Store) AddSlackSent(ctx context.Context, m SlackMessage) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO slack_messages (channel_id, ts, thread_ts, task_message_id, last_reply_ts) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (channel_id, ts) DO UPDATE SET thread_ts = excluded.thread_ts, task_message_id = excluded.task_message_id`,
		m.ChannelID, m.TS, m.ThreadTS, m.TaskMessageID, m.LastReplyTS)
	return err
}

// SlackThreadOf gives the channel and Slack thread (its root's ts) of the
// task message's first Slack message; ErrNotFound if it has none.
func (s *Store) SlackThreadOf(ctx context.Context, taskMessageID int64) (channelID, thread string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT channel_id, CASE thread_ts WHEN '' THEN ts ELSE thread_ts END FROM slack_messages
		WHERE task_message_id = ? ORDER BY ts LIMIT 1`, taskMessageID).Scan(&channelID, &thread)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return channelID, thread, err
}

// SetSlackDelivered records that the channel's messages ts went to the session.
func (s *Store) SetSlackDelivered(ctx context.Context, channelID string, ts []string, sessionID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, t := range ts {
			if _, err := tx.ExecContext(ctx, `UPDATE slack_messages SET delivered_to = ? WHERE channel_id = ? AND ts = ?`,
				sessionID, channelID, t); err != nil {
				return err
			}
		}
		return nil
	})
}

// SlackLastThread gives the Slack thread (its root's ts) of the latest of
// the channel's messages that went to the session; ErrNotFound if none did.
func (s *Store) SlackLastThread(ctx context.Context, channelID string, sessionID int64) (string, error) {
	var thread string
	err := s.db.QueryRowContext(ctx, `SELECT CASE thread_ts WHEN '' THEN ts ELSE thread_ts END FROM slack_messages
		WHERE channel_id = ? AND delivered_to = ? ORDER BY ts DESC LIMIT 1`, channelID, sessionID).Scan(&thread)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return thread, err
}

// SlackLatestThread gives the Slack thread (its root's ts) of the latest
// message people wrote in the channel that came to the task's thread, up to
// the task message upTo (0: any); ErrNotFound if none.
func (s *Store) SlackLatestThread(ctx context.Context, channelID string, taskID, upTo int64) (string, error) {
	var thread string
	err := s.db.QueryRowContext(ctx, `SELECT CASE sm.thread_ts WHEN '' THEN sm.ts ELSE sm.thread_ts END
		FROM slack_messages sm JOIN task_messages m ON m.id = sm.task_message_id
		WHERE sm.channel_id = ? AND m.task_id = ? AND m.author != ''
			AND (? = 0 OR EXISTS (SELECT 1 FROM task_messages u WHERE u.id = ?
				AND (m.created_at < u.created_at OR m.created_at = u.created_at AND m.id < u.id)))
		ORDER BY sm.ts DESC LIMIT 1`, channelID, taskID, upTo, upTo).Scan(&thread)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return thread, err
}

// SlackRequestThread gives the Slack thread a channel's thread was asked for
// in: for a thread whose root message a session of its channel posted (the
// channel's @lead starting the work), the thread of the latest Slack message
// the channel had by then. ErrNotFound if its root is not a session's of the
// channel, or the channel had no Slack message.
func (s *Store) SlackRequestThread(ctx context.Context, channelID string, threadTaskID int64) (string, error) {
	var root, channel int64
	var sess sql.NullInt64
	var anchored bool
	err := s.db.QueryRowContext(ctx, `SELECT id, task_id, session_id, anchored FROM task_messages WHERE thread_task_id = ? ORDER BY id LIMIT 1`,
		threadTaskID).Scan(&root, &channel, &sess, &anchored)
	// A reply in thread (an anchored root) was not asked for in Slack: it
	// stays in the app.
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!sess.Valid || anchored) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	var on sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT task_id FROM sessions WHERE id = ?`, sess.Int64).Scan(&on); err != nil || on.Int64 != channel {
		if err == nil || errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return "", err
	}
	return s.SlackLatestThread(ctx, channelID, channel, root)
}
