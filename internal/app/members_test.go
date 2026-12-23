package app

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

func isAttention(q agent.Request) bool {
	return strings.HasPrefix(q.Prompt, "You decide which agents")
}

// attentionFor answers attention calls: engage when the new part of the
// prompt has one of the words; everything else replies "ok".
func attentionFor(r *fakeRunner, words ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result = func(q agent.Request) string {
		if !isAttention(q) {
			return "ok"
		}
		_, fresh, _ := strings.Cut(q.Prompt, "--- new ---")
		for _, w := range words {
			if strings.Contains(fresh, w) {
				var picks []string
				for _, m := range regexp.MustCompile(`<agent handle="(@[^"]+)">`).FindAllStringSubmatch(q.Prompt, -1) {
					picks = append(picks, fmt.Sprintf(`{"member": %q, "why": "%s is mine"}`, m[1], w))
				}
				return "Sure.\n```json\n{\"pick\": [" + strings.Join(picks, ", ") + "], \"why\": \"not mine\"}\n```"
			}
		}
		return `{"pick": [], "why": "not mine"}`
	}
}

func attentionCalls(r *fakeRunner) []agent.Request {
	return slices.DeleteFunc(r.requests(), func(q agent.Request) bool { return !isAttention(q) })
}

func memberApp(t *testing.T) (*App, *fakeRunner, store.Task, store.Agent) {
	t.Helper()
	a, r := newApp(t)
	a.AttentionDelay = 10 * time.Millisecond
	ctx := context.Background()
	ch := newChannel(t, a, "feature")
	ag, err := a.Store.CreateAgent(ctx, store.Agent{Handle: "@reviewer", Role: "reviews PRs", Instructions: "Step in when a PR is opened."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invite(ctx, ch.ID, "@reviewer", nil); err != nil {
		t.Fatal(err)
	}
	a.Wait() // the join line's batch
	return a, r, ch, ag
}

func wakes(t *testing.T, a *App, taskID int64) []store.MemberWake {
	t.Helper()
	ws, err := a.Store.Wakes(context.Background(), taskID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(ws)
	return ws
}

// Attention reads each batch of a channel's and its threads' messages and
// wakes the member only on what is its job; its session gets the new
// messages, knows who it is, and can't start work. A member's own messages
// don't wake it; the user's reply in a thread it works in wakes it without
// attention, and so does its handle.
func TestMemberAttentionAndWork(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r, "PR opened")
	if ws := wakes(t, a, ch.ID); len(ws) != 1 || ws[0].Engage || ws[0].Reason != store.WakeAttention {
		t.Fatalf("join line wakes = %+v", ws)
	}

	// Planning: @lead takes it, the reviewer stays quiet.
	say(t, a, ch.ID, "let's plan the importer")
	a.Wait()
	ws := wakes(t, a, ch.ID)
	if last := ws[len(ws)-1]; last.Engage || last.Why != "not mine" || last.CostUSD != 0.5 || last.AgentID != ag.ID {
		t.Fatalf("planning wake = %+v", last)
	}
	q := attentionCalls(r)[len(attentionCalls(r))-1]
	if q.Model != DefaultAttentionModel || !q.Ask || q.Mode != "" || !strings.Contains(q.Prompt, "reviews PRs") ||
		!strings.Contains(q.Prompt, "Jean (task_message") || !strings.Contains(q.Prompt, "Step in when a PR is opened.") {
		t.Fatalf("attention request = %+v", q)
	}
	if got, _ := a.Store.Agent(ctx, ag.ID); got.CostUSD != 1.0 {
		t.Fatalf("agent cost = %v (two attention calls)", got.CostUSD)
	}

	// A PR opened in a thread: the event wakes the channel's member there.
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	a.recordPR(ctx, th.ID, openedPRs{urls: []string{"https://github.com/acme/app/pull/7"}})
	a.Wait()
	sess, err := a.Store.MemberSession(ctx, ag.ID, th.ID)
	if err != nil || sess.Title != "@reviewer" || sess.Trigger != fmt.Sprintf("agent:%d", ag.ID) {
		t.Fatalf("member session = %+v, %v", sess, err)
	}
	reqs := prompts(r, a, sess.ID)
	if len(reqs) != 1 || !strings.Contains(reqs[0].Prompt, "PR opened: https://github.com/acme/app/pull/7") || !strings.Contains(reqs[0].Prompt, "PR opened is mine") {
		t.Fatalf("member prompt = %+v", reqs)
	}
	note := reqs[0].SystemPrompt
	if !strings.Contains(note, "You are @reviewer") || !strings.Contains(note, "Step in when a PR is opened.") || !strings.Contains(note, "You may not start work yourself") {
		t.Fatalf("member note = %s", note)
	}
	if !slices.Contains(reqs[0].DisallowedTools, "mcp__assistant__create_task") {
		t.Fatalf("a member that may not start work has %v", reqs[0].DisallowedTools)
	}
	if m, _ := a.Store.ChannelMember(ctx, ch.ID, ag.ID); m.SessionID != nil {
		t.Fatalf("the channel membership got the thread's session: %+v", m)
	}
	// Its turn leaves the thread's status alone.
	if got, _ := a.Store.Task(ctx, th.ID); got.Status != store.TaskBacklog {
		t.Fatalf("thread status = %s", got.Status)
	}

	// Its own message wakes nobody (it is the only member).
	n := len(attentionCalls(r))
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &sess.ID, Body: "Found 2 issues, PR opened is fine"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if len(attentionCalls(r)) != n {
		t.Fatal("a member's own message went to its attention")
	}

	// The user writes in the thread (it has a go) where it alone works: woken
	// without attention, in the same session.
	if err := a.Store.SetGo(ctx, store.Go{TaskID: th.ID}); err != nil {
		t.Fatal(err)
	}
	say(t, a, th.ID, "can you look again?")
	a.Wait()
	if len(attentionCalls(r)) != n {
		t.Fatal("a reply where it works went through attention")
	}
	ws = wakes(t, a, th.ID)
	if last := ws[len(ws)-1]; last.Reason != store.WakeFollowed || !last.Engage || *last.SessionID != sess.ID {
		t.Fatalf("followed wake = %+v", last)
	}
	reqs = prompts(r, a, sess.ID)
	if last := reqs[len(reqs)-1]; !strings.Contains(last.Prompt, "can you look again?") || strings.Contains(last.Prompt, "Found 2 issues") || last.ResumeID == "" {
		t.Fatalf("followed prompt = %+v", last)
	}

	// Its handle wakes it in the channel without attention.
	say(t, a, ch.ID, "@reviewer what do you think of the plan?")
	a.Wait()
	if len(attentionCalls(r)) != n {
		t.Fatal("a mention went through attention")
	}
	csess, err := a.Store.MemberSession(ctx, ag.ID, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := a.Store.ChannelMember(ctx, ch.ID, ag.ID); m.SessionID == nil || *m.SessionID != csess.ID {
		t.Fatalf("channel membership session = %+v", m)
	}
	cp := prompts(r, a, csess.ID)
	if len(cp) != 1 || !strings.Contains(cp[0].Prompt, "what do you think of the plan?") || !strings.Contains(cp[0].Prompt, "let's plan the importer") {
		t.Fatalf("channel member prompt (with the earlier messages) = %+v", cp)
	}
}

// The daily cap passes a member over; a paused agent isn't woken at all; a
// mention of its team wakes it too; an agent that may start work keeps the
// tools.
func TestMemberCapsAndPause(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	a.MemberDailyTurns = 1
	say(t, a, ch.ID, "@reviewer one")
	a.Wait()
	say(t, a, ch.ID, "@reviewer two")
	a.Wait()
	ws := wakes(t, a, ch.ID)
	if last := ws[len(ws)-1]; last.Reason != store.WakeCapped || last.Engage || !strings.Contains(last.Why, "took its 1 turns today") {
		t.Fatalf("capped wake = %+v", last)
	}
	sess, _ := a.Store.MemberSession(ctx, ag.ID, ch.ID)
	if got := prompts(r, a, sess.ID); len(got) != 1 {
		t.Fatalf("a capped member worked: %d prompts", len(got))
	}

	a.MemberDailyTurns = 0
	ag.Paused = true
	a.Store.UpdateAgent(ctx, ag)
	n := len(wakes(t, a, ch.ID))
	say(t, a, ch.ID, "@reviewer three")
	a.Wait()
	if len(wakes(t, a, ch.ID)) != n {
		t.Fatal("a paused agent was woken")
	}

	// A team's handle wakes its agents.
	ag.Paused, ag.CanStartWork = false, true
	a.Store.UpdateAgent(ctx, ag)
	dev, _ := a.Store.CreateAgent(ctx, store.Agent{Handle: "@dev"})
	if _, err := a.Store.SaveTeam(ctx, store.Team{Handle: "@coding", Agents: []int64{dev.ID}, Playbook: "dev builds"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invite(ctx, ch.ID, "@coding", nil); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	say(t, a, ch.ID, "@coding please start")
	a.Wait()
	ds, err := a.Store.MemberSession(ctx, dev.ID, ch.ID)
	if err != nil {
		t.Fatalf("team mention: %v", err)
	}
	q := prompts(r, a, ds.ID)[0]
	if !strings.Contains(q.SystemPrompt, "@coding's playbook") || !strings.Contains(q.SystemPrompt, "dev builds") {
		t.Fatalf("team member note = %s", q.SystemPrompt)
	}
	// @reviewer may start work now: the tools are its.
	say(t, a, ch.ID, "@reviewer four")
	a.Wait()
	rq := prompts(r, a, sess.ID)
	if last := rq[len(rq)-1]; slices.Contains(last.DisallowedTools, "mcp__assistant__create_task") || !strings.Contains(last.SystemPrompt, "You may start work yourself") {
		t.Fatalf("a member that may start work: %+v", last)
	}
}

// Members that engage on the user's message in a channel speak after
// @lead's turn on it.
func TestLeadAnswersFirst(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	release := make(chan struct{})
	var once sync.Once
	attentionFor(r, "importer")
	base := r.result
	r.mu.Lock()
	r.result = func(q agent.Request) string {
		if strings.Contains(q.SystemPrompt, "You are @lead") {
			<-release
		}
		return base(q)
	}
	r.mu.Unlock()
	x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: "who reviews the importer?"}, PostOpts{})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		ws := wakes(t, a, ch.ID)
		if len(ws) > 0 && ws[len(ws)-1].UptoMessageID == x.ID {
			t.Fatalf("the member worked before @lead's turn ended: %+v", ws[len(ws)-1])
		}
		a.mu.Lock()
		waiting := len(a.afterLead[x.Routed.SessionID])
		a.mu.Unlock()
		if waiting == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the member's work never waited for @lead")
		}
		time.Sleep(5 * time.Millisecond)
	}
	once.Do(func() { close(release) })
	a.Wait()
	if _, err := a.Store.MemberSession(ctx, ag.ID, ch.ID); err != nil {
		t.Fatalf("the member did not work after @lead: %v", err)
	}
}

func TestParseAttention(t *testing.T) {
	for in, want := range map[string]int{`{"pick": [{"member": "@a", "why": "x"}, {"member": "@b"}], "why": "y"}`: 2, "Here:\n{\"pick\":[],\"why\":\"no\"}\n": 0} {
		got, why, err := parseAttention(in)
		if err != nil || len(got) != want || why == "" {
			t.Errorf("parseAttention(%q) = %v, %q, %v", in, got, why, err)
		}
	}
	for _, in := range []string{"yes", `{"why": "x"}`, "{nope}", `{"pick": "@a"}`} {
		if _, _, err := parseAttention(in); err == nil {
			t.Errorf("parseAttention(%q) took it", in)
		}
	}
	for _, c := range []struct {
		body string
		want bool
	}{{"@qa look", true}, {"hey @QA.", true}, {"@qa-2 look", false}, {"mail@qa.io", false}, {"(@qa)", true}} {
		if got := mentions([]store.TaskMessage{{Body: c.body}}, "@qa"); got != c.want {
			t.Errorf("mentions(%q) = %v", c.body, got)
		}
	}
}

// Events go to threads with members only.
func TestMemberEvents(t *testing.T) {
	a, _, ch, _ := memberApp(t)
	ctx := context.Background()
	lone, _ := a.Store.CreateTask(ctx, store.Task{Title: "Alone"})
	a.memberEvent(ctx, lone.ID, "PR opened: x")
	if msgs, _ := a.Store.TaskMessages(ctx, lone.ID); len(msgs) != 0 {
		t.Fatalf("event on a task without members: %+v", msgs)
	}
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", ParentID: &ch.ID})
	a.memberEvent(ctx, th.ID, "Workflow step \"Implement\": pass")
	a.Wait()
	msgs, _ := a.Store.TaskMessages(ctx, th.ID)
	if len(msgs) != 1 || msgs[0].Author != SystemAuthor {
		t.Fatalf("thread events = %+v", msgs)
	}
}

// Work in a thread goes to the channel's members: the user's message in a
// thread with no session of its own starts none (the members, who follow
// the thread, take it; a mention wakes them); once every member is paused,
// a session is started as before. A thread that already has a session
// keeps getting the messages.
func TestThreadMessageGoesToMembers(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})

	x := say(t, a, th.ID, "@reviewer look at the importer")
	a.Wait()
	if x.Routed == nil || !x.Routed.Members || x.Routed.SessionID != 0 || x.Routed.Started {
		t.Fatalf("routed = %+v", x.Routed)
	}
	sessions, _ := a.Store.Sessions(ctx, th.ID, "")
	if len(sessions) != 1 || !IsMemberSession(sessions[0]) || store.AgentOfSession(sessions[0]) != ag.ID {
		t.Fatalf("thread sessions = %+v", sessions)
	}

	paused := ag
	paused.Paused = true
	if _, err := a.Store.UpdateAgent(ctx, paused); err != nil {
		t.Fatal(err)
	}
	x = say(t, a, th.ID, "nobody's here, then")
	a.Wait()
	if x.Routed == nil || x.Routed.Members || !x.Routed.Started {
		t.Fatalf("routed with the member paused = %+v", x.Routed)
	}
	work := x.Routed.SessionID

	paused.Paused = false
	if _, err := a.Store.UpdateAgent(ctx, paused); err != nil {
		t.Fatal(err)
	}
	x = say(t, a, th.ID, "and the CSV")
	a.Wait()
	if x.Routed == nil || x.Routed.SessionID != work || x.Routed.Members {
		t.Fatalf("routed to the thread's session = %+v", x.Routed)
	}
}

