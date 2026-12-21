package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// A reminder about a message says where the message is: a channel's own
// message, one in a channel's thread, one in an #inbox task. The list holds
// those not done, the fired first; a due one fires once, on the node that
// made it; a snooze makes it pending again; done and cancel take it off.
func TestMessageReminders(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	c, err := s.CreateChannel(ctx, NewChannel{Name: "general"})
	if err != nil {
		t.Fatal(err)
	}
	th := mustTask(t, s, Task{Title: "Do it", ParentID: &c.ID})
	loose := mustTask(t, s, Task{Title: "Loose"})
	msg := func(task int64, body string) TaskMessage {
		m, err := s.AddTaskMessage(ctx, TaskMessage{TaskID: task, Author: "Ana", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	own, inThread, inInbox := msg(c.ID, "in the channel"), msg(th.ID, "in the thread"), msg(loose.ID, "in inbox")

	if _, err := s.AddMessageReminder(ctx, 9999, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no message: %v", err)
	}
	r1, err := s.AddMessageReminder(ctx, own.ID, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if r1.ChannelID == nil || *r1.ChannelID != c.ID || r1.Channel != "general" || r1.ThreadID != nil || r1.Body != "in the channel" ||
		r1.Author != "Ana" || r1.FiredAt != nil || !r1.RemindAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("channel's message = %+v", r1)
	}
	r2, _ := s.AddMessageReminder(ctx, inThread.ID, now.Add(-time.Minute))
	if r2.ChannelID == nil || *r2.ChannelID != c.ID || r2.ThreadID == nil || *r2.ThreadID != th.ID || r2.Title != "Do it" {
		t.Fatalf("thread's message = %+v", r2)
	}
	r3, _ := s.AddMessageReminder(ctx, inInbox.ID, now)
	if r3.ChannelID != nil || r3.Channel != InboxChannel || r3.ThreadID == nil || *r3.ThreadID != loose.ID {
		t.Fatalf("inbox's message = %+v", r3)
	}

	ids := func(xs []MessageReminder, err error) []int64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		out := []int64{}
		for _, x := range xs {
			out = append(out, x.ID)
		}
		return out
	}
	eq := func(got, want []int64, what string) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
	eq(ids(s.DueMessageReminders(ctx, now)), []int64{r2.ID, r3.ID}, "due")
	// Another node's reminder is that node's to fire.
	exec(t, s, fmt.Sprintf(`UPDATE message_reminders SET node_id = 7 WHERE id = %d`, r3.ID))
	eq(ids(s.DueMessageReminders(ctx, now)), []int64{r2.ID}, "due here")
	if err := s.MarkReminderFired(ctx, r2.ID, now); err != nil {
		t.Fatal(err)
	}
	eq(ids(s.DueMessageReminders(ctx, now)), []int64{}, "fired once")
	eq(ids(s.MessageReminders(ctx)), []int64{r2.ID, r3.ID, r1.ID}, "list: fired first")

	// A snooze: pending again, later, on this node.
	r2, err = s.RescheduleMessageReminder(ctx, r2.ID, now.Add(2*time.Hour))
	if err != nil || r2.FiredAt != nil || !r2.RemindAt.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("snoozed = %+v, %v", r2, err)
	}
	eq(ids(s.MessageReminders(ctx)), []int64{r3.ID, r1.ID, r2.ID}, "list after snooze")
	eq(ids(s.DueMessageReminders(ctx, now.Add(3*time.Hour))), []int64{r1.ID, r2.ID}, "due later")

	if err := s.CompleteMessageReminder(ctx, r1.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMessageReminder(ctx, r3.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMessageReminder(ctx, r3.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel twice: %v", err)
	}
	eq(ids(s.MessageReminders(ctx)), []int64{r2.ID}, "after done and cancel")
	eq(ids(s.DueMessageReminders(ctx, now.Add(3*time.Hour))), []int64{r2.ID}, "a done one never fires")

	// A reminder goes with its message's task.
	if err := s.DeleteTask(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	eq(ids(s.MessageReminders(ctx)), []int64{}, "after the thread is deleted")
}

// Upgrading keeps every message and adds no reminder; one can be set after.
func TestRemindersMigrationKeepsMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE message_reminders")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'general', 'channel', 1, 0, 1, 0, 0)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at, thread_task_id, anchored, reactions) VALUES
			(10, 5, NULL, '', 'hello', 0, 0, NULL, 0, '["👍"]'), (11, 5, NULL, 'Ana', 'there', 0, 0, NULL, 0, '[]')`,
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
	for id, body := range map[int64]string{10: "hello", 11: "there"} {
		if m, err := s.TaskMessage(ctx, id); err != nil || m.Body != body {
			t.Fatalf("message %d = %+v, %v", id, m, err)
		}
	}
	if xs, err := s.MessageReminders(ctx); err != nil || len(xs) != 0 {
		t.Fatalf("reminders = %+v, %v", xs, err)
	}
	if r, err := s.AddMessageReminder(ctx, 11, time.Now()); err != nil || r.Channel != "general" {
		t.Fatalf("reminder = %+v, %v", r, err)
	}
}
