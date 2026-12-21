package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

// say posts the user's message on the task and returns where it went.
func say(t *testing.T, a *App, taskID int64, body string) PostedMessage {
	t.Helper()
	x, err := a.PostTaskMessage(context.Background(), store.TaskMessage{TaskID: taskID, Body: body}, PostOpts{})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	return x
}

func newChannel(t *testing.T, a *App, name string) store.Task {
	t.Helper()
	ch, err := a.Store.CreateChannel(context.Background(), store.NewChannel{Name: name, Topic: "the forecast"})
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// prompts are the prompts the session got, in order.
func prompts(r *fakeRunner, a *App, sessionID int64) []agent.Request {
	var out []agent.Request
	for _, q := range r.requests() {
		if strings.Contains(q.SystemPrompt, fmt.Sprintf("session_id %d)", sessionID)) {
			out = append(out, q)
		}
	}
	return out
}

// The user's first message in a channel starts its @lead with it; the next
// goes to the same session. The lead knows what it is from its system
// prompt, and its turns leave the channel's status alone.
func TestChannelMessageGoesToLead(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "budget-forecast")

	x := say(t, a, ch.ID, "what is the forecast based on?")
	if x.Routed == nil || !x.Routed.Started || x.Routed.SessionID == 0 || x.Routed.Error != "" {
		t.Fatalf("routed = %+v", x.Routed)
	}
	lead, _ := a.Store.Session(ctx, x.Routed.SessionID)
	if lead.TaskID != ch.ID || lead.Trigger != LeadTrigger || lead.Title != LeadTitle {
		t.Fatalf("lead = %+v", lead)
	}
	reqs := r.requests()
	want := fmt.Sprintf(LeadStart, "budget-forecast") + "\n\n" + fmt.Sprintf(LeadMessage, "budget-forecast", x.ID, "what is the forecast based on?")
	note := fmt.Sprintf(LeadNote, "budget-forecast", ch.ID, lead.ID, ch.ProjectID) + a.leadAgentNote(ctx, ch, lead.ID)
	if len(reqs) != 1 || reqs[0].Prompt != want || !strings.HasSuffix(reqs[0].SystemPrompt, note) || !strings.Contains(note, "out of scope") {
		t.Fatalf("requests = %+v", reqs)
	}
	// Work goes to the channel's members; only Jean starts a workflow.
	if !strings.Contains(note, "Hand the work to the channel's members") || !strings.Contains(note, "You can't start a workflow in Channels (start_workflow, ready: true): only Jean starts one there") ||
		!strings.Contains(note, "With no member fit for the work, start_session") {
		t.Fatalf("lead note = %s", note)
	}

	y := say(t, a, ch.ID, "and split it by team")
	if y.Routed == nil || y.Routed.SessionID != lead.ID || y.Routed.Started {
		t.Fatalf("routed = %+v", y.Routed)
	}
	reqs = r.requests()
	if len(reqs) != 2 || reqs[1].ResumeID != "claude-1" || reqs[1].Prompt != fmt.Sprintf(LeadMessage, "budget-forecast", y.ID, "and split it by team") {
		t.Fatalf("requests = %+v", reqs)
	}
	if got, _ := a.Store.Task(ctx, ch.ID); got.StoredStatus != ch.StoredStatus {
		t.Fatalf("channel status %q, was %q", got.StoredStatus, ch.StoredStatus)
	}
	// A message while it works is queued for it.
	r.block = make(chan struct{})
	if _, err := a.SendMessage(ctx, lead.ID, "busy"); err != nil {
		t.Fatal(err)
	}
	z, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: "and by month"}, PostOpts{})
	if err != nil || z.Routed == nil || !z.Routed.Queued || z.Routed.SessionID != lead.ID {
		t.Fatalf("routed = %+v, %v", z.Routed, err)
	}
	close(r.block)
	a.Wait()
}

