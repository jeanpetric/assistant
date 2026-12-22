package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

func TestStopWord(t *testing.T) {
	for _, c := range []struct {
		body       string
		stop, more bool
	}{
		{"cekaj!", true, false},
		{"Čekaj", true, false},
		{"čekaj čekaj...", true, false},
		{"@coder čekaj malo", true, false},
		{"ma ne, čekaj, mislio sam na drugi ekran", true, true},
		{"cekaj @coder", true, false},
		{"stani", true, false},
		{"cekaj mislio sam drugo", true, true},
		{"pricekaj!", true, false},
		{"pričekaj review pa mergaj", false, false},
		{"čekaj na review", false, false},
		{"cekaj dok @spec ne zavrsi", false, false},
		{"Stop.", true, false},
		{"wait, I meant the other one", true, true},
		{"stop the server please", false, false},
		{"wait for the review", false, false},
		{"čekajući red je krivo sortiran", false, false},
		{"nemoj čekati", false, false},
		{"makni čekaj gumb", false, false},
		{"stop-loss polje je prazno", false, false},
		{"", false, false},
	} {
		if stop, more := stopWord(c.body); stop != c.stop || more != c.more {
			t.Errorf("%q: %v %v, want %v %v", c.body, stop, more, c.stop, c.more)
		}
	}
}

// Until @lead gives the go, a member it brings in is told only to read and
// discuss and can't give itself the go; the user's messages in the thread
// go to @lead. give_go posts the line, wakes the member it names, and
// nobody is told so again.
func TestLeadGivesTheGo(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	lead := say(t, a, ch.ID, "the export rounds wrong").Routed.SessionID
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Rounding", ParentID: &ch.ID, RootBy: &lead})

	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &lead, Body: "@reviewer what do you think?"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	sess, err := a.Store.MemberSession(ctx, ag.ID, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p := lastPrompt(t, r, a, sess.ID); !strings.HasSuffix(p, NoGo) {
		t.Fatalf("prompt = %s", p)
	}
	if note := prompts(r, a, sess.ID)[0].SystemPrompt; !strings.Contains(note, ReadyRule+memberGo) {
		t.Fatalf("note = %s", note)
	}
	if _, err := a.GiveGo(ctx, th.ID, sess.ID, "I build it"); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("a member gave itself the go: %v", err)
	}

	x := say(t, a, th.ID, "it is about the CSV one")
	if x.Routed == nil || x.Routed.SessionID != lead || !strings.Contains(lastPrompt(t, r, a, lead), "which has no go yet") {
		t.Fatalf("routed = %+v", x.Routed)
	}

	if _, err := a.GiveGo(ctx, th.ID, lead, " "); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("empty go: %v", err)
	}
	y, err := a.GiveGo(ctx, th.ID, lead, "@reviewer fix the rounding in the CSV export")
	if err != nil || y.TaskID != th.ID {
		t.Fatalf("go = %+v, %v", y, err)
	}
	a.Wait()
	if p := lastPrompt(t, r, a, sess.ID); !strings.Contains(p, "fix the rounding in the CSV") || strings.Contains(p, "There is no go") {
		t.Fatalf("after the go: %s", p)
	}
	if g, err := a.Store.Go(ctx, th.ID); err != nil || g.SessionID == nil || *g.SessionID != lead {
		t.Fatalf("go = %+v, %v", g, err)
	}
	if z := say(t, a, th.ID, "thanks"); z.Routed == nil || !z.Routed.Members {
		t.Fatalf("after the go routed = %+v", z.Routed)
	}
}