// A member's session on the channel answers in the thread of the message it
// was woken for. The user's replies there go on in that session, each once,
// whether its message named @jean or not: no second session of the agent
// starts on the thread, and @lead isn't given the answer (task #602).
func TestThreadStaysWithChannelSession(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	idea := say(t, a, ch.ID, "@reviewer look at the importer")
	a.Wait()
	sess, err := a.Store.MemberSession(ctx, ag.ID, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	post := func(body string) int64 {
		t.Helper()
		x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &sess.ID, Body: body}, PostOpts{})
		if err != nil {
			t.Fatal(err)
		}
		a.Wait()
		return x.TaskID
	}
	th := post("Done, @jean: is the CSV in scope?")
	if root, _ := a.Store.TaskMessage(ctx, idea.ID); root.ThreadTaskID == nil || *root.ThreadTaskID != th {
		t.Fatalf("answered in %d, root %+v", th, root)
	}
	lead := len(prompts(r, a, idea.Routed.SessionID))
	a.MemberDailyTurns = 1 // reached: an answer to its question still gets through
	reply := func(body string) {
		t.Helper()
		n := len(prompts(r, a, sess.ID))
		x := say(t, a, th, body)
		a.Wait()
		got := prompts(r, a, sess.ID)
		if len(got) != n+1 || strings.Count(got[n].Prompt, body) != 1 ||
			!strings.Contains(got[n].Prompt, fmt.Sprintf(MemberInThread, th, sess.ID)) {
			t.Fatalf("%q: the session got %d prompts, want 1 more than %d", body, len(got), n)
		}
		if ss, _ := a.Store.Sessions(ctx, th, ""); len(ss) != 0 {
			t.Fatalf("%q started sessions on the thread: %+v", body, ss)
		}
		ws := wakes(t, a, th)
		if last := ws[len(ws)-1]; !last.Engage || last.UptoMessageID != x.ID || *last.SessionID != sess.ID {
			t.Fatalf("%q: wake = %+v", body, last)
		}
	}
	reply("yes, the CSV too")
	if got := len(prompts(r, a, idea.Routed.SessionID)); got != lead {
		t.Fatalf("@lead got the answer: %d prompts, had %d", got, lead)
	}
	a.MemberDailyTurns = 0
	post("Started on the CSV.")
	reply("and the XLSX") // names no one: it follows the thread
	reply("@reviewer and the PDF")

	// Paused, it isn't woken: the answer to its question goes to it directly.
	post("PDF done, @jean?")
	ag.Paused = true
	if _, err := a.Store.UpdateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	if x := say(t, a, th, "great"); x.Routed == nil || x.Routed.SessionID != sess.ID {
		t.Fatalf("paused: routed %+v", x.Routed)
	}
}

