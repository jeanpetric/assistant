package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Channels (see docs/channels-plan.md and docs/channels.md): a channel is a
// task of kind channel, its title its name and its description its topic; a
// thread is a task whose parent_id is its channel, started by a message of
// the channel that names it (thread_task_id). A task with no parent that is
// not a channel is in #inbox, a pseudo-channel with no task of its own.
//
// What the user has read of a task (a channel or a thread) and how it
// notifies is its channel_reads row; without one: nothing read
// (last_read_id 0), notify default, not followed. The user's messages
// (session_id NULL, author '') are never new.

// KindChannel is a channel's task kind.
const KindChannel = "channel"

// InboxChannel names #inbox where a channel id goes.
const InboxChannel = "inbox"

// Notify levels of a channel or a thread.
const (
	NotifyDefault  = "default"
	NotifyAll      = "all"
	NotifyMentions = "mentions"
	NotifyMuted    = "muted"
)

// ValidNotify tells whether n is a notify level.
func ValidNotify(n string) bool {
	switch n {
	case NotifyDefault, NotifyAll, NotifyMentions, NotifyMuted:
		return true
	}
	return false
}

// ErrChannelNameTaken: an open channel has the name already.
var ErrChannelNameTaken = errors.New("an open channel has this name already")

// ChannelError is a request against the rules of channels and threads.
type ChannelError struct{ Msg string }

func (e ChannelError) Error() string { return e.Msg }

// channelNameErr turns the unique index on open channels' names failing
// into ErrChannelNameTaken.
func channelNameErr(err error) error {
	if err != nil && uniqueFailure(err) == "tasks.title" {
		return ErrChannelNameTaken
	}
	return err
}

// openChannel is the condition of a channel that is open, whose name no
// other open channel may have (the index tasks_channel_name).
const openChannel = `kind = 'channel' AND status != 'done' AND archived_at IS NULL`

// jeanMessage is the condition of a task message (m) the user wrote.
const jeanMessage = `(m.session_id IS NULL AND m.author = '')`

var (
	channelSpaces = regexp.MustCompile(`[\s_]+`)
	channelName   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	mentionJean   = regexp.MustCompile(`(?i)(^|\W)@jean\b`)
)

// MentionsJean reports whether a message's body writes @jean.
func MentionsJean(body string) bool { return mentionJean.MatchString(body) }

// MaxChannelName is the longest a channel's name may be (Slack's limit).
const MaxChannelName = 80

// NormalizeChannelName makes a channel's name from what was typed: trimmed,
// lowercase, runs of spaces and underscores a dash ("Budget Forecast" →
// "budget-forecast"). The result must be lowercase letters and digits in
// dash-separated words, at most MaxChannelName long; diacritics are not
// transliterated, so "čokolada" is refused.
func NormalizeChannelName(s string) (string, error) {
	n := channelSpaces.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-")
	if !channelName.MatchString(n) || len(n) > MaxChannelName {
		return "", ChannelError{fmt.Sprintf("channel name %q: use lowercase letters, digits and dashes, at most %d characters", s, MaxChannelName)}
	}
	return n, nil
}

// checkChannelRules checks a task about to be created (id 0) or updated to
// t against the rules of channels and threads, normalizing a channel's
// title. An open channel's unique name is the index's to check.
func checkChannelRules(ctx context.Context, tx *sql.Tx, id int64, t *Task) error {
	if t.Kind == KindChannel {
		name, err := NormalizeChannelName(t.Title)
		if err != nil {
			return err
		}
		t.Title = name
		if t.ParentID != nil {
			return ChannelError{"a channel can't be a thread of another channel"}
		}
	}
	if id == 0 {
		if t.ParentID != nil {
			return checkParent(ctx, tx, *t.ParentID)
		}
		return nil
	}
	var kind string
	var parent sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT kind, parent_id FROM tasks WHERE id = ?`, id).Scan(&kind, &parent)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if kind == KindChannel && t.Kind != KindChannel {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE parent_id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ChannelError{"a channel with threads can't become another kind"}
		}
	}
	if t.ParentID != nil && (!parent.Valid || parent.Int64 != *t.ParentID) {
		return checkParent(ctx, tx, *t.ParentID)
	}
	return nil
}

// checkParent checks that a task can become a thread of channel id: an
// open channel.
func checkParent(ctx context.Context, tx *sql.Tx, id int64) error {
	var kind, status string
	var archived bool
	err := tx.QueryRowContext(ctx, `SELECT kind, status, archived_at IS NOT NULL FROM tasks WHERE id = ?`, id).Scan(&kind, &status, &archived)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ChannelError{fmt.Sprintf("parent_id %d: no such task", id)}
	case err != nil:
		return err
	case kind != KindChannel:
		return ChannelError{fmt.Sprintf("parent_id %d is not a channel", id)}
	case status == TaskDone || archived:
		return ChannelError{fmt.Sprintf("channel %d is closed (done or archived)", id)}
	}
	return nil
}

// moveThreadTx follows a task's parent going from old to parent: the
// message starting the thread goes to the new channel, is made there (as
// by's, nil the user's) or, back in #inbox, deleted. An anchored root (a
// message the thread was a reply to) stays in its channel, unlinked, and the
// new channel gets a root of its own.
func (s *Store) moveThreadTx(ctx context.Context, tx *sql.Tx, id int64, old, parent, by *int64) error {
	if old == nil && parent == nil || old != nil && parent != nil && *old == *parent {
		return nil
	}
	if err := unanchorTx(ctx, tx, id); err != nil {
		return err
	}
	if parent == nil {
		_, err := tx.ExecContext(ctx, `DELETE FROM task_messages WHERE thread_task_id = ?`, id)
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE task_messages SET task_id = ? WHERE thread_task_id = ?`, *parent, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	if by != nil {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE id = ?`, *by).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ChannelError{fmt.Sprintf("session_id %d: no such session", *by)}
		}
	}
	var title string
	if err := tx.QueryRowContext(ctx, `SELECT title FROM tasks WHERE id = ?`, id).Scan(&title); err != nil {
		return err
	}
	_, err = s.insertTx(ctx, tx, "task_messages", `INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at, thread_task_id)
		VALUES (?, ?, ?, '', ?, 0, ?, ?)`, *parent, by, fmt.Sprintf("#%d %s", id, title), s.ts(), id)
	return err
}

// unanchorTx unlinks the thread's anchored root: the message stays where
// it is, starting no thread.
func unanchorTx(ctx context.Context, tx *sql.Tx, threadID int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE task_messages SET thread_task_id = NULL, anchored = 0 WHERE thread_task_id = ? AND anchored`, threadID)
	return err
}

