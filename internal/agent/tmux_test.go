package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMux is a tmux whose panes run a fake claude CLI in-process: a start
// writes SessionStart to the events file, a paste a turn to the transcript
// and UserPromptSubmit and Stop to the events.
type fakeMux struct {
	t      *testing.T
	r      *TmuxRunner
	dir    string // transcripts
	mu     sync.Mutex
	panes  map[string]*fakePane
	starts [][]string
	keys   []string
	// hold, if set, keeps a turn from ending until closed.
	hold chan struct{}
	// beforeStop, if set, runs in a turn before its Stop.
	beforeStop func(p *fakePane)
	// trust: a start asks to trust the folder first, and starts on Enter
	// with Yes selected; on No it exits. As the real CLI does, it draws the
	// prompt anew resetAfter its first key, with No selected.
	trust      bool
	resetAfter time.Duration
	stuck      bool // the prompt takes no Down
	cost       float64
	// wg holds the fake CLI's goroutines: a test's cleanup waits for them,
	// so a held turn released by a defer doesn't end after the test.
	wg sync.WaitGroup
}

type fakePane struct {
	name, dir, claude, transcript string
	argv                          []string
	dead, attached, asking, yes   bool
	reset                         time.Time // when the prompt is drawn anew
	opts                          map[string]string
}

func newFakeRunner(t *testing.T) (*TmuxRunner, *fakeMux) {
	dir := t.TempDir()
	m := &fakeMux{t: t, dir: dir, panes: map[string]*fakePane{}}
	t.Cleanup(m.wg.Wait) // before TempDir's cleanup, registered first
	r := &TmuxRunner{Mux: m, Command: "claude", Dir: filepath.Join(dir, "events"), Hook: []string{"/bin/assistant", "hook"},
		Poll: 5 * time.Millisecond, Settle: time.Millisecond, StartWait: 2 * time.Second}
	m.r = r
	return r, m
}

func (m *fakeMux) pane(name string) *fakePane {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.panes[name]
}

func (m *fakeMux) event(name string, ev map[string]any) {
	p := m.pane(name)
	if p == nil {
		return // killed while its turn ran
	}
	ev["session_id"] = p.claude
	raw, _ := json.Marshal(ev)
	if err := AppendHook(m.r.EventsPath(name), strings.NewReader(string(raw))); err != nil {
		m.t.Error(err)
	}
}

func (m *fakeMux) write(p *fakePane, lines ...any) {
	f, err := os.OpenFile(p.transcript, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		m.t.Error(err)
		return
	}
	defer f.Close()
	for _, l := range lines {
		raw, _ := json.Marshal(l)
		f.Write(append(raw, '\n'))
	}
}

func (m *fakeMux) Has(name string) bool { return m.pane(name) != nil }

func (m *fakeMux) Start(name, dir string, argv []string) error {
	m.mu.Lock()
	p := m.panes[name]
	if p == nil {
		p = &fakePane{name: name, opts: map[string]string{}}
		m.panes[name] = p
	}
	p.dir, p.argv, p.dead = dir, argv, false
	m.starts = append(m.starts, argv)
	m.mu.Unlock()
	i := slices.Index(argv, "--session-id")
	if i < 0 {
		i = slices.Index(argv, "--resume")
	}
	if i < 0 {
		p.claude = "" // the idle placeholder
		return nil
	}
	p.claude = argv[i+1]
	p.transcript = filepath.Join(m.dir, p.claude+".jsonl")
	m.mu.Lock()
	p.asking = m.trust
	m.mu.Unlock()
	if !p.asking {
		m.wg.Go(func() { m.started(p) })
	}
	return nil
}

func (m *fakeMux) started(p *fakePane) {
	m.event(p.name, map[string]any{"hook_event_name": "SessionStart", "transcript_path": p.transcript})
}

func (m *fakeMux) Paste(name, text string) error {
	p := m.pane(name)
	m.wg.Go(func() { m.turn(p, text) })
	return nil
}

