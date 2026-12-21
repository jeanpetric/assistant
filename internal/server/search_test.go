package server

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// GET /api/search and MCP search: Slack's syntax, groups, where each hit is,
// a bad query (400).
func TestSearchAPI(t *testing.T) {
	c := newClient(t)
	var ch store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "kitchen", "topic": "food"}, 201, &ch)
	var th store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "Bake a cake", "parent_id": ch.ID}, 201, &th)
	var msg store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/messages", map[string]any{"body": "Treba čokolade"}, 201, &msg)
	var loose store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "Cokolada for later"}, 201, &loose)

	var res store.SearchResults
	c.do("GET", "/api/search?q="+url.QueryEscape("cokolad"), nil, 200, &res)
	if len(res.Messages) != 1 || res.Messages[0].ID != msg.ID || *res.Messages[0].Thread != th.ID || res.Messages[0].Channel != "kitchen" ||
		res.Messages[0].Snippet != "Treba čokolade" || len(res.Messages[0].Marks) != 1 {
		t.Fatalf("messages = %+v", res.Messages)
	}
	if len(res.Tasks) != 1 || res.Tasks[0].ID != loose.ID || res.Tasks[0].Channel != "inbox" || res.Tasks[0].ChannelID != nil {
		t.Fatalf("tasks = %+v", res.Tasks)
	}
	c.do("GET", "/api/search?q="+url.QueryEscape("in:#kitchen"), nil, 200, &res)
	if len(res.Channels) != 1 || res.Channels[0].ID != ch.ID || len(res.Tasks) != 1 || len(res.Messages) != 2 { // the thread's root, the reply
		t.Fatalf("in:#kitchen = %+v", res)
	}
	c.do("GET", "/api/search?q="+url.QueryEscape("cokolad in:#inbox")+"&sort=recent&limit=1", nil, 200, &res)
	if len(res.Messages) != 0 || len(res.Tasks) != 1 {
		t.Fatalf("in:#inbox = %+v", res)
	}
	c.do("GET", "/api/search?q=", nil, 200, &res)
	if len(res.Messages)+len(res.Tasks)+len(res.Channels)+len(res.Summaries)+len(res.Memories) != 0 {
		t.Fatalf("empty = %+v", res)
	}
	c.do("GET", "/api/search?q="+url.QueryEscape("is:nothing"), nil, 400, nil)
	c.do("GET", "/api/search?q=x&limit=0", nil, 400, nil)
	c.do("GET", "/api/search?q=x&sort=best", nil, 400, nil)

	text, isErr := c.tool("search", map[string]any{"q": `"čokolade" from:me`, "sort": "recent", "limit": 5})
	if isErr {
		t.Fatal(text)
	}
	var got store.SearchResults
	if err := json.Unmarshal([]byte(text), &got); err != nil || len(got.Messages) != 1 || got.Messages[0].ID != msg.ID {
		t.Fatalf("search tool = %s, %v", text, err)
	}
	if text, isErr := c.tool("search", map[string]any{"q": "before:soon"}); !isErr || !strings.HasPrefix(text, "400") {
		t.Fatalf("bad query: %s", text)
	}
}