// Each member that wrote in a thread gets the user's reply once, in its own
// session there, and a session on the thread keeps it.
func TestThreadReplyWakesEachAgentOnce(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	say(t, a, th.ID, "@reviewer look")
	a.Wait()
	sess, err := a.Store.MemberSession(ctx, ag.ID, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &sess.ID, Body: "@jean merge it?"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	say(t, a, th.ID, "yes, merge")
	a.Wait()
	got := prompts(r, a, sess.ID)
	if len(got) != 2 || !strings.Contains(got[1].Prompt, "yes, merge") || strings.Contains(got[1].Prompt, "Answer in that thread") {
		t.Fatalf("prompts = %+v", got)
	}
	if ss, _ := a.Store.Sessions(ctx, th.ID, ""); len(ss) != 1 {
		t.Fatalf("sessions = %+v", ss)
	}
}

// The user's reply in a reply thread with a go but no session goes to its members;
// @lead gets it only when none of them takes it, or when it names @lead, so
// the two never start on the same thing (task #602).
func TestReplyThreadMembersBeforeLead(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r, "importer")
	lead := say(t, a, ch.ID, "hello").Routed.SessionID
	a.Wait()
	root, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "Deploy is done."}, PostOpts{TopLevel: true})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	leadGot := func(body string) int {
		n := 0
		for _, q := range prompts(r, a, lead) {
			n += strings.Count(q.Prompt, body)
		}
		return n
	}

	// Without a go @lead conducts: it gets it at once.
	first := replyInThread(t, a, root.ID, "well done")
	if rt := first.Message.Routed; rt == nil || rt.SessionID != lead || leadGot("well done") != 1 {
		t.Fatalf("without a go routed = %+v", rt)
	}
	if err := a.Store.SetGo(ctx, store.Go{TaskID: first.TaskID}); err != nil {
		t.Fatal(err)
	}

	// No member's job: @lead gets it, once, and its 👀 is on it.
	x := replyInThread(t, a, root.ID, "did it take long?")
	if x.Message.Routed == nil || !x.Message.Routed.Members {
		t.Fatalf("routed = %+v", x.Message.Routed)
	}
	if n := leadGot("did it take long?"); n != 1 {
		t.Fatalf("@lead got it %d times", n)
	}
	if m, _ := a.Store.TaskMessage(ctx, x.Message.ID); len(m.Reactions) != 1 || !slices.Contains(m.Reactions[0].By, LeadTitle) {
		t.Fatalf("reactions = %+v", m.Reactions)
	}

	// A member's job, by attention, then because it follows: @lead isn't given it.
	for _, body := range []string{"fix the importer", "and the CSV"} {
		say(t, a, x.TaskID, body)
		a.Wait()
		if n := leadGot(body); n != 0 {
			t.Fatalf("@lead got %q too", body)
		}
		sess, err := a.Store.MemberSession(ctx, ag.ID, x.TaskID)
		if err != nil || !strings.Contains(lastPrompt(t, r, a, sess.ID), body) {
			t.Fatalf("%q: member session %+v, %v", body, sess, err)
		}
	}

	// Named, @lead gets it at once.
	if y := say(t, a, x.TaskID, "@lead what is left?"); y.Routed == nil || y.Routed.SessionID != lead {
		t.Fatalf("@lead named: %+v", y.Routed)
	}
	a.Wait()
	if n := leadGot("what is left?"); n != 1 {
		t.Fatalf("@lead, named, got it %d times", n)
	}

	// A member past its cap doesn't take it: @lead does.
	a.MemberDailyTurns = 1
	say(t, a, x.TaskID, "the XLSX importer as well")
	a.Wait()
	if n := leadGot("the XLSX importer as well"); n != 1 {
		t.Fatalf("with the member capped @lead got it %d times", n)
	}
}