// turn is one turn of the fake CLI on prompt.
func (m *fakeMux) turn(p *fakePane, prompt string) {
	m.event(p.name, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": prompt})
	m.write(p, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}})
	m.write(p, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": "ls"}}},
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 5}}})
	m.write(p, map[string]any{"type": "user", "toolUseResult": map[string]any{"stdout": "a"}, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "content": "a"}}}})
	m.write(p, map[string]any{"type": "assistant", "isSidechain": true, "message": map[string]any{"content": []any{
		map[string]any{"type": "text", "text": "subagent"}}}})
	m.write(p, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "text", "text": "echo: " + prompt}}, "usage": map[string]any{"input_tokens": 20, "output_tokens": 7}}})
	m.mu.Lock()
	m.cost += 0.25
	cost := m.cost
	hold, before := m.hold, m.beforeStop
	m.mu.Unlock()
	m.write(p, map[string]any{"type": "cost-state", "totalCostUSD": cost, "modelUsage": map[string]any{"claude-x": map[string]any{"contextWindow": 1000}}})
	if before != nil {
		before(p)
	}
	if hold != nil {
		<-hold
	}
	m.event(p.name, map[string]any{"hook_event_name": "Stop"})
}

func (m *fakeMux) Keys(name string, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append(m.keys, keys...)
	p := m.panes[name]
	if p == nil || !p.asking {
		return nil
	}
	m.redraw(p)
	switch {
	case slices.Equal(keys, []string{"Down"}) && !m.stuck:
		p.yes = !p.yes
		if p.reset.IsZero() {
			p.reset = time.Now().Add(m.resetAfter)
		}
	case slices.Equal(keys, []string{"Enter"}) && p.yes:
		p.asking = false
		m.wg.Go(func() { m.started(p) })
	case slices.Equal(keys, []string{"Enter"}):
		p.dead = true
	}
	return nil
}

func (m *fakeMux) redraw(p *fakePane) {
	if m.resetAfter > 0 && !p.reset.IsZero() && time.Now().After(p.reset) {
		p.yes, p.reset = false, time.Now().Add(time.Hour)
	}
}

func (m *fakeMux) Kill(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.panes, name)
	return nil
}