// anchorTx makes the channel's message, which has no thread, the anchored
// root of the thread.
func anchorTx(ctx context.Context, tx *sql.Tx, threadID, msgID int64) error {
	return affected(tx.ExecContext(ctx, `UPDATE task_messages SET thread_task_id = ?, anchored = 1 WHERE id = ? AND thread_task_id IS NULL`, threadID, msgID))
}

// channelMessage is a message at the top of an open channel, as a thread is
// to be made on it.
type channelMessage struct {
	channel, project int64
	thread           sql.NullInt64 // the thread it has
	users            bool          // the user wrote it
	body             string
}

// channelMessageTx reads the channel's message msgID. ErrNotFound for no such
// message; a ChannelError for one that is not a channel's own (a thread's
// reply, a task's in #inbox) or one of a closed channel.
func channelMessageTx(ctx context.Context, tx *sql.Tx, msgID int64) (channelMessage, error) {
	var x channelMessage
	var kind string
	var parent sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT m.task_id, m.thread_task_id, `+jeanMessage+`, m.body, t.kind, t.project_id, t.parent_id
		FROM task_messages m JOIN tasks t ON t.id = m.task_id WHERE m.id = ?`, msgID).
		Scan(&x.channel, &x.thread, &x.users, &x.body, &kind, &x.project, &parent)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return x, ErrNotFound
	case err != nil:
		return x, err
	case kind != KindChannel && parent.Valid:
		return x, ChannelError{fmt.Sprintf("message %d is a reply in a thread (#%d): threads don't nest", msgID, x.channel)}
	case kind != KindChannel:
		return x, ChannelError{fmt.Sprintf("message %d is in no channel", msgID)}
	}
	return x, checkParent(ctx, tx, x.channel)
}

// createOnMessageTx creates t as the thread of the user's message t.ReplyTo in
// a channel, its anchored root, so that work taken up from it goes on where
// he wrote and the channel gets no message for it. A thread the message has
// already becomes t if it is only talk so far (no description and no
// go, which starting a session records too); one with work of its own is a ChannelError.
func (s *Store) createOnMessageTx(ctx context.Context, tx *sql.Tx, t Task) (int64, error) {
	m, err := channelMessageTx(ctx, tx, t.ReplyTo)
	switch {
	case errors.Is(err, ErrNotFound):
		return 0, ChannelError{fmt.Sprintf("reply_to %d: no such message", t.ReplyTo)}
	case err != nil:
		return 0, err
	case !m.users:
		return 0, ChannelError{fmt.Sprintf("reply_to %d is not a message of the user's: leave reply_to out for a thread with a message of its own", t.ReplyTo)}
	case t.ParentID != nil && *t.ParentID != m.channel:
		return 0, ChannelError{fmt.Sprintf("reply_to %d is not in channel %d", t.ReplyTo, *t.ParentID)}
	}
	t.ParentID = &m.channel
	if !m.thread.Valid {
		return s.createTaskTx(ctx, tx, t)
	}
	id := m.thread.Int64
	var talk bool
	if err := tx.QueryRowContext(ctx, `SELECT description = '' AND status = 'backlog' AND archived_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM thread_gos WHERE task_id = tasks.id)
		FROM tasks WHERE id = ?`, id).Scan(&talk); err != nil {
		return 0, err
	}
	if !talk {
		return 0, ChannelError{fmt.Sprintf("message %d has thread #%d, with work of its own: go on there if this is the same work (update_task changes its title and description), "+
			"or leave reply_to out for a separate thread", t.ReplyTo, id)}
	}
	if t.Kind == "" {
		t.Kind = "task"
	}
	if err := checkChannelRules(ctx, tx, id, &t); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET title = ?, description = ?, kind = ?, workdir = ?, due_at = ?, watched = ?, updated_at = ? WHERE id = ?`,
		t.Title, t.Description, t.Kind, t.Workdir, toNullMillis(t.DueAt), boolInt(t.Watched), s.ts(), id); err != nil {
		return 0, err
	}
	if t.ProjectID != 0 {
		if err := s.moveToProjectTx(ctx, tx, id, t.ProjectID); err != nil {
			return 0, err
		}
	}
	if len(t.ContextFrom) == 0 {
		t.ContextFrom = []int64{m.channel} // as the talk had it
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_context WHERE task_id = ?`, id); err != nil {
		return 0, err
	}
	return id, setNewTaskParts(ctx, tx, id, t)
}

// MaxReplyThreadTitle is the longest title of a thread made by a reply.
const MaxReplyThreadTitle = 80

var (
	mdImage    = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	mdLink     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	bareURL    = regexp.MustCompile(`<?https?://\S+>?`)
	lineMarker = regexp.MustCompile(`^\s*(#{1,6}\s+|>\s*|[-*+]\s+|\d+[.)]\s+)+`)
	emphasis   = strings.NewReplacer("**", "", "__", "", "~~", "", "*", "", "`", "")
	spaceRuns  = regexp.MustCompile(`\s+`)
)

