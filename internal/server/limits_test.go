package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

// Limits through the MCP tools (each maps to its route): numbers and hold,
// a pair at its limit, @lead's decision, Jean's override.
func TestLimitsMCP(t *testing.T) {
	c := newClient(t)
	ctx := context.Background()
	call := func(name string, args map[string]any) string {
		t.Helper()
		text, isErr := c.tool(name, args)
		if isErr {
			t.Fatalf("%s: %s", name, text)
		}
		return text
	}
	var ch store.Task
	json.Unmarshal([]byte(call("create_channel", map[string]any{"name": "ideas"})), &ch)
	var v app.LimitsView
	json.Unmarshal([]byte(call("set_limits", map[string]any{"task_id": ch.ID, "max_rounds": 2})), &v)
	if v.Own.MaxRounds != 2 || v.MaxRounds != 2 || v.CostLimit != store.DefaultCostLimit {
		t.Fatalf("set_limits = %+v", v)
	}
	st := c.app.Store
	th, _ := st.CreateTask(ctx, store.Task{Title: "T", ParentID: &ch.ID})
	rev, _ := st.CreateAgent(ctx, store.Agent{Handle: "@rev"}, store.AgentByUser, nil)
	dev, _ := st.CreateAgent(ctx, store.Agent{Handle: "@dev"}, store.AgentByUser, nil)
	st.OpenFinding(ctx, th.ID, rev.ID, dev.ID, 1)
	st.CloseRound(ctx, th.ID, rev.ID, dev.ID, 2)
	json.Unmarshal([]byte(call("get_limits", map[string]any{"task_id": th.ID})), &v)
	if len(v.Pairs) != 1 || v.Pairs[0].Reviewer != "@rev" || v.Pairs[0].Rounds != 1 || v.Pairs[0].Limit != 2 || v.Pairs[0].Backstop != 4 {
		t.Fatalf("get_limits = %+v", v)
	}
	if text, isErr := c.tool("decide_limit", map[string]any{"thread_id": th.ID, "reviewer": "@rev", "fixer": "@dev", "decision": "maybe", "reason": "x"}); !isErr || !strings.Contains(text, "progress, loop or out_of_scope") {
		t.Fatalf("a bad decision: %s", text)
	}
	var d store.LeadDecision
	json.Unmarshal([]byte(call("decide_limit", map[string]any{"thread_id": th.ID, "reviewer": "@rev", "fixer": "@dev", "decision": "loop", "reason": "circles"})), &d)
	if d.Decision != "loop" || d.ID == 0 {
		t.Fatalf("decide_limit = %+v", d)
	}
	json.Unmarshal([]byte(call("override_decision", map[string]any{"decision_id": d.ID, "decision": "progress", "more_rounds": 1, "reason": "fine"})), &d)
	if d.Override != "progress +1: fine" {
		t.Fatalf("override_decision = %+v", d)
	}
	json.Unmarshal([]byte(call("get_limits", map[string]any{"task_id": ch.ID})), &v)
	if len(v.Decisions) != 1 || v.Decisions[0].Fixer != "@dev" {
		t.Fatalf("a channel's decisions = %+v", v.Decisions)
	}
	json.Unmarshal([]byte(call("set_limits", map[string]any{"task_id": th.ID, "held": true})), &v)
	if !v.Held || v.Own.HeldReason != "held by Jean" || v.Own.MaxRounds != 0 {
		t.Fatalf("hold = %+v", v)
	}
	c.app.Wait()
}
