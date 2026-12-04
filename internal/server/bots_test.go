package server

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

func TestBotRoutes(t *testing.T) {
	c := newClient(t)
	ctx := context.Background()
	var b store.Bot
	c.do("POST", "/api/bots", map[string]any{"name": "Budgeting", "prompt": "Read {{.Bot.Name}}", "cron": "0 8 * * 1-5", "project_id": 1}, 201, &b)
	if b.ID == 0 || !b.Enabled || b.TimeoutMinutes != 30 || b.Kind != "task" || b.NextRunAt == nil {
		t.Fatalf("bot = %+v", b)
	}
	sk, _ := c.app.Store.SaveSkill(ctx, store.Skill{Name: "Digest", Body: "Do it"})
	for _, bad := range []map[string]any{
		{"name": "B", "cron": "0 8 * * *", "project_id": 1},
		{"name": "B", "prompt": "p", "skill_id": sk.ID, "cron": "0 8 * * *", "project_id": 1},
		{"name": "B", "prompt": "p", "cron": "nope", "project_id": 1},
		{"name": "B", "prompt": "p", "cron": "0 8 * * *", "project_id": 1, "kind": "nope"},
		{"name": "B", "prompt": "p", "cron": "0 8 * * *", "project_id": 99},
	} {
		c.do("POST", "/api/bots", bad, 400, nil)
	}
	path := "/api/bots/" + itoa(b.ID)
	c.do("PATCH", path, map[string]any{"enabled": false, "ready": true}, 200, &b)
	if b.Enabled || !b.Ready || b.Prompt != "Read {{.Bot.Name}}" {
		t.Fatalf("patched = %+v", b)
	}
	c.do("PATCH", path, map[string]any{"skill_id": sk.ID}, 400, nil) // a prompt and a skill
	c.do("PATCH", path, map[string]any{"skill_id": sk.ID, "prompt": ""}, 200, &b)
	if b.SkillID == nil || *b.SkillID != sk.ID || b.Prompt != "" {
		t.Fatalf("switched to a skill: %+v", b)
	}
	c.do("PATCH", path, map[string]any{"skill_id": nil, "prompt": "Again"}, 200, &b)
	if b.SkillID != nil || b.Prompt != "Again" {
		t.Fatalf("back to a prompt: %+v", b)
	}
	var got store.Bot
	c.do("GET", path, nil, 200, &got)
	var all []store.Bot
	c.do("GET", "/api/bots", nil, 200, &all)
	if got.ID != b.ID || len(all) != 1 {
		t.Fatalf("got %+v, all %+v", got, all)
	}

	// Run now works on a disabled bot; this run reports nothing, so it fails.
	var run store.BotRun
	c.do("POST", path+"/run", nil, 201, &run)
	if run.Status != store.BotRunRunning || run.SessionID == nil {
		t.Fatalf("run = %+v", run)
	}
	c.app.Wait()
	var runs []store.BotRun
	c.do("GET", path+"/runs", nil, 200, &runs)
	if len(runs) != 1 || runs[0].Status != store.BotRunFailed || runs[0].Error != "no report_findings" {
		t.Fatalf("runs = %+v", runs)
	}
	// While a run is under way, Run now is refused.
	c.app.Store.StartBotRun(ctx, b.ID)
	c.do("POST", path+"/run", nil, 409, nil)

	c.do("DELETE", path, nil, 204, nil)
	c.do("GET", path, nil, 404, nil)
	c.do("GET", path+"/runs", nil, 404, nil)
}