// A member woken on a channel's message after @lead handed it work in a
// thread is told of that thread; work handed before the message isn't named.
func TestMemberKnowsWhatLeadHanded(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	lead := say(t, a, ch.ID, "hello").Routed.SessionID
	a.Wait()
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Clickable names", ParentID: &ch.ID})
	ask, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: "make names clickable"})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.handedByLead(ctx, ag, ch, ask.ID); got != "" {
		t.Fatalf("nothing handed: %q", got)
	}
	handed, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &lead, Body: "@reviewer build this"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	want := fmt.Sprintf(HandedByLead, fmt.Sprintf("thread #%d %q", th.ID, th.Title))
	if got := a.handedByLead(ctx, ag, ch, ask.ID); got != want {
		t.Fatalf("handed = %q, want %q", got, want)
	}
	if got := a.handedByLead(ctx, ag, ch, handed.ID); got != "" {
		t.Fatalf("handed before the message: %q", got)
	}
	a.work(ctx, ag, ch, "#feature", store.MemberWake{AgentID: ag.ID, TaskID: ch.ID, ChannelID: ch.ID, UptoMessageID: ask.ID, Reason: store.WakeAttention, Why: "mine"}, ask.ID)
	a.Wait()
	sess, err := a.Store.MemberSession(ctx, ag.ID, ch.ID)
	if err != nil || !strings.Contains(lastPrompt(t, r, a, sess.ID), want) {
		t.Fatalf("prompt lacks the thread: %v", err)
	}
}

