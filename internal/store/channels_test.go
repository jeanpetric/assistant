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
	"time"
)

func ptr(id int64) *int64 { return &id }

func mustTask(t *testing.T, s *Store, x Task) Task {
	t.Helper()
	got, err := s.CreateTask(context.Background(), x)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustChannel(t *testing.T, s *Store, name string) Task {
	t.Helper()
	got, err := s.CreateChannel(context.Background(), NewChannel{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func say(t *testing.T, s *Store, taskID int64, session *int64, author, body string, question bool) TaskMessage {
	t.Helper()
	x, err := s.AddTaskMessage(context.Background(), TaskMessage{TaskID: taskID, SessionID: session, Author: author, Body: body, Question: question})
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func isChannelErr(err error) bool { return errors.As(err, new(ChannelError)) }

// Upgrading keeps every task, message and kind, adds channel, and starts
// every task read up to its latest message: nothing is new.
func TestChannelsMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE channel_reads")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO task_kinds (name, position) VALUES ('bug', 9)`,
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'Ship it', 'coding', 1, 0, 1, 0, 0), (6, 'Quiet', 'bug', 1, 1, 1, 0, 0)`,
		`INSERT INTO sessions (id, task_id, title, status, mode, created_at, updated_at) VALUES (7, 5, 'Guard', 'idle', 'plan', 0, 0)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at) VALUES
			(10, 5, 7, '', 'done @jean', 1, 0), (12, 5, NULL, '', 'ok', 0, 0), (11, 5, NULL, 'Ana', 'hi', 0, 0)`,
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
	for id, want := range map[int64]string{5: "coding", 6: "bug"} {
		if x, err := s.Task(ctx, id); err != nil || x.Kind != want || x.ParentID != nil {
			t.Fatalf("task %d = %+v, %v", id, x, err)
		}
	}
	msgs, err := s.TaskMessages(ctx, 5)
	if err != nil || len(msgs) != 3 || msgs[0].ThreadTaskID != nil {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	kinds, _ := s.Kinds(ctx)
	if !slices.Equal(kinds, []string{"task", "coding", "research", "discussion", "reminder", "bug", "channel"}) {
		t.Fatalf("kinds = %v", kinds)
	}
	for id, want := range map[int64]int64{5: 12, 6: 0} {
		if r, err := s.ReadState(ctx, id); err != nil || r.LastReadID != want || r.ReadAt == nil || r.Notify != NotifyDefault || r.Followed {
			t.Fatalf("read state of %d = %+v, %v", id, r, err)
		}
	}
	_, inbox, err := s.Channels(ctx, false)
	if err != nil || inbox != (Counts{}) {
		t.Fatalf("inbox = %+v, %v", inbox, err)
	}
	if th, err := s.FollowedThreads(ctx); err != nil || len(th) != 0 {
		t.Fatalf("threads = %+v, %v", th, err)
	}
	// A new message after the upgrade is new.
	say(t, s, 6, nil, "Ana", "news", false)
	if _, inbox, _ = s.Channels(ctx, false); inbox != (Counts{Unread: 1}) {
		t.Fatalf("inbox after a message = %+v", inbox)
	}
}

func TestChannelNames(t *testing.T) {
	for in, want := range map[string]string{
		"Budget Forecast": "budget-forecast", "  ideas_2027 ": "ideas-2027", "a  _ b": "a-b", "x": "x",
		strings.Repeat("a", 80): strings.Repeat("a", 80),
	} {
		if got, err := NormalizeChannelName(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "  ", "čokolada", "-a", "a-", "a--b", "a/b", "#a", strings.Repeat("a", 81)} {
		if got, err := NormalizeChannelName(in); !isChannelErr(err) {
			t.Errorf("%q = %q, %v; want an error", in, got, err)
		}
	}

	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "Budget Forecast")
	if c.Title != "budget-forecast" || c.Kind != KindChannel || c.ProjectID != 1 {
		t.Fatalf("channel = %+v", c)
	}
	if _, err := s.CreateChannel(ctx, NewChannel{Name: "budget_forecast"}); !errors.Is(err, ErrChannelNameTaken) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.CreateTask(ctx, Task{Title: "budget-forecast", Kind: KindChannel}); !errors.Is(err, ErrChannelNameTaken) {
		t.Fatalf("duplicate via CreateTask: %v", err)
	}
	if _, err := s.CreateChannel(ctx, NewChannel{Name: "čokolada"}); !isChannelErr(err) {
		t.Fatalf("bad name: %v", err)
	}
	// Any other task may have the name.
	other := mustTask(t, s, Task{Title: "budget-forecast"})
	// Becoming a channel normalizes the title and checks the name.
	other.Kind = KindChannel
	if err := s.UpdateTask(ctx, other); !errors.Is(err, ErrChannelNameTaken) {
		t.Fatalf("kind → channel with a taken name: %v", err)
	}
	other.Title = "Other Name"
	if err := s.UpdateTask(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(ctx, other.ID); got.Title != "other-name" {
		t.Fatalf("renamed = %q", got.Title)
	}

	// A done or archived channel frees its name; it can't reopen while taken.
	if _, err := s.SetTaskStatus(ctx, c.ID, TaskDone); err != nil {
		t.Fatal(err)
	}
	again := mustChannel(t, s, "budget-forecast")
	if _, err := s.SetTaskStatus(ctx, c.ID, TaskBacklog); !errors.Is(err, ErrChannelNameTaken) {
		t.Fatalf("reopen: %v", err)
	}
	if got, _ := s.Task(ctx, c.ID); got.Status != TaskDone {
		t.Fatalf("reopen changed the status: %+v", got)
	}
	if err := s.ArchiveTask(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	third := mustChannel(t, s, "budget-forecast")
	if err := s.UnarchiveTask(ctx, again.ID); !errors.Is(err, ErrChannelNameTaken) {
		t.Fatalf("unarchive: %v", err)
	}
	if got, _ := s.Task(ctx, again.ID); got.ArchivedAt == nil {
		t.Fatal("unarchive changed the task")
	}
	if err := s.DeleteTask(ctx, third.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UnarchiveTask(ctx, again.ID); err != nil {
		t.Fatalf("unarchive with the name free: %v", err)
	}
}

func TestThreadParentRules(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "feature")
	plain := mustTask(t, s, Task{Title: "plain"})

	for name, x := range map[string]Task{
		"no such task":    {Title: "a", ParentID: ptr(999)},
		"not a channel":   {Title: "a", ParentID: &plain.ID},
		"channel in one":  {Title: "sub", Kind: KindChannel, ParentID: &c.ID},
		"channel as root": {Title: "b", Kind: KindChannel, ParentID: ptr(999)},
	} {
		if _, err := s.CreateTask(ctx, x); !isChannelErr(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A thread can be in another project.
	p, err := s.CreateProject(ctx, Project{Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	th := mustTask(t, s, Task{Title: "Do it", Kind: "coding", ProjectID: p.ID, ParentID: &c.ID})
	if th.ParentID == nil || *th.ParentID != c.ID {
		t.Fatalf("thread = %+v", th)
	}
	// Its channel can't become another kind, nor the thread a channel.
	c.Kind = "task"
	if err := s.UpdateTask(ctx, c); !isChannelErr(err) {
		t.Fatalf("channel with threads → task: %v", err)
	}
	th.Kind = KindChannel
	if err := s.UpdateTask(ctx, th); !isChannelErr(err) {
		t.Fatalf("thread → channel: %v", err)
	}
	th.Kind = "coding"
	// A closed channel takes no new threads; those it has stay.
	if _, err := s.SetTaskStatus(ctx, c.ID, TaskDone); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(ctx, Task{Title: "late", ParentID: &c.ID}); !isChannelErr(err) {
		t.Fatalf("thread in a done channel: %v", err)
	}
	th.Title = "Do it now"
	if err := s.UpdateTask(ctx, th); err != nil {
		t.Fatalf("editing a thread of a done channel: %v", err)
	}
	if got, _ := s.Task(ctx, th.ID); got.ParentID == nil || *got.ParentID != c.ID {
		t.Fatalf("thread lost its channel: %+v", got)
	}
	if _, err := s.SetTaskStatus(ctx, c.ID, TaskBacklog); err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveTask(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MoveToChannel(ctx, plain.ID, &c.ID, nil, nil); !isChannelErr(err) {
		t.Fatalf("move to an archived channel: %v", err)
	}
	if err := s.MoveToChannel(ctx, c.ID, nil, &NewChannel{Name: "x"}, nil); !isChannelErr(err) {
		t.Fatalf("moving a channel: %v", err)
	}
	if err := s.MoveToChannel(ctx, 999, nil, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("moving no task: %v", err)
	}
}

// A thread's root message is made in its channel when it gets one, moves
// with it, and goes when it is back in #inbox; deleting a channel puts its
// threads back in #inbox.
func TestThreadRootMessage(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	a, b := mustChannel(t, s, "a"), mustChannel(t, s, "b")
	sess, err := s.CreateSession(ctx, Session{TaskID: a.ID, Status: StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	th := mustTask(t, s, Task{Title: "Fix it", ParentID: &a.ID, RootBy: &sess.ID})
	roots := func(channel int64) []ChannelMessage {
		t.Helper()
		msgs, _, err := s.ChannelMessages(ctx, channel, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		return msgs
	}
	got := roots(a.ID)
	if len(got) != 1 || got[0].Body != fmt.Sprintf("#%d Fix it", th.ID) || got[0].SessionID == nil || *got[0].SessionID != sess.ID ||
		got[0].Thread == nil || got[0].Thread.TaskID != th.ID || got[0].Thread.ReplyCount != 0 {
		t.Fatalf("a = %+v", got)
	}
	root := got[0].ID
	// Moved by the user: the same message, now in b.
	if err := s.MoveToChannel(ctx, th.ID, &b.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := roots(a.ID); len(got) != 0 {
		t.Fatalf("a after the move = %+v", got)
	}
	if got := roots(b.ID); len(got) != 1 || got[0].ID != root || got[0].Thread.TaskID != th.ID {
		t.Fatalf("b = %+v", got)
	}
	x, err := s.Thread(ctx, th.ID)
	if err != nil || x.Root == nil || x.Root.ID != root || x.Task.ParentID == nil || *x.Task.ParentID != b.ID {
		t.Fatalf("thread = %+v, %v", x, err)
	}
	// Into a new channel, in the task's project.
	if err := s.MoveToChannel(ctx, th.ID, nil, &NewChannel{Name: "New One", Topic: "t"}, nil); err != nil {
		t.Fatal(err)
	}
	moved, _ := s.Task(ctx, th.ID)
	c, _ := s.Task(ctx, *moved.ParentID)
	if c.Title != "new-one" || c.Kind != KindChannel || c.Description != "t" || c.ProjectID != th.ProjectID {
		t.Fatalf("new channel = %+v", c)
	}
	if got := roots(c.ID); len(got) != 1 || got[0].ID != root {
		t.Fatalf("new channel's messages = %+v", got)
	}
	if err := s.MoveToChannel(ctx, th.ID, nil, &NewChannel{Name: "a"}, nil); !errors.Is(err, ErrChannelNameTaken) {
		t.Fatalf("new channel with a taken name: %v", err)
	}
	// Back to #inbox: the message goes.
	if err := s.MoveToChannel(ctx, th.ID, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := roots(c.ID); len(got) != 0 {
		t.Fatalf("after #inbox = %+v", got)
	}
	inbox, err := s.InboxMessages(ctx, 100)
	if err != nil || len(inbox) != 1 || *inbox[0].ThreadTaskID != th.ID || inbox[0].Thread == nil || inbox[0].Body != fmt.Sprintf("#%d Fix it", th.ID) {
		t.Fatalf("inbox = %+v, %v", inbox, err)
	}
	// Through UpdateTask too.
	th, _ = s.Task(ctx, th.ID)
	th.ParentID = &a.ID
	if err := s.UpdateTask(ctx, th); err != nil {
		t.Fatal(err)
	}
	if got := roots(a.ID); len(got) != 1 || got[0].SessionID != nil {
		t.Fatalf("a after UpdateTask = %+v", got)
	}
	// Deleting the channel: the thread is back in #inbox.
	if err := s.DeleteTask(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(ctx, th.ID); got.ParentID != nil {
		t.Fatalf("thread of a deleted channel = %+v", got)
	}
	if x, _ := s.Thread(ctx, th.ID); x.Root != nil {
		t.Fatalf("root after delete = %+v", x.Root)
	}
	// Deleting a thread deletes its root message.
	th2 := mustTask(t, s, Task{Title: "Two", ParentID: &b.ID})
	if err := s.DeleteTask(ctx, th2.ID); err != nil {
		t.Fatal(err)
	}
	if got := roots(b.ID); len(got) != 0 {
		t.Fatalf("b after deleting its thread = %+v", got)
	}
	if _, _, err := s.ChannelMessages(ctx, th.ID, 0, 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("messages of a task that is no channel: %v", err)
	}
}

func TestReadState(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	x := mustTask(t, s, Task{Title: "x"})
	r, err := s.ReadState(ctx, x.ID)
	if err != nil || r != (ReadState{TaskID: x.ID, Notify: NotifyDefault}) {
		t.Fatalf("no row = %+v, %v", r, err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM channel_reads WHERE task_id = ?`, x.ID).Scan(&n)
	if n != 0 {
		t.Fatal("reading made a row")
	}
	m1 := say(t, s, x.ID, nil, "Ana", "one", false)
	m2 := say(t, s, x.ID, nil, "Ana", "two", false)
	if r, err = s.MarkRead(ctx, x.ID, &m2.ID); err != nil || r.LastReadID != m2.ID || r.ReadAt == nil {
		t.Fatalf("mark read = %+v, %v", r, err)
	}
	if r, _ = s.MarkRead(ctx, x.ID, &m1.ID); r.LastReadID != m2.ID {
		t.Fatalf("went back to %d", r.LastReadID)
	}
	m3 := say(t, s, x.ID, nil, "Ana", "three", false)
	if r, _ = s.MarkRead(ctx, x.ID, nil); r.LastReadID != m3.ID {
		t.Fatalf("latest = %d, want %d", r.LastReadID, m3.ID)
	}
	if r, err = s.SetNotify(ctx, x.ID, NotifyMuted); err != nil || r.Notify != NotifyMuted || r.LastReadID != m3.ID {
		t.Fatalf("notify = %+v, %v", r, err)
	}
	if _, err := s.SetNotify(ctx, x.ID, "loud"); !isChannelErr(err) {
		t.Fatalf("bad notify: %v", err)
	}
	if r, err = s.SetFollowed(ctx, x.ID, true); err != nil || !r.Followed || r.Notify != NotifyMuted {
		t.Fatalf("follow = %+v, %v", r, err)
	}
	for _, err := range []error{
		func() error { _, err := s.MarkRead(ctx, 999, nil); return err }(),
		func() error { _, err := s.SetNotify(ctx, 999, NotifyAll); return err }(),
		func() error { _, err := s.SetFollowed(ctx, 999, true); return err }(),
		func() error { _, err := s.ReadState(ctx, 999); return err }(),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("no task: %v", err)
		}
	}
	// A fresh task: its row comes with the first follow.
	y := mustTask(t, s, Task{Title: "y"})
	if r, _ := s.SetFollowed(ctx, y.ID, true); r.LastReadID != 0 || r.Notify != NotifyDefault {
		t.Fatalf("lazy row = %+v", r)
	}
}