// ReplyThreadTitle is the title of a thread made by a reply to the message
// id with body: its first line that has text once Markdown is stripped
// (images, links' targets, bare links, headings, quotes, list markers,
// emphasis, code marks), at most MaxReplyThreadTitle characters with "…";
// "Reply to message <id>" when no line has any.
func ReplyThreadTitle(id int64, body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = mdImage.ReplaceAllString(line, "")
		line = mdLink.ReplaceAllString(line, "$1")
		line = bareURL.ReplaceAllString(line, "")
		line = lineMarker.ReplaceAllString(line, "")
		line = strings.TrimSpace(spaceRuns.ReplaceAllString(emphasis.Replace(line), " "))
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > MaxReplyThreadTitle {
			line = strings.TrimSpace(string(r[:MaxReplyThreadTitle-1])) + "…"
		}
		return line
	}
	return fmt.Sprintf("Reply to message %d", id)
}

// ReplyThread is where a reply in thread to a channel's message went: the
// thread (its task), and the reply when this call made the thread (posting
// it with it); nil Reply: the message had a thread already, for the caller
// to post in.
type ReplyThread struct {
	TaskID int64
	Reply  *TaskMessage
}

// StartReplyThread replies in thread to the channel's message msgID, as
// Slack does to any message. A message with a thread has it, and nothing
// changes. Else, in one transaction: a thread is made (kind task, the
// channel's project, building on the channel, titled by ReplyThreadTitle),
// the message becomes its anchored root, and reply (its task_id set here) is
// its first message. ErrNotFound for no such message; a ChannelError for a
// message that is not a channel's own (a thread's reply, a task's in
// #inbox) or one of a closed channel.
func (s *Store) StartReplyThread(ctx context.Context, msgID int64, reply TaskMessage) (ReplyThread, error) {
	var out ReplyThread
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		m, err := channelMessageTx(ctx, tx, msgID)
		if err != nil {
			return err
		}
		if m.thread.Valid {
			out.TaskID = m.thread.Int64
			return nil
		}
		out.TaskID, err = s.createTaskTx(ctx, tx, Task{Title: ReplyThreadTitle(msgID, m.body), Kind: "task", ProjectID: m.project, ParentID: &m.channel,
			ContextFrom: []int64{m.channel}, ReplyTo: msgID})
		if err != nil {
			return err
		}
		reply.TaskID = out.TaskID
		id, err = s.addTaskMessageTx(ctx, tx, reply)
		return err
	})
	if err != nil || id == 0 {
		return out, err
	}
	added, err := s.TaskMessage(ctx, id)
	if err != nil {
		return out, err
	}
	if !reply.Quiet {
		s.messageAdded(added)
	}
	out.Reply = &added
	return out, nil
}

// NewChannel is a channel to create: its name (normalized), topic and
// project (0: see CreateChannel).
type NewChannel struct {
	Name      string `json:"name"`
	Topic     string `json:"topic"`
	ProjectID int64  `json:"project_id"`
}

// CreateChannel creates a channel in its project, by default project 1
// (else the first one).
func (s *Store) CreateChannel(ctx context.Context, c NewChannel) (Task, error) {
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.createChannelTx(ctx, tx, c, 1)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.Task(ctx, id)
}