func (m *fakeMux) List() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for n := range m.panes {
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

func (m *fakeMux) Set(name, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.panes[name]
	if p == nil {
		return errors.New("no session " + name)
	}
	p.opts[key] = value
	return nil
}

func (m *fakeMux) Info(name string) (PaneInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.panes[name]
	if p == nil {
		return PaneInfo{}, errors.New("no session " + name)
	}
	opts := map[string]string{}
	for k, v := range p.opts {
		opts[k] = v
	}
	return PaneInfo{Dead: p.dead, Attached: p.attached, Opts: opts}, nil
}

func (m *fakeMux) Screen(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.panes[name]; p != nil && p.asking {
		m.redraw(p)
		if p.yes {
			return " Trust this folder?\n\n   No, exit\n ❯ " + TrustPrompt
		}
		return " Trust this folder?\n\n ❯ No, exit\n   " + TrustPrompt
	}
	return "screen of " + name
}

func TestTmuxTrustsTheFolder(t *testing.T) {
	r, m := newFakeRunner(t)
	m.trust = true
	evs := runTurn(t, r, Request{Tmux: "asst-t1-s2", Prompt: "hi"})
	if got := evs[len(evs)-1].Content; got != "echo: hi" {
		t.Errorf("result %q, want echo: hi", got)
	}
	if !slices.Equal(m.keys, []string{"Down", "Enter"}) {
		t.Errorf("keys %q, want Down Enter", m.keys)
	}
}

// The CLI draws its trust prompt anew soon after a key, back on "No, exit":
// Enter waits until Yes stays selected.
func TestTmuxTrustPromptDrawnAnew(t *testing.T) {
	r, m := newFakeRunner(t)
	m.trust, m.resetAfter = true, 30*time.Millisecond
	r.TrustSettle = 200 * time.Millisecond
	evs := runTurn(t, r, Request{Tmux: "asst-t1-s2", Prompt: "hi"})
	if got := evs[len(evs)-1].Content; got != "echo: hi" {
		t.Errorf("result %q, want echo: hi", got)
	}
	if !slices.Equal(m.keys, []string{"Down", "Down", "Enter"}) {
		t.Errorf("keys %q, want Down Down Enter", m.keys)
	}
}

// A prompt that can't be answered fails with a short reason; Enter is never
// pressed on No.
func TestTmuxTrustPromptStuck(t *testing.T) {
	r, m := newFakeRunner(t)
	m.trust, m.stuck = true, true
	r.StartWait, r.TrustSettle = 100*time.Millisecond, 20*time.Millisecond
	err := r.Run(context.Background(), Request{Tmux: "asst-t1-s2", Prompt: "hi", Workdir: "/new"}, func(Event) {})
	var e *StartError
	if !errors.As(err, &e) || e.Reason != "Claude asks whether to trust the folder /new, and the app could not confirm it" || !strings.Contains(e.Screen, "No, exit") {
		t.Fatalf("err = %v", err)
	}
	if slices.Contains(m.keys, "Enter") {
		t.Errorf("keys %q: Enter on No", m.keys)
	}
}

func TestStartErrorReasons(t *testing.T) {
	for _, x := range []struct {
		screen string
		waited time.Duration
		want   string
	}{
		{"────\nNo conversation found with session ID: x\n\n\nPane is dead (status 1, Thu Dec 24 07:46:15 2026)", 0, "Claude exited on start (No conversation found with session ID: x)"},
		{"Pane is dead (status 1)", 0, "Claude exited on start"},
		{"loading", time.Minute, "Claude did not start within 1m0s"},
		{" ❯ No, exit\n   " + TrustPrompt + "\nPane is dead", 0, "Claude asks whether to trust the folder /w, and the app could not confirm it"},
	} {
		if got := startError("/w", x.screen, x.waited).Reason; got != x.want {
			t.Errorf("reason of %q = %q, want %q", x.screen, got, x.want)
		}
	}
	err := Tmux{Command: "/nonexistent"}.Start("x", filepath.Join(t.TempDir(), "gone"), nil)
	var e *StartError
	if !errors.As(err, &e) || !strings.Contains(e.Reason, "does not exist") {
		t.Errorf("start in a missing folder: %v", err)
	}
}

func runTurn(t *testing.T, r *TmuxRunner, req Request) []Event {
	t.Helper()
	var evs []Event
	if err := r.Run(context.Background(), req, func(ev Event) { evs = append(evs, ev) }); err != nil {
		t.Fatal(err)
	}
	return evs
}

func kinds(evs []Event) []string {
	var out []string
	for _, ev := range evs {
		s := ev.Role + "/" + ev.Kind
		if ev.Content != "" {
			s += ":" + ev.Content
		}
		out = append(out, s)
	}
	return out
}

// A turn read to its end just as the app stopped is over when it is picked
// up again: nothing is told twice, and it doesn't wait for another Stop. One
// that goes on, or ended meanwhile, is read.
func TestTmuxPicksUpFinishedTurn(t *testing.T) {
	r, m := newFakeRunner(t)
	req := Request{Tmux: "asst-t1-s2", Prompt: "hi"}
	runTurn(t, r, req)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	observe := func() []Event {
		t.Helper()
		var evs []Event
		if err := r.Run(ctx, Request{Tmux: req.Tmux, Observe: true}, func(ev Event) { evs = append(evs, ev) }); err != nil {
			t.Fatal(err)
		}
		return evs
	}
	if evs := observe(); len(evs) != 0 {
		t.Fatalf("events %q, want none", kinds(evs))
	}
	m.turn(m.pane(req.Tmux), "typed while away")
	evs := observe()
	if len(evs) == 0 || evs[len(evs)-1].Content != "echo: typed while away" {
		t.Fatalf("events %q, want the later turn's", kinds(evs))
	}
	if evs := observe(); len(evs) != 0 {
		t.Fatalf("events %q, want none", kinds(evs))
	}
}

func TestTmuxTurns(t *testing.T) {
	r, m := newFakeRunner(t)
	req := Request{Tmux: "asst-t1-s2", Prompt: "hi", Workdir: "/w", Mode: "bypassPermissions", SystemPrompt: "sys",
		DisallowedTools: []string{"mcp__x"}, Model: "opus"}
	evs := runTurn(t, r, req)
	if evs[0].Kind != "init" || evs[0].ClaudeSessionID == "" {
		t.Fatalf("first event %+v, want init with the session id", evs[0])
	}
	id := evs[0].ClaudeSessionID
	want := []string{"system/init", `assistant/tool_use:Bash {"command":"ls"}`, "system/usage", "tool/tool_result:a",
		"assistant/text:echo: hi", "system/usage", "system/result:echo: hi"}
	if got := kinds(evs); !slices.Equal(got, want) {
		t.Fatalf("events\n got %q\nwant %q", got, want)
	}
	res := evs[len(evs)-1]
	if res.CostUSD != 0.25 || res.ContextWindows["claude-x"] != 1000 {
		t.Errorf("result cost %v windows %v, want 0.25 and claude-x 1000", res.CostUSD, res.ContextWindows)
	}
	argv := m.starts[0]
	for _, w := range []string{"--session-id", id, "--permission-mode", "bypassPermissions", "--append-system-prompt", "sys",
		"--disallowedTools", "AskUserQuestion,mcp__x", "--model", "opus"} {
		if !slices.Contains(argv, w) {
			t.Errorf("argv %q lacks %q", argv, w)
		}
	}
	settings := argv[slices.Index(argv, "--settings")+1]
	if !strings.Contains(settings, `"Stop"`) || !strings.Contains(settings, "/bin/assistant hook "+r.EventsPath("asst-t1-s2")) {
		t.Errorf("settings %s: want the hooks appending to the events file", settings)
	}
	if p := m.pane("asst-t1-s2"); p.dir != "/w" {
		t.Errorf("pane dir %q, want /w", p.dir)
	}

	// The next turn goes to the CLI already running; its cost is what it added.
	req.ResumeID, req.Prompt = id, "again"
	evs = runTurn(t, r, req)
	if len(m.starts) != 1 {
		t.Errorf("%d starts, want the running CLI reused", len(m.starts))
	}
	if res := evs[len(evs)-1]; res.Content != "echo: again" || res.CostUSD != 0.25 {
		t.Errorf("second result %+v, want echo: again costing 0.25", res)
	}
	if slices.Contains(kinds(evs), "user/text:hi") {
		t.Errorf("the first turn's prompt came back: %q", kinds(evs))
	}
}

func TestTmuxResumesStoppedCLI(t *testing.T) {
	r, m := newFakeRunner(t)
	req := Request{Tmux: "asst-t1-s2", Prompt: "hi", Workdir: "/w"}
	id := runTurn(t, r, req)[0].ClaudeSessionID
	m.pane("asst-t1-s2").opts["active"] = "1" // long ago
	if err := r.StopIdle(time.Minute); err != nil {
		t.Fatal(err)
	}
	if r.Running("asst-t1-s2") || len(m.starts) != 2 {
		t.Fatalf("the idle CLI still runs (%d starts)", len(m.starts))
	}
	if !m.Has("asst-t1-s2") {
		t.Fatal("the tmux session was killed with the CLI")
	}
	req.ResumeID, req.Prompt = id, "back"
	evs := runTurn(t, r, req)
	argv := m.starts[2]
	if i := slices.Index(argv, "--resume"); i < 0 || argv[i+1] != id {
		t.Errorf("argv %q, want --resume %s", argv, id)
	}
	if got := evs[len(evs)-1].Content; got != "echo: back" {
		t.Errorf("result %q, want echo: back", got)
	}
}

func TestTmuxStopIdleSparesBusyAndAttached(t *testing.T) {
	r, m := newFakeRunner(t)
	runTurn(t, r, Request{Tmux: "asst-t1-s1", Prompt: "a"})
	runTurn(t, r, Request{Tmux: "asst-t1-s2", Prompt: "b"})
	m.pane("asst-t1-s1").opts["active"] = "1"
	m.pane("asst-t1-s2").opts["active"] = "1"
	m.pane("asst-t1-s2").attached = true
	r.StopIdle(time.Hour)
	if r.Running("asst-t1-s1") || !r.Running("asst-t1-s2") {
		t.Errorf("running s1 %v s2 %v, want only the attached s2", r.Running("asst-t1-s1"), r.Running("asst-t1-s2"))
	}
	// A recent turn keeps it.
	runTurn(t, r, Request{Tmux: "asst-t1-s3", Prompt: "c"})
	r.StopIdle(time.Hour)
	if !r.Running("asst-t1-s3") {
		t.Error("a CLI active just now was stopped")
	}
}

func TestTmuxTypedPrompts(t *testing.T) {
	r, m := newFakeRunner(t)
	req := Request{Tmux: "asst-t1-s2", Prompt: "hi"}
	req.ResumeID = runTurn(t, r, req)[0].ClaudeSessionID
	if _, ok := r.Pending("asst-t1-s2"); ok {
		t.Fatal("pending prompt after the app's own turn")
	}
	// The user types in the terminal: the app reads that turn.
	m.turn(m.pane("asst-t1-s2"), "typed")
	prompt, ok := r.Pending("asst-t1-s2")
	if !ok || prompt != "typed" {
		t.Fatalf("pending %q %v, want typed", prompt, ok)
	}
	evs := runTurn(t, r, Request{Tmux: "asst-t1-s2", Prompt: prompt, Observe: true})
	if got := kinds(evs); slices.Contains(got, "user/text:typed") || got[len(got)-1] != "system/result:echo: typed" {
		t.Errorf("observed events %q: want the turn without its prompt", got)
	}
	if len(m.starts) != 1 {
		t.Errorf("%d starts, want 1", len(m.starts))
	}
	if _, ok := r.Pending("asst-t1-s2"); ok {
		t.Error("the observed prompt is still pending")
	}
	// A typed turn the app missed shows with the next one, its prompt as the user's.
	m.turn(m.pane("asst-t1-s2"), "missed")
	time.Sleep(20 * time.Millisecond)
	req.Prompt = "next"
	got := kinds(runTurn(t, r, req))
	if !slices.Contains(got, "user/text:missed") || !slices.Contains(got, "assistant/text:echo: missed") || slices.Contains(got, "user/text:next") {
		t.Errorf("events %q: want the missed turn with its prompt, and not ours", got)
	}
	if got[len(got)-1] != "system/result:echo: next" {
		t.Errorf("last event %q, want our turn's result", got[len(got)-1])
	}
}

func TestTmuxPicksUpTurnAfterRestart(t *testing.T) {
	r, m := newFakeRunner(t)
	req := Request{Tmux: "asst-t1-s2", Prompt: "hi"}
	req.ResumeID = runTurn(t, r, req)[0].ClaudeSessionID
	hold := make(chan struct{})
	m.hold = hold
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error)
	var mu sync.Mutex
	var first []Event
	req.Prompt = "long"
	go func() {
		done <- r.Run(ctx, req, func(ev Event) { mu.Lock(); first = append(first, ev); mu.Unlock() })
	}()
	for {
		mu.Lock()
		n := len(first)
		mu.Unlock()
		if n >= 5 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel(ErrDetach)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("detached turn: %v", err)
	}
	if len(m.keys) != 0 {
		t.Errorf("keys %q sent on detach, want none", m.keys)
	}
	close(hold) // the turn ends while the app is away
	time.Sleep(20 * time.Millisecond)
	evs := runTurn(t, r, Request{Tmux: "asst-t1-s2", Observe: true})
	if got := kinds(evs); len(got) != 1 || got[0] != "system/result:echo: long" {
		t.Errorf("picked up %q, want only the result: the rest was read before", got)
	}
}

