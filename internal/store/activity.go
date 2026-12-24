package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// TaskMessage is a short message on a task's activity thread: from one of its
// agent sessions (SessionID), or from the user (SessionID nil). A question
// waits for the user's answer until AnsweredAt. A message from someone in a
// Slack channel connected to the task names them as Author.
type TaskMessage struct {
	ID        int64  `json:"id"`
	TaskID    int64  `json:"task_id"`
	SessionID *int64 `json:"session_id"`
	Author    string `json:"author"`
	// SessionTitle names the author session; empty for the user, or once the
	// session is deleted.
	SessionTitle string `json:"session_title"`
	// SessionNode names the computer the author session runs on when that is
	// another node, which alone can pass it an answer; empty otherwise.
	SessionNode string     `json:"session_node,omitempty"`
	Body        string     `json:"body"`
	Question    bool       `json:"question"`
	AnsweredAt  *time.Time `json:"answered_at"`
	CreatedAt   time.Time  `json:"created_at"`
	// ThreadTaskID is the thread a channel's message starts (see channels.go).
	ThreadTaskID *int64 `json:"thread_task_id"`
	// Anchored: the message starting the thread was written before it, and
	// the thread hangs on it (a reply in thread); not a generated root.
	Anchored bool `json:"anchored"`
	// Proposal is the agent proposal the message carries as a card, if any
	// (filled in by the API's channel and thread views).
	Proposal *AgentProposal `json:"proposal,omitempty"`
	// Reactions are the emoji on the message, each once with who put it
	// on, in the order first put on. The user's ✅ (Done) retires the
	// message's task (see app.React); an agent puts 👀 (Looked) on the
	// user's message it takes up.
	Reactions []Reaction `json:"reactions"`
	// Quiet: on a message to add, the message hook doesn't hear of it, so it
	// wakes no agent. Not stored.
	Quiet bool `json:"-"`
}

const taskMessageCols = `m.id, m.task_id, m.session_id, m.author, COALESCE(s.title, ''),
	CASE WHEN s.node_id != (SELECT node_id FROM sync_node WHERE id = 1)
		THEN CASE WHEN s.node_name != '' THEN s.node_name ELSE 'node ' || s.node_id END ELSE '' END, m.body, m.question, m.answered_at, m.created_at, m.thread_task_id, m.anchored, m.reactions
	FROM task_messages m LEFT JOIN sessions s ON s.id = m.session_id`

func scanTaskMessage(row interface{ Scan(...any) error }) (TaskMessage, error) {
	var x TaskMessage
	var sess, answered, thread sql.NullInt64
	var created int64
	var reactions string
	if err := row.Scan(&x.ID, &x.TaskID, &sess, &x.Author, &x.SessionTitle, &x.SessionNode, &x.Body, &x.Question, &answered, &created, &thread, &x.Anchored, &reactions); err != nil {
		if err == sql.ErrNoRows {
			err = ErrNotFound
		}
		return x, err
	}
	x.SessionID, x.AnsweredAt, x.CreatedAt = fromNullID(sess), fromNullMillis(answered), fromMillis(created)
	x.ThreadTaskID = fromNullID(thread)
	x.Reactions = groupReactions(parseReactions(reactions))
	return x, nil
}

// AddTaskMessage adds a message to the end of its task's thread. The
// user's own message (no session, no author) follows a task that is not a
// channel (see channels.go).
func (s *Store) AddTaskMessage(ctx context.Context, x TaskMessage) (TaskMessage, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.addTaskMessageTx(ctx, tx, x)
		return err
	})
	if err != nil {
		return x, err
	}
	added, err := s.TaskMessage(ctx, id)
	if err == nil && !x.Quiet {
		s.messageAdded(added)
	}
	return added, err
}

func (s *Store) addTaskMessageTx(ctx context.Context, tx *sql.Tx, x TaskMessage) (int64, error) {
	id, err := s.insertTx(ctx, tx, "task_messages", `INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		x.TaskID, x.SessionID, x.Author, x.Body, boolInt(x.Question), s.ts())
	if err != nil || x.SessionID != nil || x.Author != "" {
		return id, err
	}
	var kind string
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM tasks WHERE id = ?`, x.TaskID).Scan(&kind); err != nil || kind == KindChannel {
		return id, err
	}
	return id, upsertRead(ctx, tx, x.TaskID, "followed", 1)
}