func (s *Store) createChannelTx(ctx context.Context, tx *sql.Tx, c NewChannel, project int64) (int64, error) {
	if c.ProjectID == 0 {
		c.ProjectID = project
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE id = ?`, project).Scan(&n); err != nil {
			return 0, err
		}
		if n == 0 {
			c.ProjectID = 0 // the first one
		}
	}
	return s.createTaskTx(ctx, tx, Task{Title: c.Name, Description: c.Topic, Kind: KindChannel, ProjectID: c.ProjectID})
}

// MoveToChannel makes the task a thread of channel (nil: back to #inbox),
// or of a new channel made by this move (in the task's project unless it
// names one); by is the session moving it (nil: the user).
func (s *Store) MoveToChannel(ctx context.Context, id int64, channel *int64, create *NewChannel, by *int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var title, kind string
		var project int64
		var old sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT title, kind, project_id, parent_id FROM tasks WHERE id = ?`, id).Scan(&title, &kind, &project, &old)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if kind == KindChannel {
			return ChannelError{"a channel can't be a thread of another channel"}
		}
		if create != nil {
			c, err := s.createChannelTx(ctx, tx, *create, project)
			if err != nil {
				return err
			}
			channel = &c
		} else if channel != nil && (!old.Valid || old.Int64 != *channel) {
			if err := checkParent(ctx, tx, *channel); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET parent_id = ?, updated_at = ? WHERE id = ?`, channel, s.ts(), id); err != nil {
			return err
		}
		return s.moveThreadTx(ctx, tx, id, fromNullID(old), channel, by)
	})
}

// ReadState is what the user has read of a task and how it notifies.
type ReadState struct {
	TaskID     int64      `json:"task_id"`
	LastReadID int64      `json:"last_read_id"` // the highest task message id read
	ReadAt     *time.Time `json:"read_at"`      // nil: never marked read
	Notify     string     `json:"notify"`
	Followed   bool       `json:"followed"`
}

// ReadState is the task's read state; ErrNotFound for no such task.
func (s *Store) ReadState(ctx context.Context, taskID int64) (ReadState, error) {
	r := ReadState{TaskID: taskID, Notify: NotifyDefault}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id = ?`, taskID).Scan(&n); err != nil {
		return r, err
	}
	if n == 0 {
		return r, ErrNotFound
	}
	var at sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT last_read_id, read_at, notify, followed FROM channel_reads WHERE task_id = ?`, taskID).
		Scan(&r.LastReadID, &at, &r.Notify, &r.Followed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	if at.Valid && at.Int64 > 0 {
		r.ReadAt = fromNullMillis(at)
	}
	return r, nil
}

// upsertRead sets one column of the task's read state, making its row.
func upsertRead(ctx context.Context, tx *sql.Tx, taskID int64, col string, val any) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO channel_reads (task_id, read_at, `+col+`) VALUES (?, 0, ?)
		ON CONFLICT (task_id) DO UPDATE SET `+col+` = excluded.`+col+` WHERE `+col+` IS NOT excluded.`+col, taskID, val)
	return err
}

// MarkRead marks the task read up to message upTo (nil: its latest); it
// never goes back to an earlier message.
func (s *Store) MarkRead(ctx context.Context, taskID int64, upTo *int64) (ReadState, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id = ?`, taskID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		last := int64(0)
		if upTo != nil {
			last = *upTo
		} else if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM task_messages WHERE task_id = ?`, taskID).Scan(&last); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO channel_reads (task_id, last_read_id, read_at) VALUES (?, ?, ?)
			ON CONFLICT (task_id) DO UPDATE SET last_read_id = MAX(last_read_id, excluded.last_read_id), read_at = excluded.read_at`,
			taskID, last, s.ts())
		return err
	})
	if err != nil {
		return ReadState{}, err
	}
	return s.ReadState(ctx, taskID)
}

// markAllRead marks read every task matching where (over tasks t) up to
// its latest message.
func (s *Store) markAllRead(ctx context.Context, where string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_reads (task_id, last_read_id, read_at)
		SELECT m.task_id, MAX(m.id), ? FROM task_messages m JOIN tasks t ON t.id = m.task_id WHERE `+where+` GROUP BY m.task_id
		ON CONFLICT (task_id) DO UPDATE SET last_read_id = excluded.last_read_id, read_at = excluded.read_at
			WHERE excluded.last_read_id > channel_reads.last_read_id`, s.ts())
	return err
}

// inboxTask is the condition of a task (t) in #inbox.
const inboxTask = `(t.parent_id IS NULL AND t.kind != 'channel' AND t.archived_at IS NULL)`

// MarkInboxRead marks every task in #inbox read.
func (s *Store) MarkInboxRead(ctx context.Context) error { return s.markAllRead(ctx, inboxTask) }

// MarkAllRead marks every task read: channels, threads and #inbox.
func (s *Store) MarkAllRead(ctx context.Context) error { return s.markAllRead(ctx, "1") }

// SetNotify sets how the task notifies.
func (s *Store) SetNotify(ctx context.Context, taskID int64, notify string) (ReadState, error) {
	if !ValidNotify(notify) {
		return ReadState{}, ChannelError{fmt.Sprintf("notify %q: use default, all, mentions or muted", notify)}
	}
	return s.setRead(ctx, taskID, "notify", notify)
}

// SetFollowed follows or unfollows the task.
func (s *Store) SetFollowed(ctx context.Context, taskID int64, followed bool) (ReadState, error) {
	return s.setRead(ctx, taskID, "followed", boolInt(followed))
}