// The user's message follows a thread (not a channel) and is never new; no
// one else's follows.
func TestAutoFollow(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "c")
	th := mustTask(t, s, Task{Title: "th", ParentID: &c.ID})
	sess, _ := s.CreateSession(ctx, Session{TaskID: th.ID, Status: StatusIdle, Mode: "plan"})
	say(t, s, th.ID, &sess.ID, "", "agent", false)
	say(t, s, th.ID, nil, "Ana", "slack", false)
	say(t, s, th.ID, nil, WorkflowAuthor, "workflow", false)
	if r, _ := s.ReadState(ctx, th.ID); r.Followed {
		t.Fatal("followed by someone else's message")
	}
	say(t, s, th.ID, nil, "", "mine", false)
	if r, _ := s.ReadState(ctx, th.ID); !r.Followed {
		t.Fatal("not followed after the user wrote")
	}
	say(t, s, c.ID, nil, "", "in the channel", false)
	if r, _ := s.ReadState(ctx, c.ID); r.Followed {
		t.Fatal("a channel followed")
	}
	// The user's own messages are never new.
	u, _ := s.loadUnread(ctx)
	if got := u.threadCounts(th.ID, NotifyDefault); got != (Counts{Unread: 3, Hard: 3}) {
		t.Fatalf("thread counts = %+v", got)
	}
	if got := u.channelCounts(c.ID); got != (Counts{}) {
		t.Fatalf("channel counts = %+v", got)
	}
}

