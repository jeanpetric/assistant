package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

// fakeTerminals stands in for agent.TmuxRunner.
type fakeTerminals struct {
	mu       sync.Mutex
	sessions []string
	killed   []string
	opened   []agent.Request
	pending  map[string]string
	running  map[string]bool
	idle     time.Duration
	offers   []agent.Event // offered, not withdrawn
	guards   map[string]string
}

func (f *fakeTerminals) Open(ctx context.Context, req agent.Request) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, req)
	return nil
}
func (f *fakeTerminals) AttachCommand(name string) string { return "tmux attach -t " + name }
func (f *fakeTerminals) Sessions() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sessions), nil
}
func (f *fakeTerminals) Kill(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = append(f.killed, name)
	f.sessions = slices.DeleteFunc(f.sessions, func(s string) bool { return s == name })
	return nil
}
func (f *fakeTerminals) Pending(name string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pending[name]
	delete(f.pending, name)
	return p, ok
}
func (f *fakeTerminals) Running(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running[name]
}
func (f *fakeTerminals) StopIdle(idle time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idle = idle
	return nil
}

func (f *fakeTerminals) Offer(name string, id int64, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offers = append(f.offers, agent.Event{Kind: "delivered", Offer: id, Content: text})
	return nil
}
func (f *fakeTerminals) Withdraw(name string, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offers = slices.DeleteFunc(f.offers, func(o agent.Event) bool { return id == 0 || o.Offer == id })
	return nil
}

func (f *fakeTerminals) Guard(name, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.guards == nil {
		f.guards = map[string]string{}
	}
	f.guards[name] = reason
	return nil
}
func (f *fakeTerminals) guarded(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.guards[name] != ""
}

func newTerminalApp(t *testing.T) (*App, *fakeRunner, *fakeTerminals) {
	a, r := newApp(t)
	term := &fakeTerminals{pending: map[string]string{}, running: map[string]bool{}}
	a.Terminals = term
	return a, r, term
}

func TestTmuxNameForTaskSessions(t *testing.T) {
	a, r, _ := newTerminalApp(t)
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T"})
	sess, err := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "g", Agent: agent.Gemini})
	a.StartSession(ctx, StartOpts{Prompt: "alone"})
	a.Wait()
	want := map[string]string{"p": TmuxName(task.ID, sess.ID), "g": "", "alone": ""}
	for _, req := range r.requests() {
		if req.Tmux != want[req.Prompt] {
			t.Errorf("prompt %q ran in tmux %q, want %q", req.Prompt, req.Tmux, want[req.Prompt])
		}
	}
	sess, _ = a.Store.Session(ctx, sess.ID)
	if got := a.TerminalCommand(sess); got != "tmux attach -t "+TmuxName(task.ID, sess.ID) {
		t.Errorf("terminal command %q", got)
	}
	a.Terminals = nil
	if got := a.TerminalCommand(sess); got != "" {
		t.Errorf("terminal command %q without tmux", got)
	}
}

func TestParseTmuxName(t *testing.T) {
	for _, c := range []struct {
		name       string
		task, sess int64
		ok         bool
	}{
		{"asst-t4-s62", 4, 62, true},
		{"asst-t4-s62x", 0, 0, false},
		{"asst-t4", 0, 0, false},
		{"other", 0, 0, false},
	} {
		task, sess, ok := parseTmuxName(c.name)
		if ok != c.ok || (ok && (task != c.task || sess != c.sess)) {
			t.Errorf("%s: %d %d %v", c.name, task, sess, ok)
		}
	}
}

