package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

func replyInThread(t *testing.T, a *App, msgID int64, body string) ThreadReply {
	t.Helper()
	x, err := a.ReplyInThread(context.Background(), msgID, store.TaskMessage{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	return x
}

func lastPrompt(t *testing.T, r *fakeRunner, a *App, sessionID int64) string {
	t.Helper()
	got := prompts(r, a, sessionID)
	if len(got) == 0 {
		t.Fatalf("session %d got nothing", sessionID)
	}
	return got[len(got)-1].Prompt
}

// The user's reply in thread to a plain message of the channel makes the
// thread and goes to the channel's @lead with the message replied to, as do
// the next replies while the thread has no session of its own; once it has
// one, they go there.
func TestReplyThreadGoesToLead(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	lead := say(t, a, ch.ID, "hello").Routed.SessionID
	if note := fmt.Sprintf(LeadNote, "ops", ch.ID, lead, ch.ProjectID); !strings.Contains(note, `"[#ops] Jean in thread #N (reply to task_message M)"`) {
		t.Fatalf("the lead's note doesn't tell of reply threads: %s", note)
	}
	root, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "Deploy is done.\nAll green."}, PostOpts{TopLevel: true})
	if err != nil {
		t.Fatal(err)
	}

	x := replyInThread(t, a, root.ID, "did it include the hotfix?")
	m := x.Message
	if x.TaskID == 0 || m.TaskID != x.TaskID || m.Routed == nil || m.Routed.SessionID != lead || m.Routed.Started || m.Routed.Error != "" || m.AnsweredID != nil {
		t.Fatalf("reply = %+v, routed %+v", x, m.Routed)
	}
	th, _ := a.Store.Task(ctx, x.TaskID)
	if th.ParentID == nil || *th.ParentID != ch.ID || th.Title != "Deploy is done." {
		t.Fatalf("thread = %+v", th)
	}
	want := fmt.Sprintf(ReplyMessage, "ops", th.ID, root.ID, m.ID, "did it include the hotfix?", fmt.Sprintf("@lead (session #%d)", lead),
		"> Deploy is done.\n> All green.", lead)
	if got := lastPrompt(t, r, a, lead); got != want {
		t.Fatalf("lead got %q, want %q", got, want)
	}
	for _, s := range []string{"post_task_message with task_id", "send_message", "start_session on task", "only Jean starts a workflow", "write @jean"} {
		if !strings.Contains(want, s) {
			t.Fatalf("ReplyMessage lacks %q", s)
		}
	}
	if ss, _ := a.Store.Sessions(ctx, th.ID, ""); len(ss) != 0 {
		t.Fatalf("the reply thread got sessions: %+v", ss)
	}

	// The next reply, on the thread: @lead again.
	y := say(t, a, th.ID, "and the migration?")
	if y.Routed == nil || y.Routed.SessionID != lead || !strings.Contains(lastPrompt(t, r, a, lead), fmt.Sprintf("task_message %d:\n\nand the migration?", y.ID)) {
		t.Fatalf("second reply routed %+v", y.Routed)
	}
	// Replying in thread again to the message posts in the same thread.
	z := replyInThread(t, a, root.ID, "thanks")
	if z.TaskID != th.ID || z.Message.TaskID != th.ID || z.Message.Routed == nil || z.Message.Routed.SessionID != lead {
		t.Fatalf("third reply = %+v", z)
	}

	// @lead starts work on it: replies go to that session.
	work, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "check the deploy", ReportTo: &lead})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	w := say(t, a, th.ID, "found it?")
	if w.Routed == nil || w.Routed.SessionID != work.ID || lastPrompt(t, r, a, work.ID) != fmt.Sprintf(ThreadMessage, "ops", "found it?") {
		t.Fatalf("with a session routed %+v", w.Routed)
	}
}