// Every notify level of a channel and of a thread.
func TestUnreadLevels(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "c")
	th := mustTask(t, s, Task{Title: "th", ParentID: &c.ID})
	s.MarkRead(ctx, c.ID, nil) // the thread's root message
	fill := func(id int64) {
		say(t, s, id, nil, "Ana", "plain", false)
		say(t, s, id, nil, "Ana", "hey @Jean, look", false)
		say(t, s, id, nil, "Ana", "mail jean@x.com, @jeanne", false)
		say(t, s, id, nil, "Ana", "which one?", true)
	}
	fill(c.ID)
	fill(th.ID)
	counts := func() (Counts, Counts) {
		t.Helper()
		u, err := s.loadUnread(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return u.channelCounts(c.ID), u.threadCounts(th.ID, u.read(c.ID).Notify)
	}
	for _, tc := range []struct {
		notify string
		want   Counts
	}{
		{NotifyDefault, Counts{Unread: 4, Hard: 2}},
		{NotifyAll, Counts{Unread: 4, Hard: 4}},
		{NotifyMentions, Counts{Unread: 2, Hard: 2}},
		{NotifyMuted, Counts{Unread: 2, Hard: 2}},
	} {
		s.SetNotify(ctx, c.ID, tc.notify)
		if got, _ := counts(); got != tc.want {
			t.Errorf("channel %s = %+v, want %+v", tc.notify, got, tc.want)
		}
	}

	// A thread, followed or not, in a channel muted or not.
	for _, tc := range []struct {
		notify, channel string
		followed        bool
		want            Counts
	}{
		{NotifyDefault, NotifyDefault, false, Counts{Unread: 4, Hard: 2}},
		{NotifyDefault, NotifyDefault, true, Counts{Unread: 4, Hard: 4}},
		{NotifyDefault, NotifyMuted, true, Counts{Unread: 4, Hard: 2}},
		{NotifyAll, NotifyDefault, false, Counts{Unread: 4, Hard: 4}},
		{NotifyMentions, NotifyDefault, false, Counts{Unread: 2, Hard: 2}},
		{NotifyMentions, NotifyDefault, true, Counts{Unread: 4, Hard: 4}},
		{NotifyMentions, NotifyMuted, true, Counts{Unread: 2, Hard: 2}},
		{NotifyMuted, NotifyDefault, true, Counts{Unread: 2, Hard: 2}}, // the question and @jean
	} {
		s.SetNotify(ctx, th.ID, tc.notify)
		s.SetNotify(ctx, c.ID, tc.channel)
		s.SetFollowed(ctx, th.ID, tc.followed)
		if _, got := counts(); got != tc.want {
			t.Errorf("thread %s, channel %s, followed %v = %+v, want %+v", tc.notify, tc.channel, tc.followed, got, tc.want)
		}
	}

	// Channels counts only the channel's own messages; read, nothing is new.
	s.SetNotify(ctx, c.ID, NotifyDefault)
	chans, _, err := s.Channels(ctx, false)
	if err != nil || len(chans) != 1 || chans[0].Counts != (Counts{Unread: 4, Hard: 2}) || chans[0].Notify != NotifyDefault {
		t.Fatalf("channels = %+v, %v", chans, err)
	}
	s.MarkRead(ctx, c.ID, nil)
	if chans, _, _ = s.Channels(ctx, false); chans[0].Counts != (Counts{}) {
		t.Fatalf("after read = %+v", chans[0])
	}
}

