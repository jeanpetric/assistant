package app

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// After a push to a thread's PR the push check runs once per head commit,
// without a model, and its result is a line in the thread that the
// members' attention reads.
func TestPushCheck(t *testing.T) {
	a, r, ch, _ := memberApp(t)
	ctx := context.Background()
	attentionFor(r, "failed")
	var mu sync.Mutex
	head := "abc1234def"
	a.GH = func(_ context.Context, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Join(args[:3], " ") != "pr view https://github.com/acme/app/pull/7" {
			t.Errorf("gh %v", args)
		}
		return []byte(head + "\n"), nil
	}
	a.PushCheck = `echo "2 findings on #{{.Task.ID}}"; exit 1`
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID, Workdir: t.TempDir()})
	n := len(r.requests())
	a.recordPR(ctx, th.ID, openedPRs{urls: []string{"https://github.com/acme/app/pull/7"}})
	a.Wait()
	msgs, _ := a.Store.TaskMessages(ctx, th.ID)
	if len(msgs) != 2 || msgs[0].Body != "PR opened: https://github.com/acme/app/pull/7" ||
		!strings.HasPrefix(msgs[1].Body, "echo on `abc1234`: failed (exit 1)") || !strings.Contains(msgs[1].Body, "2 findings on #") || msgs[1].Author != SystemAuthor {
		t.Fatalf("thread = %+v", msgs)
	}
	// The member's attention read it (and engaged on "failed").
	if len(attentionCalls(r)) == 0 || len(r.requests()) == n {
		t.Fatal("no attention on the check's line")
	}
	// A turn on the thread with the same head checks nothing again.
	before, _ := a.Store.TaskMessages(ctx, th.ID)
	a.checkPush(ctx, th.ID)
	a.Wait()
	if after, _ := a.Store.TaskMessages(ctx, th.ID); len(after) != len(before) {
		t.Fatalf("same head checked again: %d → %d", len(before), len(after))
	}
	// A new head is checked; passing says so.
	mu.Lock()
	head = "fff0000"
	mu.Unlock()
	a.PushCheck = "true"
	a.checkPush(ctx, th.ID)
	a.Wait()
	after, _ := a.Store.TaskMessages(ctx, th.ID)
	if last := after[len(after)-1]; last.Body != "true on `fff0000`: passed" {
		t.Fatalf("new head = %+v", last)
	}
	// Off, or a thread without members: nothing.
	a.PushCheck = ""
	a.checkPush(ctx, th.ID)
	lone, _ := a.Store.CreateTask(ctx, store.Task{Title: "Lone", Fields: map[string]string{"pull_request": "https://github.com/acme/app/pull/8"}})
	a.PushCheck = "true"
	a.checkPush(ctx, lone.ID)
	a.Wait()
	if msgs, _ := a.Store.TaskMessages(ctx, lone.ID); len(msgs) != 0 {
		t.Fatalf("checked a task in no channel: %+v", msgs)
	}
}

func TestPushCheckResult(t *testing.T) {
	long := strings.Repeat("x", pushCheckOutput+10)
	got := pushCheckResult("verify check --pr u", "0123456789", long, 1, nil)
	if !strings.HasPrefix(got, "verify on `0123456`: failed (exit 1)\n\n```\n…x") || len(got) > pushCheckOutput+100 {
		t.Fatalf("result = %.120q…", got)
	}
}