func (s *Store) TaskMessage(ctx context.Context, id int64) (TaskMessage, error) {
	return scanTaskMessage(s.db.QueryRowContext(ctx, `SELECT `+taskMessageCols+` WHERE m.id = ?`, id))
}

// TaskMessages lists the task's thread, oldest first.
func (s *Store) TaskMessages(ctx context.Context, taskID int64) ([]TaskMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskMessageCols+` WHERE m.task_id = ? ORDER BY m.id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskMessage{}
	for rows.Next() {
		x, err := scanTaskMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ThreadMessagesBy lists the session's messages in the channel's threads
// after message afterID, oldest first.
func (s *Store) ThreadMessagesBy(ctx context.Context, channelID, sessionID, afterID int64) ([]TaskMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskMessageCols+` JOIN tasks t ON t.id = m.task_id
		WHERE t.parent_id = ? AND m.session_id = ? AND m.id > ? ORDER BY m.id`, channelID, sessionID, afterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskMessage{}
	for rows.Next() {
		x, err := scanTaskMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// OpenQuestion is the task's latest question not answered yet that a session
// asked, the one a reply goes to; ErrNotFound if none waits. A question
// without a session (the workflow's, before task #566) has no one to take
// the answer.
func (s *Store) OpenQuestion(ctx context.Context, taskID int64) (TaskMessage, error) {
	return scanTaskMessage(s.db.QueryRowContext(ctx, `SELECT `+taskMessageCols+`
		WHERE m.task_id = ? AND m.session_id IS NOT NULL AND m.question AND m.answered_at IS NULL ORDER BY m.id DESC LIMIT 1`, taskID))
}

// AnswerQuestionsWithoutSession marks the task's open questions that no
// session asked (a held thread's, the workflow's from before task #566)
// answered: the user's message on the task answers them, though it goes to
// no one.
func (s *Store) AnswerQuestionsWithoutSession(ctx context.Context, taskID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE task_messages SET answered_at = ? WHERE task_id = ? AND session_id IS NULL
		AND question AND answered_at IS NULL`, s.ts(), taskID)
	return err
}

// HasOpenQuestion reports whether the session asked a question on a task's
// thread that waits for an answer.
func (s *Store) HasOpenQuestion(ctx context.Context, sessionID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_messages WHERE session_id = ? AND question AND answered_at IS NULL`,
		sessionID).Scan(&n)
	return n > 0, err
}

// SessionOpenQuestion is the latest question the session asked on a task's
// thread that waits for an answer; ErrNotFound if none does.
func (s *Store) SessionOpenQuestion(ctx context.Context, sessionID int64) (TaskMessage, error) {
	return scanTaskMessage(s.db.QueryRowContext(ctx, `SELECT `+taskMessageCols+`
		WHERE m.session_id = ? AND m.question AND m.answered_at IS NULL ORDER BY m.id DESC LIMIT 1`, sessionID))
}

// SetQuestionAnswered marks the question answered now, or open again.
func (s *Store) SetQuestionAnswered(ctx context.Context, id int64, answered bool) error {
	var at sql.NullInt64
	if answered {
		at = sql.NullInt64{Int64: s.ts(), Valid: true}
	}
	return affected(s.db.ExecContext(ctx, `UPDATE task_messages SET answered_at = ? WHERE id = ? AND question`, at, id))
}

// AnswerSessionQuestions marks every question the session asked answered: the
// user continued the session.
func (s *Store) AnswerSessionQuestions(ctx context.Context, sessionID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE task_messages SET answered_at = ? WHERE session_id = ? AND question AND answered_at IS NULL`,
		s.ts(), sessionID)
	return err
}

// ErrNotYourMessage: a message may be edited only by whoever wrote it.
var ErrNotYourMessage = errors.New("only its author can edit a message")