func (s *Store) setRead(ctx context.Context, taskID int64, col string, val any) (ReadState, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id = ?`, taskID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return upsertRead(ctx, tx, taskID, col, val)
	})
	if err != nil {
		return ReadState{}, err
	}
	return s.ReadState(ctx, taskID)
}

// ---- counting ----

// unread is the state counting needs: every read row, and every message
// not read yet that the user did not write.
type unread struct {
	reads map[int64]ReadState
	msgs  map[int64][]unreadMsg // by task
}

type unreadMsg struct {
	id                int64
	question, mention bool
}

func (s *Store) loadUnread(ctx context.Context) (unread, error) {
	u := unread{reads: map[int64]ReadState{}, msgs: map[int64][]unreadMsg{}}
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, last_read_id, notify, followed FROM channel_reads`)
	if err != nil {
		return u, err
	}
	for rows.Next() {
		var r ReadState
		if err := rows.Scan(&r.TaskID, &r.LastReadID, &r.Notify, &r.Followed); err != nil {
			rows.Close()
			return u, err
		}
		u.reads[r.TaskID] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return u, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT m.task_id, m.id, m.question, m.body FROM task_messages m
		LEFT JOIN channel_reads r ON r.task_id = m.task_id
		WHERE m.id > COALESCE(r.last_read_id, 0) AND NOT `+jeanMessage+` ORDER BY m.id`)
	if err != nil {
		return u, err
	}
	defer rows.Close()
	for rows.Next() {
		var task int64
		var m unreadMsg
		var body string
		if err := rows.Scan(&task, &m.id, &m.question, &body); err != nil {
			return u, err
		}
		m.mention = mentionJean.MatchString(body)
		u.msgs[task] = append(u.msgs[task], m)
	}
	return u, rows.Err()
}

func (u unread) read(taskID int64) ReadState {
	if r, ok := u.reads[taskID]; ok {
		return r
	}
	return ReadState{TaskID: taskID, Notify: NotifyDefault}
}

// Counts are a channel's or a thread's messages that are new to the user:
// Unread those that show (soft: bold), Hard those of them that notify (a
// number on the icon, an entry in Threads).
type Counts struct {
	Unread int `json:"unread"`
	Hard   int `json:"hard"`
}

func (c *Counts) add(o Counts) { c.Unread += o.Unread; c.Hard += o.Hard }

// channelCounts counts a channel's own (top-level) new messages; its
// threads' replies count in their threads. default: every message shows,
// questions and @jean notify; all: every message notifies; mentions and
// muted: only questions and @jean, which notify.
func (u unread) channelCounts(id int64) Counts {
	var c Counts
	notify := u.read(id).Notify
	for _, m := range u.msgs[id] {
		hard := m.question || m.mention
		switch notify {
		case NotifyAll:
			c.Unread++
			c.Hard++
		case NotifyMentions, NotifyMuted:
			if hard {
				c.Unread++
				c.Hard++
			}
		default:
			c.Unread++
			if hard {
				c.Hard++
			}
		}
	}
	return c
}

// threadCounts counts a thread's new replies; channelNotify is its
// channel's notify level (default for #inbox). As a channel's, but a reply
// in a followed thread notifies too, unless the channel is muted; a muted
// thread shows nothing but questions and @jean, which notify.
func (u unread) threadCounts(id int64, channelNotify string) Counts {
	var c Counts
	r := u.read(id)
	for _, m := range u.msgs[id] {
		if r.Notify == NotifyMuted {
			if m.question || m.mention {
				c.Unread++
				c.Hard++
			}
			continue
		}
		hard := m.question || m.mention || r.Followed && channelNotify != NotifyMuted
		switch r.Notify {
		case NotifyAll:
			c.Unread++
			c.Hard++
		case NotifyMentions:
			if hard {
				c.Unread++
				c.Hard++
			}
		default:
			c.Unread++
			if hard {
				c.Hard++
			}
		}
	}
	return c
}

// ---- channels ----

// Channel is a channel in the sidebar, with its own new messages.
type Channel struct {
	ID             int64     `json:"id"`
	Name           string    `json:"name"`
	Topic          string    `json:"topic"`
	ProjectID      int64     `json:"project_id"`
	Workspace      string    `json:"workspace"` // its project's
	Status         string    `json:"status"`
	Archived       bool      `json:"archived"`
	Notify         string    `json:"notify"`
	LastActivityAt time.Time `json:"last_activity_at"` // its latest message or its threads', else its creation
	Counts
}

// Channels lists the open channels by name (all: the done and archived
// ones too), and #inbox's counts: those of its tasks, each a thread.
func (s *Store) Channels(ctx context.Context, all bool) ([]Channel, Counts, error) {
	var inbox Counts
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.title, t.description, t.project_id, (SELECT p.workspace FROM projects p WHERE p.id = t.project_id), t.status, t.archived_at IS NOT NULL,
		MAX(t.created_at, COALESCE((SELECT MAX(m.created_at) FROM task_messages m WHERE m.task_id = t.id
			OR m.task_id IN (SELECT id FROM tasks c WHERE c.parent_id = t.id)), 0))
		FROM tasks t WHERE t.kind = 'channel' AND (? OR t.status != 'done' AND t.archived_at IS NULL) ORDER BY t.title, t.id`, all)
	if err != nil {
		return nil, inbox, err
	}
	out := []Channel{}
	for rows.Next() {
		var c Channel
		var last int64
		if err := rows.Scan(&c.ID, &c.Name, &c.Topic, &c.ProjectID, &c.Workspace, &c.Status, &c.Archived, &last); err != nil {
			rows.Close()
			return nil, inbox, err
		}
		c.LastActivityAt = fromMillis(last)
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, inbox, err
	}
	u, err := s.loadUnread(ctx)
	if err != nil {
		return nil, inbox, err
	}
	for i := range out {
		out[i].Notify = u.read(out[i].ID).Notify
		out[i].Counts = u.channelCounts(out[i].ID)
	}
	ids, err := s.taskIDs(ctx, `SELECT t.id FROM tasks t WHERE `+inboxTask)
	if err != nil {
		return nil, inbox, err
	}
	for _, id := range ids {
		inbox.add(u.threadCounts(id, NotifyDefault))
	}
	return out, inbox, nil
}

