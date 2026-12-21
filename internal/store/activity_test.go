package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A task's thread lists its messages oldest first, each from its session (by
// title) or the user; the latest open question is the one an answer goes to.
func TestTaskMessages(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	task, _ := s.CreateTask(ctx, Task{Title: "t"})
	other, _ := s.CreateTask(ctx, Task{Title: "other"})
	sess, _ := s.CreateSession(ctx, Session{TaskID: task.ID, Title: "Spec review", Mode: "plan"})

	if _, err := s.OpenQuestion(ctx, task.ID); err != ErrNotFound {
		t.Fatalf("open question on an empty thread: %v", err)
	}
	add := func(x TaskMessage) TaskMessage {
		t.Helper()
		x, err := s.AddTaskMessage(ctx, x)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	note := add(TaskMessage{TaskID: task.ID, SessionID: &sess.ID, Body: "Spec rejected."})
	q1 := add(TaskMessage{TaskID: task.ID, SessionID: &sess.ID, Body: "Show it?", Question: true})
	q2 := add(TaskMessage{TaskID: task.ID, SessionID: &sess.ID, Body: "Or refuse?", Question: true})
	mine := add(TaskMessage{TaskID: task.ID, Body: "hi"})
	add(TaskMessage{TaskID: other.ID, Body: "elsewhere"})
	if note.SessionTitle != "Spec review" || note.Question || mine.SessionID != nil || mine.SessionTitle != "" || q1.AnsweredAt != nil {
		t.Fatalf("note = %+v, mine = %+v, q1 = %+v", note, mine, q1)
	}

	xs, err := s.TaskMessages(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, x := range xs {
		bodies = append(bodies, x.Body)
	}
	if !slices.Equal(bodies, []string{"Spec rejected.", "Show it?", "Or refuse?", "hi"}) {
		t.Fatalf("thread = %v", bodies)
	}
	if q, err := s.OpenQuestion(ctx, task.ID); err != nil || q.ID != q2.ID {
		t.Fatalf("open question = %+v, %v", q, err)
	}
	if open, _ := s.HasOpenQuestion(ctx, sess.ID); !open {
		t.Fatal("session's questions not open")
	}
	s.SetQuestionAnswered(ctx, q2.ID, true)
	if q, err := s.OpenQuestion(ctx, task.ID); err != nil || q.ID != q1.ID {
		t.Fatalf("open question = %+v, %v", q, err)
	}
	if x, _ := s.TaskMessage(ctx, q2.ID); x.AnsweredAt == nil {
		t.Fatal("answered question has no answered_at")
	}
	s.SetQuestionAnswered(ctx, q1.ID, true)
	if open, _ := s.HasOpenQuestion(ctx, sess.ID); open {
		t.Fatal("answered questions still open")
	}
	s.SetQuestionAnswered(ctx, q1.ID, false)
	if q, err := s.OpenQuestion(ctx, task.ID); err != nil || q.ID != q1.ID || q.AnsweredAt != nil {
		t.Fatalf("reopened question = %+v, %v", q, err)
	}
	if err := s.SetQuestionAnswered(ctx, note.ID, true); err != ErrNotFound {
		t.Fatalf("answering a plain message: %v", err)
	}

	// A deleted session leaves its messages without a link; a deleted task
	// takes its thread along.
	exec(t, s, fmt.Sprintf(`DELETE FROM sessions WHERE id = %d`, sess.ID))
	if x, err := s.TaskMessage(ctx, note.ID); err != nil || x.SessionID != nil || x.SessionTitle != "" || x.Body != "Spec rejected." {
		t.Fatalf("message of a deleted session = %+v, %v", x, err)
	}
	if err := s.DeleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM task_messages`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d messages left, want the other task's", n)
	}
}

// The thread is synced like the task's other rows.
func TestTaskMessagesSync(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	task, _ := s.CreateTask(ctx, Task{Title: "t"})
	s.SetSyncEnabled(ctx, true)
	q, _ := s.AddTaskMessage(ctx, TaskMessage{TaskID: task.ID, Body: "?", Question: true})
	s.SetQuestionAnswered(ctx, q.ID, true)
	var got []string
	for _, x := range outbox(t, s) {
		if strings.Contains(x, "task_messages") {
			got = append(got, x)
		}
	}
	pk := fmt.Sprintf("[%d]", q.ID)
	if want := []string{"insert task_messages " + pk, "update task_messages " + pk}; !slices.Equal(got, want) {
		t.Fatalf("outbox = %v, want %v", got, want)
	}
}

// Upgrading starts every task with an empty thread, its data kept.
func TestTaskMessagesMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE task_messages")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'Ship it', 1, 0, 1, 0, 0)`,
		`INSERT INTO sessions (id, task_id, title, status, mode, created_at, updated_at, needs_input) VALUES (7, 5, 'Guard', 'idle', 'plan', 0, 0, 'asked a question')`,
		`INSERT INTO messages (id, session_id, role, kind, content, created_at) VALUES (3, 7, 'assistant', 'text', 'Which one?', 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if task, err := s.Task(ctx, 5); err != nil || task.Title != "Ship it" {
		t.Fatalf("task = %+v, %v", task, err)
	}
	if sess, err := s.Session(ctx, 7); err != nil || sess.Title != "Guard" || sess.NeedsInput != "asked a question" {
		t.Fatalf("session = %+v, %v", sess, err)
	}
	if msgs, err := s.Messages(ctx, 7, 0); err != nil || len(msgs) != 1 || msgs[0].Content != "Which one?" {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	if xs, err := s.TaskMessages(ctx, 5); err != nil || len(xs) != 0 {
		t.Fatalf("thread = %+v, %v", xs, err)
	}
	sid := int64(7)
	if x, err := s.AddTaskMessage(ctx, TaskMessage{TaskID: 5, SessionID: &sid, Body: "Done."}); err != nil || x.SessionTitle != "Guard" {
		t.Fatalf("message = %+v, %v", x, err)
	}
}

// Upgrading closes the workflow's open questions (task #566) and keeps every
// message; the agents' questions stay open.
func TestWorkflowQuestionsMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "UPDATE task_messages SET answered_at = created_at")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'Ship it', 1, 0, 1, 0, 0)`,
		`INSERT INTO sessions (id, task_id, title, status, mode, created_at, updated_at) VALUES (7, 5, 'Fixer', 'idle', 'plan', 0, 0)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, answered_at, created_at) VALUES
			(10, 5, 7, '', 'Which API?', 1, NULL, 100),
			(11, 5, NULL, 'Workflow', 'Workflow "Coding" needs you.', 1, NULL, 200),
			(12, 5, NULL, 'Workflow', 'Workflow "Coding" needs you. Older.', 1, 50, 40),
			(13, 5, NULL, 'Workflow', 'Workflow "Coding" is done.', 0, NULL, 300),
			(14, 5, NULL, '', 'my reply', 0, NULL, 400)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	xs, err := s.TaskMessages(ctx, 5)
	if err != nil || len(xs) != 5 {
		t.Fatalf("thread = %+v, %v", xs, err)
	}
	byID := map[int64]TaskMessage{}
	for _, x := range xs {
		byID[x.ID] = x
	}
	if q := byID[11]; q.AnsweredAt == nil || !q.Question || q.Body != `Workflow "Coding" needs you.` {
		t.Fatalf("workflow question = %+v", q)
	}
	if byID[10].AnsweredAt != nil || byID[13].AnsweredAt != nil || byID[14].AnsweredAt != nil || byID[12].AnsweredAt == nil {
		t.Fatalf("thread = %+v", xs)
	}
	if q, err := s.OpenQuestion(ctx, 5); err != nil || q.ID != 10 {
		t.Fatalf("open question = %+v, %v", q, err)
	}
}

// A question without a session is never the one a reply goes to.
func TestOpenQuestionNeedsASession(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	task, _ := s.CreateTask(ctx, Task{Title: "t"})
	if _, err := s.AddTaskMessage(ctx, TaskMessage{TaskID: task.ID, Author: WorkflowAuthor, Body: "needs you", Question: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenQuestion(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open question: %v", err)
	}
}

// Upgrading closes the open questions of channels and their threads (task
// #566) and lets their sessions stop waiting; every message stays, and a
// question on a task outside Channels stays open.
func TestChannelQuestionsMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "UPDATE sessions SET needs_input = '' WHERE needs_input = 'asked a question on the task'")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES
			(1, 'ops', 'channel', 1, 0, 1, 0, 0), (3, 'Loose', '', 1, 2, 1, 0, 0)`,
		`INSERT INTO tasks (id, title, parent_id, lane_id, position, project_id, created_at, updated_at) VALUES (2, 'Fix it', 1, 1, 1, 1, 0, 0)`,
		`INSERT INTO sessions (id, task_id, title, status, mode, needs_input, created_at, updated_at) VALUES
			(7, 2, 'In thread', 'idle', 'plan', 'asked a question on the task', 0, 0),
			(8, 3, 'Loose', 'idle', 'plan', 'asked a question on the task', 0, 0)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, answered_at, created_at) VALUES
			(10, 2, 7, '', 'Which API?', 1, NULL, 100),
			(11, 1, NULL, 'Channels', 'Held.', 1, NULL, 200),
			(12, 3, 8, '', 'A or B?', 1, NULL, 300),
			(13, 2, NULL, '', 'my reply', 0, NULL, 400)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for id, answered := range map[int64]bool{10: true, 11: true, 12: false, 13: false} {
		m, err := s.TaskMessage(ctx, id)
		if err != nil || (m.AnsweredAt != nil) != answered {
			t.Fatalf("message %d = %+v, %v", id, m, err)
		}
	}
	for id, waits := range map[int64]bool{7: false, 8: true} {
		if sess, err := s.Session(ctx, id); err != nil || (sess.NeedsInput != "") != waits {
			t.Fatalf("session %d = %+v, %v", id, sess, err)
		}
	}
}

// The migration of task #586, after #566's, closes what is still open in
// channels and threads (a session's and the app's questions) and clears
// the sessions' "asked a question" waits, a turn end's too; every row is
// kept, a plain task's question stays open, other waits stay.
func TestChannelTurnWaitsMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "AND task_id IN (SELECT id FROM tasks WHERE kind = 'channel' OR parent_id IS NOT NULL);")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, lane_id, position, project_id, kind, created_at, updated_at) VALUES (5, 'ops', 1, 0, 1, 'channel', 0, 0)`,
		`INSERT INTO tasks (id, title, lane_id, position, project_id, parent_id, created_at, updated_at) VALUES (6, 'Fix it', 1, 0, 1, 5, 0, 0)`,
		`INSERT INTO tasks (id, title, lane_id, position, project_id, created_at, updated_at) VALUES (7, 'Loose', 1, 0, 1, 0, 0)`,
		`INSERT INTO sessions (id, task_id, title, status, mode, trigger, needs_input, created_at, updated_at) VALUES
			(1, 5, 'lead', 'idle', 'plan', 'lead', 'asked a question on the task', 0, 0),
			(2, 6, 'thread', 'idle', 'plan', 'manual', 'asked a question', 0, 0),
			(3, 6, 'step', 'idle', 'plan', 'workflow', 'asked a question on the task', 0, 0),
			(4, 7, 'loose', 'idle', 'plan', 'manual', 'asked a question on the task', 0, 0),
			(5, 6, 'denied', 'idle', 'plan', 'manual', 'needs permission for Bash', 0, 0)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, answered_at, created_at) VALUES
			(10, 5, 1, '', 'Which team first?', 1, NULL, 100),
			(11, 6, 2, '', 'Roll back?', 1, NULL, 200),
			(12, 6, NULL, 'Channels', 'Held (decision #1): too costly.', 1, NULL, 300),
			(13, 6, 3, '', 'Which API?', 1, NULL, 400),
			(14, 7, 4, '', 'A or B?', 1, NULL, 500),
			(15, 6, NULL, '', 'my reply', 0, NULL, 600)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	byID := map[int64]TaskMessage{}
	for _, task := range []int64{5, 6, 7} {
		xs, err := s.TaskMessages(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range xs {
			byID[x.ID] = x
		}
	}
	if len(byID) != 6 {
		t.Fatalf("messages = %+v", byID)
	}
	for _, id := range []int64{10, 11, 12, 13} {
		if m := byID[id]; m.AnsweredAt == nil || !m.Question {
			t.Fatalf("channel question %d = %+v", id, m)
		}
	}
	if byID[12].Body != "Held (decision #1): too costly." || byID[14].AnsweredAt != nil || byID[15].AnsweredAt != nil {
		t.Fatalf("messages = %+v", byID)
	}
	for id, want := range map[int64]string{1: "", 2: "", 3: "", 4: "asked a question on the task", 5: "needs permission for Bash"} {
		if sess, err := s.Session(ctx, id); err != nil || sess.NeedsInput != want {
			t.Fatalf("session %d needs %q, want %q (%v)", id, sess.NeedsInput, want, err)
		}
	}
}