// EditTaskMessage changes a message's body. Only its author edits it: the
// user (sessionID nil) their own messages, a session its own. Slack
// messages and the messages starting a thread (the server writes those)
// can't be edited.
func (s *Store) EditTaskMessage(ctx context.Context, id int64, sessionID *int64, body string) (TaskMessage, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return TaskMessage{}, ChannelError{"body is required"}
	}
	m, err := s.TaskMessage(ctx, id)
	if err != nil {
		return m, err
	}
	switch {
	case m.ThreadTaskID != nil:
		return m, ChannelError{"the message starting a thread can't be edited"}
	case m.Author != "":
		return m, ErrNotYourMessage
	case (m.SessionID == nil) != (sessionID == nil), m.SessionID != nil && *m.SessionID != *sessionID:
		return m, ErrNotYourMessage
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE task_messages SET body = ? WHERE id = ?`, body, id); err != nil {
		return m, err
	}
	return s.TaskMessage(ctx, id)
}

// Done is the reaction that marks a message's task done and retires it.
const Done = "✅"

// Looked is the reaction an agent puts on the user's message it takes up
// (see app.lookedAt), so the user sees at a glance that someone has read it.
const Looked = "👀"

// Reaction is one emoji on a message and who put it on, oldest first: ""
// is the user, else an agent's name (its session's title, e.g. "@lead").
type Reaction struct {
	Emoji string   `json:"emoji"`
	By    []string `json:"by"`
}

// reacted is one emoji one reactor put on, as task_messages.reactions keeps
// it: a JSON array of these, in the order put on. The first version kept
// the user's emoji as plain strings; those read as the user's.
type reacted struct {
	Emoji string `json:"emoji"`
	By    string `json:"by,omitempty"`
}

func parseReactions(raw string) []reacted {
	var items []json.RawMessage
	if json.Unmarshal([]byte(raw), &items) != nil {
		return nil
	}
	out := make([]reacted, 0, len(items))
	for _, it := range items {
		var r reacted
		if json.Unmarshal(it, &r.Emoji) != nil && json.Unmarshal(it, &r) != nil {
			continue
		}
		if r.Emoji != "" {
			out = append(out, r)
		}
	}
	return out
}

// groupReactions gives each emoji once, in the order first put on, with
// everyone who put it on.
func groupReactions(rs []reacted) []Reaction {
	out := []Reaction{}
	for _, r := range rs {
		i := slices.IndexFunc(out, func(x Reaction) bool { return x.Emoji == r.Emoji })
		if i < 0 {
			out = append(out, Reaction{Emoji: r.Emoji, By: []string{}})
			i = len(out) - 1
		}
		out[i].By = append(out[i].By, r.By)
	}
	return out
}

// ToggleReaction puts the user's emoji on the message, or takes it off when
// the user's is there already; added says which.
func (s *Store) ToggleReaction(ctx context.Context, id int64, emoji string) (TaskMessage, bool, error) {
	return s.react(ctx, id, emoji, "", true)
}

// AddReaction puts by's emoji on the message; added is false when by's is
// there already (then nothing changes).
func (s *Store) AddReaction(ctx context.Context, id int64, emoji, by string) (TaskMessage, bool, error) {
	if strings.TrimSpace(by) == "" {
		return TaskMessage{}, false, ChannelError{"who reacts is required"}
	}
	return s.react(ctx, id, emoji, strings.TrimSpace(by), false)
}

// RemoveReaction takes by's emoji off the message; removed is false when it
// wasn't there.
func (s *Store) RemoveReaction(ctx context.Context, id int64, emoji, by string) (m TaskMessage, removed bool, err error) {
	if m, err = s.TaskMessage(ctx, id); err != nil {
		return m, false, err
	}
	for _, r := range m.Reactions {
		if r.Emoji == strings.TrimSpace(emoji) && slices.Contains(r.By, by) {
			m, _, err = s.react(ctx, id, emoji, by, true)
			return m, err == nil, err
		}
	}
	return m, false, nil
}

func (s *Store) react(ctx context.Context, id int64, emoji, by string, toggle bool) (TaskMessage, bool, error) {
	emoji = strings.TrimSpace(emoji)
	if emoji == "" || len(emoji) > 32 || strings.ContainsAny(emoji, " \t\n") {
		return TaskMessage{}, false, ChannelError{"emoji is required: one emoji"}
	}
	added, changed := true, true
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT reactions FROM task_messages WHERE id = ?`, id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		rs := parseReactions(raw)
		if i := slices.Index(rs, reacted{emoji, by}); i >= 0 {
			added = false
			if !toggle {
				changed = false
				return nil
			}
			rs = slices.Delete(rs, i, i+1)
		} else {
			rs = append(rs, reacted{emoji, by})
		}
		b, _ := json.Marshal(rs)
		_, err = tx.ExecContext(ctx, `UPDATE task_messages SET reactions = ? WHERE id = ?`, string(b), id)
		return err
	})
	if err != nil {
		return TaskMessage{}, false, err
	}
	m, err := s.TaskMessage(ctx, id)
	return m, added && changed, err
}
