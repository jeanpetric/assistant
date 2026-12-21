package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/slack/slacktest"
	"github.com/jeanpetric/assistant/internal/store"
)

// msgEvent is the message event Slack sends for the fake's message ts.
func (f *fakeSlack) msgEvent(channel, ts string) slack.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.msgs[channel] {
		if m.TS == ts {
			return slack.Event{Type: "message", Channel: channel, ChannelType: "channel", User: m.User, BotID: m.BotID,
				Subtype: m.Subtype, Text: m.Text, TS: m.TS, ThreadTS: m.ThreadTS}
		}
	}
	panic("no message " + ts)
}

func handle(t *testing.T, a *App, evs ...slack.Event) {
	t.Helper()
	if err := a.HandleSlackEvents(context.Background(), evs); err != nil {
		t.Fatal(err)
	}
	a.Wait()
}

// slackChannelTask is the open channel task connected to the whole Slack
// channel, with its connection.
func slackChannelOf(t *testing.T, a *App, channel string) (store.Task, store.SlackConnection, bool) {
	t.Helper()
	ctx := context.Background()
	conns, err := a.Store.SlackConnections(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range conns {
		if c.ChannelID == channel && c.Scope == store.SlackChannel {
			task, err := a.Store.Task(ctx, c.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			return task, c, true
		}
	}
	return store.Task{}, store.SlackConnection{}, false
}

// Socket Mode end to end against the fake server: the bot invited to a
// channel makes it a channel here; a message event goes to the thread and
// starts the channel's @lead, which becomes the connection's session;
// Slack's disconnect brings a new connection, whose poll takes in what the
// events missed; archiving the channel ends it.
func TestSlackSocketMode(t *testing.T) {
	a, r := newApp(t)
	f, c := newFakeSlack(t)
	a.Slack = c
	f.purpose = map[string]string{"C1": "Help with the product"}
	a.Now = func() time.Time { return time.Unix(1793351400, 0) } // before the fake's messages
	fs := slacktest.NewSocket()
	defer fs.Close()
	a.SlackSocket = &slack.Socket{AppToken: slacktest.AppToken, BaseURL: fs.BaseURL, Backoff: 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.RunSlackSocket(ctx, time.Hour); close(done) }()
	defer func() { cancel(); <-done; a.Wait() }()
	if err := fs.WaitConnected(1); err != nil {
		t.Fatal(err)
	}

	// Invited.
	if err := fs.EventAcked(map[string]any{"type": "member_joined_channel", "user": botUser, "channel": "C1", "channel_type": "C", "inviter": "UANA"}); err != nil {
		t.Fatal(err)
	}
	var ch store.Task
	var conn store.SlackConnection
	eventually(t, "the channel", func() bool { var ok bool; ch, conn, ok = slackChannelOf(t, a, "C1"); return ok })
	if ch.Kind != store.KindChannel || ch.Title != "help" || ch.Description != "Help with the product" || conn.SessionID != nil || conn.ChannelName != "help" {
		t.Fatalf("channel = %+v, connection = %+v", ch, conn)
	}
	if got := taskThread(t, a, ch.ID); len(got) != 1 || !strings.HasPrefix(got[0], "Channels: Connected to Slack #help") {
		t.Fatalf("channel thread = %q", got)
	}
	if len(r.requests()) != 0 {
		t.Fatal("joining started a session")
	}

	// A message: on the thread, to a new @lead that takes the connection.
	ts := f.ask("C1", "UANA", "how do I export?", "")
	if err := fs.EventAcked(map[string]any{"type": "message", "channel": "C1", "user": "UANA", "text": "<@" + botUser + "> how do I export?", "ts": ts, "channel_type": "channel"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the lead", func() bool { _, conn, _ = slackChannelOf(t, a, "C1"); return conn.SessionID != nil })
	a.Wait()
	lead, _ := a.Store.Session(context.Background(), *conn.SessionID)
	if lead.Trigger != LeadTrigger || lead.TaskID != ch.ID {
		t.Fatalf("lead = %+v", lead)
	}
	reqs := prompts(r, a, lead.ID)
	if len(reqs) != 1 || !strings.Contains(reqs[0].Prompt, "[Slack #help] Ana — task_message") || !strings.Contains(reqs[0].Prompt, "how do I export?") ||
		!strings.HasSuffix(reqs[0].SystemPrompt, fmt.Sprintf(SlackLeadNote, "help", ch.ID, lead.ID, ch.ProjectID)) {
		t.Fatalf("lead got %+v", reqs)
	}
	if got := f.reactions("C1", ts); !slices.Equal(got, []string{"eyes"}) {
		t.Fatalf("reactions = %v", got)
	}

	// A message the events miss (no event sent), then Slack asks for a new
	// connection: the poll on connecting takes it in.
	missed := f.post("C1", "UIVO", "while you were away", "")
	if err := fs.Disconnect("refresh_requested"); err != nil {
		t.Fatal(err)
	}
	if err := fs.WaitConnected(2); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the missed message", func() bool { return slices.Contains(taskThread(t, a, ch.ID), "Ivo: while you were away") })
	a.Wait()
	// Its event coming late takes nothing in twice.
	if err := fs.EventAcked(map[string]any{"type": "message", "channel": "C1", "user": "UIVO", "text": "while you were away", "ts": missed}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	a.Wait()
	n := 0
	for _, x := range taskThread(t, a, ch.ID) {
		if x == "Ivo: while you were away" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("taken in %d times", n)
	}

	// Archived: disconnected, the channel done.
	if err := fs.EventAcked(map[string]any{"type": "channel_archive", "channel": "C1", "user": "UANA"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the channel done", func() bool {
		got, _ := a.Store.Task(context.Background(), ch.ID)
		return got.StoredStatus == store.TaskDone
	})
	if _, _, ok := slackChannelOf(t, a, "C1"); ok {
		t.Fatal("still connected")
	}
	if got := taskThread(t, a, ch.ID); !strings.HasPrefix(got[len(got)-1], "Channels: Disconnected: Slack archived Slack #help") {
		t.Fatalf("last line = %q", got[len(got)-1])
	}
}

// Message events of a connected channel, in one batch: each connection's
// reach its session as one message; replies go to their thread's
// connection; the bot's own, edits and the channel's own messages, and
// other channels' messages, are left out; a later poll takes nothing twice.
func TestSlackMessageEvents(t *testing.T) {
	s := newSlackApp(t)
	a, f := s.a, s.f
	ctx := context.Background()
	root := f.post("C1", "UANA", "first", "")
	reply := f.post("C1", "UIVO", "a reply", root)
	mine := f.post("C1", botUser, "the bot's", "")
	other := f.post("C9", "UANA", "elsewhere", "")
	handle(t, a,
		f.msgEvent("C1", root), f.msgEvent("C1", reply), f.msgEvent("C1", mine), f.msgEvent("C9", other),
		slack.Event{Type: "message", Subtype: "message_changed", Channel: "C1", TS: "1793351999.000100"},
		slack.Event{Type: "message", Subtype: "channel_join", Channel: "C1", User: "UIVO", TS: "1793351998.000100"},
	)
	if got := s.thread(t); !slices.Equal(got, []string{"Ana: first", "Ivo: a reply"}) {
		t.Fatalf("thread = %q", got)
	}
	got := s.prompts()
	if len(got) != 1 || !strings.Contains(got[0], "Ana — task_message") || !strings.Contains(got[0], fmt.Sprintf("ts %s, thread %s: a reply", reply, root)) {
		t.Fatalf("prompts = %q", got)
	}
	conn, _ := a.Store.SlackConnection(ctx, s.conn.ID)
	if conn.Cursor != mine {
		t.Fatalf("cursor = %s, want %s", conn.Cursor, mine)
	}
	if st := a.SlackStatus(s.conn.ID); st.LastSyncAt == nil || st.Undelivered != "" {
		t.Fatalf("status = %+v", st)
	}
	// A poll after them takes nothing in twice.
	s.sync(t)
	if got := s.thread(t); len(got) != 2 {
		t.Fatalf("thread after a poll = %q", got)
	}

	// A thread connected on its own takes its replies.
	sub, _ := a.Store.CreateTask(ctx, store.Task{Title: "Sub"})
	subSess, _ := a.StartSession(ctx, StartOpts{TaskID: sub.ID, Prompt: "x"})
	a.Wait()
	link := slack.ThreadURL("https://x.slack.com/", "C1", root)
	if _, err := a.ConnectSlack(ctx, SlackConnect{TaskID: sub.ID, Thread: link, SessionID: &subSess.ID}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	r2 := f.post("C1", "UANA", "to the thread", root)
	top := f.post("C1", "UANA", "to the channel", "")
	handle(t, a, f.msgEvent("C1", r2), f.msgEvent("C1", top))
	if got := taskThread(t, a, sub.ID); !slices.Equal(got, []string{"Ana: to the thread"}) {
		t.Fatalf("sub thread = %q", got)
	}
	if got := s.thread(t); got[len(got)-1] != "Ana: to the channel" {
		t.Fatalf("channel thread = %q", got)
	}

	// A hub takes in nothing.
	a.SyncRole = RoleHub
	late := f.post("C1", "UANA", "on the hub", "")
	handle(t, a, f.msgEvent("C1", late))
	if got := s.thread(t); got[len(got)-1] == "Ana: on the hub" {
		t.Fatal("a hub took in a message")
	}
}

// Joining a channel whose name an open channel has makes name-2; being
// invited again to a channel connected as a whole changes nothing; joins
// and leaves of other users are ignored.
func TestSlackJoinedNames(t *testing.T) {
	a, _ := newApp(t)
	f, c := newFakeSlack(t)
	a.Slack = c
	ctx := context.Background()
	newChannel(t, a, "help")
	f.channels["C2"] = "Ops_Team"
	f.channels["C3"] = "čokolada"
	handle(t, a,
		slack.Event{Type: "member_joined_channel", User: botUser, Channel: "C1"},
		slack.Event{Type: "member_joined_channel", User: "UANA", Channel: "C2"},
	)
	ch, _, ok := slackChannelOf(t, a, "C1")
	if !ok || ch.Title != "help-2" || ch.Description != "Company Slack #help" {
		t.Fatalf("channel = %+v", ch)
	}
	if _, _, ok := slackChannelOf(t, a, "C2"); ok {
		t.Fatal("another user joining took the channel")
	}
	handle(t, a, slack.Event{Type: "member_joined_channel", User: botUser, Channel: "C1"},
		slack.Event{Type: "member_joined_channel", User: botUser, Channel: "C2"},
		slack.Event{Type: "member_joined_channel", User: botUser, Channel: "C3"})
	all, _ := a.Store.SlackConnections(ctx, 0)
	if len(all) != 3 {
		t.Fatalf("connections = %+v", all)
	}
	if ch, _, _ := slackChannelOf(t, a, "C2"); ch.Title != "ops-team" {
		t.Fatalf("C2 = %q", ch.Title)
	}
	if ch, _, _ := slackChannelOf(t, a, "C3"); ch.Title != "slack-c3" {
		t.Fatalf("C3 = %q", ch.Title)
	}
	// Another user leaving changes nothing.
	handle(t, a, slack.Event{Type: "member_left_channel", User: "UANA", Channel: "C1"})
	if _, _, ok := slackChannelOf(t, a, "C1"); !ok {
		t.Fatal("another user leaving ended the connection")
	}
	// The bot removed (either event) ends it.
	handle(t, a, slack.Event{Type: "member_left_channel", User: botUser, Channel: "C1"}, slack.Event{Type: "channel_left", Channel: "C2"})
	for _, id := range []string{"C1", "C2"} {
		if _, _, ok := slackChannelOf(t, a, id); ok {
			t.Fatalf("%s still connected", id)
		}
	}
	if got, _ := a.Store.Task(ctx, ch.ID); got.StoredStatus != store.TaskDone {
		t.Fatalf("help-2 = %s", got.StoredStatus)
	}
}

// Leaving a channel ends every connection to it: a channel task's is done,
// another task's connections end with a notification and the task stays.
func TestSlackLeftOtherTasks(t *testing.T) {
	s := newSlackApp(t) // the task "Support", connected to the whole of C1
	a, f := s.a, s.f
	ctx := context.Background()
	root := f.post("C1", "UANA", "a thread", "")
	sub, _ := a.Store.CreateTask(ctx, store.Task{Title: "Sub"})
	if _, err := a.ConnectSlack(ctx, SlackConnect{TaskID: sub.ID, Thread: root, Channel: "C1"}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	handle(t, a, slack.Event{Type: "channel_deleted", Channel: "C1"})
	if all, _ := a.Store.SlackConnections(ctx, 0); len(all) != 0 {
		t.Fatalf("connections = %+v", all)
	}
	for _, id := range []int64{s.task.ID, sub.ID} {
		if got, _ := a.Store.Task(ctx, id); got.StoredStatus == store.TaskDone {
			t.Fatalf("task %d done", id)
		}
	}
	ns := notifications(t, a)
	if !slices.Contains(ns, "Slack deleted Slack #help: the task's connection to #help ended") ||
		!slices.Contains(ns, "Slack deleted Slack #help: the task's connection to a thread of #help ended") {
		t.Fatalf("notifications = %q", ns)
	}
}

// An auto-joined channel whose first message is the user's in the Channels
// app: the @lead started for it takes the Slack connection, and Slack's
// messages go to the same session.
func TestSlackJoinedLeadFromApp(t *testing.T) {
	a, r := newApp(t)
	f, c := newFakeSlack(t)
	a.Slack = c
	ctx := context.Background()
	handle(t, a, slack.Event{Type: "member_joined_channel", User: botUser, Channel: "C1"})
	ch, conn, _ := slackChannelOf(t, a, "C1")
	x := say(t, a, ch.ID, "hello from the app")
	if x.Routed == nil || !x.Routed.Started {
		t.Fatalf("routed = %+v", x.Routed)
	}
	conn, _ = a.Store.SlackConnection(ctx, conn.ID)
	if conn.SessionID == nil || *conn.SessionID != x.Routed.SessionID {
		t.Fatalf("connection = %+v", conn)
	}
	lead := x.Routed.SessionID
	if reqs := prompts(r, a, lead); !strings.HasSuffix(reqs[0].SystemPrompt, fmt.Sprintf(SlackLeadNote, "help", ch.ID, lead, ch.ProjectID)) {
		t.Fatalf("the first turn has no Slack note: %s", reqs[0].SystemPrompt)
	}
	ts := f.post("C1", "UANA", "and from Slack", "")
	handle(t, a, f.msgEvent("C1", ts))
	if reqs := prompts(r, a, lead); len(reqs) != 2 || !strings.Contains(reqs[1].Prompt, "and from Slack") {
		t.Fatalf("lead got %+v", reqs)
	}
	// The user's message went to Slack too, marked.
	f.mu.Lock()
	first := f.msgs["C1"][0].Text
	f.mu.Unlock()
	if first != SlackFromUser+" hello from the app" {
		t.Fatalf("Slack got %q", first)
	}
}

// Members' messages in a Slack channel go to Slack marked with their
// handle: on the channel in the thread of its latest Slack message, in a
// thread started by @lead in the Slack thread it was asked in; a thread the
// user moved there, a private channel's thread and the app's own lines stay
// here.
func TestSlackMemberReplies(t *testing.T) {
	a, _ := newApp(t)
	f, c := newFakeSlack(t)
	a.Slack = c
	ctx := context.Background()
	handle(t, a, slack.Event{Type: "member_joined_channel", User: botUser, Channel: "C1"})
	ch, _, _ := slackChannelOf(t, a, "C1")
	ag, err := a.Store.CreateAgent(ctx, store.Agent{Handle: "@reviewer", Role: "reviews", Instructions: "x"}, store.AgentByUser, nil)
	if err != nil {
		t.Fatal(err)
	}
	member := func(taskID int64) int64 {
		sess, err := a.Store.CreateSession(ctx, store.Session{TaskID: taskID, Title: "@reviewer", Trigger: fmt.Sprintf("%s%d", store.AgentTrigger, ag.ID), Mode: "default"})
		if err != nil {
			t.Fatal(err)
		}
		return sess.ID
	}
	post := func(taskID, sessID int64, body string) PostedMessage {
		x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: taskID, SessionID: &sessID, Body: body}, PostOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	ask := f.post("C1", "UANA", "please review the importer", "")
	handle(t, a, f.msgEvent("C1", ask))
	lead, _ := a.leadSession(ctx, ch.ID)

	// On the channel: in the request's thread.
	x := post(ch.ID, member(ch.ID), "On it.")
	if x.Slack == nil || x.Slack.Error != "" || x.Slack.ThreadTS != ask {
		t.Fatalf("slack = %+v", x.Slack)
	}
	f.mu.Lock()
	last := f.msgs["C1"][len(f.msgs["C1"])-1]
	f.mu.Unlock()
	if last.Text != "*@reviewer:* On it." || last.ThreadTS != ask {
		t.Fatalf("Slack got %+v", last)
	}

	// A thread @lead started: in the thread it was asked in.
	th, err := a.Store.CreateTask(ctx, store.Task{Title: "Review importer", ParentID: &ch.ID, RootBy: &lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	later := f.post("C1", "UIVO", "unrelated, later", "")
	handle(t, a, f.msgEvent("C1", later))
	x = post(th.ID, member(th.ID), "Two findings.")
	if x.Slack == nil || x.Slack.ThreadTS != ask {
		t.Fatalf("thread's slack = %+v", x.Slack)
	}

	// A thread the user moved there: stays.
	moved, _ := a.Store.CreateTask(ctx, store.Task{Title: "Moved", ParentID: &ch.ID})
	if x := post(moved.ID, member(moved.ID), "Hi."); x.Slack != nil {
		t.Fatalf("moved thread's message went to Slack: %+v", x.Slack)
	}
	// A private channel's thread: stays.
	private := newChannel(t, a, "private")
	pth, _ := a.Store.CreateTask(ctx, store.Task{Title: "Secret", ParentID: &private.ID, RootBy: &lead.ID})
	if x := post(pth.ID, member(pth.ID), "Secret."); x.Slack != nil {
		t.Fatalf("private thread's message went to Slack: %+v", x.Slack)
	}
	if x := post(private.ID, member(private.ID), "Secret."); x.Slack != nil {
		t.Fatalf("private channel's message went to Slack: %+v", x.Slack)
	}
	// The app's own line: stays.
	f.mu.Lock()
	n := len(f.msgs["C1"])
	f.mu.Unlock()
	a.memberLine(ctx, ch.ID, "@qa joined")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs["C1"]) != n {
		t.Fatal("a Channels line went to Slack")
	}
}