// Without a @lead yet, the reply starts one; the reply's message names the
// new session. Any author's message can be replied to: the app's lines too.
func TestReplyThreadStartsLead(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ideas")
	line, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Author: "Channels", Body: "@qa joined"})
	if err != nil {
		t.Fatal(err)
	}
	x := replyInThread(t, a, line.ID, "why?")
	rt := x.Message.Routed
	if rt == nil || !rt.Started || rt.Error != "" {
		t.Fatalf("routed = %+v", rt)
	}
	lead, _ := a.Store.Session(ctx, rt.SessionID)
	if lead.TaskID != ch.ID || lead.Trigger != LeadTrigger {
		t.Fatalf("lead = %+v", lead)
	}
	want := fmt.Sprintf(LeadStart, "ideas") + "\n\n" + fmt.Sprintf(ReplyMessage, "ideas", x.TaskID, line.ID, x.Message.ID, "why?", "Channels", "> @qa joined", lead.ID)
	if got := lastPrompt(t, r, a, lead.ID); got != want {
		t.Fatalf("lead got %q, want %q", got, want)
	}
}

// In a channel a session's question becomes a message to @jean, which
// leaves no one waiting (task #566); a reply in thread to it goes to the
// session that wrote it, every time; @lead hears nothing.
func TestReplyThreadAnswersRootQuestion(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	lead := say(t, a, ch.ID, "hello").Routed.SessionID
	asker, err := a.StartSession(ctx, StartOpts{TaskID: ch.ID, Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	q, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &asker.ID, Body: "Roll back or fix forward?", Question: true}, PostOpts{TopLevel: true})
	if err != nil || q.Question || q.Body != "@jean Roll back or fix forward?" {
		t.Fatalf("question = %+v, %v", q, err)
	}
	if s, _ := a.Store.Session(ctx, asker.ID); s.NeedsInput != "" {
		t.Fatalf("asker needs input: %q", s.NeedsInput)
	}
	if ps := prompts(r, a, asker.ID); len(ps) == 0 || !strings.Contains(ps[len(ps)-1].SystemPrompt, JeanNote) {
		t.Fatal("the asker's system prompt lacks the channels note")
	}
	n := len(prompts(r, a, lead))
	x := replyInThread(t, a, q.ID, "fix forward")
	if x.Message.AnsweredID != nil || x.Message.Routed == nil || x.Message.Routed.SessionID != asker.ID || x.Message.Routed.Error != "" {
		t.Fatalf("reply = %+v", x.Message)
	}
	if got := lastPrompt(t, r, a, asker.ID); got != fmt.Sprintf(AnswerPrompt, "@jean Roll back or fix forward?", "fix forward") {
		t.Fatalf("asker got %q", got)
	}
	if y := say(t, a, x.TaskID, "and tell me when done"); y.Routed == nil || y.Routed.SessionID != asker.ID {
		t.Fatalf("the next reply routed %+v", y.Routed)
	}
	if len(prompts(r, a, lead)) != n {
		t.Fatal("the lead got the reply")
	}
}

// A session's reply in thread is the session's and goes nowhere; a reply to
// a root that @lead made goes as any message in that thread (a new session
// for a thread without one); bad requests are refused.
func TestReplyInThreadOthers(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	lead := say(t, a, ch.ID, "hello").Routed.SessionID
	msg := say(t, a, ch.ID, "plain")
	n := len(r.requests())
	x, err := a.ReplyInThread(ctx, msg.ID, store.TaskMessage{SessionID: &lead, Body: "noted"})
	a.Wait()
	if err != nil || x.Message.SessionID == nil || *x.Message.SessionID != lead || x.Message.Routed != nil || len(r.requests()) != n {
		t.Fatalf("session's reply = %+v, %v", x, err)
	}

	gen, err := a.Store.CreateTask(ctx, store.Task{Title: "Rotate keys", ParentID: &ch.ID, RootBy: &lead})
	if err != nil {
		t.Fatal(err)
	}
	root, err := a.Store.ThreadRoot(ctx, gen.ID)
	if err != nil {
		t.Fatal(err)
	}
	y := replyInThread(t, a, root.ID, "today")
	if y.TaskID != gen.ID || y.Message.Routed == nil || !y.Message.Routed.Started {
		t.Fatalf("reply to a generated root = %+v", y)
	}
	if s, _ := a.Store.Session(ctx, y.Message.Routed.SessionID); s.TaskID != gen.ID {
		t.Fatalf("session = %+v", s)
	}

	if _, err := a.ReplyInThread(ctx, msg.ID, store.TaskMessage{Body: "  "}); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("empty body: %v", err)
	}
	bogus := int64(99999)
	if _, err := a.ReplyInThread(ctx, msg.ID, store.TaskMessage{SessionID: &bogus, Body: "x"}); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("unknown session: %v", err)
	}
	if _, err := a.ReplyInThread(ctx, 99999, store.TaskMessage{Body: "x"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown message: %v", err)
	}
}