// teamThread is a thread with a go in which @reviewer, @dev and @qa have all
// worked, @qa last; answer sets the attention call's reply.
func teamThread(t *testing.T) (a *App, r *fakeRunner, th store.Task, lead int64, sessions map[string]int64, answer func(string)) {
	t.Helper()
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	ids := map[string]int64{"@reviewer": ag.ID}
	for _, h := range []string{"@dev", "@qa"} {
		x, err := a.Store.CreateAgent(ctx, store.Agent{Handle: h, Role: "the " + h})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Invite(ctx, ch.ID, h, nil); err != nil {
			t.Fatal(err)
		}
		ids[h] = x.ID
	}
	lead = say(t, a, ch.ID, "hello").Routed.SessionID
	a.Wait()
	th, err := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.SetGo(ctx, store.Go{TaskID: th.ID}); err != nil {
		t.Fatal(err)
	}
	say(t, a, th.ID, "@reviewer @dev @qa hello")
	a.Wait()
	sessions = map[string]int64{}
	for _, h := range []string{"@reviewer", "@dev", "@qa"} {
		s, err := a.Store.MemberSession(ctx, ids[h], th.ID)
		if err != nil {
			t.Fatal(err)
		}
		sessions[h] = s.ID
		if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &s.ID, Body: "hi from " + h}, PostOpts{}); err != nil {
			t.Fatal(err)
		}
		a.Wait()
	}
	return a, r, th, lead, sessions, func(reply string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.result = func(q agent.Request) string {
			if isAttention(q) {
				return reply
			}
			return "ok"
		}
	}
}

