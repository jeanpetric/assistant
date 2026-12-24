package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/server"
	"github.com/jeanpetric/assistant/internal/store"
)

// sandbox is a throwaway copy of the app: its own empty database, a copy of
// agents/, no Slack, no tmux. The case is played in it by the app's own code
// (Jean's message is posted and routed), so @lead gets exactly the system
// prompt and message the app would give it. Only @lead's first turn runs on
// the real CLI; whatever it sets off (a woken member, a session) is answered
// by a stub.
type sandbox struct {
	dir   string
	store *store.Store
	app   *app.App
	turn  *leadTurn
	mcp   *mcpRecorder
	srv   *httptest.Server
}

type options struct {
	Claude       string // the CLI
	Model        string
	AgentsDir    string
	Instructions []byte // in place of the agent's file in AgentsDir; nil: as it is there
	Budget       string // --max-budget-usd of one run
	Timeout      time.Duration
}

func newSandbox(o options) (sb *sandbox, err error) {
	dir, err := os.MkdirTemp("", "agent-eval-")
	if err != nil {
		return nil, err
	}
	sb = &sandbox{dir: dir}
	defer func() {
		if err != nil {
			sb.close()
		}
	}()
	work, agents := filepath.Join(dir, "work"), filepath.Join(dir, "agents")
	if err = os.Mkdir(work, 0o700); err != nil {
		return nil, err
	}
	// A copy, as the app writes to it.
	if err = os.CopyFS(agents, os.DirFS(o.AgentsDir)); err != nil {
		return nil, err
	}
	if o.Instructions != nil {
		if err = os.WriteFile(filepath.Join(agents, "lead.md"), o.Instructions, 0o600); err != nil {
			return nil, err
		}
	}
	if sb.store, err = store.Open(filepath.Join(dir, "eval.db")); err != nil {
		return nil, err
	}
	sb.store.SetAgentsDir(agents)
	if err = sb.store.LoadDefinitions(context.Background()); err != nil {
		return nil, err
	}
	sb.turn = &leadTurn{timeout: o.Timeout}
	sb.app = app.New(sb.store, sb.turn, work, "bypassPermissions")
	sb.app.AttentionDelay = time.Millisecond
	sb.mcp = &mcpRecorder{app: server.New(sb.app)}
	sb.srv = httptest.NewServer(sb.mcp)
	config := compact(map[string]any{"mcpServers": map[string]any{"assistant": map[string]string{"type": "http", "url": sb.srv.URL + "/mcp"}}})
	// The sandbox's MCP server is all the agent has: no files, no shell, no
	// web, none of the user's settings, hooks or other MCP servers.
	sb.turn.real = agent.ClaudeRunner{Command: o.Claude, ExtraArgs: []string{"--tools", "", "--strict-mcp-config", "--mcp-config", config,
		"--setting-sources", "", "--no-session-persistence", "--max-budget-usd", o.Budget, "--model", o.Model}}
	return sb, nil
}

func (sb *sandbox) close() {
	if sb.app != nil {
		sb.app.Wait()
	}
	if sb.srv != nil {
		sb.srv.Close()
	}
	if sb.store != nil {
		sb.store.Close()
	}
	os.RemoveAll(sb.dir)
}

// Run is one go at a case: what the agent did, and what is wrong with it.
type Run struct {
	Calls   []Call
	Texts   []string // what it wrote in its session, which nobody is sent
	Wrong   []string
	Err     error // it could not be judged: neither passed nor failed
	CostUSD float64
	Took    time.Duration
	Model   string
	Request agent.Request // what the app gave the agent
}

func (r Run) Passed() bool { return r.Err == nil && len(r.Wrong) == 0 }

func runCase(c Case, o options) Run {
	sb, err := newSandbox(o)
	if err != nil {
		return Run{Err: err}
	}
	defer sb.close()
	if err := sb.play(context.Background(), c); err != nil {
		return Run{Err: err}
	}
	sb.app.Wait()
	r := sb.turn.run()
	r.Calls = sb.mcp.recorded()
	switch {
	case r.Err != nil:
	case !sb.mcp.listed():
		// Without its tools an agent calls nothing, which would pass a must_not.
		r.Err = errors.New("the agent never loaded the app's tools")
	default:
		r.Wrong = c.Expect.Check(r.Calls)
	}
	return r
}

// play sets the scene, with the ids the message and channel really had, and
// posts Jean's message.
func (sb *sandbox) play(ctx context.Context, c Case) error {
	if err := sb.store.AddBlock(ctx, "tasks", c.Channel.ID, c.Channel.ID); err != nil {
		return err
	}
	ch, err := sb.store.CreateChannel(ctx, store.NewChannel{Name: c.Channel.Name})
	if err != nil {
		return err
	}
	for _, m := range c.Members {
		if _, err := sb.app.Invite(ctx, ch.ID, m, nil); err != nil {
			return fmt.Errorf("invite %s: %w", m, err)
		}
	}
	sb.app.Wait()
	if err := sb.store.AddBlock(ctx, "task_messages", c.Message.ID, c.Message.ID); err != nil {
		return err
	}
	x, err := sb.app.PostTaskMessage(ctx, store.TaskMessage{TaskID: ch.ID, Body: c.Message.Body}, app.PostOpts{})
	switch {
	case err != nil:
		return err
	case ch.ID != c.Channel.ID || x.ID != c.Message.ID:
		return fmt.Errorf("the sandbox gave ids %d and %d, not the case's", ch.ID, x.ID)
	case x.Routed == nil || x.Routed.Error != "":
		return fmt.Errorf("the message was not routed: %+v", x.Routed)
	}
	return nil
}