func TestChannelsAndInbox(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	b := mustChannel(t, s, "beta")
	a := mustChannel(t, s, "alpha")
	done := mustChannel(t, s, "gone")
	s.SetTaskStatus(ctx, done.ID, TaskDone)
	th := mustTask(t, s, Task{Title: "th", ParentID: &b.ID})
	in1 := mustTask(t, s, Task{Title: "in1"})
	in2 := mustTask(t, s, Task{Title: "in2"})
	arch := mustTask(t, s, Task{Title: "archived"})
	s.ArchiveTask(ctx, arch.ID)
	say(t, s, in1.ID, nil, "Ana", "q?", true)
	say(t, s, in2.ID, nil, "Ana", "hi", false)
	say(t, s, arch.ID, nil, "Ana", "hi", false)
	say(t, s, th.ID, nil, "Ana", "reply", false)
	say(t, s, b.ID, nil, "Ana", "top", false)

	chans, inbox, err := s.Channels(ctx, false)
	if err != nil || len(chans) != 2 || chans[0].ID != a.ID || chans[1].ID != b.ID {
		t.Fatalf("channels = %+v, %v", chans, err)
	}
	// beta: its own message is new (not the user's root message); the reply counts in the thread.
	if chans[1].Counts != (Counts{Unread: 1}) || !chans[1].LastActivityAt.After(chans[0].LastActivityAt.Add(-1)) {
		t.Fatalf("beta = %+v", chans[1])
	}
	if inbox != (Counts{Unread: 2, Hard: 1}) {
		t.Fatalf("inbox = %+v", inbox)
	}
	if all, _, _ := s.Channels(ctx, true); len(all) != 3 {
		t.Fatalf("all = %+v", all)
	}
	msgs, err := s.InboxMessages(ctx, 100)
	if err != nil || len(msgs) != 2 || *msgs[0].ThreadTaskID != in1.ID || *msgs[1].ThreadTaskID != in2.ID ||
		msgs[0].Thread.Counts != (Counts{Unread: 1, Hard: 1}) || msgs[0].Thread.ReplyCount != 1 {
		t.Fatalf("inbox messages = %+v, %v", msgs, err)
	}
	if msgs, _ := s.InboxMessages(ctx, 1); len(msgs) != 1 || *msgs[0].ThreadTaskID != in2.ID {
		t.Fatalf("latest inbox message = %+v", msgs)
	}
	if err := s.MarkInboxRead(ctx); err != nil {
		t.Fatal(err)
	}
	if chans, inbox, _ = s.Channels(ctx, false); inbox != (Counts{}) || chans[1].Unread != 1 {
		t.Fatalf("after inbox read: inbox %+v, beta %+v", inbox, chans[1])
	}
	if err := s.MarkAllRead(ctx); err != nil {
		t.Fatal(err)
	}
	u, _ := s.loadUnread(ctx)
	if len(u.msgs) != 0 {
		t.Fatalf("after all read: %+v", u.msgs)
	}

	// Paging a channel's messages.
	var ids []int64
	for i := range 5 {
		ids = append(ids, say(t, s, a.ID, nil, "Ana", fmt.Sprint(i), false).ID)
	}
	page, r, err := s.ChannelMessages(ctx, a.ID, ids[4], 2)
	if err != nil || len(page) != 2 || page[0].ID != ids[2] || page[1].ID != ids[3] || r.LastReadID != 0 {
		t.Fatalf("page = %+v, %+v, %v", page, r, err)
	}
}