func (s *Store) taskIDs(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ThreadInfo is a thread as a message starting it shows it.
type ThreadInfo struct {
	TaskID      int64      `json:"task_id"`
	Title       string     `json:"title"`
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	ReplyCount  int        `json:"reply_count"`
	LastReplyAt *time.Time `json:"last_reply_at"`
	Counts
}

// ChannelMessage is a channel's message; one starting a thread has it.
type ChannelMessage struct {
	TaskMessage
	Thread *ThreadInfo `json:"thread"`
}

// effectiveStatus is a task's (t) status as the board shows it.
const effectiveStatus = `CASE WHEN t.status = 'backlog' AND EXISTS (SELECT 1 FROM sessions s WHERE s.task_id = t.id AND s.status = 'running') THEN 'running' ELSE t.status END`

// threadInfos describes the threads ids, each counted in a channel
// notifying channelNotify.
func (s *Store) threadInfos(ctx context.Context, u unread, ids []int64, channelNotify string) (map[int64]*ThreadInfo, error) {
	out := map[int64]*ThreadInfo{}
	if len(ids) == 0 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.title, t.kind, `+effectiveStatus+`,
		(SELECT COUNT(*) FROM task_messages m WHERE m.task_id = t.id), (SELECT MAX(m.created_at) FROM task_messages m WHERE m.task_id = t.id)
		FROM tasks t WHERE t.id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x ThreadInfo
		var last sql.NullInt64
		if err := rows.Scan(&x.TaskID, &x.Title, &x.Kind, &x.Status, &x.ReplyCount, &last); err != nil {
			return nil, err
		}
		x.LastReplyAt = fromNullMillis(last)
		x.Counts = u.threadCounts(x.TaskID, channelNotify)
		out[x.TaskID] = &x
	}
	return out, rows.Err()
}

