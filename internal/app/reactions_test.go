package app

import (
	"context"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// ✅ on a thread's message retires the thread: done and archived; taking it
// off brings it back, still done. ✅ on the channel message a thread hangs
// on retires that thread; on a plain channel message it is only an emoji.
// Other emoji retire nothing.
func TestReactDoneRetiresTask(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	plain, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Author: "Ana", Body: "deploy is done"})
	if err != nil {
		t.Fatal(err)
	}
	th, err := a.Store.StartReplyThread(ctx, plain.ID, store.TaskMessage{Author: "Ana", Body: "what changed?"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Author: "Ana", Body: "lunch?"})
	if err != nil {
		t.Fatal(err)
	}
	task := func(id int64) store.Task {
		t.Helper()
		x, err := a.Store.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}

	x, err := a.React(ctx, th.Reply.ID, "👍")
	if err != nil || x.Retired != nil || x.Restored != nil || len(x.Message.Reactions) != 1 || task(th.TaskID).ArchivedAt != nil {
		t.Fatalf("👍 = %+v, %v", x, err)
	}
	x, err = a.React(ctx, th.Reply.ID, store.Done)
	if got := task(th.TaskID); err != nil || x.Retired == nil || *x.Retired != th.TaskID || got.ArchivedAt == nil || got.Status != store.TaskDone {
		t.Fatalf("✅ = %+v, %v; thread %+v", x, err, got)
	}
	x, err = a.React(ctx, th.Reply.ID, store.Done)
	if got := task(th.TaskID); err != nil || x.Restored == nil || *x.Restored != th.TaskID || got.ArchivedAt != nil || got.Status != store.TaskDone {
		t.Fatalf("✅ off = %+v, %v; thread %+v", x, err, got)
	}

	// The channel message the thread hangs on.
	x, err = a.React(ctx, plain.ID, store.Done)
	if got := task(th.TaskID); err != nil || x.Retired == nil || *x.Retired != th.TaskID || got.ArchivedAt == nil {
		t.Fatalf("✅ on the root = %+v, %v; thread %+v", x, err, got)
	}
	// A plain channel message: the channel stays.
	x, err = a.React(ctx, other.ID, store.Done)
	if got := task(ch.ID); err != nil || x.Retired != nil || got.ArchivedAt != nil || len(x.Message.Reactions) != 1 {
		t.Fatalf("✅ on a plain message = %+v, %v; channel %+v", x, err, got)
	}

	// An ordinary task's activity message.
	tk, err := a.Store.CreateTask(ctx, store.Task{Title: "Idea", ProjectID: ch.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	note, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: tk.ID, Body: "finished"})
	if err != nil {
		t.Fatal(err)
	}
	x, err = a.React(ctx, note.ID, " ✅ ")
	if got := task(tk.ID); err != nil || x.Retired == nil || got.ArchivedAt == nil || got.Status != store.TaskDone {
		t.Fatalf("✅ on a task = %+v, %v; task %+v", x, err, got)
	}
}