func TestFollowedThreads(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "c")
	quiet := mustTask(t, s, Task{Title: "quiet", ParentID: &c.ID})
	busy := mustTask(t, s, Task{Title: "busy", ParentID: &c.ID})
	asked := mustTask(t, s, Task{Title: "asked"})
	notFollowed := mustTask(t, s, Task{Title: "nf", ParentID: &c.ID})
	for _, x := range []Task{quiet, busy, asked} {
		say(t, s, x.ID, nil, "", "mine", false)
	}
	q := say(t, s, asked.ID, nil, "Ana", "which?", true)
	say(t, s, busy.ID, nil, "Ana", "done", false)
	say(t, s, notFollowed.ID, nil, "Ana", "x", false)
	got, err := s.FollowedThreads(ctx)
	// The latest first; both replies may fall in one millisecond, then the higher id is first.
	if err == nil && len(got) == 2 && got[0].TaskID == asked.ID && got[0].LastReplyAt.Equal(*got[1].LastReplyAt) {
		got[0], got[1] = got[1], got[0]
	}
	if err != nil || len(got) != 2 || got[0].TaskID != busy.ID || got[1].TaskID != asked.ID {
		t.Fatalf("threads = %+v, %v", got, err)
	}
	if got[0].Channel != "c" || got[0].Counts != (Counts{Unread: 1, Hard: 1}) || got[1].Channel != "inbox" || !got[1].OpenQuestion {
		t.Fatalf("threads = %+v", got)
	}
	// Read, an open question keeps a thread listed.
	s.MarkAllRead(ctx)
	if got, _ = s.FollowedThreads(ctx); len(got) != 1 || got[0].TaskID != asked.ID || got[0].Counts != (Counts{}) {
		t.Fatalf("after read = %+v", got)
	}
	s.SetQuestionAnswered(ctx, q.ID, true)
	if got, _ = s.FollowedThreads(ctx); len(got) != 0 {
		t.Fatalf("after answer = %+v", got)
	}
	// A thread not followed is listed while a new reply notifies (@jean,
	// a question), so every notifying reply is in Threads; archived ones not.
	say(t, s, notFollowed.ID, nil, "Ana", "plain", false)
	if got, _ = s.FollowedThreads(ctx); len(got) != 0 {
		t.Fatalf("plain reply in a thread not followed = %+v", got)
	}
	say(t, s, notFollowed.ID, nil, "Ana", "@jean look", false)
	if got, _ = s.FollowedThreads(ctx); len(got) != 1 || got[0].TaskID != notFollowed.ID || got[0].Counts != (Counts{Unread: 2, Hard: 1}) {
		t.Fatalf("mention in a thread not followed = %+v", got)
	}
	if err := s.ArchiveTask(ctx, notFollowed.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.FollowedThreads(ctx); len(got) != 0 {
		t.Fatalf("archived = %+v", got)
	}
}

