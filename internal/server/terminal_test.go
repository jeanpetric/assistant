package server

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

type fakeTerminals struct{ opened []agent.Request }

func (f *fakeTerminals) Open(ctx context.Context, req agent.Request) error {
	f.opened = append(f.opened, req)
	return nil
}
func (f *fakeTerminals) AttachCommand(name string) string  { return "tmux attach -t " + name }
func (f *fakeTerminals) Sessions() ([]string, error)       { return nil, nil }
func (f *fakeTerminals) Kill(string) error                 { return nil }
func (f *fakeTerminals) Pending(string) (string, bool)     { return "", false }
func (f *fakeTerminals) Running(string) bool               { return false }
func (f *fakeTerminals) StopIdle(idle time.Duration) error { return nil }
func (f *fakeTerminals) Offer(string, int64, string) error { return nil }
func (f *fakeTerminals) Withdraw(string, int64) error      { return nil }
func (f *fakeTerminals) Guard(string, string) error        { return nil }

func TestOpenTerminalAPI(t *testing.T) {
	c := newClient(t)
	term := &fakeTerminals{}
	c.app.Terminals = term
	c.app.OpenCommand = func(string) error { return nil }
	ctx := t.Context()
	task, _ := c.app.Store.CreateTask(ctx, store.Task{Title: "T"})
	sess, err := c.app.StartSession(ctx, app.StartOpts{TaskID: task.ID, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	alone, _ := c.app.StartSession(ctx, app.StartOpts{Prompt: "alone"})
	c.app.Wait()
	name := app.TmuxName(task.ID, sess.ID)

	var got struct {
		Session struct {
			Terminal string `json:"terminal"`
		} `json:"session"`
	}
	c.do("GET", "/api/sessions/"+itoa(sess.ID), nil, http.StatusOK, &got)
	if got.Session.Terminal != "tmux attach -t "+name {
		t.Errorf("terminal %q", got.Session.Terminal)
	}
	var out app.TerminalOpened
	c.do("POST", "/api/sessions/"+itoa(sess.ID)+"/terminal", nil, http.StatusOK, &out)
	if !out.Opened || out.Command != "tmux attach -t "+name || len(term.opened) != 1 {
		t.Errorf("opened %+v, %d opens", out, len(term.opened))
	}
	c.do("POST", "/api/sessions/"+itoa(alone.ID)+"/terminal", nil, http.StatusBadRequest, nil)

	text, isErr := c.tool("open_terminal", map[string]any{"session_id": sess.ID})
	if isErr || !strings.Contains(text, `"command":"tmux attach -t `+name+`"`) {
		t.Errorf("open_terminal: %s", text)
	}

	js, _ := webFS.ReadFile("web/app.js")
	for _, want := range []string{"s.terminal && s.claude_session_id ?", "api('POST', `/api/sessions/${s.id}/terminal`)", "navigator.clipboard.writeText(out.command)"} {
		if !bytes.Contains(js, []byte(want)) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}