// In a channel connected to company Slack, a reply thread stays in the app:
// the user's replies, @lead's and a member's messages there, also on a
// message that came from Slack.
func TestReplyThreadNotToSlack(t *testing.T) {
	a, _ := newApp(t)
	f, c := newFakeSlack(t)
	a.Slack = c
	ctx := context.Background()
	handle(t, a, slack.Event{Type: "member_joined_channel", User: botUser, Channel: "C1"})
	ch, _, _ := slackChannelOf(t, a, "C1")
	ask := f.post("C1", "UANA", "is the importer done?", "")
	handle(t, a, f.msgEvent("C1", ask))
	lead, err := a.leadSession(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _, err := a.Store.ChannelMessages(ctx, ch.ID, 0, 100)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("channel = %+v, %v", msgs, err)
	}
	var fromSlack store.ChannelMessage
	for _, m := range msgs {
		if m.Author != "" && strings.Contains(m.Body, "importer") {
			fromSlack = m
		}
	}
	if fromSlack.ID == 0 {
		t.Fatalf("no Slack message in %+v", msgs)
	}
	f.mu.Lock()
	sent := len(f.msgs["C1"])
	f.mu.Unlock()

	x := replyInThread(t, a, fromSlack.ID, "@lead what is left?")
	if x.Message.Slack != nil || x.Message.Routed == nil || x.Message.Routed.SessionID != lead.ID {
		t.Fatalf("reply = %+v, routed %+v", x.Message, x.Message.Routed)
	}
	ag, err := a.Store.CreateAgent(ctx, store.Agent{Handle: "@reviewer", Role: "reviews", Instructions: "x"})
	if err != nil {
		t.Fatal(err)
	}
	member, err := a.Store.CreateSession(ctx, store.Session{TaskID: x.TaskID, Title: "@reviewer", Trigger: fmt.Sprintf("%s%d", store.AgentTrigger, ag.ID), Mode: "default"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sess := range []int64{lead.ID, member.ID} {
		y, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: x.TaskID, SessionID: &sess, Body: "Only the tests."}, PostOpts{})
		if err != nil || y.Slack != nil {
			t.Fatalf("session %d's message: %+v, %v", sess, y.Slack, err)
		}
	}
	if y := say(t, a, x.TaskID, "ok"); y.Slack != nil {
		t.Fatalf("the user's reply went to Slack: %+v", y.Slack)
	}
	other, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead.ID, Body: "Importer: tests left."})
	if err != nil {
		t.Fatal(err)
	}
	z, err := a.ReplyInThread(ctx, other.ID, store.TaskMessage{SessionID: &lead.ID, Body: "details here"})
	if err != nil || z.Message.Slack != nil {
		t.Fatalf("@lead's reply in thread: %+v, %v", z, err)
	}
	// A member in a reply thread on @lead's message: not taken for the Slack
	// thread the work was asked in.
	member2, err := a.Store.CreateSession(ctx, store.Session{TaskID: z.TaskID, Title: "@reviewer", Trigger: fmt.Sprintf("%s%d", store.AgentTrigger, ag.ID), Mode: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if y, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: z.TaskID, SessionID: &member2.ID, Body: "Looks fine."}, PostOpts{}); err != nil || y.Slack != nil {
		t.Fatalf("member in a reply thread on @lead's message: %+v, %v", y.Slack, err)
	}
	a.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs["C1"]) != sent {
		t.Fatalf("Slack got %+v", f.msgs["C1"][sent:])
	}
}

