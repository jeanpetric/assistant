package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// /channels is the Channels app: its own page and manifest (start_url and
// scope /channels, its own name and icons), a service worker that may
// control it, and the board's helpers loaded from /.
func TestChannelsPage(t *testing.T) {
	c := newClient(t)
	get := func(path string) (int, string, string) {
		res, err := http.Get(c.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Content-Type"), string(b)
	}
	for _, path := range []string{"/channels", "/channels/"} {
		code, ct, body := get(path)
		if code != 200 || !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s: %d %s", path, code, ct)
		}
		for _, want := range []string{`data-app="channels"`, `href="/channels/manifest.json"`, `src="/app.js"`, `src="/markdown.js"`, `src="/channels/channels.js"`, `href="/style.css"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s lacks %s", path, want)
			}
		}
	}
	_, _, raw := get("/channels/manifest.json")
	var m struct {
		Name, StartURL, Scope, Display string
		Icons                          []struct{ Src, Sizes, Type string }
	}
	if err := json.Unmarshal([]byte(strings.NewReplacer(`"start_url"`, `"StartURL"`).Replace(raw)), &m); err != nil {
		t.Fatal(err)
	}
	if m.Name != "Assistant Channels" || m.StartURL != "/channels" || m.Scope != "/channels" || m.Display != "standalone" || len(m.Icons) != 3 {
		t.Fatalf("manifest = %+v", m)
	}
	for _, i := range m.Icons {
		if code, ct, _ := get(i.Src); code != 200 || ct != i.Type {
			t.Fatalf("icon %s: %d %s", i.Src, code, ct)
		}
	}
	// At the root, so its scope may be /channels (the start_url, no slash).
	if code, ct, body := get("/channels-sw.js"); code != 200 || !strings.Contains(ct, "javascript") || !strings.Contains(body, "addEventListener('fetch'") {
		t.Fatalf("service worker: %d %s", code, ct)
	}
	// The board links to the Channels app, which opens in its own window.
	if _, _, body := get("/"); !strings.Contains(body, `href="/channels" target="assistant-channels"`) {
		t.Fatal("board lacks the Channels link")
	}
}

// A channel connected to company Slack carries its link; others an empty one.
func TestChannelsSlackMark(t *testing.T) {
	c := newClient(t)
	var a, b store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "shared"}, 201, &a)
	c.do("POST", "/api/channels", map[string]any{"name": "private"}, 201, &b)
	if _, err := c.app.Store.AddSlackConnection(t.Context(), store.SlackConnection{TaskID: a.ID, ChannelID: "C1", ChannelName: "shared", Scope: store.SlackChannel}); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Channels []struct {
			Name, Slack string
		}
	}
	c.do("GET", "/api/channels", nil, 200, &list)
	if len(list.Channels) != 2 || list.Channels[0].Name != "private" || list.Channels[0].Slack != "" ||
		list.Channels[1].Slack != "https://slack.com/app_redirect?channel=C1" {
		t.Fatalf("channels = %+v", list)
	}
}

// PATCH /api/task-messages/{id} and the MCP edit_task_message: an author
// edits their own message only.
func TestEditTaskMessageAPI(t *testing.T) {
	c := newClient(t)
	var task store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "t"}, 201, &task)
	sess, err := c.app.Store.CreateSession(t.Context(), store.Session{TaskID: task.ID, Status: store.StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	var mine, agent store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/messages", map[string]any{"body": "mine"}, 201, &mine)
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/messages", map[string]any{"body": "agent", "session_id": sess.ID}, 201, &agent)
	var got store.TaskMessage
	c.do("PATCH", "/api/task-messages/"+itoa(mine.ID), map[string]any{"body": "mine, edited"}, 200, &got)
	if got.Body != "mine, edited" || got.ID != mine.ID {
		t.Fatalf("edited = %+v", got)
	}
	c.do("PATCH", "/api/task-messages/"+itoa(agent.ID), map[string]any{"body": "x"}, 403, nil)
	c.do("PATCH", "/api/task-messages/"+itoa(mine.ID), map[string]any{"body": " "}, 400, nil)
	c.do("PATCH", "/api/task-messages/99999", map[string]any{"body": "x"}, 404, nil)

	if text, isErr := c.tool("edit_task_message", map[string]any{"message_id": agent.ID, "session_id": sess.ID, "body": "agent, edited"}); isErr || !strings.Contains(text, "agent, edited") {
		t.Fatalf("edit_task_message = %s", text)
	}
	if text, isErr := c.tool("edit_task_message", map[string]any{"message_id": mine.ID, "session_id": sess.ID, "body": "x"}); !isErr || !strings.HasPrefix(text, "403") {
		t.Fatalf("edit someone else's = %s", text)
	}
	if _, isErr := c.tool("edit_task_message", map[string]any{"message_id": mine.ID, "body": "x"}); !isErr {
		t.Fatal("edit_task_message without session_id")
	}
}