func TestTmuxCancelInterrupts(t *testing.T) {
	r, m := newFakeRunner(t)
	m.hold = make(chan struct{})
	defer close(m.hold)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.Run(ctx, Request{Tmux: "asst-t1-s2", Prompt: "hi"}, func(Event) {}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled turn: %v", err)
	}
	if !slices.Equal(m.keys, []string{"Escape"}) {
		t.Errorf("keys %q, want Escape", m.keys)
	}
}

func TestTmuxPermissionWait(t *testing.T) {
	r, m := newFakeRunner(t)
	m.beforeStop = func(p *fakePane) {
		m.event(p.name, map[string]any{"hook_event_name": "Notification", "notification_type": "permission_prompt", "message": "Claude needs your permission to use Bash"})
		m.event(p.name, map[string]any{"hook_event_name": "Notification", "notification_type": "idle_prompt", "message": "waiting"})
		time.Sleep(20 * time.Millisecond)
	}
	got := kinds(runTurn(t, r, Request{Tmux: "asst-t1-s2", Prompt: "hi"}))
	if !slices.Contains(got, "system/waiting:Claude needs your permission to use Bash") || slices.Contains(got, "system/waiting:waiting") {
		t.Errorf("events %q: want one waiting event, for the permission", got)
	}
}

func TestTmuxCLIExits(t *testing.T) {
	r, m := newFakeRunner(t)
	m.hold = make(chan struct{})
	defer close(m.hold)
	done := make(chan error)
	go func() { done <- r.Run(context.Background(), Request{Tmux: "asst-t1-s2", Prompt: "hi"}, func(Event) {}) }()
	time.Sleep(50 * time.Millisecond)
	m.mu.Lock()
	m.panes["asst-t1-s2"].dead = true
	m.mu.Unlock()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "claude exited") {
		t.Fatalf("err %v, want claude exited", err)
	}
	if r.Running("asst-t1-s2") {
		t.Error("a dead pane counts as running")
	}
}