// ChannelMessages is a page of a channel's messages, oldest first: the
// latest limit of those before message before (0: all).
func (s *Store) ChannelMessages(ctx context.Context, channelID, before int64, limit int) ([]ChannelMessage, ReadState, error) {
	var kind string
	err := s.db.QueryRowContext(ctx, `SELECT kind FROM tasks WHERE id = ?`, channelID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) || err == nil && kind != KindChannel {
		return nil, ReadState{}, ErrNotFound
	}
	if err != nil {
		return nil, ReadState{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (SELECT `+taskMessageCols+` WHERE m.task_id = ? AND (? = 0 OR m.id < ?)
		ORDER BY m.id DESC LIMIT ?) ORDER BY 1`, channelID, before, before, limit)
	if err != nil {
		return nil, ReadState{}, err
	}
	out := []ChannelMessage{}
	var threads []int64
	for rows.Next() {
		x, err := scanTaskMessage(rows)
		if err != nil {
			rows.Close()
			return nil, ReadState{}, err
		}
		if x.ThreadTaskID != nil {
			threads = append(threads, *x.ThreadTaskID)
		}
		out = append(out, ChannelMessage{TaskMessage: x})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, ReadState{}, err
	}
	u, err := s.loadUnread(ctx)
	if err != nil {
		return nil, ReadState{}, err
	}
	infos, err := s.threadInfos(ctx, u, threads, u.read(channelID).Notify)
	if err != nil {
		return nil, ReadState{}, err
	}
	for i := range out {
		if id := out[i].ThreadTaskID; id != nil {
			out[i].Thread = infos[*id]
		}
	}
	r, err := s.ReadState(ctx, channelID)
	return out, r, err
}

// InboxMessages lists #inbox: each of its tasks as a message starting its
// thread ("#id title", at the task's creation), the latest limit by their
// last activity, oldest first.
func (s *Store) InboxMessages(ctx context.Context, limit int) ([]ChannelMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (SELECT t.id, t.title, t.created_at,
		MAX(t.updated_at, COALESCE((SELECT MAX(m.created_at) FROM task_messages m WHERE m.task_id = t.id), 0)) AS last
		FROM tasks t WHERE `+inboxTask+` ORDER BY last DESC, t.id DESC LIMIT ?) ORDER BY last, id`, limit)
	if err != nil {
		return nil, err
	}
	out := []ChannelMessage{}
	var ids []int64
	for rows.Next() {
		var id, created, last int64
		var title string
		if err := rows.Scan(&id, &title, &created, &last); err != nil {
			rows.Close()
			return nil, err
		}
		tid := id
		out = append(out, ChannelMessage{TaskMessage: TaskMessage{Body: fmt.Sprintf("#%d %s", id, title), CreatedAt: fromMillis(created), ThreadTaskID: &tid}})
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	u, err := s.loadUnread(ctx)
	if err != nil {
		return nil, err
	}
	infos, err := s.threadInfos(ctx, u, ids, NotifyDefault)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Thread = infos[*out[i].ThreadTaskID]
	}
	return out, nil
}

// Thread is a task as a thread: the message starting it in its channel
// (nil in #inbox) and its replies, its own messages.
type Thread struct {
	Task struct {
		ID       int64  `json:"id"`
		Title    string `json:"title"`
		Kind     string `json:"kind"`
		Status   string `json:"status"`
		ParentID *int64 `json:"parent_id"`
	} `json:"task"`
	Root       *TaskMessage  `json:"root"`
	Replies    []TaskMessage `json:"replies"`
	Notify     string        `json:"notify"`
	Followed   bool          `json:"followed"`
	LastReadID int64         `json:"last_read_id"`
}

// ThreadRoot is the message starting the task's thread in its channel;
// ErrNotFound if it has none (it is in #inbox).
func (s *Store) ThreadRoot(ctx context.Context, taskID int64) (TaskMessage, error) {
	return scanTaskMessage(s.db.QueryRowContext(ctx, `SELECT `+taskMessageCols+` WHERE m.thread_task_id = ? ORDER BY m.id LIMIT 1`, taskID))
}

// Thread is the task as a thread.
func (s *Store) Thread(ctx context.Context, taskID int64) (Thread, error) {
	var x Thread
	var parent sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT t.id, t.title, t.kind, `+effectiveStatus+`, t.parent_id FROM tasks t WHERE t.id = ?`, taskID).
		Scan(&x.Task.ID, &x.Task.Title, &x.Task.Kind, &x.Task.Status, &parent)
	if errors.Is(err, sql.ErrNoRows) {
		return x, ErrNotFound
	}
	if err != nil {
		return x, err
	}
	x.Task.ParentID = fromNullID(parent)
	root, err := s.ThreadRoot(ctx, taskID)
	switch {
	case err == nil:
		x.Root = &root
	case !errors.Is(err, ErrNotFound):
		return x, err
	}
	if x.Replies, err = s.TaskMessages(ctx, taskID); err != nil {
		return x, err
	}
	r, err := s.ReadState(ctx, taskID)
	x.Notify, x.Followed, x.LastReadID = r.Notify, r.Followed, r.LastReadID
	return x, err
}

// FollowedThread is a followed thread with new replies or an open question.
type FollowedThread struct {
	TaskID       int64      `json:"task_id"`
	Title        string     `json:"title"`
	Kind         string     `json:"kind"`
	Status       string     `json:"status"`
	ParentID     *int64     `json:"parent_id"`
	Channel      string     `json:"channel"`   // its channel's name; "inbox" without one
	Workspace    string     `json:"workspace"` // its project's
	OpenQuestion bool       `json:"open_question"`
	LastReplyAt  *time.Time `json:"last_reply_at"`
	Counts
}

// FollowedThreads lists the followed threads (#inbox's tasks included)
// with new replies or an open question, and any other thread (not
// archived) whose new replies notify (a question, @jean), the latest
// activity first: the Threads view. So every notifying reply is in one
// place, and the app's badge is its channels', #inbox's and these
// channel threads' hard counts.
func (s *Store) FollowedThreads(ctx context.Context) ([]FollowedThread, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.title, t.kind, `+effectiveStatus+`, t.parent_id, COALESCE(c.title, 'inbox'),
		(SELECT p.workspace FROM projects p WHERE p.id = t.project_id),
		COALESCE((SELECT notify FROM channel_reads cr WHERE cr.task_id = c.id), 'default'),
		EXISTS (SELECT 1 FROM task_messages m WHERE m.task_id = t.id AND m.question AND m.answered_at IS NULL),
		(SELECT MAX(m.created_at) FROM task_messages m WHERE m.task_id = t.id), COALESCE(r.followed, 0)
		FROM tasks t LEFT JOIN channel_reads r ON r.task_id = t.id LEFT JOIN tasks c ON c.id = t.parent_id
		WHERE t.kind != 'channel' AND (r.followed OR t.archived_at IS NULL AND EXISTS (SELECT 1 FROM task_messages m
			WHERE m.task_id = t.id AND m.id > COALESCE(r.last_read_id, 0) AND (m.session_id IS NOT NULL OR m.author != '')))`)
	if err != nil {
		return nil, err
	}
	type row struct {
		x        FollowedThread
		notify   string
		followed bool
	}
	var all []row
	for rows.Next() {
		var r row
		var parent, last sql.NullInt64
		if err := rows.Scan(&r.x.TaskID, &r.x.Title, &r.x.Kind, &r.x.Status, &parent, &r.x.Channel, &r.x.Workspace, &r.notify, &r.x.OpenQuestion, &last, &r.followed); err != nil {
			rows.Close()
			return nil, err
		}
		r.x.ParentID, r.x.LastReplyAt = fromNullID(parent), fromNullMillis(last)
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	u, err := s.loadUnread(ctx)
	if err != nil {
		return nil, err
	}
	out := []FollowedThread{}
	for _, r := range all {
		r.x.Counts = u.threadCounts(r.x.TaskID, r.notify)
		if r.followed && (r.x.Unread > 0 || r.x.OpenQuestion) || r.x.Hard > 0 {
			out = append(out, r.x)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].LastReplyAt, out[j].LastReplyAt
		if a == nil || b == nil {
			return a != nil
		}
		if !a.Equal(*b) {
			return a.After(*b)
		}
		return out[i].TaskID > out[j].TaskID
	})
	return out, nil
}

// ThreadCard is a thread as the Threads view shows it, as Slack's does:
// its message in the channel, how many replies it has and the latest of
// them, with its read state.
type ThreadCard struct {
	FollowedThread
	Root       *TaskMessage  `json:"root"`        // nil in #inbox
	Latest     []TaskMessage `json:"latest"`      // the last replies, oldest first: ThreadCardReplies, more when more are new
	ReplyCount int           `json:"reply_count"` // all of them
	LastReadID int64         `json:"last_read_id"`
}