func TestRunTerminalsKillsDoneTasks(t *testing.T) {
	a, r, term := newTerminalApp(t)
	ctx := context.Background()
	live, _ := a.Store.CreateTask(ctx, store.Task{Title: "live"})
	done, _ := a.Store.CreateTask(ctx, store.Task{Title: "done"})
	archived, _ := a.Store.CreateTask(ctx, store.Task{Title: "archived"})
	s1, _ := a.StartSession(ctx, StartOpts{TaskID: live.ID, Prompt: "a"})
	s2, _ := a.StartSession(ctx, StartOpts{TaskID: done.ID, Prompt: "b"})
	s3, _ := a.StartSession(ctx, StartOpts{TaskID: archived.ID, Prompt: "c"})
	a.Wait()
	a.Store.SetTaskStatus(ctx, done.ID, store.TaskDone)
	a.Store.ArchiveTask(ctx, archived.ID)
	term.sessions = []string{TmuxName(live.ID, s1.ID), TmuxName(done.ID, s2.ID), TmuxName(archived.ID, s3.ID),
		TmuxName(live.ID, 999), TmuxName(done.ID, s1.ID), "asst-junk"}
	a.IdleTimeout = 30 * time.Minute

	// A turn running in it keeps it until the turn ends.
	r.block = make(chan struct{})
	if _, err := a.SendMessage(ctx, s2.ID, "more"); err != nil {
		t.Fatal(err)
	}
	a.Store.SetTaskStatus(ctx, done.ID, store.TaskDone) // the turn made it running
	if err := a.RunTerminals(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{TmuxName(archived.ID, s3.ID), TmuxName(live.ID, 999), TmuxName(done.ID, s1.ID)}
	if !slices.Equal(term.killed, want) {
		t.Errorf("killed %q, want %q", term.killed, want)
	}
	close(r.block)
	a.Wait()
	a.Store.SetTaskStatus(ctx, done.ID, store.TaskDone)
	a.RunTerminals(ctx)
	if !slices.Contains(term.killed, TmuxName(done.ID, s2.ID)) {
		t.Errorf("killed %q: the done task's session lives on", term.killed)
	}
	if slices.Contains(term.killed, TmuxName(live.ID, s1.ID)) {
		t.Error("killed the live task's session")
	}
	if term.idle != 30*time.Minute {
		t.Errorf("idle %v, want 30m", term.idle)
	}
}

func TestRunTerminalsReadsTypedTurns(t *testing.T) {
	a, r, term := newTerminalApp(t)
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T"})
	sess, _ := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "p"})
	a.Wait()
	name := TmuxName(task.ID, sess.ID)
	term.sessions = []string{name}
	term.pending[name] = "typed in the terminal"
	a.RunTerminals(ctx)
	a.Wait()
	reqs := r.requests()
	last := reqs[len(reqs)-1]
	if !last.Observe || last.Prompt != "typed in the terminal" || last.ResumeID != "claude-1" || last.Tmux != name {
		t.Errorf("request %+v, want an observed turn on the typed prompt", last)
	}
	msgs, _ := a.Store.Messages(ctx, sess.ID, 0)
	if !slices.ContainsFunc(msgs, func(m store.Message) bool { return m.Role == "user" && m.Content == "typed in the terminal" }) {
		t.Error("the typed prompt is not in the transcript")
	}
}

func TestRecoverTerminals(t *testing.T) {
	a, r, term := newTerminalApp(t)
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T"})
	s1, _ := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "a"})
	s2, _ := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "b"})
	a.Wait()
	for _, id := range []int64{s1.ID, s2.ID} {
		a.Store.SetSessionStatus(ctx, id, store.StatusInterrupted, "")
	}
	n1, n2 := TmuxName(task.ID, s1.ID), TmuxName(task.ID, s2.ID)
	term.sessions = []string{n1, n2}
	term.running[n1] = true // s2's CLI is gone: it stays interrupted
	before, _ := a.Store.Messages(ctx, s1.ID, 0)
	a.RecoverTerminals(ctx)
	a.Wait()
	reqs := r.requests()
	if last := reqs[len(reqs)-1]; len(reqs) != 3 || !last.Observe || last.Prompt != "" || last.Tmux != n1 {
		t.Fatalf("requests %d, last %+v: want s1's turn picked up", len(reqs), last)
	}
	after, _ := a.Store.Messages(ctx, s1.ID, 0)
	if slices.ContainsFunc(after[len(before):], func(m store.Message) bool { return m.Role == "user" }) {
		t.Error("picking up a turn recorded a prompt")
	}
	if s, _ := a.Store.Session(ctx, s1.ID); s.Status != store.StatusIdle {
		t.Errorf("s1 %s, want idle", s.Status)
	}
	if s, _ := a.Store.Session(ctx, s2.ID); s.Status != store.StatusInterrupted {
		t.Errorf("s2 %s, want interrupted", s.Status)
	}
}

