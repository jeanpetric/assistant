package app

import (
	"context"
	"errors"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// An archived channel is read-only for the user (the channel and its
// threads), wakes neither @lead nor members on a session's message, and
// takes its threads off the board; unarchived, it works as before.
func TestArchivedChannel(t *testing.T) {
	a, r, ch, _ := memberApp(t)
	ctx := context.Background()
	attentionFor(r, "PR opened")
	first := say(t, a, ch.ID, "hello")
	lead := first.Routed.SessionID
	th, err := a.Store.CreateTask(ctx, store.Task{Title: "a thread", ParentID: &ch.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ArchiveChannel(ctx, th.ID); !errors.As(err, new(store.ChannelError)) {
		t.Fatalf("archive_channel on a thread: %v", err)
	}
	if err := a.ArchiveChannel(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Store.Task(ctx, th.ID); got.ArchivedAt == nil {
		t.Fatal("the thread stayed on the board")
	}
	before, wakesBefore, leadBefore := len(attentionCalls(r)), len(wakes(t, a, ch.ID)), len(prompts(r, a, lead))

	for _, id := range []int64{ch.ID, th.ID} {
		if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: id, Body: "PR opened"}, PostOpts{}); !errors.Is(err, ErrBadMessage) {
			t.Fatalf("the user's message to task %d: %v", id, err)
		}
	}
	if _, err := a.ReplyInThread(ctx, first.ID, store.TaskMessage{Body: "PR opened"}); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("reply in thread: %v", err)
	}
	if _, err := a.React(ctx, first.ID, store.Done); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("reaction in an archived channel: %v", err)
	}
	// A session finishing its turn may still post; it wakes no one.
	if x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "@reviewer PR opened"}, PostOpts{}); err != nil || x.TaskID != ch.ID {
		t.Fatalf("session's message = %+v, %v (no new thread in an archived channel)", x.TaskMessage, err)
	}
	a.Wait()
	if n := len(attentionCalls(r)); n != before {
		t.Fatalf("attention ran %d times on an archived channel", n-before)
	}
	if n := len(wakes(t, a, ch.ID)); n != wakesBefore {
		t.Fatalf("%d wakes on an archived channel", n-wakesBefore)
	}
	if n := len(prompts(r, a, lead)); n != leadBefore {
		t.Fatalf("@lead got %d prompts", n-leadBefore)
	}

	if err := a.UnarchiveChannel(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Store.Task(ctx, th.ID); got.ArchivedAt != nil {
		t.Fatal("the thread didn't come back")
	}
	if x := say(t, a, ch.ID, "back again"); x.Routed == nil || x.Routed.SessionID != lead {
		t.Fatalf("after unarchive: %+v", x.Routed)
	}
}