func TestTmuxOpenAndKill(t *testing.T) {
	r, m := newFakeRunner(t)
	if err := r.Open(context.Background(), Request{Tmux: "asst-t1-s2"}); err == nil {
		t.Error("opened a session with no claude session")
	}
	if err := r.Open(context.Background(), Request{Tmux: "asst-t1-s2", ResumeID: "abc", Workdir: "/w"}); err != nil {
		t.Fatal(err)
	}
	if argv := m.starts[0]; argv[slices.Index(argv, "--resume")+1] != "abc" {
		t.Errorf("argv %q, want --resume abc", argv)
	}
	r.Open(context.Background(), Request{Tmux: "asst-t1-s2", ResumeID: "abc"})
	if len(m.starts) != 1 {
		t.Errorf("%d starts, want the running CLI kept", len(m.starts))
	}
	if got := r.AttachCommand("asst-t1-s2"); got != "tmux attach -t asst-t1-s2" {
		t.Errorf("attach command %q", got)
	}
	m.Start("other", "/", []string{"sh"})
	if names, _ := r.Sessions(); !slices.Equal(names, []string{"asst-t1-s2"}) {
		t.Errorf("sessions %q, want only the runner's", names)
	}
	if err := r.Kill("asst-t1-s2"); err != nil {
		t.Fatal(err)
	}
	if m.Has("asst-t1-s2") {
		t.Error("killed session still there")
	}
	if _, err := os.Stat(r.EventsPath("asst-t1-s2")); !os.IsNotExist(err) {
		t.Errorf("events file kept: %v", err)
	}
}