func TestBotMCPTools(t *testing.T) {
	c := newClient(t)
	ctx := context.Background()
	_, out := c.rpc(map[string]any{"id": 1, "method": "tools/list"})
	var names []string
	for _, x := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	for _, want := range []string{"list_bots", "create_bot", "update_bot", "delete_bot", "run_bot", "report_findings"} {
		if !slices.Contains(names, want) {
			t.Errorf("no tool %s", want)
		}
	}
	for _, n := range names {
		if strings.Contains(n, "schedule") {
			t.Errorf("schedule tool %s", n)
		}
	}
	// A bot's session may use report_findings alone of these tools.
	denied := c.app.BotDisallowedTools
	if len(denied) != len(names)-1 || slices.Contains(denied, "mcp__assistant__report_findings") ||
		!slices.Contains(denied, "mcp__assistant__create_task") || !slices.Contains(denied, "mcp__assistant__list_bots") {
		t.Fatalf("denied = %v", denied)
	}

	text, isErr := c.tool("create_bot", map[string]any{"name": "B", "prompt": "p", "cron": "0 8 * * *", "project_id": 1})
	var b store.Bot
	if isErr || json.Unmarshal([]byte(text), &b) != nil || b.ID == 0 {
		t.Fatalf("create_bot: %s", text)
	}
	if text, isErr := c.tool("create_bot", map[string]any{"name": "B", "cron": "0 8 * * *", "project_id": 1}); !isErr || !strings.HasPrefix(text, "400") {
		t.Fatalf("create_bot without a prompt: %s", text)
	}
	if text, isErr := c.tool("update_bot", map[string]any{"bot_id": b.ID, "name": "Renamed"}); isErr || !strings.Contains(text, `"name":"Renamed"`) {
		t.Fatalf("update_bot: %s", text)
	}
	if text, isErr := c.tool("list_bots", nil); isErr || !strings.Contains(text, "Renamed") {
		t.Fatalf("list_bots: %s", text)
	}
	text, isErr = c.tool("run_bot", map[string]any{"bot_id": b.ID})
	var run store.BotRun
	if isErr || json.Unmarshal([]byte(text), &run) != nil || run.SessionID == nil {
		t.Fatalf("run_bot: %s", text)
	}
	c.app.Wait()

	// report_findings: only the session of a run under way.
	if text, isErr := c.tool("report_findings", map[string]any{"session_id": *run.SessionID, "findings": []any{}}); !isErr || !strings.HasPrefix(text, "409") {
		t.Fatalf("finished run: %s", text)
	}
	live, _ := c.app.Store.StartBotRun(ctx, b.ID)
	sess, _ := c.app.Store.CreateSession(ctx, store.Session{Title: "Bot: B", Trigger: fmt.Sprintf("bot:%d", b.ID)})
	c.app.Store.SetBotRunSession(ctx, live.ID, sess.ID)
	if text, isErr := c.tool("report_findings", map[string]any{"session_id": sess.ID,
		"findings": []any{map[string]any{"key": "k", "title": "T", "summary": "S", "link": "https://l"}}, "resolved_keys": []string{"old"}}); isErr {
		t.Fatalf("report_findings: %s", text)
	}
	if got, _ := c.app.Store.BotRun(ctx, live.ID); !strings.Contains(got.Report, `"key":"k"`) || !strings.Contains(got.Report, `"resolved_keys":["old"]`) {
		t.Fatalf("report = %q", got.Report)
	}
	if text, isErr := c.tool("report_findings", map[string]any{"session_id": sess.ID,
		"findings": []any{map[string]any{"key": "", "title": "T"}}}); !isErr || !strings.HasPrefix(text, "400") {
		t.Fatalf("empty key: %s", text)
	}
	// done_tasks only from a bot with close_tasks.
	done := map[string]any{"session_id": sess.ID, "findings": []any{}, "done_tasks": []any{map[string]any{"task_id": 1, "reason": "PR merged"}}}
	if text, isErr := c.tool("report_findings", done); !isErr || !strings.HasPrefix(text, "400") {
		t.Fatalf("done_tasks without close_tasks: %s", text)
	}
	if text, isErr := c.tool("update_bot", map[string]any{"bot_id": b.ID, "close_tasks": true, "allowed_tools": []string{"Bash(gh pr view:*)"}}); isErr ||
		!strings.Contains(text, `"close_tasks":true`) || !strings.Contains(text, `"allowed_tools":["Bash(gh pr view:*)"]`) {
		t.Fatalf("update_bot close_tasks: %s", text)
	}
	if text, isErr := c.tool("report_findings", done); isErr || !strings.Contains(text, `"done_tasks":1`) {
		t.Fatalf("done_tasks: %s", text)
	}
	if text, isErr := c.tool("delete_bot", map[string]any{"bot_id": b.ID}); isErr {
		t.Fatalf("delete_bot: %s", text)
	}
	if _, err := c.app.Store.Bot(ctx, b.ID); err == nil {
		t.Fatal("bot not deleted")
	}
}
