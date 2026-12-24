package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrDetach, as the cause of a tmux turn's cancelled context, leaves the turn
// running in its tmux session: the app is stopping and picks it up again on
// its next start (TmuxRunner.Run with Observe). Any other cancel interrupts it.
var ErrDetach = errors.New("detached from the tmux session")

// TmuxPrefix starts the names of the tmux sessions TmuxRunner runs.
const TmuxPrefix = "asst-"

// TmuxRunner runs a session's turns in the interactive claude CLI inside its
// own tmux session (Request.Tmux), where the user can open it; turns without
// one go to Print. Each turn's prompt is pasted into the CLI; its transcript
// is read from the JSONL the CLI writes, and the CLI's hooks (SessionStart,
// UserPromptSubmit, Stop, Notification) append their input to an events file
// in Dir, which tells when the CLI is up and when a turn ends.
//
// The tmux session keeps between turns what the runner needs to know (see
// tmuxOpts): the CLI session its pane runs, how far its transcript and events
// were read and when it was last active. A pane whose CLI was stopped for
// being idle (StopIdle) gets it back on the next turn or Open.
type TmuxRunner struct {
	Print     Runner
	Mux       Mux
	Command   string   // defaults to "claude"
	ExtraArgs []string // appended to every CLI start
	// Dir holds the events files, one per tmux session.
	Dir string
	// Hook is the command each hook runs; the events file is added as its
	// last argument, and the hook's input is on its stdin (see RunHook).
	Hook []string
	// Poll is how often a turn reads the transcript and events (default
	// 250ms), StartWait how long the CLI may take to start (default 60s),
	// Settle the pause between its start and the first paste (default 1.5s).
	Poll, StartWait, Settle time.Duration
	// TrustSettle is how long Yes stays selected on the trust prompt before
	// Enter (default 750ms, see trustAnswer).
	TrustSettle time.Duration

	mu     sync.Mutex
	locks  map[string]*sync.Mutex
	active map[string]int // turns running per tmux session
}

func (r *TmuxRunner) dur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func (r *TmuxRunner) lock(name string) func() {
	r.mu.Lock()
	if r.locks == nil {
		r.locks = map[string]*sync.Mutex{}
	}
	l := r.locks[name]
	if l == nil {
		l = &sync.Mutex{}
		r.locks[name] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (r *TmuxRunner) setActive(name string, d int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		r.active = map[string]int{}
	}
	r.active[name] += d
	if r.active[name] <= 0 {
		delete(r.active, name)
	}
}

func (r *TmuxRunner) isActive(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[name] > 0
}

// EventsPath is the file the tmux session's hooks append to.
func (r *TmuxRunner) EventsPath(name string) string { return filepath.Join(r.Dir, name+".events") }

// AttachCommand is the shell command that opens the tmux session.
func (r *TmuxRunner) AttachCommand(name string) string {
	if t, ok := r.Mux.(Tmux); ok && t.Socket != "" {
		return fmt.Sprintf("tmux -L %s attach -t %s", shellQuote(t.Socket), shellQuote(name))
	}
	return "tmux attach -t " + shellQuote(name)
}

// hookEvent is a hook's input, as it lands in the events file.
type hookEvent struct {
	Event            string `json:"hook_event_name"`
	SessionID        string `json:"session_id"`
	TranscriptPath   string `json:"transcript_path"`
	Prompt           string `json:"prompt"`
	Message          string `json:"message"`
	NotificationType string `json:"notification_type"`
	// Set on Stop by CLIs that give it: the turn's final reply.
	LastAssistantMessage string `json:"last_assistant_message"`
	// Offer: on Delivered (written by RunHook), the offered message taken in.
	Offer int64 `json:"offer,omitempty"`
}

// hookSettings is the --settings JSON that installs the hooks for one events file.
func (r *TmuxRunner) hookSettings(events string) string {
	argv := append(append([]string{}, r.Hook...), events)
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = shellQuote(a)
	}
	entry := []map[string]any{{"hooks": []map[string]string{{"type": "command", "command": strings.Join(quoted, " ")}}}}
	hooks := map[string]any{}
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop", "Notification", "PostToolUse", "PostToolUseFailure"} {
		hooks[ev] = entry
	}
	hooks["PreToolUse"] = []map[string]any{{"matcher": strings.Join(EditTools, "|"), "hooks": entry[0]["hooks"]}}
	raw, _ := json.Marshal(map[string]any{"hooks": hooks})
	return string(raw)
}

// TmuxDisallowed are tools a tmux session may not use: the interactive CLI
// would wait in its terminal for the answer, where the app cannot give it.
// The agent asks in its reply instead.
var TmuxDisallowed = []string{"AskUserQuestion"}

