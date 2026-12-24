package app

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

func setFolder(t *testing.T, a *App, id int64, dir string) store.Task {
	t.Helper()
	task, err := a.Store.Task(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	task.Workdir = dir
	if err := a.Store.UpdateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

// A thread's agents start in its own folder, else its channel's, else the
// project's, else the app's.
func TestFolder(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	p, _ := a.Store.CreateProject(ctx, store.Project{Name: "P"})
	ch, err := a.Store.CreateChannel(ctx, store.NewChannel{Name: "c", ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", ParentID: &ch.ID, ProjectID: p.ID})
	check := func(id int64, dir, from string) {
		t.Helper()
		task, _ := a.Store.Task(ctx, id)
		if f, err := a.Folder(ctx, task); err != nil || f != (Folder{dir, from}) {
			t.Fatalf("folder = %+v, %v, want %s from %s", f, err, dir, from)
		}
		if got := a.taskWorkdir(ctx, task); got != dir {
			t.Fatalf("command steps run in %s, want %s", got, dir)
		}
	}
	check(th.ID, "/default/dir", FolderApp)
	p.Workdir = "/project"
	if err := a.Store.UpdateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	check(ch.ID, "/project", FolderProject)
	check(th.ID, "/project", FolderProject)
	ch = setFolder(t, a, ch.ID, "/channel")
	check(ch.ID, "/channel", FolderChannel)
	check(th.ID, "/channel", FolderChannel)
	if f, err := a.DefaultFolder(ctx, ch); err != nil || f != (Folder{"/project", FolderProject}) {
		t.Fatalf("default folder = %+v, %v", f, err)
	}
	if sess, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "x"}); err != nil || sess.Workdir != "/channel" {
		t.Fatalf("session = %+v, %v", sess, err)
	}
	setFolder(t, a, th.ID, "/own")
	check(th.ID, "/own", FolderTask)
	a.Wait()
}

// Once the channel's folder changes, its next message starts a new @lead
// there, with the channel so far; one at work finishes first.
func TestLeadFollowsTheFolder(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "health")
	first := say(t, a, ch.ID, "the first thing").Routed.SessionID

	r.block = make(chan struct{})
	if _, err := a.SendMessage(ctx, first, "busy"); err != nil {
		t.Fatal(err)
	}
	setFolder(t, a, ch.ID, "/new")
	x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: "while it works"}, PostOpts{})
	if err != nil || !x.Routed.Queued || x.Routed.SessionID != first {
		t.Fatalf("routed = %+v, %v", x.Routed, err)
	}
	close(r.block)
	a.Wait()

	y := say(t, a, ch.ID, "after it")
	if y.Routed.SessionID == first || !y.Routed.Started {
		t.Fatalf("routed = %+v", y.Routed)
	}
	lead, _ := a.Store.Session(ctx, y.Routed.SessionID)
	if lead.Workdir != "/new" || lead.Trigger != LeadTrigger || lead.ParentID == nil || *lead.ParentID != first {
		t.Fatalf("lead = %+v", lead)
	}
	reqs := r.requests()
	if q := reqs[len(reqs)-1]; q.ResumeID != "" || q.Workdir != "/new" || !strings.Contains(q.Prompt, LeadMoved) || !strings.Contains(q.Prompt, "the first thing") ||
		!strings.HasSuffix(q.Prompt, "after it") {
		t.Fatalf("request = %+v", q)
	}
	if z := say(t, a, ch.ID, "and on"); z.Routed.SessionID != lead.ID || z.Routed.Started {
		t.Fatalf("routed = %+v", z.Routed)
	}
}

// A member's session on the channel moves to a new folder too; one on a
// thread goes on where its work is.
func TestMembersFollowTheFolder(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	say(t, a, ch.ID, "@reviewer hi")
	say(t, a, th.ID, "@reviewer look")
	inChannel, err := a.Store.MemberSession(ctx, ag.ID, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	inThread, err := a.Store.MemberSession(ctx, ag.ID, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	setFolder(t, a, ch.ID, "/new")
	say(t, a, ch.ID, "@reviewer again")
	say(t, a, th.ID, "@reviewer again")
	if s, _ := a.Store.MemberSession(ctx, ag.ID, ch.ID); s.ID == inChannel.ID || s.Workdir != "/new" {
		t.Fatalf("channel session = %+v", s)
	}
	if s, _ := a.Store.MemberSession(ctx, ag.ID, th.ID); s.ID != inThread.ID {
		t.Fatalf("thread session = %+v, was %d", s, inThread.ID)
	}
}

// An agent that can't start says so, and why, in the thread of the message
// it was given; that line wakes no one.
func TestStartFailureIsSaidInTheThread(t *testing.T) {
	a, r, ch, _ := memberApp(t)
	ctx := context.Background()
	attentionFor(r, "could not start")
	r.noStart = func(q agent.Request) error {
		if isAttention(q) {
			return nil
		}
		return &agent.StartError{Reason: "Claude asks whether to trust the folder " + q.Workdir + ", and the app could not confirm it", Screen: "❯ No, exit"}
	}
	lines := func(id int64) []string {
		msgs, err := a.Store.TaskMessages(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range msgs {
			if strings.Contains(m.Body, "could not start") {
				if m.Author != SystemAuthor || strings.Contains(m.Body, "No, exit") {
					t.Fatalf("line = %+v", m)
				}
				out = append(out, m.Body)
			}
		}
		return out
	}
	want := func(who string) string {
		return who + " could not start: Claude asks whether to trust the folder /default/dir, and the app could not confirm it." + FolderHint
	}

	x := say(t, a, ch.ID, "it itches")
	root, _ := a.Store.TaskMessage(ctx, x.ID)
	if root.ThreadTaskID == nil {
		t.Fatal("no thread on the message")
	}
	if got := lines(*root.ThreadTaskID); fmt.Sprint(got) != fmt.Sprint([]string{want("@lead")}) {
		t.Fatalf("lines = %q", got)
	}
	if got := lines(ch.ID); len(got) != 0 {
		t.Fatalf("channel lines = %q", got)
	}

	// A member, in a thread. The line wakes no member, though attention would
	// pick one for it.
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	n := len(r.requests())
	say(t, a, th.ID, "@reviewer look")
	a.Wait()
	if got := lines(th.ID); fmt.Sprint(got) != fmt.Sprint([]string{want("@reviewer")}) {
		t.Fatalf("lines = %q", got)
	}
	if got := len(r.requests()) - n; got != 1 {
		t.Fatalf("%d runs, want the member's one", got)
	}

	// Once it can start, the new @lead knows what the failed one was told.
	r.mu.Lock()
	r.noStart = nil
	r.mu.Unlock()
	y := say(t, a, ch.ID, "still there?")
	reqs := prompts(r, a, y.Routed.SessionID)
	if len(reqs) != 1 || !strings.Contains(reqs[0].Prompt, LeadNeverStarted) || !strings.Contains(reqs[0].Prompt, "it itches") {
		t.Fatalf("requests = %+v", reqs)
	}
	// A turn that fails later is not a failed start.
	r.mu.Lock()
	r.fail = func(agent.Request) error { return fmt.Errorf("boom") }
	r.mu.Unlock()
	z := say(t, a, ch.ID, "again")
	if m, _ := a.Store.TaskMessage(ctx, z.ID); m.ThreadTaskID != nil {
		t.Fatalf("a thread on %+v", m)
	}
}