// @lead hands work over with a plain message, without the go: the result
// reminds it. The member's message naming @lead wakes it, with the go to
// give; after the go there is no reminder, and @lead's own message naming
// itself wakes nobody (task #616).
func TestLeadHearsOfTheMissingGo(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	lead := say(t, a, ch.ID, "the export rounds wrong").Routed.SessionID
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Rounding", ParentID: &ch.ID, RootBy: &lead})
	post := func(sid int64, body string) PostedMessage {
		t.Helper()
		x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &sid, Body: body}, PostOpts{})
		if err != nil {
			t.Fatal(err)
		}
		a.Wait()
		return x
	}

	if x := post(lead, "Looking into it."); x.Note != "" {
		t.Fatalf("note without a member = %q", x.Note)
	}
	if x := post(lead, "@reviewer fix the rounding"); !strings.Contains(x.Note, "@reviewer was woken") || !strings.Contains(x.Note, "call give_go now") {
		t.Fatalf("note = %q", x.Note)
	}
	sess, err := a.Store.MemberSession(ctx, ag.ID, th.ID)
	if err != nil {
		t.Fatal(err)
	}

	if x := post(sess.ID, "@lead there is no go here, can you give it?"); x.Note != "" {
		t.Fatalf("a member's note = %q", x.Note)
	}
	p := lastPrompt(t, r, a, lead)
	if !strings.Contains(p, "@reviewer named you in thread") || !strings.Contains(p, "can you give it?") || !strings.Contains(p, "That thread has no go") {
		t.Fatalf("@lead got %s", p)
	}

	if x, err := a.GiveGo(ctx, th.ID, lead, "@reviewer go"); err != nil || x.Note != "" {
		t.Fatalf("go = %+v, %v", x, err)
	}
	a.Wait()
	if x := post(lead, "@reviewer the CSV one too"); x.Note != "" {
		t.Fatalf("note after the go = %q", x.Note)
	}
	post(sess.ID, "@lead done")
	if p := lastPrompt(t, r, a, lead); !strings.Contains(p, "@lead done") || strings.Contains(p, "has no go") {
		t.Fatalf("after the go @lead got %s", p)
	}
	n := len(prompts(r, a, lead))
	post(lead, "I am @lead here")
	post(sess.ID, "all green")
	if got := len(prompts(r, a, lead)); got != n {
		t.Fatalf("@lead woken %d times by messages not for it", got-n)
	}
}

// On a channel the go is recorded after its message: no reminder comes with
// it. A session names @lead in a channel without one or members: it starts.
func TestLeadCalledOnAChannel(t *testing.T) {
	a, r, ch, _ := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	lead := say(t, a, ch.ID, "the export rounds wrong").Routed.SessionID
	if x, err := a.GiveGo(ctx, ch.ID, lead, "@reviewer fix it"); err != nil || x.Note != "" || x.TaskID == ch.ID {
		t.Fatalf("go = %+v, %v", x, err)
	}
	a.Wait()

	other := newChannel(t, a, "ops")
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", ParentID: &other.ID})
	sess, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "go on"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &sess.ID, Body: "@lead which one first?"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	started, err := a.Store.LeadSession(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p := lastPrompt(t, r, a, started.ID); !strings.Contains(p, "which one first?") {
		t.Fatalf("@lead got %s", p)
	}
}

// Addressed by the user himself, a member judges on its own, without @lead:
// it may give itself the go, on a channel for the message's thread.
func TestDirectlyAddressedMemberGivesItsOwnGo(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	say(t, a, ch.ID, "@reviewer check PR 7")
	sess, err := a.Store.MemberSession(ctx, ag.ID, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p := lastPrompt(t, r, a, sess.ID); !strings.Contains(p, "Jean addressed you himself") {
		t.Fatalf("prompt = %s", p)
	}
	x, err := a.GiveGo(ctx, ch.ID, sess.ID, "Checking PR 7.")
	if err != nil || x.TaskID == ch.ID {
		t.Fatalf("go = %+v, %v", x, err)
	}
	a.Wait()
	if _, err := a.Store.Go(ctx, x.TaskID); err != nil {
		t.Fatalf("the message's thread has no go: %v", err)
	}
}

// A session or a workflow started on a thread is its go; a plain task has none.
func TestStartedWorkIsAGo(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", ParentID: &ch.ID})
	plain, _ := a.Store.CreateTask(ctx, store.Task{Title: "P"})
	for _, id := range []int64{th.ID, plain.ID} {
		if _, err := a.StartSession(ctx, StartOpts{TaskID: id, Prompt: "go on"}); err != nil {
			t.Fatal(err)
		}
	}
	a.Wait()
	if _, err := a.Store.Go(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.Go(ctx, plain.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("plain task: %v", err)
	}
	if _, err := a.GiveGo(ctx, plain.ID, 1, "x"); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("go on a plain task: %v", err)
	}
}

// Nobody is woken while the user types, in the channel or in a thread of
// it; after, @lead gets the message, with its text as it reads by then.
func TestMessagesWaitWhileTyping(t *testing.T) {
	a, r, ch, _ := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	a.HoldMessages = true
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", ParentID: &ch.ID})
	if err := a.Typing(ctx, th.ID, true); err != nil {
		t.Fatal(err)
	}
	n := len(r.requests())
	x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: "agents start too soon, more in the thread"}, PostOpts{})
	if err != nil || x.Routed == nil || !x.Routed.Held {
		t.Fatalf("posted = %+v, %v", x.Routed, err)
	}
	time.Sleep(100 * time.Millisecond)
	if got := len(r.requests()); got != n {
		t.Fatalf("%d agents woken while he types", got-n)
	}
	if held, _ := a.Store.HeldMessages(ctx); len(held) != 1 {
		t.Fatalf("held = %+v", held)
	}
	if _, err := a.Store.EditTaskMessage(ctx, x.ID, nil, "edited meanwhile"); err != nil {
		t.Fatal(err)
	}
	a.Typing(ctx, th.ID, false)
	a.Wait()
	lead, err := a.Store.LeadSession(ctx, ch.ID)
	if err != nil || !strings.Contains(lastPrompt(t, r, a, lead.ID), "edited meanwhile") {
		t.Fatalf("lead = %+v, %v", lead, err)
	}
	if held, _ := a.Store.HeldMessages(ctx); len(held) != 0 {
		t.Fatalf("still held: %+v", held)
	}
	if m, _ := a.Store.TaskMessage(ctx, x.ID); len(m.Reactions) != 1 {
		t.Fatalf("reactions = %+v", m.Reactions)
	}
}