// The user's message in a thread where several members work wakes one, picked
// in one call; with none fit @lead gets it, and when the call fails the one
// who wrote last. A mention or an answer needs no call and wakes no one else
// (task #619).
func TestThreadMessageWakesOne(t *testing.T) {
	a, r, th, lead, sessions, answer := teamThread(t)
	who := func(body string) (out []string) {
		for h, id := range map[string]int64{"@dev": sessions["@dev"], "@lead": lead, "@qa": sessions["@qa"], "@reviewer": sessions["@reviewer"]} {
			for _, q := range prompts(r, a, id) {
				if strings.Contains(q.Prompt[strings.LastIndex(q.Prompt, "New since")+1:], body) || (h == "@lead" && strings.Contains(q.Prompt, body)) {
					out = append(out, h)
					break
				}
			}
		}
		slices.Sort(out)
		return out
	}
	for _, c := range []struct {
		body, reply, want string
		calls             int
	}{
		{"and the CSV", `{"pick": [{"member": "@dev", "why": "it builds"}, {"member": "@qa", "why": "it tests"}], "why": "not theirs"}`, "@dev", 1},
		{"how is the weather", `{"pick": [], "why": "nobody's"}`, "@lead", 1},
		{"go on then", "no idea", "@qa", 1},
		{"@reviewer look again", `{"pick": [{"member": "@dev", "why": "x"}], "why": "y"}`, "@reviewer", 0},
		{"@lead what is left", `{"pick": [{"member": "@dev", "why": "x"}], "why": "y"}`, "@lead", 0},
	} {
		answer(c.reply)
		n := len(attentionCalls(r))
		x := say(t, a, th.ID, c.body)
		a.Wait()
		if got := strings.Join(who(c.body), " "); got != c.want {
			t.Errorf("%q woke %s, want %s", c.body, got, c.want)
		}
		calls := attentionCalls(r)[n:]
		if len(calls) != c.calls {
			t.Errorf("%q: %d attention calls, want %d", c.body, len(calls), c.calls)
		}
		if c.calls == 0 {
			continue
		}
		if p := calls[0].Prompt; !strings.Contains(p, "Pick the ONE agent") || !strings.Contains(p, "write before him was @qa.") {
			t.Errorf("%q: prompt %s", c.body, p)
		}
		var cost float64
		for _, w := range wakes(t, a, th.ID) {
			if w.UptoMessageID == x.ID {
				cost += w.CostUSD
			}
		}
		if cost < 0.49 || cost > 0.51 {
			t.Errorf("%q: the wakes cost %v, want the one call's 0.5", c.body, cost)
		}
	}

	// An answer to a member's @jean goes to that member alone.
	dev := sessions["@dev"]
	answer(`{"pick": [], "why": "no"}`)
	if _, err := a.PostTaskMessage(context.Background(), store.TaskMessage{TaskID: th.ID, SessionID: &dev, Body: "@jean XLSX too?"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	n := len(attentionCalls(r))
	say(t, a, th.ID, "sure, both")
	a.Wait()
	if got := strings.Join(who("sure, both"), " "); got != "@dev" || len(attentionCalls(r)) != n {
		t.Errorf("the answer woke %s, with %d calls", got, len(attentionCalls(r))-n)
	}
}

// An agent's message is read by one call for all the other members, which may
// pick more than one, never its writer (task #619).
func TestAgentMessageWakesThoseWithWork(t *testing.T) {
	a, r, th, _, sessions, answer := teamThread(t)
	answer(`{"pick": [{"member": "@reviewer", "why": "a PR to review"}, {"member": "@qa", "why": "a change to test"}, {"member": "@dev", "why": "own"}], "why": "no"}`)
	n := len(attentionCalls(r))
	dev := sessions["@dev"]
	x, err := a.Store.AddTaskMessage(context.Background(), store.TaskMessage{TaskID: th.ID, SessionID: &dev, Body: "Done: PR 7"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	calls := attentionCalls(r)[n:]
	if len(calls) != 1 || strings.Contains(calls[0].Prompt, `handle="@dev"`) || !strings.Contains(calls[0].Prompt, "Pick each agent") {
		t.Fatalf("calls = %+v", calls)
	}
	var woke int
	for _, w := range wakes(t, a, th.ID) {
		if w.UptoMessageID == x.ID && w.Engage {
			woke++
			if *w.SessionID != sessions["@reviewer"] && *w.SessionID != sessions["@qa"] {
				t.Errorf("woke session %d", *w.SessionID)
			}
		}
	}
	if woke != 2 {
		t.Fatalf("%d woken, want 2", woke)
	}
}

// Before the go @lead conducts the thread: the user's message goes to it, not
// to a member that wrote there as well (task #619).
func TestMessageGivenToLeadWakesNoMember(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	a.HoldMessages = true
	lead := say(t, a, ch.ID, "hello")
	a.Wait()
	sess, err := a.Store.LeadSession(ctx, ch.ID)
	if err != nil {
		t.Fatalf("lead for %+v: %v", lead.Routed, err)
	}
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Importer", ParentID: &ch.ID})
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &sess.ID, Body: "@reviewer what do you think?"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	member, err := a.Store.MemberSession(ctx, ag.ID, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := len(prompts(r, a, member.ID))
	say(t, a, th.ID, "it is about the CSV")
	a.Wait()
	if got := lastPrompt(t, r, a, sess.ID); !strings.Contains(got, "it is about the CSV") {
		t.Fatalf("@lead got %s", got)
	}
	if got := len(prompts(r, a, member.ID)); got != n {
		t.Fatal("the member was woken too")
	}
}