// Only the user's messages that answer nothing are routed: a session's,
// a Slack author's and an answer to a question are not, and nor is a
// message on a task in no channel.
func TestRouteOnlyUsersMessages(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ideas")
	other, _ := a.Store.CreateTask(ctx, store.Task{Title: "Loose"})
	if x := say(t, a, other.ID, "note to self"); x.Routed != nil {
		t.Fatalf("routed = %+v", x.Routed)
	}
	if x := say(t, a, ch.ID, "hi"); x.Routed == nil {
		t.Fatal("the user's message went to no @lead")
	}
	asker, err := a.StartSession(ctx, StartOpts{TaskID: ch.ID, Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	n := len(r.requests())
	if y, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &asker.ID, Body: "On it."}, PostOpts{TopLevel: true}); err != nil || y.Routed != nil {
		t.Fatalf("routed = %+v, %v", y, err)
	}
	// A question asked before Channels asked by @jean.
	if _, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &asker.ID, Body: "Which team first?", Question: true}); err != nil {
		t.Fatal(err)
	}
	ans := say(t, a, ch.ID, "sales")
	if ans.Routed != nil || ans.AnsweredID == nil {
		t.Fatalf("answer = %+v", ans)
	}
	if reqs := r.requests(); len(reqs) != n+1 || !strings.HasPrefix(reqs[n].Prompt, "The user answered your question") {
		t.Fatalf("requests = %+v", reqs[n:])
	}
	if _, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Author: "Ana", Body: "from Slack"}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if len(r.requests()) != n+1 {
		t.Fatal("a Slack author's message was routed")
	}
}

// The @lead starts a thread as its note says: a sub-task of the channel
// that builds on it, whose root message is the lead's in the channel; the
// thread's session reports back to the lead and posts in the thread; the
// user's reply in the thread goes to that session, not to the lead.
func TestLeadStartsThread(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "budget-forecast")
	lead := say(t, a, ch.ID, "please fix the rounding in the export").Routed.SessionID

	// What the lead does with create_task and start_session.
	th, err := a.Store.CreateTask(ctx, store.Task{Title: "Fix export rounding", Kind: "coding", ParentID: &ch.ID, ContextFrom: []int64{ch.ID},
		Description: "Jean asked in #budget-forecast to fix the rounding in the export.", RootBy: &lead})
	if err != nil {
		t.Fatal(err)
	}
	msgs, _, err := a.Store.ChannelMessages(ctx, ch.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(msgs, func(m store.ChannelMessage) bool { return m.ThreadTaskID != nil && *m.ThreadTaskID == th.ID })
	if i < 0 || msgs[i].SessionID == nil || *msgs[i].SessionID != lead || msgs[i].Body != fmt.Sprintf("#%d Fix export rounding", th.ID) {
		t.Fatalf("channel messages = %+v", msgs)
	}
	if got, _ := a.Store.Task(ctx, th.ID); !slices.Equal(got.ContextFrom, []int64{ch.ID}) || got.ParentID == nil || *got.ParentID != ch.ID {
		t.Fatalf("thread = %+v", got)
	}
	work, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "fix it", ReportTo: &lead})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	sys := prompts(r, a, work.ID)
	if len(sys) != 1 || !strings.HasSuffix(sys[0].SystemPrompt, fmt.Sprintf(ThreadNote, "budget-forecast", ch.ID)) {
		t.Fatalf("thread session requests = %+v", sys)
	}
	if rs := reports(r); len(rs) != 1 || !strings.Contains(rs[0], fmt.Sprintf("Session #%d", work.ID)) || !strings.Contains(rs[0], "finished") {
		t.Fatalf("reports = %q", rs)
	}
	// The thread session's message lands in the thread.
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &work.ID, Body: "Fixed: rounding is half-even now."}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	thread, err := a.Store.Thread(ctx, th.ID)
	if err != nil || len(thread.Replies) != 1 || thread.Root == nil || *thread.Root.ThreadTaskID != th.ID {
		t.Fatalf("thread = %+v, %v", thread, err)
	}

	n := len(prompts(r, a, lead))
	x := say(t, a, th.ID, "also the CSV, please")
	if x.Routed == nil || x.Routed.SessionID != work.ID || x.Routed.Started {
		t.Fatalf("routed = %+v", x.Routed)
	}
	got := prompts(r, a, work.ID)
	if last := got[len(got)-1]; last.Prompt != fmt.Sprintf(ThreadMessage, "budget-forecast", "also the CSV, please") || last.ResumeID == "" {
		t.Fatalf("thread session got %q", last.Prompt)
	}
	// Its report went to the lead; the user's message itself did not.
	for _, q := range prompts(r, a, lead)[n:] {
		if strings.Contains(q.Prompt, "also the CSV") && !strings.HasPrefix(q.Prompt, "Session #") {
			t.Fatalf("the lead got the thread's message: %q", q.Prompt)
		}
	}
}