// A message held when the app stopped goes on after the next start.
func TestHeldMessageSurvivesRestart(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	a.AttentionDelay = time.Millisecond
	a.HoldMessages = true
	ch := newChannel(t, a, "ops")
	m, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: "look at the alert"})
	if err != nil {
		t.Fatal(err)
	}
	a.Store.HoldMessage(ctx, m.ID)
	a.RecoverHeld(ctx)
	a.Wait()
	if got := r.requests(); len(got) != 1 || !strings.Contains(got[0].Prompt, "look at the alert") {
		t.Fatalf("requests = %+v", got)
	}
}

// An agent that waits for more is woken once the user has been quiet, not
// while he types or just after he wrote; its next turn ends the wait.
func TestWaitForMore(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	lead := say(t, a, ch.ID, "agents rush. more in the thread").Routed.SessionID
	if err := a.WaitForMore(ctx, ch.ID, lead); err != nil {
		t.Fatal(err)
	}
	run := func() int {
		n := len(r.requests())
		if err := a.RunWaits(ctx); err != nil {
			t.Fatal(err)
		}
		a.Wait()
		return len(r.requests()) - n
	}
	if n := run(); n != 0 {
		t.Fatal("woken at once")
	}
	a.Now = func() time.Time { return time.Now().Add(5 * time.Minute) }
	a.Typing(ctx, ch.ID, true)
	if n := run(); n != 0 {
		t.Fatal("woken while he types")
	}
	a.Typing(ctx, ch.ID, false)
	if n := run(); n != 1 || !strings.Contains(lastPrompt(t, r, a, lead), "Jean has written nothing more for 4m0s") {
		t.Fatalf("woken %d times", n)
	}
	if n := run(); n != 0 {
		t.Fatal("woken twice")
	}

	a.WaitForMore(ctx, ch.ID, lead)
	say(t, a, ch.ID, "that is all")
	if ws, _ := a.Store.Waits(ctx); len(ws) != 0 {
		t.Fatalf("his next message left the wait: %+v", ws)
	}
	plain, _ := a.Store.CreateTask(ctx, store.Task{Title: "P"})
	if err := a.WaitForMore(ctx, plain.ID, lead); !errors.Is(err, ErrBadMessage) {
		t.Fatalf("wait on a plain task: %v", err)
	}
}