// args are the CLI's arguments for a start in a tmux session.
func (r *TmuxRunner) args(req Request, id string, fresh bool) []string {
	command := r.Command
	if command == "" {
		command = "claude"
	}
	// The tmux server may have been started from a claude session.
	args := []string{"env", "-u", "CLAUDECODE", "-u", "CLAUDE_CODE_ENTRYPOINT", command}
	if fresh {
		args = append(args, "--session-id", id)
	} else {
		args = append(args, "--resume", id)
	}
	args = append(args, "--settings", r.hookSettings(r.EventsPath(req.Tmux)))
	if req.Mode != "" && req.Mode != "default" {
		args = append(args, "--permission-mode", req.Mode)
	}
	if req.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", req.SystemPrompt)
	}
	args = append(args, "--disallowedTools", strings.Join(append(append([]string{}, TmuxDisallowed...), req.DisallowedTools...), ","))
	if len(req.AllowedTools) > 0 {
		args = append(args, "--allowedTools", strings.Join(req.AllowedTools, ","))
	}
	args = append(args, r.ExtraArgs...)
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	return args
}

// ensure has the CLI run req's session in the tmux session, starting it
// (fresh without req.ResumeID, resumed otherwise) unless it runs there
// already. It returns the CLI's session id.
func (r *TmuxRunner) ensure(ctx context.Context, req Request) (string, error) {
	name := req.Tmux
	defer r.lock(name)()
	var info PaneInfo
	if r.Mux.Has(name) {
		var err error
		if info, err = r.Mux.Info(name); err != nil {
			return "", err
		}
		if cur := info.Opts["claude"]; !info.Dead && cur != "" && cur == req.ResumeID {
			return cur, nil
		}
	}
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return "", err
	}
	events := r.EventsPath(name)
	evOff := fileSize(events)
	id, fresh := req.ResumeID, req.ResumeID == ""
	if fresh {
		id = newUUID()
	}
	if err := r.Mux.Start(name, req.Workdir, r.args(req, id, fresh)); err != nil {
		return "", err
	}
	if err := r.Mux.Set(name, "claude", id); err != nil {
		return "", err
	}
	r.Mux.Set(name, "dir", req.Workdir)
	r.Mux.Set(name, "active", strconv.FormatInt(time.Now().Unix(), 10))
	wait := r.dur(r.StartWait, 60*time.Second)
	deadline := time.Now().Add(wait)
	trust := trustAnswer{settle: r.dur(r.TrustSettle, 750*time.Millisecond)}
	for {
		evs, _ := readEvents(events, evOff)
		for _, ev := range evs {
			if ev.Event != "SessionStart" {
				continue
			}
			if ev.SessionID != "" && ev.SessionID != id {
				id = ev.SessionID
				r.Mux.Set(name, "claude", id)
			}
			// A new transcript is read from here on: what it held before
			// (an earlier -p session's turns) is in the app already.
			if ev.TranscriptPath != "" && ev.TranscriptPath != info.Opts["transcript"] {
				r.Mux.Set(name, "transcript", ev.TranscriptPath)
				r.Mux.Set(name, "offset", strconv.FormatInt(fileSize(ev.TranscriptPath), 10))
			}
			if err := sleep(ctx, r.dur(r.Settle, 1500*time.Millisecond)); err != nil {
				return "", err
			}
			return id, nil
		}
		if i, err := r.Mux.Info(name); err == nil && i.Dead {
			r.Mux.Set(name, "claude", "")
			return "", startError(req.Workdir, r.Mux.Screen(name), 0)
		}
		if time.Now().After(deadline) {
			return "", startError(req.Workdir, r.Mux.Screen(name), wait)
		}
		// The interactive CLI asks whether to trust a new folder before it
		// runs hooks; the user chose the session's directory (print mode
		// skips the question).
		if key := trust.key(r.Mux.Screen(name), time.Now()); key != "" {
			r.Mux.Keys(name, key)
		}
		if err := sleep(ctx, r.dur(r.Poll, 250*time.Millisecond)); err != nil {
			return "", err
		}
	}
}

// Open has the CLI run req's session in its tmux session, resuming it if
// it was stopped, so the user can attach to it.
func (r *TmuxRunner) Open(ctx context.Context, req Request) error {
	if req.Tmux == "" || req.ResumeID == "" {
		return errors.New("the session has no claude session to open yet")
	}
	_, err := r.ensure(ctx, req)
	return err
}