type printRunner struct{ got Request }

func (p *printRunner) Run(ctx context.Context, req Request, emit func(Event)) error {
	p.got = req
	emit(Event{Kind: "result", Content: "print"})
	return nil
}

func TestTmuxRunnerPrintsWithoutTmux(t *testing.T) {
	r, m := newFakeRunner(t)
	p := &printRunner{}
	r.Print = p
	evs := runTurn(t, r, Request{Prompt: "x"})
	if p.got.Prompt != "x" || len(evs) != 1 || len(m.starts) != 0 {
		t.Errorf("print runner got %+v, events %v, starts %d", p.got, evs, len(m.starts))
	}
}

func TestTranscriptPrompts(t *testing.T) {
	var p TranscriptParser
	line := func(content any, extra map[string]any) []byte {
		l := map[string]any{"type": "user", "message": map[string]any{"content": content}}
		for k, v := range extra {
			l[k] = v
		}
		raw, _ := json.Marshal(l)
		return raw
	}
	cases := []struct {
		line []byte
		want []string
	}{
		{line("typed", nil), []string{"user/text:typed"}},
		{line([]any{map[string]any{"type": "text", "text": "blocks"}}, nil), []string{"user/text:blocks"}},
		{line("<command-name>/login</command-name>", nil), []string{"user/context:<command-name>/login</command-name>"}},
		{line("caveat", map[string]any{"isMeta": true}), nil},
		{line("[Request interrupted by user]", nil), []string{"user/context:[Request interrupted by user]"}},
		{[]byte(`{"type":"mode","mode":"x"}`), nil},
		{[]byte(`not json`), nil},
	}
	for _, c := range cases {
		if got := kinds(p.Line(c.line)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.line, got, c.want)
		}
	}
}

