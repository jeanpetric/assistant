package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

// A reminder about a message fires once, when its time comes: a
// notification on the message's task that stays even when the task is done,
// saying who wrote what where.
func TestMessageRemindersFire(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 9, 59, 0, 0, time.Local)
	a.Now = func() time.Time { return now }
	c, err := a.Store.CreateChannel(ctx, store.NewChannel{Name: "general"})
	if err != nil {
		t.Fatal(err)
	}
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Fix it", ParentID: &c.ID})
	m1, _ := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: c.ID, Author: "Ana", Body: "Look at\nthe budget"})
	m2, _ := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, Body: strings.Repeat("x", 200)})
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.Local)
	r1, _ := a.Store.AddMessageReminder(ctx, m1.ID, at)
	a.Store.AddMessageReminder(ctx, m2.ID, at)
	a.Store.SetTaskStatus(ctx, th.ID, store.TaskDone)

	if err := a.RunMessageReminders(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := a.Store.Notifications(ctx, true); len(n) != 0 {
		t.Fatalf("notified early: %+v", n)
	}
	now = at
	a.RunMessageReminders(ctx)
	a.RunMessageReminders(ctx)
	n, _ := a.Store.Notifications(ctx, true)
	if len(n) != 2 {
		t.Fatalf("notifications = %+v", n)
	}
	got := map[int64]string{*n[0].TaskID: n[0].Message, *n[1].TaskID: n[1].Message}
	if got[c.ID] != "Reminder: Ana in #general: Look at the budget" {
		t.Fatalf("channel's = %q", got[c.ID])
	}
	if want := "Reminder: you in #" + itoa(th.ID) + " Fix it: " + strings.Repeat("x", 119) + "…"; got[th.ID] != want {
		t.Fatalf("thread's = %q", got[th.ID])
	}
	if r, _ := a.Store.MessageReminder(ctx, r1.ID); r.FiredAt == nil || !r.FiredAt.Equal(at) {
		t.Fatalf("fired_at = %v", r.FiredAt)
	}
}