func (r *TmuxRunner) Run(ctx context.Context, req Request, emit func(Event)) error {
	if req.Tmux == "" {
		if r.Print == nil {
			return errors.New("no runner for turns outside tmux")
		}
		return r.Print.Run(ctx, req, emit)
	}
	if req.Fork {
		return errors.New("a tmux session cannot fork")
	}
	name := req.Tmux
	r.setActive(name, 1)
	defer func() {
		r.Mux.Set(name, "active", strconv.FormatInt(time.Now().Unix(), 10))
		r.setActive(name, -1)
	}()
	if !req.Observe {
		id, err := r.ensure(ctx, req)
		if err != nil {
			return err
		}
		emit(Event{Role: "system", Kind: "init", ClaudeSessionID: id})
	} else if !r.Mux.Has(name) {
		return fmt.Errorf("tmux session %s is gone", name)
	}
	info, err := r.Mux.Info(name)
	if err != nil {
		return err
	}
	t := &turn{r: r, name: name, emit: emit, transcript: info.Opts["transcript"]}
	t.off, _ = strconv.ParseInt(info.Opts["offset"], 10, 64)
	t.evOff, _ = strconv.ParseInt(info.Opts["events"], 10, 64)
	// Picking up a turn, its reply may have been read before.
	t.p.costBefore(t.transcript, t.off, req.Observe && req.Prompt == "")
	events := r.EventsPath(name)
	switch {
	case !req.Observe:
		// Our paste's prompt is the first after this; earlier ones were typed
		// in the terminal while the app did not watch.
		t.evOff = fileSize(events)
		t.skipFrom, t.stopOK = fileSize(t.transcript), true
		if err := r.Mux.Paste(name, req.Prompt); err != nil {
			return err
		}
	case req.Prompt != "":
		// A prompt typed in the terminal: the app has recorded it; the turn
		// is the one it starts.
		t.skipFrom = t.off
	default:
		// Picking up a turn that ran on while the app was away.
		t.skipFrom, t.stopOK = -1, true
	}
	if req.Observe && req.Prompt == "" && turnOver(events, t.evOff) {
		return nil
	}
	poll := r.dur(r.Poll, 250*time.Millisecond)
	for i := 0; ; i++ {
		t.drain()
		evs, next := readEvents(events, t.evOff)
		for _, ev := range evs {
			switch ev.Event {
			case "UserPromptSubmit":
				t.stopOK = true
			case "Stop":
				if !t.stopOK {
					continue
				}
				// The transcript's last lines may land just after the hook.
				time.Sleep(poll)
				t.drain()
				t.evOff = next
				t.save()
				if ev.LastAssistantMessage != "" {
					t.p.last = ev.LastAssistantMessage
				}
				emit(t.p.result())
				return nil
			case "Delivered":
				emit(Event{Role: "user", Kind: "delivered", Content: ev.Prompt, Offer: ev.Offer})
			case "Notification":
				if ev.NotificationType == "permission_prompt" || ev.NotificationType == "elicitation_dialog" {
					emit(Event{Role: "system", Kind: "waiting", Content: ev.Message})
				}
			}
		}
		t.evOff = next
		if i%4 == 3 {
			if info, err := r.Mux.Info(name); err != nil || info.Dead {
				t.drain()
				t.save()
				r.Mux.Set(name, "claude", "")
				return fmt.Errorf("claude exited in tmux session %s: %s", name, r.Mux.Screen(name))
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), ErrDetach) {
				t.save()
				return ctx.Err()
			}
			r.Mux.Keys(name, "Escape")
			// What the interrupt writes is not news.
			time.Sleep(poll)
			t.emit = func(Event) {}
			t.drain()
			t.evOff = fileSize(events)
			t.save()
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// turnOver reports whether the turn to pick up was read to its end before:
// its Stop is among the events read (up to off), and nothing started or ended
// since. The app was stopped just as the turn ended, after its result was
// passed on; waiting for another Stop would never end.
func turnOver(events string, off int64) bool {
	evs, _ := readEvents(events, 0)
	later, _ := readEvents(events, off)
	last := ""
	for i, ev := range evs {
		if ev.Event != "UserPromptSubmit" && ev.Event != "Stop" {
			continue
		}
		if i >= len(evs)-len(later) {
			return false
		}
		last = ev.Event
	}
	return last == "Stop"
}

// turn is a turn being read from its transcript.
type turn struct {
	r          *TmuxRunner
	name       string
	emit       func(Event)
	transcript string
	off, evOff int64
	saved      int64
	// skipFrom: the first prompt at or after this offset is the turn's own,
	// which the app recorded; -1 skips none.
	skipFrom int64
	stopOK   bool // a Stop ends the turn; until then, one is an earlier turn's
	p        TranscriptParser
}

func (t *turn) drain() {
	if t.transcript == "" {
		return
	}
	lines, next := readLines(t.transcript, t.off)
	for _, l := range lines {
		for _, ev := range t.p.Line(l.data) {
			if ev.Role == "user" && ev.Kind == "text" && t.skipFrom >= 0 && l.off >= t.skipFrom {
				t.skipFrom = -1
				continue
			}
			t.emit(ev)
		}
	}
	t.off = next
	if t.off != t.saved {
		t.save()
	}
}

func (t *turn) save() {
	t.r.Mux.Set(t.name, "offset", strconv.FormatInt(t.off, 10))
	t.r.Mux.Set(t.name, "events", strconv.FormatInt(t.evOff, 10))
	t.saved = t.off
}

// Pending is a prompt the user typed in the tmux session's terminal that no
// turn has read yet.
func (r *TmuxRunner) Pending(name string) (string, bool) {
	if r.isActive(name) {
		return "", false
	}
	info, err := r.Mux.Info(name)
	if err != nil {
		return "", false
	}
	off, _ := strconv.ParseInt(info.Opts["events"], 10, 64)
	evs, _ := readEvents(r.EventsPath(name), off)
	for _, ev := range evs {
		if ev.Event == "UserPromptSubmit" {
			return ev.Prompt, true
		}
	}
	return "", false
}

// Running reports whether the tmux session's pane runs the CLI.
func (r *TmuxRunner) Running(name string) bool {
	if !r.Mux.Has(name) {
		return false
	}
	info, err := r.Mux.Info(name)
	return err == nil && !info.Dead && info.Opts["claude"] != ""
}

// Sessions are the tmux sessions the runner made.
func (r *TmuxRunner) Sessions() ([]string, error) {
	names, err := r.Mux.List()
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, TmuxPrefix) {
			out = append(out, n)
		}
	}
	return out, err
}