// A thread with no session gets one for the user's message: the task's
// brief and the message, reporting to the channel's @lead.
func TestThreadMessageStartsSession(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	lead := say(t, a, ch.ID, "hello").Routed.SessionID
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Rotate keys", Description: "the old ones expire", ParentID: &ch.ID})

	x := say(t, a, th.ID, "do it today")
	if x.Routed == nil || !x.Routed.Started {
		t.Fatalf("routed = %+v", x.Routed)
	}
	sess, _ := a.Store.Session(ctx, x.Routed.SessionID)
	if sess.TaskID != th.ID || sess.ReportTo == nil || *sess.ReportTo != lead {
		t.Fatalf("session = %+v", sess)
	}
	got := prompts(r, a, sess.ID)
	if len(got) != 1 || !strings.Contains(got[0].Prompt, "the old ones expire") || !strings.HasSuffix(got[0].Prompt, fmt.Sprintf(ThreadMessage, "ops", "do it today")) {
		t.Fatalf("prompt = %+v", got)
	}
	eventually(t, "the report", func() bool { return len(reports(r)) == 1 })
}

// While a thread's workflow runs, the user's message goes to its
// conversation; once the workflow is done, the channel's @lead hears of it.
func TestThreadWorkflow(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	lead := say(t, a, ch.ID, "hello").Routed.SessionID
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Plan the move", ParentID: &ch.ID})
	run, err := a.StartWorkflow(ctx, th.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run, _ = a.Store.WorkflowRun(ctx, run.ID)
	conv := run.Steps[0]
	if conv.SessionID == nil {
		t.Fatalf("run = %+v", run)
	}
	x := say(t, a, th.ID, "start with the database")
	if x.Routed == nil || x.Routed.SessionID != *conv.SessionID {
		t.Fatalf("routed = %+v", x.Routed)
	}
	n := len(prompts(r, a, lead))
	if err := a.FinishConversation(ctx, conv.ID); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	got := prompts(r, a, lead)[n:]
	if len(got) != 1 || !strings.HasPrefix(got[0].Prompt, fmt.Sprintf("[#ops] Thread #%d %q: Workflow", th.ID, "Plan the move")) {
		t.Fatalf("lead got %+v", got)
	}
}

// A @lead whose context passes the limit hands off once it is idle (never
// after its first turn, or a new one full already would loop): it writes a
// brief, and a new @lead (its child) starts from the channel's digest and
// the brief; the channel's messages go to the new one.
func TestLeadHandoff(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	a.LeadContextLimit = 1000
	ch := newChannel(t, a, "budget-forecast")
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Fix export rounding", ParentID: &ch.ID})
	r.usageFor = func(q agent.Request) []int {
		switch {
		case strings.HasPrefix(q.Prompt, "[#budget-forecast] Jean") && strings.Contains(q.Prompt, "split the forecast"):
			return []int{5000} // the first lead's context is full
		case strings.HasPrefix(q.Prompt, fmt.Sprintf(LeadHandoffIntro, "budget-forecast")):
			return []int{5000} // so is the new one's, but after its first turn it stays
		}
		return []int{10}
	}
	r.result = func(q agent.Request) string {
		if q.Prompt == HandoffPrompt {
			return "BRIEF: Jean wants the forecast split by team."
		}
		return "ok"
	}
	old := say(t, a, ch.ID, "hello").Routed.SessionID
	if s, _ := a.Store.LeadSession(ctx, ch.ID); s.ID != old {
		t.Fatal("handed off after its first turn")
	}
	say(t, a, ch.ID, "split the forecast by team")
	var next store.Session
	eventually(t, "the new lead", func() bool {
		s, err := a.Store.LeadSession(ctx, ch.ID)
		next = s
		return err == nil && s.ID != old && s.Status == store.StatusIdle
	})
	if next.ParentID == nil || *next.ParentID != old || next.Trigger != LeadTrigger || next.Title != LeadTitle {
		t.Fatalf("new lead = %+v", next)
	}
	got := prompts(r, a, next.ID)
	if len(got) != 1 {
		t.Fatalf("new lead requests = %+v", got)
	}
	p := got[0].Prompt
	for _, want := range []string{fmt.Sprintf(LeadHandoffIntro, "budget-forecast"), "Topic: the forecast", "split the forecast by team",
		fmt.Sprintf("#%d Fix export rounding", th.ID), "BRIEF: Jean wants", LeadHandoffEnd} {
		if !strings.Contains(p, want) {
			t.Fatalf("handoff prompt lacks %q:\n%s", want, p)
		}
	}
	if x := say(t, a, ch.ID, "thanks"); x.Routed == nil || x.Routed.SessionID != next.ID {
		t.Fatalf("routed = %+v", x.Routed)
	}
	// The new lead's small context hands off nothing more.
	a.Wait()
	if s, _ := a.Store.LeadSession(ctx, ch.ID); s.ID != next.ID {
		t.Fatalf("lead = %+v", s)
	}
}

// A Slack channel connection on a channel is its @lead: it takes the
// existing lead session, whose note is the Slack lead's, and the user's
// messages from the Channels app go to it.
func TestSlackChannelLead(t *testing.T) {
	a, r := newApp(t)
	_, c := newFakeSlack(t)
	a.Slack = c
	ctx := context.Background()
	ch := newChannel(t, a, "budget-forecast")
	lead := say(t, a, ch.ID, "hello").Routed.SessionID

	conn, err := a.ConnectSlack(ctx, SlackConnect{TaskID: ch.ID, Channel: "C1", Scope: store.SlackChannel})
	if err != nil || conn.SessionID == nil || *conn.SessionID != lead {
		t.Fatalf("connected = %+v, %v", conn, err)
	}
	a.Wait()
	got := prompts(r, a, lead)
	note := fmt.Sprintf(SlackLeadNote, "help", ch.ID, lead, ch.ProjectID)
	if last := got[len(got)-1]; last.Prompt != fmt.Sprintf(SlackChannelStart, "help") || !strings.HasSuffix(last.SystemPrompt, note) {
		t.Fatalf("lead got %+v", last)
	}
	if x := say(t, a, ch.ID, "anything new?"); x.Routed == nil || x.Routed.SessionID != lead {
		t.Fatalf("routed = %+v", x.Routed)
	}

	// A channel without a lead gets one for its connection.
	if err := a.DisconnectSlack(ctx, conn.ID); err != nil {
		t.Fatal(err)
	}
	other := newChannel(t, a, "other")
	conn, err = a.ConnectSlack(ctx, SlackConnect{TaskID: other.ID, Channel: "C1", Scope: store.SlackChannel})
	if err != nil || conn.SessionID == nil {
		t.Fatalf("connected = %+v, %v", conn, err)
	}
	a.Wait()
	sess, _ := a.Store.Session(ctx, *conn.SessionID)
	if sess.Trigger != LeadTrigger || sess.Title != LeadTitle {
		t.Fatalf("session = %+v", sess)
	}
}

// A @lead handed off takes its Slack connection to the new session.
func TestLeadHandoffMovesSlack(t *testing.T) {
	a, r := newApp(t)
	_, c := newFakeSlack(t)
	a.Slack = c
	ctx := context.Background()
	ch := newChannel(t, a, "budget-forecast")
	conn, err := a.ConnectSlack(ctx, SlackConnect{TaskID: ch.ID, Channel: "C1", Scope: store.SlackChannel})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	old := *conn.SessionID
	a.LeadContextLimit = 1000
	r.usageFor = func(q agent.Request) []int {
		if strings.HasPrefix(q.Prompt, "[#budget-forecast] Jean") {
			return []int{5000}
		}
		return []int{10}
	}
	if x := say(t, a, ch.ID, "full now"); x.Routed == nil || x.Routed.SessionID != old {
		t.Fatalf("routed = %+v", x.Routed)
	}
	eventually(t, "the new lead", func() bool {
		got, err := a.Store.SlackConnection(ctx, conn.ID)
		return err == nil && got.SessionID != nil && *got.SessionID != old
	})
	a.Wait()
	got, _ := a.Store.SlackConnection(ctx, conn.ID)
	next, _ := a.Store.Session(ctx, *got.SessionID)
	if next.ParentID == nil || *next.ParentID != old || next.Trigger != LeadTrigger {
		t.Fatalf("new lead = %+v", next)
	}
}