func TestOpenTerminal(t *testing.T) {
	a, _, term := newTerminalApp(t)
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", Workdir: "/repo"})
	sess, _ := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "p", Mode: "plan"})
	alone, _ := a.StartSession(ctx, StartOpts{Prompt: "q"})
	a.Wait()
	var ran []string
	a.OpenCommand = func(c string) error { ran = append(ran, c); return nil }
	out, err := a.OpenTerminal(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	name := TmuxName(task.ID, sess.ID)
	if !out.Opened || out.Command != "tmux attach -t "+name || !slices.Equal(ran, []string{out.Command}) {
		t.Errorf("opened %+v, ran %q", out, ran)
	}
	if req := term.opened[0]; req.Tmux != name || req.ResumeID != "claude-1" || req.Workdir != "/repo" || req.Mode != "plan" {
		t.Errorf("open request %+v", req)
	}
	a.OpenCommand = func(string) error { return errors.New("no Terminal") }
	if out, err := a.OpenTerminal(ctx, sess.ID); err != nil || out.Opened || out.Error != "no Terminal" || out.Command == "" {
		t.Errorf("failed open: %+v %v, want the command to copy", out, err)
	}
	if _, err := a.OpenTerminal(ctx, alone.ID); !errors.Is(err, ErrNoTerminal) {
		t.Errorf("standalone session: %v, want ErrNoTerminal", err)
	}
}

// causeRunner blocks each turn until it is cancelled and records why.
type causeRunner struct {
	mu     sync.Mutex
	causes []error
	events []agent.Event
}

func (c *causeRunner) Run(ctx context.Context, req agent.Request, emit func(agent.Event)) error {
	emit(agent.Event{Role: "system", Kind: "init", ClaudeSessionID: "c"})
	for _, ev := range c.events {
		emit(ev)
	}
	<-ctx.Done()
	c.mu.Lock()
	c.causes = append(c.causes, context.Cause(ctx))
	c.mu.Unlock()
	return ctx.Err()
}

func TestShutdownDetachesTmuxTurns(t *testing.T) {
	a, _, _ := newTerminalApp(t)
	r := &causeRunner{}
	a.Runner = r
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T"})
	s1, _ := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "a"})
	a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "b"})
	time.Sleep(20 * time.Millisecond)
	a.Cancel(ctx, s1.ID)
	time.Sleep(20 * time.Millisecond)
	a.Shutdown()
	if len(r.causes) != 2 || errors.Is(r.causes[0], agent.ErrDetach) || !errors.Is(r.causes[1], agent.ErrDetach) {
		t.Errorf("causes %v: want the cancel to interrupt and the shutdown to detach", r.causes)
	}
}

func TestWaitingForPermission(t *testing.T) {
	a, _, _ := newTerminalApp(t)
	r := &causeRunner{events: []agent.Event{{Role: "system", Kind: "waiting", Content: "needs permission"}}}
	a.Runner = r
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T"})
	sess, _ := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "a"})
	time.Sleep(20 * time.Millisecond)
	s, _ := a.Store.Session(ctx, sess.ID)
	if s.NeedsInput != "waits for your permission in its terminal" || s.Status != store.StatusRunning {
		t.Errorf("session %s needs %q, want running and waiting for permission", s.Status, s.NeedsInput)
	}
	msgs, _ := a.Store.Messages(ctx, sess.ID, 0)
	if slices.ContainsFunc(msgs, func(m store.Message) bool { return m.Kind == "waiting" }) {
		t.Error("the waiting event landed in the transcript")
	}
	a.Cancel(ctx, sess.ID)
	a.Wait()
}

func TestWaitingClearsWhenTurnGoesOn(t *testing.T) {
	a, r := newApp(t)
	a.Terminals = &fakeTerminals{}
	r.events = []agent.Event{{Role: "system", Kind: "waiting", Content: "x"}, {Role: "assistant", Kind: "text", Content: "go on"}}
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T"})
	sess, _ := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "a"})
	a.Wait()
	if s, _ := a.Store.Session(ctx, sess.ID); s.NeedsInput != "" {
		t.Errorf("needs input %q after the user approved in the terminal", s.NeedsInput)
	}
}