// leadTurn is the sandbox app's Runner: @lead's first turn goes to the real
// CLI, everything else gets a stub's answer.
type leadTurn struct {
	real    agent.Runner
	timeout time.Duration

	mu     sync.Mutex
	taken  bool
	result Run
	ended  bool
}

func (t *leadTurn) Run(ctx context.Context, req agent.Request, emit func(agent.Event)) error {
	t.mu.Lock()
	mine := !t.taken && !req.Ask && strings.Contains(req.SystemPrompt, "You are "+app.LeadTitle+",")
	if mine {
		t.taken = true
	}
	t.mu.Unlock()
	if !mine {
		reply := "ok"
		if req.Ask { // which members a message is for (see app.AttentionPrompt)
			reply = `{"pick": []}`
		}
		emit(agent.Event{Role: "system", Kind: "init", ClaudeSessionID: "stub"})
		emit(agent.Event{Role: "system", Kind: "result", Content: reply})
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	r := Run{Request: req}
	start := time.Now()
	r.Err = t.real.Run(ctx, req, func(ev agent.Event) {
		switch {
		case ev.Kind == "init":
			r.Model = ev.Model
		case ev.Role == "assistant" && ev.Kind == "text":
			r.Texts = append(r.Texts, ev.Content)
		case ev.Kind == "result":
			t.ended = true
			r.CostUSD = ev.CostUSD
		case ev.Kind == "error":
			r.Texts = append(r.Texts, "error: "+ev.Content)
		}
		emit(ev)
	})
	r.Took = time.Since(start)
	if r.Err == nil && !t.ended {
		r.Err = errors.New("the CLI ended without a result: " + strings.Join(r.Texts, " "))
	}
	t.mu.Lock()
	t.result = r
	t.mu.Unlock()
	return r.Err
}

func (t *leadTurn) run() Run {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.taken {
		return Run{Err: errors.New("the app gave @lead no turn")}
	}
	return t.result
}

// writeTools are the changing tools that act on the sandbox's own database
// only, so they are let through; so are all that read. Any other is recorded
// and refused: it could run a command (gh, a workflow's check) or write files.
var writeTools = []string{"post_task_message", "edit_task_message", "reply_in_thread", "create_task", "update_task", "move_task", "give_go", "wait_for_more",
	"start_session", "send_message", "invite_member", "kick_member", "propose_agent", "set_reminder", "mark_read"}

func letThrough(tool string) bool {
	for _, p := range []string{"get_", "list_", "search"} {
		if strings.HasPrefix(tool, p) {
			return true
		}
	}
	return slices.Contains(writeTools, tool)
}

// mcpRecorder is the MCP server the agent talks to: the sandbox app's own,
// with every tool call written down.
type mcpRecorder struct {
	app http.Handler

	mu    sync.Mutex
	calls []Call
	list  bool
}

func (m *mcpRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	json.Unmarshal(raw, &req)
	if req.Method != "tools/call" {
		if req.Method == "tools/list" {
			m.mu.Lock()
			m.list = true
			m.mu.Unlock()
		}
		m.app.ServeHTTP(w, r)
		return
	}
	// Written down before it runs, so that calls stay in order.
	m.mu.Lock()
	i := len(m.calls)
	m.calls = append(m.calls, Call{Tool: req.Params.Name, Args: req.Params.Arguments})
	m.mu.Unlock()
	rec := httptest.NewRecorder()
	if letThrough(req.Params.Name) {
		m.app.ServeHTTP(rec, r)
	} else {
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteString(compact(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"isError": true,
			"content": []map[string]string{{"type": "text", "text": req.Params.Name + " is not available here"}}}}))
	}
	var res struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &res)
	failed := ""
	switch {
	case res.Error != nil:
		failed = res.Error.Message
	case res.Result.IsError && len(res.Result.Content) > 0:
		failed = res.Result.Content[0].Text
	case res.Result.IsError:
		failed = "failed"
	}
	m.mu.Lock()
	m.calls[i].Error = failed
	m.mu.Unlock()
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.WriteHeader(rec.Code)
	w.Write(rec.Body.Bytes())
}

func (m *mcpRecorder) recorded() []Call {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func (m *mcpRecorder) listed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.list
}

// toolNames are the app's tools, as its MCP server lists them.
func (sb *sandbox) toolNames() ([]string, error) {
	res, err := http.Post(sb.srv.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	var names []string
	for _, t := range out.Result.Tools {
		names = append(names, t.Name)
	}
	return names, nil
}