func TestTranscriptCostRestarts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.jsonl")
	os.WriteFile(path, []byte(`{"type":"cost-state","totalCostUSD":2}`+"\n"), 0o600)
	var p TranscriptParser
	p.costBefore(path, fileSize(path), false)
	p.Line([]byte(`{"type":"cost-state","totalCostUSD":2.5}`))
	p.Line([]byte(`{"type":"cost-state","totalCostUSD":0.25}`)) // a new process counting from 0
	if got := p.result().CostUSD; got != 0.75 {
		t.Errorf("cost %v, want 0.75", got)
	}
}

func TestAppendHook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "e.events")
	if err := AppendHook(path, strings.NewReader("{\n  \"hook_event_name\": \"Stop\"\n}\n")); err != nil {
		t.Fatal(err)
	}
	AppendHook(path, strings.NewReader(`{"hook_event_name":"SessionStart","transcript_path":"/t"}`))
	if err := AppendHook(path, strings.NewReader("nope")); err == nil {
		t.Error("appended input that is not JSON")
	}
	evs, next := readEvents(path, 0)
	if len(evs) != 2 || evs[0].Event != "Stop" || evs[1].TranscriptPath != "/t" || next != fileSize(path) {
		t.Errorf("events %+v next %d", evs, next)
	}
}

func TestReadLinesWaitsForWholeLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	os.WriteFile(path, []byte("a\nb"), 0o600)
	lines, next := readLines(path, 0)
	if len(lines) != 1 || next != 2 {
		t.Fatalf("lines %d next %d, want the whole line only", len(lines), next)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("c\n")
	f.Close()
	lines, _ = readLines(path, next)
	if len(lines) != 1 || string(lines[0].data) != "bc\n" {
		t.Errorf("lines %v", lines)
	}
}

// killTestServer stops a test's tmux server and removes its socket file,
// which tmux leaves behind in its directory ($TMUX_TMPDIR or /tmp, then
// tmux-<uid>) even when the server has already exited.
func killTestServer(socket string) {
	exec.Command("tmux", "-L", socket, "kill-server").Run()
	dir := os.Getenv("TMUX_TMPDIR")
	if dir == "" {
		dir = "/tmp"
	}
	os.Remove(filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), socket))
}

