package app

import (
	"context"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

// In a channel and its threads no question waits on the user (task #586):
// a session's question: true is a plain message that tags @jean, its
// session waits for nothing. A workflow's step or fixer still asks, and so
// does any session on a plain task.
func TestNoQuestionsInChannels(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	th, err := a.Store.CreateTask(ctx, store.Task{Title: "Fix it", ParentID: &ch.ID, ProjectID: ch.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := a.Store.CreateTask(ctx, store.Task{Title: "Loose"})
	start := func(taskID int64, trigger string) store.Session {
		t.Helper()
		s, err := a.StartSession(ctx, StartOpts{TaskID: taskID, Prompt: "work", Trigger: trigger})
		if err != nil {
			t.Fatal(err)
		}
		a.Wait()
		return s
	}
	ask := func(taskID, sessionID int64, body string) PostedMessage {
		t.Helper()
		x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: taskID, SessionID: &sessionID, Body: body, Question: true}, PostOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	needs := func(id int64) string {
		t.Helper()
		s, _ := a.Store.Session(ctx, id)
		return s.NeedsInput
	}

	thread := start(th.ID, "")
	if x := ask(th.ID, thread.ID, "Roll back or fix forward?"); x.Question || x.Body != "@jean Roll back or fix forward?" || !store.MentionsJean(x.Body) {
		t.Fatalf("thread question = %+v", x.TaskMessage)
	}
	if x := ask(th.ID, thread.ID, "Which one, @Jean?"); x.Question || x.Body != "Which one, @Jean?" {
		t.Fatalf("tagged already = %+v", x.TaskMessage)
	}
	if got := needs(thread.ID); got != "" {
		t.Fatalf("thread session waits: %q", got)
	}
	if _, err := a.Store.OpenQuestion(ctx, th.ID); err == nil {
		t.Fatal("the thread has an open question")
	}

	// A workflow's session on the thread waits on the user by design.
	step := start(th.ID, WorkflowTrigger)
	if x := ask(th.ID, step.ID, "Which API?"); !x.Question || x.Body != "Which API?" || needs(step.ID) == "" {
		t.Fatalf("workflow question = %+v, needs %q", x.TaskMessage, needs(step.ID))
	}

	// A plain task keeps its questions.
	loose := start(plain.ID, "")
	if x := ask(plain.ID, loose.ID, "A or B?"); !x.Question || x.Body != "A or B?" || needs(loose.ID) == "" {
		t.Fatalf("plain question = %+v, needs %q", x.TaskMessage, needs(loose.ID))
	}
}

// A session in a channel that ends its turn asking leaves no needs_input: it
// tags @jean instead, as its note says. A permission or a plan still waits.
func TestChannelTurnAskingWaitsOnNoOne(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	th, err := a.Store.CreateTask(ctx, store.Task{Title: "Fix it", ParentID: &ch.ID, ProjectID: ch.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	set := func(reply string, tools, denied []string) {
		r.mu.Lock()
		r.result = func(agent.Request) string { return reply }
		r.tools, r.denied = tools, denied
		r.mu.Unlock()
	}
	needs := func(id int64) string {
		t.Helper()
		s, _ := a.Store.Session(ctx, id)
		return s.NeedsInput
	}
	set("Done. Which branch?", nil, nil)
	sess, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if got := needs(sess.ID); got != "" {
		t.Fatalf("a question mark: %q", got)
	}
	reqs := r.requests()
	if sys := reqs[len(reqs)-1].SystemPrompt; !strings.Contains(sys, JeanNote) || strings.Contains(sys, "question: true") {
		t.Fatalf("system prompt = %s", sys)
	}
	set("ok", []string{`AskUserQuestion {"questions":[]}`}, nil)
	a.SendMessage(ctx, sess.ID, "ask")
	a.Wait()
	if got := needs(sess.ID); got != "" {
		t.Fatalf("ask tool: %q", got)
	}
	set("Here is the plan.", []string{`ExitPlanMode {"plan":"x"}`}, nil)
	a.SendMessage(ctx, sess.ID, "plan it")
	a.Wait()
	if got := needs(sess.ID); got != "waits for its plan to be approved" {
		t.Fatalf("plan: %q", got)
	}
	set("I could not run it?", nil, []string{"Bash"})
	a.SendMessage(ctx, sess.ID, "again")
	a.Wait()
	if got := needs(sess.ID); got != "needs permission for Bash" {
		t.Fatalf("denied: %q", got)
	}

	// A workflow's session on the thread still waits when it asks, and its
	// note keeps question: true.
	set("Which API?", nil, nil)
	step, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "work", Trigger: WorkflowTrigger})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if got := needs(step.ID); got != "asked a question" {
		t.Fatalf("workflow session: %q", got)
	}
	if p, _ := a.sessionPrompt(ctx, step); !strings.Contains(p, "question: true") || strings.Contains(p, JeanNote) {
		t.Fatalf("workflow session's prompt = %s", p)
	}

}

// @jean is the user: writing it wakes no member, and the user can't be
// invited or removed as an agent.
func TestJeanIsNoAgent(t *testing.T) {
	a, _, ch, _ := memberApp(t)
	ctx := context.Background()
	if mentions([]store.TaskMessage{{Body: "@jean which one?"}}, "@reviewer", "@dev") {
		t.Fatal("@jean woke an agent")
	}
	for _, h := range []string{"@jean", "jean", "@Jean"} {
		if _, err := a.Invite(ctx, ch.ID, h, nil); err == nil || err.Error() != "@jean is the user, not an agent" {
			t.Fatalf("invite %s: %v", h, err)
		}
		if _, err := a.Kick(ctx, ch.ID, h, nil); err == nil || err.Error() != "@jean is the user, not an agent" {
			t.Fatalf("kick %s: %v", h, err)
		}
	}
}
