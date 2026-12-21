package app

import (
	"context"
	"fmt"
	"slices"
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

func looked(m store.TaskMessage) []string {
	for _, r := range m.Reactions {
		if r.Emoji == store.Looked {
			return r.By
		}
	}
	return nil
}

// The agent that takes up the user's message puts 👀 on it by itself: the
// channel's @lead, a member woken for it (by its handle), the session whose
// question it answers. An agent's own message gets none.
func TestLookedAtReaction(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)

	x := say(t, a, ch.ID, "let's plan the importer")
	if x.Routed == nil || x.Routed.SessionID == 0 || !slices.Equal(looked(x.TaskMessage), []string{LeadTitle}) {
		t.Fatalf("channel message = %+v, routed %+v", x.Reactions, x.Routed)
	}
	if got, _ := a.Store.TaskMessage(ctx, x.ID); !slices.Equal(looked(got), []string{LeadTitle}) {
		t.Fatalf("stored = %+v", got.Reactions)
	}
	lead := x.Routed.SessionID

	// A thread left to its members: the woken member's 👀.
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	x = say(t, a, th.ID, "@reviewer look at the importer")
	a.Wait()
	if got, _ := a.Store.TaskMessage(ctx, x.ID); x.Routed == nil || !x.Routed.Members || !slices.Equal(looked(got), []string{ag.Handle}) {
		t.Fatalf("thread message = %+v, routed %+v", got.Reactions, x.Routed)
	}

	// @lead's own message on the channel: nobody looks at it.
	own, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "Planned.", Question: true}, PostOpts{TopLevel: true})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if got, _ := a.Store.TaskMessage(ctx, own.ID); looked(got) != nil {
		t.Fatalf("agent's message = %+v", got.Reactions)
	}

	// An answer to a question of a session not titled by a handle.
	tk, _ := a.Store.CreateTask(ctx, store.Task{Title: "Idea", ProjectID: ch.ProjectID})
	sess, err := a.StartSession(ctx, StartOpts{TaskID: tk.ID, Title: "Idea", Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: tk.ID, SessionID: &sess.ID, Body: "which CSV?", Question: true}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	x = say(t, a, tk.ID, "the big one")
	if want := []string{fmt.Sprintf("session #%d", sess.ID)}; x.AnsweredID == nil || !slices.Equal(looked(x.TaskMessage), want) {
		t.Fatalf("answer = %+v, answered %v", x.Reactions, x.AnsweredID)
	}
	// A note that answers nothing on a plain task: nobody takes it.
	x = say(t, a, tk.ID, "thanks")
	if looked(x.TaskMessage) != nil {
		t.Fatalf("plain note = %+v", x.Reactions)
	}
}

// @lead routes every channel message but takes up only those no member is
// called to: a message naming a member gets that member's 👀 alone, and
// one a member's attention engages on loses @lead's 👀 when it is woken.
func TestLookedAtMemberNotLead(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r, "PR opened")

	x := say(t, a, ch.ID, "@reviewer can you check the importer?")
	a.Wait()
	if x.Routed == nil || x.Routed.SessionID == 0 || looked(x.TaskMessage) != nil {
		t.Fatalf("named member: posted %+v, routed %+v", x.Reactions, x.Routed)
	}
	if got, _ := a.Store.TaskMessage(ctx, x.ID); !slices.Equal(looked(got), []string{ag.Handle}) {
		t.Fatalf("named member: stored %+v", got.Reactions)
	}

	x = say(t, a, ch.ID, "PR opened for the CSV export")
	if !slices.Equal(looked(x.TaskMessage), []string{LeadTitle}) {
		t.Fatalf("before attention: %+v", x.Reactions)
	}
	a.Wait()
	if got, _ := a.Store.TaskMessage(ctx, x.ID); !slices.Equal(looked(got), []string{ag.Handle}) {
		t.Fatalf("member engaged: stored %+v", got.Reactions)
	}

}

// A user's message carrying a running agent's 👀 shows that agent at work,
// thread or not, until it posts again there or its turn ends; another
// agent's 👀 whose session isn't running shows nothing.
func TestMarkWorking(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	coder, err := a.Store.CreateSession(ctx, store.Session{TaskID: ch.ID, Title: "@coder"})
	if err != nil {
		t.Fatal(err)
	}
	lead, err := a.Store.CreateSession(ctx, store.Session{TaskID: ch.ID, Title: "@lead"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.SetSessionStatus(ctx, lead.ID, store.StatusIdle, ""); err != nil {
		t.Fatal(err)
	}
	msg := func(body string, sid *int64) *store.TaskMessage {
		t.Helper()
		m, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: sid, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return &m
	}
	esc := msg("fix Esc", nil)
	other := msg("and the title", nil)
	for _, x := range []struct {
		m  *store.TaskMessage
		by string
	}{{esc, "@coder"}, {esc, "@lead"}, {other, "@lead"}} {
		got, _, err := a.Store.AddReaction(ctx, x.m.ID, store.Looked, x.by)
		if err != nil {
			t.Fatal(err)
		}
		*x.m = got
	}
	if err := a.MarkWorking(ctx, esc, other); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(esc.Working, []string{"@coder"}) || other.Working != nil {
		t.Fatalf("working = %v, %v", esc.Working, other.Working)
	}

	// @coder posted after it: it has spoken, no longer marked.
	reply := msg("on it", &coder.ID)
	if err := a.MarkWorking(ctx, esc, other, reply); err != nil {
		t.Fatal(err)
	}
	if esc.Working != nil {
		t.Fatalf("after the reply = %v", esc.Working)
	}

	// The turn ended.
	if err := a.Store.SetSessionStatus(ctx, coder.ID, store.StatusIdle, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.MarkWorking(ctx, esc); err != nil || esc.Working != nil {
		t.Fatalf("finished = %v, %v", esc.Working, err)
	}
}