// TestTmuxReal drives a real tmux server (its own socket) with sh standing
// in for the CLI.
func TestTmuxReal(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	tm := Tmux{Socket: fmt.Sprintf("asst-test-%d", os.Getpid())}
	t.Cleanup(func() { killTestServer(tm.Socket) })
	if names, err := tm.List(); err != nil || len(names) != 0 {
		t.Fatalf("list without a server: %q %v", names, err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := tm.Start("asst-t1-s22", dir, []string{"sh", "-c", "IFS= read -r l; printf '%s' \"$l\" > " + out}); err != nil {
		t.Fatal(err)
	}
	if tm.Has("asst-t1-s2") {
		t.Error("Has matched a longer name")
	}
	if err := tm.Set("asst-t1-s22", "claude", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := tm.Paste("asst-t1-s22", `say "hi" $HOME`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := tm.Info("asst-t1-s22")
		if err != nil {
			t.Fatal(err)
		}
		if info.Dead {
			if info.Opts["claude"] != "abc" {
				t.Errorf("opts %v, want claude abc", info.Opts)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pane still running: %s", tm.Screen("asst-t1-s22"))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got, _ := os.ReadFile(out); !strings.Contains(string(got), `say "hi" $HOME`) {
		t.Errorf("pane read %q", got)
	}
	if names, _ := tm.List(); !slices.Equal(names, []string{"asst-t1-s22"}) {
		t.Errorf("list %q", names)
	}
	if err := tm.Kill("asst-t1-s22"); err != nil || tm.Has("asst-t1-s22") {
		t.Errorf("kill: %v", err)
	}
}

// TestTmuxStartRetriesForkFailure: a respawn that fails with tmux's "fork
// failed" (macOS, now and then) is tried again; a dead pane is respawned
// without -k.
func TestTmuxStartRetriesForkFailure(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := filepath.Join(dir, "tmux")
	os.WriteFile(script, []byte(`#!/bin/sh
echo "$*" >> `+log+`
case "$1" in
display-message) printf '1\t0\t\t\t\t\t\t\n' ;;
respawn-pane)
  if [ ! -e `+dir+`/failed ]; then touch `+dir+`/failed; echo "respawn pane failed: fork failed: Device not configured" >&2; exit 1; fi ;;
esac
`), 0o755)
	tm := Tmux{Command: script}
	if err := tm.Start("asst-t1-s2", dir, []string{"claude", "x"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	var respawns []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "respawn-pane") {
			respawns = append(respawns, l)
		}
	}
	if len(respawns) != 2 {
		t.Fatalf("respawns %q, want a failed one and its retry", respawns)
	}
	for _, r := range respawns {
		if strings.Contains(r, " -k ") {
			t.Errorf("respawned a dead pane with -k: %s", r)
		}
	}
}

// TestTmuxRealStartReplacesLivePane: Start on a session whose pane still runs
// replaces its process.
func TestTmuxRealStartReplacesLivePane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	tm := Tmux{Socket: fmt.Sprintf("asst-test-live-%d", os.Getpid())}
	t.Cleanup(func() { killTestServer(tm.Socket) })
	dir := t.TempDir()
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("asst-t1-s%d", i)
		if err := tm.Start(name, dir, []string{"sh", "-c", "exec sleep 60"}); err != nil {
			t.Fatalf("start %s: %v", name, err)
		}
	}
	out := filepath.Join(dir, "out")
	if err := tm.Start("asst-t1-s0", dir, []string{"sh", "-c", "echo replaced > " + out}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, _ := os.ReadFile(out); strings.TrimSpace(string(got)) == "replaced" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live pane not replaced: %s", tm.Screen("asst-t1-s0"))
		}
		time.Sleep(50 * time.Millisecond)
	}
}