// Only a message's author edits it: the user theirs, a session its own; not
// Slack messages nor the message starting a thread.
func TestEditTaskMessage(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "c")
	th := mustTask(t, s, Task{Title: "th", ParentID: &c.ID})
	sess, err := s.CreateSession(ctx, Session{TaskID: th.ID, Status: StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	mine := say(t, s, th.ID, nil, "", "mine", false)
	agent := say(t, s, th.ID, &sess.ID, "", "agent", false)
	slack := say(t, s, th.ID, nil, "Ana", "slack", false)
	msgs, _, err := s.ChannelMessages(ctx, c.ID, 0, 10)
	if err != nil || len(msgs) != 1 || msgs[0].ThreadTaskID == nil {
		t.Fatalf("root = %+v, %v", msgs, err)
	}
	other := sess.ID + 1000
	for _, x := range []struct {
		id   int64
		by   *int64
		body string
		want string // "" ok, else the error's text start
	}{
		{mine.ID, nil, "  mine, edited ", ""},
		{mine.ID, &sess.ID, "x", ErrNotYourMessage.Error()},
		{agent.ID, nil, "x", ErrNotYourMessage.Error()},
		{agent.ID, &other, "x", ErrNotYourMessage.Error()},
		{agent.ID, &sess.ID, "agent, edited", ""},
		{slack.ID, nil, "x", ErrNotYourMessage.Error()},
		{msgs[0].ID, nil, "x", "the message starting a thread"},
		{mine.ID, nil, "  ", "body is required"},
		{99999, nil, "x", ErrNotFound.Error()},
	} {
		got, err := s.EditTaskMessage(ctx, x.id, x.by, x.body)
		switch {
		case x.want == "" && (err != nil || got.Body != strings.TrimSpace(x.body)):
			t.Errorf("edit %d by %v = %+v, %v", x.id, x.by, got, err)
		case x.want != "" && (err == nil || !strings.HasPrefix(err.Error(), x.want)):
			t.Errorf("edit %d by %v: err %v, want %q", x.id, x.by, err, x.want)
		}
	}
}

// Channels, threads, their root messages and read state are on every node
// after a sync; two nodes' open channels of one name end up with two names.
func TestSyncChannels(t *testing.T) {
	ctx := context.Background()
	ns := nodes(t, 2)
	a, b := ns[0], ns[1]
	c := mustChannel(t, a, "feature")
	th := mustTask(t, a, Task{Title: "Do it", ParentID: &c.ID})
	say(t, a, th.ID, nil, "", "mine", false)
	if _, err := a.SetNotify(ctx, c.ID, NotifyMentions); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	same(t, a, b)
	got, ok := task(t, b, th.ID)
	if !ok || got.ParentID == nil || *got.ParentID != c.ID {
		t.Fatalf("thread on b = %+v", got)
	}
	x, err := b.Thread(ctx, th.ID)
	if err != nil || x.Root == nil || *x.Root.ThreadTaskID != th.ID || !x.Followed {
		t.Fatalf("thread on b = %+v, %v", x, err)
	}
	if r, _ := b.ReadState(ctx, c.ID); r.Notify != NotifyMentions {
		t.Fatalf("notify on b = %+v", r)
	}
	// Read on b is read on a.
	m := say(t, a, th.ID, nil, "Ana", "news", false)
	exchange(t, a, b)
	if _, err := b.MarkRead(ctx, th.ID, nil); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	if r, _ := a.ReadState(ctx, th.ID); r.LastReadID != m.ID {
		t.Fatalf("read on a = %+v", r)
	}

	// Both nodes make #dup while apart.
	tick()
	da := mustChannel(t, a, "dup")
	tick()
	db := mustChannel(t, b, "dup")
	exchange(t, a, b)
	same(t, a, b)
	x1, _ := task(t, a, da.ID)
	x2, _ := task(t, a, db.ID)
	names := []string{x1.Title, x2.Title}
	slices.Sort(names)
	if !slices.Equal(names, []string{"dup", "dup-2"}) {
		t.Fatalf("names = %v", names)
	}
	// Deleting the channel on b puts the thread back in #inbox on a.
	if err := b.DeleteTask(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	same(t, a, b)
	if got, _ := task(t, a, th.ID); got.ParentID != nil {
		t.Fatalf("thread on a after b deleted its channel = %+v", got)
	}
}

// Archiving a channel takes its threads with it; unarchiving brings back
// those, not a thread archived before, and a thread of an archived channel
// can't be unarchived alone. Messages stay.
func TestArchiveChannel(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "feature")
	open1 := mustTask(t, s, Task{Title: "open", ParentID: ptr(c.ID)})
	done := mustTask(t, s, Task{Title: "done", ParentID: ptr(c.ID)})
	if _, err := s.SetTaskStatus(ctx, done.ID, TaskDone); err != nil {
		t.Fatal(err)
	}
	early := mustTask(t, s, Task{Title: "archived before", ParentID: ptr(c.ID)})
	if err := s.ArchiveTask(ctx, early.ID); err != nil {
		t.Fatal(err)
	}
	other := mustTask(t, s, Task{Title: "elsewhere"})
	say(t, s, c.ID, nil, "", "hello", false)

	if _, ok, err := s.ArchivedChannel(ctx, open1.ID); err != nil || ok {
		t.Fatalf("open channel: %v %v", ok, err)
	}
	s.SetClock(func() time.Time { return time.Now().Add(time.Hour) })
	if err := s.ArchiveTask(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{c.ID, open1.ID, done.ID, early.ID} {
		if got, _ := s.Task(ctx, id); got.ArchivedAt == nil {
			t.Fatalf("task %d not archived", id)
		}
	}
	if got, _ := s.Task(ctx, other.ID); got.ArchivedAt != nil {
		t.Fatal("a task of no channel was archived")
	}
	for _, id := range []int64{c.ID, open1.ID} {
		if name, ok, err := s.ArchivedChannel(ctx, id); err != nil || !ok || name != "feature" {
			t.Fatalf("ArchivedChannel(%d) = %q %v %v", id, name, ok, err)
		}
	}
	if _, ok, _ := s.ArchivedChannel(ctx, other.ID); ok {
		t.Fatal("a task of no channel is in an archived channel")
	}
	chans, _, err := s.Channels(ctx, false)
	if err != nil || len(chans) != 0 {
		t.Fatalf("open channels = %+v %v", chans, err)
	}
	if chans, _, _ = s.Channels(ctx, true); len(chans) != 1 || !chans[0].Archived {
		t.Fatalf("all channels = %+v", chans)
	}
	if err := s.UnarchiveTask(ctx, open1.ID); !isChannelErr(err) {
		t.Fatalf("unarchive a thread of an archived channel: %v", err)
	}
	// No new threads in it.
	if _, err := s.CreateTask(ctx, Task{Title: "new", ParentID: ptr(c.ID)}); !isChannelErr(err) {
		t.Fatalf("thread in an archived channel: %v", err)
	}

	s.SetClock(func() time.Time { return time.Now().Add(2 * time.Hour) })
	if err := s.UnarchiveTask(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{c.ID: false, open1.ID: false, done.ID: false, early.ID: true} {
		if got, _ := s.Task(ctx, id); (got.ArchivedAt != nil) != want {
			t.Fatalf("task %d archived = %v, want %v", id, got.ArchivedAt != nil, want)
		}
	}
	if got, _ := s.Task(ctx, done.ID); got.Status != TaskDone {
		t.Fatalf("done thread came back as %q", got.Status)
	}
	msgs, err := s.TaskMessages(ctx, c.ID)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("messages = %v %v", msgs, err)
	}
}

// The Threads view lists read threads too: channel threads the user wrote
// in, followed ones and ones that notify; each with its root, reply count
// and latest replies.
func TestThreadsView(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "c")
	root := say(t, s, c.ID, nil, "", "can you split it?", false)
	rt, err := s.StartReplyThread(ctx, root.ID, TaskMessage{Body: "please"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.CreateSession(ctx, Session{TaskID: rt.TaskID, Status: StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	sid := sess.ID
	for _, b := range []string{"on it", "half done", "done"} {
		say(t, s, rt.TaskID, &sid, "", b, false)
	}
	agents := mustTask(t, s, Task{Title: "agents only", ParentID: &c.ID})
	say(t, s, agents.ID, &sid, "", "nobody asked", false)
	s.MarkAllRead(ctx)
	quiet := mustTask(t, s, Task{Title: "quiet", ParentID: &c.ID})
	say(t, s, quiet.ID, &sid, "", "fyi", false)
	followed := mustTask(t, s, Task{Title: "inbox task"})
	say(t, s, followed.ID, &sid, "", "x", false)
	if _, err := s.SetFollowed(ctx, followed.ID, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.ThreadsView(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	for _, x := range got {
		ids = append(ids, x.TaskID)
	}
	// Latest first: the followed inbox task, the unread agents' thread, then the read one the user wrote in.
	if want := []int64{followed.ID, quiet.ID, rt.TaskID}; fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	th := got[2]
	if th.Root == nil || th.Root.ID != root.ID || th.ReplyCount != 4 || len(th.Latest) != ThreadCardReplies || th.Latest[0].Body != "on it" ||
		th.Latest[2].Body != "done" || th.Unread != 0 || th.LastReadID != th.Latest[2].ID {
		t.Fatalf("read thread = %+v", th)
	}
	if got[1].Unread != 1 || got[1].Root == nil || got[1].Root.Anchored || got[0].Channel != "inbox" || got[0].Root != nil {
		t.Fatalf("others = %+v / %+v", got[1], got[0])
	}

	// An archived thread (✅) stays; a thread of an archived channel goes.
	if err := s.ArchiveTask(ctx, rt.TaskID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ThreadsView(ctx, ""); len(got) != 3 || got[2].TaskID != rt.TaskID {
		t.Fatalf("archived thread = %+v", got)
	}
	c2 := mustChannel(t, s, "old")
	gone := mustTask(t, s, Task{Title: "gone", ParentID: &c2.ID})
	say(t, s, gone.ID, nil, "", "mine", false)
	if err := s.ArchiveTask(ctx, c2.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ThreadsView(ctx, ""); len(got) != 3 {
		t.Fatalf("thread of an archived channel listed: %+v", got)
	}
	// More new replies than ThreadCardReplies: every new one, up to ThreadCardNewReplies.
	for i := range 5 {
		say(t, s, quiet.ID, &sid, "", fmt.Sprint("new ", i), false)
	}
	got, _ = s.ThreadsView(ctx, "")
	if got[0].TaskID != quiet.ID || got[0].Unread != 6 || len(got[0].Latest) != 6 || got[0].Latest[0].Body != "fyi" {
		t.Fatalf("new replies = %+v", got[0])
	}
	for i := range ThreadCardNewReplies {
		say(t, s, quiet.ID, &sid, "", fmt.Sprint("more ", i), false)
	}
	if got, _ = s.ThreadsView(ctx, ""); len(got[0].Latest) != ThreadCardNewReplies {
		t.Fatalf("capped = %d", len(got[0].Latest))
	}
	// A workspace's view has only its threads.
	if got, _ := s.ThreadsView(ctx, "Elsewhere"); len(got) != 0 {
		t.Fatalf("other workspace = %+v", got)
	}
	if got, _ := s.ThreadsView(ctx, got[0].Workspace); len(got) != 3 {
		t.Fatalf("own workspace = %+v", got)
	}
}

// Read threads stop at ThreadsViewLimit; one with something new is listed
// past it.
func TestThreadsViewLimit(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c := mustChannel(t, s, "c")
	old := mustTask(t, s, Task{Title: "old but new", ParentID: &c.ID})
	say(t, s, old.ID, nil, "", "mine", false)
	s.MarkAllRead(ctx)
	sess, err := s.CreateSession(ctx, Session{TaskID: old.ID, Status: StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	say(t, s, old.ID, &sess.ID, "", "an answer", false)
	for i := range ThreadsViewLimit + 2 {
		x := mustTask(t, s, Task{Title: fmt.Sprint("t", i), ParentID: &c.ID})
		say(t, s, x.ID, nil, "", "mine", false)
	}
	got, err := s.ThreadsView(ctx, "")
	if err != nil || len(got) != ThreadsViewLimit+1 || got[len(got)-1].TaskID != old.ID {
		t.Fatalf("got %d threads, last %+v, %v", len(got), got[len(got)-1].FollowedThread, err)
	}
}