// Kill ends the tmux session and its CLI.
func (r *TmuxRunner) Kill(name string) error {
	defer r.lock(name)()
	err := r.Mux.Kill(name)
	os.Remove(r.EventsPath(name))
	r.Withdraw(name, 0)
	r.Guard(name, "")
	return err
}

// StopIdle stops the CLI in each tmux session that has had no turn for idle
// and that no terminal shows; the session stays, and the next turn or Open
// resumes the CLI.
func (r *TmuxRunner) StopIdle(idle time.Duration) error {
	names, err := r.Sessions()
	if err != nil {
		return err
	}
	now := time.Now()
	for _, name := range names {
		r.stopIdle(name, idle, now)
	}
	return nil
}

func (r *TmuxRunner) stopIdle(name string, idle time.Duration, now time.Time) {
	defer r.lock(name)()
	info, err := r.Mux.Info(name)
	if err != nil || info.Dead || info.Opts["claude"] == "" {
		return
	}
	stamp := strconv.FormatInt(now.Unix(), 10)
	if r.isActive(name) || info.Attached {
		r.Mux.Set(name, "active", stamp)
		return
	}
	last, _ := strconv.ParseInt(info.Opts["active"], 10, 64)
	if last == 0 {
		r.Mux.Set(name, "active", stamp)
		return
	}
	if now.Sub(time.Unix(last, 0)) < idle {
		return
	}
	msg := fmt.Sprintf("claude was stopped after %s without a turn; the next message, or opening the session from the app, resumes it.", idle)
	if err := r.Mux.Start(name, info.Opts["dir"], []string{"sh", "-c", "echo " + shellQuote(msg) + "; exec sleep 2147483647"}); err == nil {
		r.Mux.Set(name, "claude", "")
	}
}

// TranscriptParser converts the lines of the JSONL transcript the claude CLI
// writes into events. A turn's result is made from what it saw.
type TranscriptParser struct {
	last    string  // the latest assistant text
	cost    float64 // the session's cost as last written
	added   float64 // cost added since the parser started
	windows map[string]int
}

// costBefore reads the session's cost so far from the transcript's first off
// bytes: what is written after adds to it. With reply, the latest assistant
// text there is the reply so far.
func (p *TranscriptParser) costBefore(path string, off int64, reply bool) {
	if path == "" || off == 0 {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, off))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		b := sc.Bytes()
		if bytes.Contains(b, []byte(`"cost-state"`)) {
			var l transcriptLine
			if json.Unmarshal(b, &l) == nil && l.Type == "cost-state" {
				p.cost = l.TotalCostUSD
			}
		} else if reply && bytes.Contains(b, []byte(`"assistant"`)) {
			var l transcriptLine
			if json.Unmarshal(b, &l) == nil && l.Type == "assistant" && !l.IsSidechain {
				for _, ev := range contentEvents("assistant", l.Message.Content) {
					if ev.Kind == "text" {
						p.last = ev.Content
					}
				}
			}
		}
	}
}