func waitRunning(t *testing.T, a *App, id int64) {
	t.Helper()
	for i := 0; !a.isRunning(id); i++ {
		if i > 500 {
			t.Fatalf("session %d doesn't run", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// "čekaj" stops the member that works on the thread, also from its session
// on the channel, takes the go back and wakes nobody; a session of another
// thread works on. His next message starts a new turn.
func TestCekajStopsTheThreadsWork(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	say(t, a, ch.ID, "@reviewer check PR 7")
	sess, err := a.Store.MemberSession(ctx, ag.ID, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	x, err := a.GiveGo(ctx, ch.ID, sess.ID, "Checking.")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := a.Store.CreateTask(ctx, store.Task{Title: "Other", ParentID: &ch.ID})
	a.Wait()

	r.block = make(chan struct{})
	busy, err := a.StartSession(ctx, StartOpts{TaskID: other.ID, Prompt: "other work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: x.TaskID, Body: "and PR 8"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	waitRunning(t, a, sess.ID)
	th, _ := a.Store.Task(ctx, x.TaskID)
	for i := 0; len(a.Working(ctx, th)) == 0 && i < 200; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if got := a.WorkingNames(ctx, th); !slices.Equal(got, []string{"@reviewer"}) {
		t.Fatalf("working = %v", got)
	}
	n := len(r.requests())
	y, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, Body: "cekaj!"}, PostOpts{})
	if err != nil || !y.Stop || !slices.Equal(y.Stopped, []string{"@reviewer"}) || y.Routed != nil {
		t.Fatalf("stopped = %+v, %v", y, err)
	}
	if a.isRunning(sess.ID) || !a.isRunning(busy.ID) {
		t.Fatalf("running: member %v, other thread %v", a.isRunning(sess.ID), a.isRunning(busy.ID))
	}
	if len(y.Reactions) != 1 || y.Reactions[0].Emoji != StopEmoji {
		t.Fatalf("reactions = %+v", y.Reactions)
	}
	if _, err := a.Store.Go(ctx, th.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the go stayed: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if got := len(r.requests()); got != n {
		t.Fatalf("%d agents woken by it", got-n)
	}
	close(r.block)
	a.Wait()

	say(t, a, th.ID, "only PR 8 then")
	if p := lastPrompt(t, r, a, sess.ID); !strings.Contains(p, "cekaj!") || !strings.Contains(p, "only PR 8 then") || !strings.Contains(p, "There is no go") {
		t.Fatalf("next prompt = %s", p)
	}
}

// A "čekaj" that comes before a message was passed on keeps it back; @lead
// gets it with his next one. The Stop button does the same without a message.
func TestCekajKeepsBackWhatWaits(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	a.HoldMessages = true
	a.AttentionDelay = 50 * time.Millisecond
	post := func(body string) {
		t.Helper()
		if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: body}, PostOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	post("delete the old bots")
	post("čekaj")
	a.Wait()
	if got := r.requests(); len(got) != 0 {
		t.Fatalf("requests = %+v", got)
	}
	if held, _ := a.Store.HeldMessages(ctx); len(held) != 0 {
		t.Fatalf("held = %+v", held)
	}
	post("only the paused ones")
	a.Wait()
	got := r.requests()
	if len(got) != 1 || !strings.Contains(got[0].Prompt, "delete the old bots") || !strings.Contains(got[0].Prompt, "only the paused ones") {
		t.Fatalf("requests = %+v", got)
	}
	post("and the archived")
	if _, err := a.StopWork(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if n := len(r.requests()); n != 1 {
		t.Fatalf("%d requests after Stop", n)
	}
}

// The user's message reaches an agent of a channel while it works: it is
// offered to the turn, and once taken in it is in the transcript and no
// longer queued; one the turn didn't take is its next turn. A session on a
// plain task gets it only after.
func TestMessageReachesARunningTurn(t *testing.T) {
	a, r, term := newTerminalApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "ops")
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", ParentID: &ch.ID})
	plain, _ := a.Store.CreateTask(ctx, store.Task{Title: "P"})
	run := &offerRunner{fakeRunner: r, term: term, take: make(chan struct{}), done: make(chan struct{})}
	a.Runner = run
	s1, err := a.StartSession(ctx, StartOpts{TaskID: th.ID, Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	s2, _ := a.StartSession(ctx, StartOpts{TaskID: plain.ID, Prompt: "build"})
	for _, id := range []int64{s1.ID, s2.ID} {
		if queued, err := a.SendMessage(ctx, id, "use the other table"); err != nil || !queued {
			t.Fatalf("queued = %v, %v", queued, err)
		}
	}
	if len(term.offers) != 1 {
		t.Fatalf("offers = %+v", term.offers)
	}
	close(run.take)
	for i := 0; a.hasQueued(ctx, s1.ID); i++ {
		if i > 500 {
			t.Fatal("still queued after the turn took it in")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if queued, _ := a.SendMessage(ctx, s1.ID, "and add a test"); !queued {
		t.Fatal("not queued")
	}
	close(run.done)
	a.Wait()
	var got []string
	msgs, _ := a.Store.Messages(ctx, s1.ID, 0)
	for _, m := range msgs {
		if m.Role == "user" {
			got = append(got, m.Content)
		}
	}
	if !slices.Equal(got, []string{"build", "use the other table", "and add a test"}) {
		t.Fatalf("transcript = %q", got)
	}
	if len(term.offers) != 0 {
		t.Fatalf("offers left: %+v", term.offers)
	}
}

// offerRunner's turns take in what is offered once take is closed, and end
// with done.
type offerRunner struct {
	*fakeRunner
	term       *fakeTerminals
	take, done chan struct{}
}

func (o *offerRunner) Run(ctx context.Context, req agent.Request, emit func(agent.Event)) error {
	if req.Prompt == "build" {
		<-o.take
		if strings.Contains(req.SystemPrompt, "thread of the channel") {
			o.term.mu.Lock()
			offers := o.term.offers
			o.term.offers = nil
			o.term.mu.Unlock()
			for _, ev := range offers {
				emit(ev)
			}
		}
		<-o.done
	}
	return o.fakeRunner.Run(ctx, req, emit)
}

// A member @lead brings in can't edit files until the go, which lets its
// running turn at once; one the user addressed himself can, and the guard
// never outlives the turn.
func TestNoGoGuardsFiles(t *testing.T) {
	a, r, ch, ag := memberApp(t)
	ctx := context.Background()
	attentionFor(r)
	lead := say(t, a, ch.ID, "the export rounds wrong").Routed.SessionID
	term := &fakeTerminals{pending: map[string]string{}, running: map[string]bool{}}
	a.Terminals = term
	th, _ := a.Store.CreateTask(ctx, store.Task{Title: "Rounding", ParentID: &ch.ID, RootBy: &lead})
	ask := func() store.Session {
		t.Helper()
		if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, SessionID: &lead, Body: "@reviewer what do you think?"}, PostOpts{}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 500; i++ {
			if s, err := a.Store.MemberSession(ctx, ag.ID, th.ID); err == nil && a.isRunning(s.ID) {
				return s
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("the member wasn't woken")
		return store.Session{}
	}
	r.block = make(chan struct{})
	sess := ask()
	name := TmuxName(th.ID, sess.ID)
	for i := 0; !term.guarded(name) && i < 500; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if !term.guarded(name) {
		t.Fatal("not guarded without a go")
	}
	if _, err := a.GiveGo(ctx, th.ID, lead, "@reviewer fix it"); err != nil {
		t.Fatal(err)
	}
	if term.guarded(name) {
		t.Fatal("still guarded after the go")
	}
	close(r.block)
	a.Wait()

	a.Store.ClearGo(ctx, th.ID)
	r.block = make(chan struct{})
	ask()
	for i := 0; !term.guarded(name) && i < 500; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if !term.guarded(name) {
		t.Fatal("not guarded once the go was taken back")
	}
	if _, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: th.ID, Body: "@reviewer just fix it"}, PostOpts{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; term.guarded(name); i++ {
		if i > 500 {
			t.Fatal("guarded though the user addressed it")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(r.block)
	a.Wait()

	// In print mode the tools are left out of the turn.
	a.Terminals = nil
	other, _ := a.Store.CreateTask(ctx, store.Task{Title: "Other", ParentID: &ch.ID, RootBy: &lead})
	a.PostTaskMessage(ctx, store.TaskMessage{TaskID: other.ID, SessionID: &lead, Body: "@reviewer and this?"}, PostOpts{})
	a.Wait()
	s2, err := a.Store.MemberSession(ctx, ag.ID, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if q := prompts(r, a, s2.ID)[0]; !slices.Contains(q.DisallowedTools, "Edit") || !slices.Contains(q.DisallowedTools, "Write") {
		t.Fatalf("disallowed = %v", q.DisallowedTools)
	}
}