// ThreadCardReplies is how many of a thread's latest replies a ThreadCard
// carries, more when more are new (up to ThreadCardNewReplies);
// ThreadsViewLimit how many read threads the view lists.
const (
	ThreadCardReplies    = 3
	ThreadCardNewReplies = 10
	ThreadsViewLimit     = 50
)

// ThreadsView lists the threads of the Threads view of the workspace (""
// for all), read ones too, the latest activity first: every one with
// something new, and read ones up to ThreadsViewLimit. They are the threads
// (archived ones too, not those of an archived channel) the user
// wrote in (a reply, or the message the thread was started on; not the
// "#id title" line of a thread made for work), follows, or that have new
// replies for them, and followed tasks of #inbox.
func (s *Store) ThreadsView(ctx context.Context, workspace string) ([]ThreadCard, error) {
	mine := `m.session_id IS NULL AND m.author = ''`
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.title, t.kind, `+effectiveStatus+`, t.parent_id, COALESCE(c.title, 'inbox'),
		(SELECT p.workspace FROM projects p WHERE p.id = t.project_id),
		COALESCE((SELECT notify FROM channel_reads cr WHERE cr.task_id = c.id), 'default'),
		EXISTS (SELECT 1 FROM task_messages m WHERE m.task_id = t.id AND m.question AND m.answered_at IS NULL),
		(SELECT MAX(m.created_at) FROM task_messages m WHERE m.task_id = t.id) AS last
		FROM tasks t LEFT JOIN channel_reads r ON r.task_id = t.id LEFT JOIN tasks c ON c.id = t.parent_id
		WHERE t.kind != 'channel' AND (c.id IS NULL OR c.archived_at IS NULL) AND EXISTS (SELECT 1 FROM task_messages m WHERE m.task_id = t.id)
			AND (? = '' OR (SELECT p.workspace FROM projects p WHERE p.id = t.project_id) = ?)
			AND (r.followed OR c.id IS NOT NULL AND (
				EXISTS (SELECT 1 FROM task_messages m WHERE m.task_id = t.id AND `+mine+`)
				OR EXISTS (SELECT 1 FROM task_messages m WHERE m.thread_task_id = t.id AND m.anchored AND `+mine+`)
				OR EXISTS (SELECT 1 FROM task_messages m WHERE m.task_id = t.id AND m.id > COALESCE(r.last_read_id, 0) AND (m.session_id IS NOT NULL OR m.author != ''))))
		ORDER BY last DESC, t.id DESC`, workspace, workspace)
	if err != nil {
		return nil, err
	}
	type row struct {
		x      ThreadCard
		notify string
	}
	var all []row
	for rows.Next() {
		var r row
		var parent, last sql.NullInt64
		if err := rows.Scan(&r.x.TaskID, &r.x.Title, &r.x.Kind, &r.x.Status, &parent, &r.x.Channel, &r.x.Workspace, &r.notify, &r.x.OpenQuestion, &last); err != nil {
			rows.Close()
			return nil, err
		}
		r.x.ParentID, r.x.LastReplyAt = fromNullID(parent), fromNullMillis(last)
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	u, err := s.loadUnread(ctx)
	if err != nil {
		return nil, err
	}
	out := []ThreadCard{}
	read := 0
	for _, r := range all {
		x := r.x
		x.Counts = u.threadCounts(x.TaskID, r.notify)
		x.LastReadID = u.read(x.TaskID).LastReadID
		// Every thread with something new is listed; read ones up to the limit.
		if x.Unread == 0 && x.Hard == 0 && !x.OpenQuestion {
			if read >= ThreadsViewLimit {
				continue
			}
			read++
		}
		if root, err := s.ThreadRoot(ctx, x.TaskID); err == nil {
			x.Root = &root
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_messages WHERE task_id = ?`, x.TaskID).Scan(&x.ReplyCount); err != nil {
			return nil, err
		}
		// The last replies, and every new one up to ThreadCardNewReplies, so the
		// New line sits before the first of them.
		n := min(max(ThreadCardReplies, x.Unread), ThreadCardNewReplies)
		latest, err := s.latestMessages(ctx, x.TaskID, n)
		if err != nil {
			return nil, err
		}
		x.Latest = latest
		out = append(out, x)
	}
	return out, nil
}

// latestMessages is the task's last n messages, oldest first.
func (s *Store) latestMessages(ctx context.Context, taskID int64, n int) ([]TaskMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskMessageCols+` WHERE m.task_id = ? ORDER BY m.id DESC LIMIT ?`, taskID, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskMessage{}
	for rows.Next() {
		m, err := scanTaskMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

// LatestUserMessage is the user's latest message at the top of the channel
// (not Slack's, which have an author): the one an agent's answer there
// replies to. ErrNotFound if the user wrote none.
func (s *Store) LatestUserMessage(ctx context.Context, channelID int64) (TaskMessage, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM task_messages WHERE task_id = ? AND session_id IS NULL AND author = '' ORDER BY id DESC LIMIT 1`, channelID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskMessage{}, ErrNotFound
	}
	if err != nil {
		return TaskMessage{}, err
	}
	return s.TaskMessage(ctx, id)
}