// A session's message on a channel answers the user's latest message there:
// it goes into that message's thread (made by the first answer, used by the
// next ones, a question included), so the channel keeps one message per
// idea. top_level keeps it at the top; a channel the user never wrote in
// gets it at the top too.
func TestSessionAnswersInThread(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	idea := say(t, a, ch.ID, "an idea: one message per idea")
	lead := idea.Routed.SessionID
	coder, err := a.StartSession(ctx, StartOpts{TaskID: ch.ID, Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()

	x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "Got it."}, PostOpts{})
	if err != nil {
		t.Fatal(err)
	}
	root, _ := a.Store.TaskMessage(ctx, idea.ID)
	if root.ThreadTaskID == nil || !root.Anchored || x.TaskID != *root.ThreadTaskID || x.Routed != nil {
		t.Fatalf("answer = %+v, root %+v", x, root)
	}
	th := *root.ThreadTaskID
	// A question in a channel is a plain message tagging the user (task #586).
	q, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &coder.ID, Body: "Which channel first?", Question: true}, PostOpts{})
	// In Channels a question asks @jean and waits for nothing; the user's
	// reply in the thread goes to the session that asked (task #566).
	if err != nil || q.TaskID != th || q.Question || q.Body != "@jean Which channel first?" {
		t.Fatalf("question = %+v, %v", q, err)
	}
	if s, _ := a.Store.Session(ctx, coder.ID); s.NeedsInput != "" {
		t.Fatalf("the asker waits: %q", s.NeedsInput)
	}
	if ans := say(t, a, th, "this one"); ans.AnsweredID != nil || ans.Routed == nil || ans.Routed.SessionID != coder.ID {
		t.Fatalf("answer in thread = %+v", ans)
	}
	// The next reply, with no new @jean since, goes as any.
	if ans := say(t, a, th, "and thanks"); ans.Routed != nil && ans.Routed.SessionID == coder.ID {
		t.Fatalf("the next reply went to the asker: %+v", ans.Routed)
	}
	if top, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "News for all."}, PostOpts{TopLevel: true}); err != nil || top.TaskID != ch.ID {
		t.Fatalf("top level = %+v, %v", top, err)
	}
	msgs, _ := a.Store.TaskMessages(ctx, ch.ID)
	if len(msgs) != 2 || msgs[0].ID != idea.ID || msgs[1].Body != "News for all." {
		t.Fatalf("channel = %+v", msgs)
	}

	// A second message of the user: answers go into its own thread.
	next := say(t, a, ch.ID, "second idea")
	y, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "On it."}, PostOpts{})
	if got, _ := a.Store.TaskMessage(ctx, next.ID); err != nil || got.ThreadTaskID == nil || *got.ThreadTaskID == th || y.TaskID != *got.ThreadTaskID {
		t.Fatalf("second answer = %+v, root %+v, %v", y, got, err)
	}

	quiet := newChannel(t, a, "quiet")
	z, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: quiet.ID, SessionID: &lead, Body: "hello"}, PostOpts{})
	if err != nil || z.TaskID != quiet.ID {
		t.Fatalf("no user message = %+v, %v", z, err)
	}
}

// Work @lead takes up from the user's message goes on in that message's
// thread: its go lands there and the channel gets no message for it.
func TestLeadWorksInMessagesThread(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "invoices")
	ask := say(t, a, ch.ID, "please fix the rounding")
	lead := ask.Routed.SessionID
	th, err := a.Store.CreateTask(ctx, store.Task{Title: "Fix rounding", Description: "d", Kind: "coding", ParentID: &ch.ID, RootBy: &lead, ReplyTo: ask.ID})
	if err != nil {
		t.Fatal(err)
	}
	x, err := a.GiveGo(ctx, th.ID, lead, "On the rounding now.")
	if err != nil || x.TaskID != th.ID {
		t.Fatalf("go = %+v, %v", x, err)
	}
	// What @lead says on the channel lands in the same thread.
	y, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, SessionID: &lead, Body: "Half-even it is."}, PostOpts{})
	if err != nil || y.TaskID != th.ID {
		t.Fatalf("answer = %+v, %v", y, err)
	}
	if msgs, _ := a.Store.TaskMessages(ctx, ch.ID); len(msgs) != 1 || msgs[0].ID != ask.ID {
		t.Fatalf("channel = %+v", msgs)
	}
	work, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "fix it", ReportTo: &lead})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if z := say(t, a, th.ID, "also the CSV"); z.Routed == nil || z.Routed.SessionID != work.ID {
		t.Fatalf("routed = %+v", z.Routed)
	}
	if sys := prompts(r, a, lead)[0].SystemPrompt; !strings.Contains(sys, "reply_to the task_message id") {
		t.Fatalf("lead note = %s", sys)
	}
}