type transcriptLine struct {
	Type          string          `json:"type"`
	IsSidechain   bool            `json:"isSidechain"`
	IsMeta        bool            `json:"isMeta"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	TotalCostUSD  float64         `json:"totalCostUSD"`
	ModelUsage    map[string]struct {
		ContextWindow int `json:"contextWindow"`
	} `json:"modelUsage"`
	Message struct {
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens         int `json:"input_tokens"`
			CacheCreationTokens int `json:"cache_creation_input_tokens"`
			CacheReadTokens     int `json:"cache_read_input_tokens"`
			OutputTokens        int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// Line converts one transcript line. A prompt (the user's own message,
// pasted or typed) is a user text event; what the CLI adds on the user's
// side (an expanded skill, a command's output) is context. Subagents' lines,
// bookkeeping and malformed lines yield none.
func (p *TranscriptParser) Line(line []byte) []Event {
	var l transcriptLine
	if err := json.Unmarshal(line, &l); err != nil || l.IsSidechain {
		return nil
	}
	switch l.Type {
	case "assistant":
		out := contentEvents("assistant", l.Message.Content)
		for _, ev := range out {
			if ev.Kind == "text" {
				p.last = ev.Content
			}
		}
		if u := l.Message.Usage; u != nil {
			if n := u.InputTokens + u.CacheCreationTokens + u.CacheReadTokens + u.OutputTokens; n > 0 {
				out = append(out, Event{Role: "system", Kind: "usage", ContextTokens: n})
			}
		}
		return out
	case "user":
		if l.IsMeta {
			return nil
		}
		out := contentEvents("user", l.Message.Content)
		if len(l.ToolUseResult) > 0 && string(l.ToolUseResult) != "null" {
			return out
		}
		for i, ev := range out {
			if ev.Kind == "context" && isPrompt(ev.Content) {
				out[i].Kind = "text"
			}
		}
		return out
	case "cost-state":
		// The total carries on across the CLI's restarts; a lower one started over.
		if l.TotalCostUSD >= p.cost {
			p.added += l.TotalCostUSD - p.cost
		} else {
			p.added += l.TotalCostUSD
		}
		p.cost = l.TotalCostUSD
		for model, u := range l.ModelUsage {
			if u.ContextWindow > 0 {
				if p.windows == nil {
					p.windows = map[string]int{}
				}
				p.windows[model] = u.ContextWindow
			}
		}
	}
	return nil
}

// isPrompt tells the user's own words from what the CLI writes on their side.
func isPrompt(s string) bool {
	s = strings.TrimSpace(s)
	return !strings.HasPrefix(s, "<command-") && !strings.HasPrefix(s, "<local-command") &&
		!strings.HasPrefix(s, "[Request interrupted") && !strings.HasPrefix(s, "<system-reminder>")
}

// result is the turn's result event: its final reply and the cost it added.
func (p *TranscriptParser) result() Event {
	ev := Event{Role: "system", Kind: "result", Content: p.last, CostUSD: p.added, ContextWindows: p.windows}
	p.added = 0
	return ev
}

type fileLine struct {
	off  int64
	data []byte
}

// readLines reads the complete lines of path from off on, returning them and
// the offset after the last.
func readLines(path string, off int64) ([]fileLine, int64) {
	f, err := os.Open(path)
	if err != nil {
		return nil, off
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, off
	}
	rd := bufio.NewReaderSize(f, 1<<20)
	var out []fileLine
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			// A partial line is read once it is complete.
			return out, off
		}
		if len(bytes.TrimSpace(line)) > 0 {
			out = append(out, fileLine{off: off, data: line})
		}
		off += int64(len(line))
	}
}

func readEvents(path string, off int64) ([]hookEvent, int64) {
	lines, next := readLines(path, off)
	var out []hookEvent
	for _, l := range lines {
		var ev hookEvent
		if json.Unmarshal(l.data, &ev) == nil && ev.Event != "" {
			out = append(out, ev)
		}
	}
	return out, next
}

// AppendHook appends a hook's input (JSON on r) to the events file at path as
// one line.
func AppendHook(path string, r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return fmt.Errorf("hook input: %w", err)
	}
	buf.WriteByte('\n')
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func fileSize(path string) int64 {
	if path == "" {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// shellQuote quotes s for sh.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:@") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
