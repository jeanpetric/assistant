package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestReplyThreadTitle(t *testing.T) {
	long := strings.Repeat("word ", 30)
	for _, c := range []struct{ body, want string }{
		{"Plain message", "Plain message"},
		{"## **Bold** heading\nsecond line", "Bold heading"},
		{"\n\n> quoted `code` and [a link](https://x.y/z)", "quoted code and a link"},
		{"- item one\n- item two", "item one"},
		{"![shot](https://img/x.png)\nThe screenshot above", "The screenshot above"},
		{"![shot](https://img/x.png)", "Reply to message 42"},
		{"https://example.com/only-a-link", "Reply to message 42"},
		{"   ", "Reply to message 42"},
		{long, strings.TrimSpace(string([]rune(long)[:79])) + "…"},
		{strings.Repeat("č", 80), strings.Repeat("č", 80)},
	} {
		if got := ReplyThreadTitle(42, c.body); got != c.want {
			t.Errorf("ReplyThreadTitle(%q) = %q, want %q", c.body, got, c.want)
		}
		if n := len([]rune(ReplyThreadTitle(42, c.body))); n > MaxReplyThreadTitle {
			t.Errorf("title of %q has %d characters", c.body, n)
		}
	}
}

// A reply in thread to a channel's plain message: the first one makes the
// thread (a task of the channel, its project, building on it, titled by the
// message) with the message as its anchored root, and is its first reply;
// later ones find the thread.
func TestStartReplyThread(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	p, err := s.CreateProject(ctx, Project{Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateChannel(ctx, NewChannel{Name: "general", ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.CreateSession(ctx, Session{TaskID: c.ID, Status: StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	var heard []TaskMessage
	s.SetMessageHook(func(m TaskMessage) { heard = append(heard, m) })
	msg := say(t, s, c.ID, &sess.ID, "", "**Deploy** is done\nmore", false)

	got, err := s.StartReplyThread(ctx, msg.ID, TaskMessage{Body: "nice, what changed?"})
	if err != nil || got.Reply == nil || got.TaskID == 0 {
		t.Fatalf("first reply = %+v, %v", got, err)
	}
	th, err := s.Task(ctx, got.TaskID)
	if err != nil || th.Title != "Deploy is done" || th.Kind != "task" || th.ProjectID != p.ID || th.ParentID == nil || *th.ParentID != c.ID ||
		len(th.ContextFrom) != 1 || th.ContextFrom[0] != c.ID || th.Status != TaskBacklog {
		t.Fatalf("thread = %+v, %v", th, err)
	}
	if r := got.Reply; r.TaskID != th.ID || r.Body != "nice, what changed?" || r.SessionID != nil {
		t.Fatalf("reply = %+v", r)
	}
	if len(heard) != 2 || heard[1].ID != got.Reply.ID {
		t.Fatalf("hook heard %+v", heard)
	}
	root, _ := s.TaskMessage(ctx, msg.ID)
	if root.ThreadTaskID == nil || *root.ThreadTaskID != th.ID || !root.Anchored || root.TaskID != c.ID || root.Body != msg.Body {
		t.Fatalf("root = %+v", root)
	}
	msgs, _, err := s.ChannelMessages(ctx, c.ID, 0, 100)
	if err != nil || len(msgs) != 1 || msgs[0].Thread == nil || msgs[0].Thread.TaskID != th.ID || msgs[0].Thread.ReplyCount != 1 {
		t.Fatalf("channel = %+v, %v", msgs, err)
	}
	x, err := s.Thread(ctx, th.ID)
	if err != nil || x.Root == nil || x.Root.ID != msg.ID || len(x.Replies) != 1 || !x.Followed {
		t.Fatalf("thread view = %+v, %v", x, err)
	}
	// The root can't be edited while the thread hangs on it.
	if _, err := s.EditTaskMessage(ctx, msg.ID, &sess.ID, "x"); !isChannelErr(err) {
		t.Fatalf("edit an anchored root: %v", err)
	}

	// Again: the same thread, nothing made.
	again, err := s.StartReplyThread(ctx, msg.ID, TaskMessage{Body: "second"})
	if err != nil || again.TaskID != th.ID || again.Reply != nil {
		t.Fatalf("second reply = %+v, %v", again, err)
	}
	if n := countTasks(t, s); n != 2 {
		t.Fatalf("%d tasks", n)
	}

	// A session's reply is the session's.
	other := say(t, s, c.ID, nil, "", "", false)
	byAgent, err := s.StartReplyThread(ctx, other.ID, TaskMessage{SessionID: &sess.ID, Body: "on it"})
	if err != nil || byAgent.Reply == nil || byAgent.Reply.SessionID == nil || *byAgent.Reply.SessionID != sess.ID {
		t.Fatalf("session's reply = %+v, %v", byAgent, err)
	}
	if th2, _ := s.Task(ctx, byAgent.TaskID); th2.Title != fmt.Sprintf("Reply to message %d", other.ID) {
		t.Fatalf("empty message's thread = %+v", th2)
	}
}

func countTasks(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Two first replies at once make one thread.
func TestStartReplyThreadConcurrent(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "general")
	msg := say(t, s, c.ID, nil, "", "hello", false)
	var wg sync.WaitGroup
	ids := make([]int64, 8)
	errs := make([]error, 8)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.StartReplyThread(ctx, msg.ID, TaskMessage{Body: "hi"})
			ids[i], errs[i] = r.TaskID, err
		}()
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("replies: %v %v", ids, errs)
		}
	}
	if n := countTasks(t, s); n != 2 {
		t.Fatalf("%d tasks", n)
	}
}

func TestStartReplyThreadRefused(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "general")
	th := mustTask(t, s, Task{Title: "Work", ParentID: &c.ID})
	inThread := say(t, s, th.ID, nil, "", "a reply", false)
	loose := mustTask(t, s, Task{Title: "Loose"})
	inInbox := say(t, s, loose.ID, nil, "", "on a task in #inbox", false)
	if _, err := s.StartReplyThread(ctx, inThread.ID, TaskMessage{Body: "x"}); !isChannelErr(err) || !strings.Contains(err.Error(), "nest") {
		t.Fatalf("in a thread: %v", err)
	}
	if _, err := s.StartReplyThread(ctx, inInbox.ID, TaskMessage{Body: "x"}); !isChannelErr(err) {
		t.Fatalf("in #inbox: %v", err)
	}
	if _, err := s.StartReplyThread(ctx, 99999, TaskMessage{Body: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	msg := say(t, s, c.ID, nil, "", "closing soon", false)
	if _, err := s.SetTaskStatus(ctx, c.ID, TaskDone); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartReplyThread(ctx, msg.ID, TaskMessage{Body: "x"}); !isChannelErr(err) {
		t.Fatalf("closed channel: %v", err)
	}
	if n := countTasks(t, s); n != 3 {
		t.Fatalf("%d tasks after refusals", n)
	}
	if m, _ := s.TaskMessage(ctx, msg.ID); m.ThreadTaskID != nil || m.Anchored {
		t.Fatalf("refused message = %+v", m)
	}
}

// Moving or deleting a reply thread leaves the message it replied to in its
// channel, unlinked; a generated root goes as before.
func TestAnchoredRootOutlivesItsThread(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	a, b := mustChannel(t, s, "a"), mustChannel(t, s, "b")
	channel := func(id int64) []ChannelMessage {
		t.Helper()
		msgs, _, err := s.ChannelMessages(ctx, id, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	reply := func(body string) (TaskMessage, int64) {
		t.Helper()
		m := say(t, s, a.ID, nil, "", body, false)
		r, err := s.StartReplyThread(ctx, m.ID, TaskMessage{Body: "re"})
		if err != nil {
			t.Fatal(err)
		}
		return m, r.TaskID
	}
	unlinked := func(m TaskMessage) {
		t.Helper()
		got, err := s.TaskMessage(ctx, m.ID)
		if err != nil || got.TaskID != a.ID || got.ThreadTaskID != nil || got.Anchored || got.Body != m.Body {
			t.Fatalf("message %d = %+v, %v", m.ID, got, err)
		}
	}

	// To another channel: b gets a root of its own.
	m1, th1 := reply("one")
	if err := s.MoveToChannel(ctx, th1, &b.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	unlinked(m1)
	if got := channel(b.ID); len(got) != 1 || got[0].Body != fmt.Sprintf("#%d one", th1) || got[0].Anchored || got[0].Thread == nil {
		t.Fatalf("b = %+v", got)
	}
	if x, _ := s.Thread(ctx, th1); x.Root == nil || x.Root.TaskID != b.ID || len(x.Replies) != 1 {
		t.Fatalf("moved thread = %+v", x)
	}
	// To #inbox.
	m2, th2 := reply("two")
	if err := s.MoveToChannel(ctx, th2, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	unlinked(m2)
	if x, _ := s.Thread(ctx, th2); x.Root != nil {
		t.Fatalf("thread in #inbox has root %+v", x.Root)
	}
	// Through UpdateTask.
	m3, th3 := reply("three")
	t3, _ := s.Task(ctx, th3)
	t3.ParentID = nil
	if err := s.UpdateTask(ctx, t3); err != nil {
		t.Fatal(err)
	}
	unlinked(m3)
	// Deleted.
	m4, th4 := reply("four")
	if err := s.DeleteTask(ctx, th4); err != nil {
		t.Fatal(err)
	}
	unlinked(m4)
	if got := channel(a.ID); len(got) != 4 {
		t.Fatalf("a keeps its messages: %+v", got)
	}
	// A generated root still goes with its thread.
	gen := mustTask(t, s, Task{Title: "Generated", ParentID: &a.ID})
	if err := s.DeleteTask(ctx, gen.ID); err != nil {
		t.Fatal(err)
	}
	if got := channel(a.ID); len(got) != 4 {
		t.Fatalf("a after deleting a generated thread: %+v", got)
	}
	if err := s.DeleteTask(ctx, 99999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete unknown: %v", err)
	}
}

// The anchored flag travels with the message; on the other node the thread
// hangs on the same message.
func TestSyncReplyThread(t *testing.T) {
	ctx := context.Background()
	ns := nodes(t, 2)
	a, b := ns[0], ns[1]
	c := mustChannel(t, a, "feature")
	m := say(t, a, c.ID, nil, "", "look at this", false)
	exchange(t, a, b)
	r, err := a.StartReplyThread(ctx, m.ID, TaskMessage{Body: "looked"})
	if err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	same(t, a, b)
	got, err := b.TaskMessage(ctx, m.ID)
	if err != nil || !got.Anchored || got.ThreadTaskID == nil || *got.ThreadTaskID != r.TaskID {
		t.Fatalf("root on b = %+v, %v", got, err)
	}
	// Deleted on b: the message stays on a.
	if err := b.DeleteTask(ctx, r.TaskID); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	same(t, a, b)
	if got, err := a.TaskMessage(ctx, m.ID); err != nil || got.Anchored || got.ThreadTaskID != nil {
		t.Fatalf("root on a = %+v, %v", got, err)
	}
}

// Upgrading keeps every message, none anchored.
func TestAnchoredMigrationKeepsMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "ADD COLUMN anchored")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'general', 'channel', 1, 0, 1, 0, 0)`,
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at, parent_id) VALUES (6, 'Work', 'task', 1, 1, 1, 0, 0, 5)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at, thread_task_id) VALUES
			(10, 5, NULL, '', 'hello', 0, 0, NULL), (11, 5, NULL, '', '#6 Work', 0, 0, 6), (12, 6, NULL, 'Ana', 'reply', 0, 0, NULL)`,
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
	for id, body := range map[int64]string{10: "hello", 11: "#6 Work", 12: "reply"} {
		m, err := s.TaskMessage(ctx, id)
		if err != nil || m.Body != body || m.Anchored {
			t.Fatalf("message %d = %+v, %v", id, m, err)
		}
	}
	// The old root is a generated one: it goes with its thread.
	if err := s.DeleteTask(ctx, 6); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TaskMessage(ctx, 11); !errors.Is(err, ErrNotFound) {
		t.Fatalf("generated root after delete: %v", err)
	}
}

// Work taken up from the user's message in a channel (ReplyTo) is that
// message's thread, with no message of its own in the channel; a thread that
// is only talk so far becomes the task, one with work of its own is refused.
func TestCreateTaskOnMessage(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	ch := mustChannel(t, s, "ops")
	other := mustChannel(t, s, "other")
	proj, err := s.CreateProject(ctx, Project{Name: "Elsewhere"})
	if err != nil {
		t.Fatal(err)
	}
	src := mustTask(t, s, Task{Title: "Research"})
	sess, err := s.CreateSession(ctx, Session{TaskID: ch.ID, Status: StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	onChannel := func(want int) {
		t.Helper()
		if msgs, err := s.TaskMessages(ctx, ch.ID); err != nil || len(msgs) != want {
			t.Fatalf("channel = %+v, %v; want %d messages", msgs, err, want)
		}
	}
	work := func(msg int64) Task {
		return Task{Title: "Fix it", Description: "d", Kind: "coding", ProjectID: proj.ID, ParentID: &ch.ID, ContextFrom: []int64{ch.ID, src.ID}, RootBy: &sess.ID, ReplyTo: msg}
	}
	check := func(got Task, msg int64) {
		t.Helper()
		root, err := s.ThreadRoot(ctx, got.ID)
		if err != nil || root.ID != msg || !root.Anchored || got.Title != "Fix it" || got.Description != "d" || got.Kind != "coding" || got.ProjectID != proj.ID ||
			got.ParentID == nil || *got.ParentID != ch.ID || !slices.Equal(got.ContextFrom, []int64{ch.ID, src.ID}) {
			t.Fatalf("task = %+v, root %+v, %v", got, root, err)
		}
	}

	// A message without a thread.
	msg := say(t, s, ch.ID, nil, "", "please fix it", false)
	first := mustTask(t, s, work(msg.ID))
	check(first, msg.ID)
	onChannel(1)
	// A second piece of work from it is refused, naming the thread; without
	// ReplyTo it gets a thread of its own.
	if _, err := s.CreateTask(ctx, work(msg.ID)); !isChannelErr(err) || !strings.Contains(err.Error(), fmt.Sprintf("#%d", first.ID)) {
		t.Fatalf("second work: %v", err)
	}
	second := work(0)
	mustTask(t, s, second)
	onChannel(2)

	// Talked about first: the same thread becomes the task, its replies stay.
	msg = say(t, s, ch.ID, nil, "", "and this", false)
	talk, err := s.StartReplyThread(ctx, msg.ID, TaskMessage{SessionID: &sess.ID, Body: "Which one?"})
	if err != nil {
		t.Fatal(err)
	}
	got := mustTask(t, s, work(msg.ID))
	if got.ID != talk.TaskID {
		t.Fatalf("task %d, thread %d", got.ID, talk.TaskID)
	}
	check(got, msg.ID)
	if replies, _ := s.TaskMessages(ctx, got.ID); len(replies) != 1 || replies[0].Body != "Which one?" {
		t.Fatalf("replies = %+v", replies)
	}
	onChannel(3)

	// With a go, work has started there.
	msg = say(t, s, ch.ID, nil, "", "one more", false)
	if talk, err = s.StartReplyThread(ctx, msg.ID, TaskMessage{SessionID: &sess.ID, Body: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGo(ctx, Go{TaskID: talk.TaskID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(ctx, work(msg.ID)); !isChannelErr(err) {
		t.Fatalf("a thread with a go: %v", err)
	}

	byAgent := say(t, s, ch.ID, &sess.ID, "", "news", false)
	slack := say(t, s, ch.ID, nil, "Ana", "from Slack", false)
	elsewhere := say(t, s, other.ID, nil, "", "hi", false)
	reply := say(t, s, first.ID, nil, "", "a reply", false)
	for _, id := range []int64{byAgent.ID, slack.ID, elsewhere.ID, reply.ID, 99999} {
		if _, err := s.CreateTask(ctx, work(id)); !isChannelErr(err) {
			t.Fatalf("message %d: %v", id, err)
		}
	}
	// The channel may be left out.
	x := work(elsewhere.ID)
	x.ParentID = nil
	if got := mustTask(t, s, x); got.ParentID == nil || *got.ParentID != other.ID {
		t.Fatalf("task = %+v", got)
	}
}
