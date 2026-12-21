package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

type pairFixture struct {
	a          *App
	r          *fakeRunner
	ch, th     store.Task
	rev, dev   store.Agent
	revS, devS store.Session
}

func newPairFixture(t *testing.T) *pairFixture {
	t.Helper()
	a, r, ch, rev := memberApp(t)
	ctx := context.Background()
	attentionFor(r) // attention never engages; mentions do
	dev, err := a.Store.CreateAgent(ctx, store.Agent{Handle: "@dev", Role: "fixes"}, store.AgentByUser, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invite(ctx, ch.ID, "@dev", nil); err != nil {
		t.Fatal(err)
	}
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	session := func(ag store.Agent) store.Session {
		s, err := a.Store.CreateSession(ctx, store.Session{TaskID: th.ID, Title: ag.Handle, Trigger: fmt.Sprintf("%s%d", store.AgentTrigger, ag.ID), Status: store.StatusIdle})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a.Wait()
	return &pairFixture{a: a, r: r, ch: ch, th: th, rev: rev, dev: dev, revS: session(rev), devS: session(dev)}
}

// post writes a message as the session and lets the members hear it.
func (f *pairFixture) post(t *testing.T, s store.Session, body string) store.TaskMessage {
	t.Helper()
	m, err := f.a.Store.AddTaskMessage(context.Background(), store.TaskMessage{TaskID: f.th.ID, SessionID: &s.ID, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	f.a.Wait()
	return m
}

func (f *pairFixture) round(t *testing.T, n int) {
	t.Helper()
	f.post(t, f.revS, fmt.Sprintf("@dev finding %d", n))
	f.post(t, f.devS, fmt.Sprintf("fixed %d, @reviewer have a look", n))
}

func (f *pairFixture) pair(t *testing.T) store.MemberPair {
	t.Helper()
	p, err := f.a.Store.Pair(context.Background(), f.th.ID, f.rev.ID, f.dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *pairFixture) leadPrompts() []agent.Request {
	return slices.DeleteFunc(f.r.requests(), func(q agent.Request) bool { return !strings.Contains(q.SystemPrompt, "You are @lead") })
}

// woke tells whether the agent was woken to work on the message.
func (f *pairFixture) woke(t *testing.T, agentID, msgID int64) *store.MemberWake {
	for _, w := range wakes(t, f.a, f.th.ID) {
		if w.AgentID == agentID && w.UptoMessageID == msgID && w.Engage {
			return &w
		}
	}
	return nil
}

// A reviewer addressing @dev and @dev answering is a round; at the soft
// limit @lead is woken and the pair waits for it; progress lets them go on
// (the one waiting is woken), loop pauses them and asks the user, whose
// override is told to @lead; at twice the limit the backstop holds the
// thread, which only the user's message reaches until they let it go.
func TestSoftLimitsAndBackstop(t *testing.T) {
	f := newPairFixture(t)
	a, ctx := f.a, context.Background()
	f.round(t, 1)
	f.round(t, 2)
	if p := f.pair(t); p.Rounds != 2 || p.Asked || p.OpenFindingID != nil {
		t.Fatalf("after 2 rounds: %+v", p)
	}
	if _, err := a.Store.Pair(ctx, f.th.ID, f.dev.ID, f.rev.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the fix that names the reviewer opened a pair the other way: %v", err)
	}
	if len(f.leadPrompts()) != 0 {
		t.Fatal("@lead woken before the limit")
	}
	f.round(t, 3)
	p := f.pair(t)
	if p.Rounds != 3 || !p.Asked {
		t.Fatalf("at the limit: %+v", p)
	}
	lp := f.leadPrompts()
	if len(lp) != 1 || !strings.Contains(lp[0].Prompt, "Soft limit in thread #"+fmt.Sprint(f.th.ID)) || !strings.Contains(lp[0].Prompt, "@reviewer and @dev went 3 rounds (limit 3, backstop 6") ||
		!strings.Contains(lp[0].Prompt, "fixed 3, @reviewer have a look") || !strings.Contains(lp[0].Prompt, "decide_limit") {
		t.Fatalf("@lead's prompt = %+v", lp)
	}

	// While @lead decides, the reviewer's next finding wakes nobody.
	held := f.post(t, f.revS, "@dev finding 4")
	if f.woke(t, f.dev.ID, held.ID) != nil {
		t.Fatal("@dev worked while @lead decided")
	}

	// Progress: one more round; @dev gets the waiting finding.
	if _, err := a.DecideLimit(ctx, f.th.ID, LimitDecision{Reviewer: "@reviewer", Fixer: "@dev", Decision: "progress"}); !errors.Is(err, ErrBadDecision) {
		t.Fatalf("a decision without a reason: %v", err)
	}
	d, err := a.DecideLimit(ctx, f.th.ID, LimitDecision{Reviewer: "@reviewer", Fixer: "@dev", Decision: store.DecisionProgress, MoreRounds: 1, Reason: "each round fixed something"})
	if err != nil || d.MoreRounds != 1 || d.Rounds != 3 || d.Decision != "progress" {
		t.Fatalf("progress = %+v, %v", d, err)
	}
	a.Wait()
	if p := f.pair(t); p.Allowed != 4 || p.Asked || p.Paused {
		t.Fatalf("after progress: %+v", p)
	}
	if w := f.woke(t, f.dev.ID, held.ID); w == nil || w.Reason != store.WakeResumed {
		t.Fatalf("@dev not woken on the waiting finding: %+v", wakes(t, a, f.th.ID))
	}

	// Round 4 is the new limit: @lead again; it calls it a loop.
	f.post(t, f.devS, "fixed 4")
	if p := f.pair(t); p.Rounds != 4 || !p.Asked {
		t.Fatalf("round 4: %+v", p)
	}
	loop, err := a.DecideLimit(ctx, f.th.ID, LimitDecision{Reviewer: "@reviewer", Fixer: "@dev", Decision: store.DecisionLoop, Reason: "the same null check back and forth."})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	msgs, _ := a.Store.TaskMessages(ctx, f.th.ID)
	// No question in a channel: @lead's line tags the user, nothing waits on him.
	if q := msgs[len(msgs)-1]; q.Question || q.Body != "@jean @lead paused @reviewer and @dev after 4 rounds, going in circles: the same null check back and forth. How should they go on?" {
		t.Fatalf("loop line = %+v", q)
	}
	// It pings him as an agent's mention does.
	if ns, _ := a.Store.Notifications(ctx, true); len(ns) == 0 || ns[0].Message != SystemAuthor+MentionedYou+msgs[len(msgs)-1].Body || ns[0].TaskID == nil || *ns[0].TaskID != f.th.ID {
		t.Fatalf("loop notification = %+v", ns)
	}
	if p := f.pair(t); !p.Paused {
		t.Fatalf("loop left the pair going: %+v", p)
	}
	paused := f.post(t, f.revS, "@dev finding 5")
	if f.woke(t, f.dev.ID, paused.ID) != nil {
		t.Fatal("a paused pair worked")
	}

	// Jean overrides: two more rounds; @lead is asked to propose an edit.
	n := len(f.leadPrompts())
	o, err := a.Override(ctx, loop.ID, LimitDecision{Decision: store.DecisionProgress, MoreRounds: 2, Reason: "it is converging"})
	if err != nil || o.Override != "progress +2: it is converging" || o.OverriddenAt == nil {
		t.Fatalf("override = %+v, %v", o, err)
	}
	a.Wait()
	lp = f.leadPrompts()
	if len(lp) != n+1 || !strings.Contains(lp[n].Prompt, fmt.Sprintf("Jean overrode your decision #%d", loop.ID)) || !strings.Contains(lp[n].Prompt, "propose_agent (agent_id 1") {
		t.Fatalf("@lead not told of the override: %+v", lp[n:])
	}
	if p := f.pair(t); p.Allowed != 6 || p.Paused {
		t.Fatalf("after the override: %+v", p)
	}

	// Rounds 5 and 6: 6 is twice the limit, the backstop holds the thread.
	f.post(t, f.devS, "fixed 5")
	f.round(t, 6)
	lim, _ := a.Store.Limits(ctx, f.th.ID)
	if !lim.Held || !strings.Contains(lim.HeldReason, "went 6 rounds, the backstop of 2× their limit of 3") {
		t.Fatalf("limits = %+v", lim)
	}
	ds, _ := a.Store.Decisions(ctx, f.ch.ID)
	if len(ds) != 3 || ds[0].Decision != store.DecisionHold || ds[0].Rounds != 6 {
		t.Fatalf("decisions = %+v", ds)
	}
	msgs, _ = a.Store.TaskMessages(ctx, f.th.ID)
	want := fmt.Sprintf("@jean Held (decision #%d): %s. Agents' messages wake nobody here until you let it go (Let go on the thread, or set_limits held false); your own messages still reach them.", ds[0].ID, lim.HeldReason)
	if q := msgs[len(msgs)-1]; q.Question || q.Body != want {
		t.Fatalf("hold line = %+v", q)
	}
	if ns, _ := a.Store.Notifications(ctx, true); len(ns) == 0 || ns[0].Message != SystemAuthor+MentionedYou+want {
		t.Fatalf("hold notification = %+v", ns)
	}
	stuck := f.post(t, f.revS, "@dev finding 7")
	if f.woke(t, f.dev.ID, stuck.ID) != nil {
		t.Fatal("a held thread woke a member")
	}
	// The user's own message still reaches them.
	x := say(t, a, f.th.ID, "@dev just do the null check")
	if f.woke(t, f.dev.ID, x.ID) == nil {
		t.Fatal("the user's message in a held thread woke nobody")
	}
	// Overriding a hold lets the thread go.
	if _, err := a.Override(ctx, ds[0].ID, LimitDecision{Decision: store.DecisionLoop}); !errors.Is(err, ErrBadDecision) {
		t.Fatalf("a hold overridden with loop: %v", err)
	}
	if _, err := a.Override(ctx, ds[0].ID, LimitDecision{Decision: store.DecisionProgress}); err != nil {
		t.Fatal(err)
	}
	if lim, _ := a.Store.Limits(ctx, f.th.ID); lim.Held {
		t.Fatal("still held")
	}
	if p := f.pair(t); p.Allowed != 9 || p.Paused || p.Asked {
		t.Fatalf("after letting go: %+v", p)
	}
	// Jean's own loop decision tags no one: he wrote it.
	if _, err := a.Override(ctx, d.ID, LimitDecision{Decision: store.DecisionLoop, Reason: "enough."}); err != nil {
		t.Fatal(err)
	}
	msgs, _ = a.Store.TaskMessages(ctx, f.th.ID)
	if q := msgs[len(msgs)-1]; q.Question || !strings.HasPrefix(q.Body, "Jean paused @reviewer and @dev") || strings.Contains(q.Body, "@jean") {
		t.Fatalf("Jean's loop line = %+v", q)
	}
	if ns, _ := a.Store.Notifications(ctx, true); len(ns) > 0 && strings.HasPrefix(ns[0].Message, "Channels mentioned you: Jean paused") {
		t.Fatalf("Jean's own line pinged him: %+v", ns[0])
	}
}

// Out of scope opens a follow-up thread in the channel that builds on the
// thread; a channel's own numbers set the limit; past the thread's cost
// limit the backstop holds it.
func TestOutOfScopeLimitsAndCost(t *testing.T) {
	f := newPairFixture(t)
	a, ctx := f.a, context.Background()
	if _, err := a.SetLimits(ctx, store.TaskLimits{TaskID: f.ch.ID, MaxRounds: 1}); err != nil {
		t.Fatal(err)
	}
	f.round(t, 1)
	if p := f.pair(t); !p.Asked {
		t.Fatalf("the channel's limit of 1: %+v", p)
	}
	if _, err := a.DecideLimit(ctx, f.th.ID, LimitDecision{Reviewer: "@reviewer", Fixer: "@dev", Decision: store.DecisionOutOfScope, Reason: "x"}); !errors.Is(err, ErrBadDecision) {
		t.Fatalf("out of scope without a follow-up: %v", err)
	}
	if _, err := a.DecideLimit(ctx, f.th.ID, LimitDecision{Reviewer: "@dev", Fixer: "@reviewer", Decision: store.DecisionLoop, Reason: "x"}); !errors.Is(err, ErrBadDecision) {
		t.Fatalf("a pair that isn't one: %v", err)
	}
	d, err := a.DecideLimit(ctx, f.th.ID, LimitDecision{Reviewer: "@reviewer", Fixer: "@dev", Decision: store.DecisionOutOfScope, Reason: "the API redesign is its own work", FollowUp: "Importer API redesign"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	threads, _, _ := a.Store.ChannelMessages(ctx, f.ch.ID, 0, 100)
	var follow *store.Task
	for _, m := range threads {
		if m.ThreadTaskID != nil && *m.ThreadTaskID != f.th.ID {
			t2, _ := a.Store.Task(ctx, *m.ThreadTaskID)
			follow = &t2
		}
	}
	if follow == nil || follow.Title != "Importer API redesign" || !strings.Contains(follow.Description, "Follow-up of #") || !strings.Contains(d.Reason, fmt.Sprintf("follow-up #%d", follow.ID)) {
		t.Fatalf("follow-up = %+v, decision %+v", follow, d)
	}
	if users, _ := a.Store.ContextUsers(ctx, f.th.ID); !slices.Contains(users, follow.ID) {
		t.Fatalf("the follow-up doesn't build on the thread: %v", users)
	}
	if p := f.pair(t); !p.Paused {
		t.Fatalf("out of scope left the pair going: %+v", p)
	}

	// Cost: the thread's limit is $0.40; its sessions cost more.
	if _, err := a.SetLimits(ctx, store.TaskLimits{TaskID: f.th.ID, CostLimit: 0.4}); err != nil {
		t.Fatal(err)
	}
	a.Store.AddSessionCost(ctx, f.devS.ID, 0.5)
	say(t, a, f.th.ID, "status?")
	lim, _ := a.Store.Limits(ctx, f.th.ID)
	if !lim.Held || !strings.Contains(lim.HeldReason, "past its limit of $0.40") {
		t.Fatalf("cost backstop: %+v", lim)
	}
	if lim, err := a.SetLimits(ctx, store.TaskLimits{TaskID: f.th.ID, CostLimit: 5}); err != nil || lim.Held {
		t.Fatalf("let go by hand: %+v, %v", lim, err)
	}
}
