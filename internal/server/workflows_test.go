package server

import (
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

func TestWorkflowsAPI(t *testing.T) {
	c := newClient(t)
	var sk store.Skill
	c.do("POST", "/api/skills", map[string]any{"name": "Guard", "body": "check"}, 200, &sk)
	gate := map[string]any{"name": "OK?", "type": "gate"}
	for _, bad := range []map[string]any{
		{"phases": []any{}},
		{"phases": []any{map[string]any{"name": "x", "steps": []any{}}}},
		{"phases": []any{map[string]any{"steps": []any{map[string]any{"type": "skill"}}}}},
		{"phases": []any{map[string]any{"steps": []any{map[string]any{"type": "skill", "skill_id": 999}}}}},
		{"phases": []any{map[string]any{"steps": []any{map[string]any{"type": "skill", "skill_id": sk.ID, "fixer_skill_id": 999}}}}},
		{"phases": []any{map[string]any{"steps": []any{map[string]any{"type": "command", "command": ""}}}}},
		{"phases": []any{map[string]any{"steps": []any{map[string]any{"type": "skill", "skill_id": sk.ID, "max_rounds": -2}}}}},
	} {
		c.do("PUT", "/api/workflows/coding", bad, 400, nil)
	}
	c.do("PUT", "/api/workflows/nope", map[string]any{"phases": []any{map[string]any{"steps": []any{gate}}}}, 400, nil)

	var w store.Workflow
	c.do("PUT", "/api/workflows/coding", map[string]any{"name": "Coding", "phases": []any{
		map[string]any{"name": "Spec", "steps": []any{map[string]any{"name": "Guard", "type": "skill", "skill_id": sk.ID}}},
		map[string]any{"name": "Approve", "steps": []any{gate}},
	}}, 200, &w)
	if w.Kind != "coding" || w.Phases[0].Steps[0].MaxRounds != 3 || w.Phases[1].Steps[0].ID == "" {
		t.Fatalf("workflow = %+v", w)
	}
	var list []store.Workflow
	c.do("GET", "/api/workflows", nil, 200, &list)
	// Every kind is listed: coding with its own, the others with the built-in Conversation.
	if len(list) != 6 || list[0].Kind != "task" || !list[0].Builtin || list[0].Phases[0].Steps[0].Type != store.StepConversation ||
		list[1].Name != "Coding" || list[1].Builtin {
		t.Fatalf("list = %+v", list)
	}

	var task store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "x", "kind": "coding"}, 201, &task)
	var plain store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "y"}, 201, &plain)
	c.do("POST", "/api/tasks/"+itoa(plain.ID)+"/workflow/start", nil, 200, nil)
	c.app.Wait()
	if got, _ := c.app.Store.LatestWorkflowRun(t.Context(), plain.ID); got.Workflow.Name != store.BuiltinWorkflowName {
		t.Fatalf("plain task's run = %+v", got.Workflow)
	}
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/workflow/stop", nil, 409, nil)

	type state struct {
		Run       *store.WorkflowRun `json:"run"`
		Available bool               `json:"available"`
	}
	var st state
	c.do("GET", "/api/tasks/"+itoa(task.ID)+"/workflow", nil, 200, &st)
	if st.Run != nil || !st.Available {
		t.Fatalf("before start = %+v", st)
	}
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/workflow/start", nil, 200, &st)
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/workflow/start", nil, 409, nil)
	c.app.Wait()
	// The echo agent reports nothing: the step needs the user.
	var full struct {
		Workflow state `json:"workflow"`
	}
	c.do("GET", "/api/tasks/"+itoa(task.ID), nil, 200, &full)
	run := full.Workflow.Run
	if run == nil || run.Status != store.RunNeedsYou || run.Steps[0].Status != store.StepNeedsYou || run.Steps[0].SessionID == nil {
		t.Fatalf("run = %+v", run)
	}
	var b struct {
		Workflows map[string]struct {
			Status string `json:"status"`
			Phase  int    `json:"phase"`
			Phases int    `json:"phases"`
		} `json:"workflows"`
	}
	c.do("GET", "/api/board", nil, 200, &b)
	if card := b.Workflows[itoa(task.ID)]; card.Status != "needs_you" || card.Phases != 2 {
		t.Fatalf("board workflows = %+v", b.Workflows)
	}

	// report_step: a bad verdict, a session that runs no step.
	sid := itoa(*run.Steps[0].SessionID)
	c.do("POST", "/api/sessions/"+sid+"/report-step", map[string]any{"verdict": "great"}, 400, nil)
	var other store.Session
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/sessions", map[string]any{"prompt": "hi"}, 201, &other)
	c.app.Wait()
	c.do("POST", "/api/sessions/"+itoa(other.ID)+"/report-step", map[string]any{"verdict": "pass"}, 409, nil)
	c.do("POST", "/api/sessions/"+sid+"/report-step", map[string]any{"verdict": "pass", "summary": "fine"}, 200, nil)
	c.app.Wait()

	// The gate: unknown action, approve.
	c.do("GET", "/api/tasks/"+itoa(task.ID)+"/workflow", nil, 200, &st)
	g := st.Run.Steps[1]
	if st.Run.Phase != 1 || st.Run.Status != store.RunNeedsYou || g.Status != store.StepPending {
		t.Fatalf("at the gate = %+v", st.Run)
	}
	c.do("POST", "/api/workflow-steps/"+itoa(g.ID)+"/nope", nil, 404, nil)
	c.do("POST", "/api/workflow-steps/"+itoa(g.ID)+"/finish", nil, 409, nil) // not a conversation
	var done store.WorkflowRun
	c.do("POST", "/api/workflow-steps/"+itoa(g.ID)+"/approve", map[string]any{}, 200, &done)
	if done.Status != store.RunDone {
		t.Fatalf("after approve = %+v", done)
	}
	c.do("POST", "/api/workflow-steps/"+itoa(g.ID)+"/skip", nil, 409, nil)

	// Rejecting: a new run, then archive stops it.
	c.do("PUT", "/api/workflows/coding", map[string]any{"phases": []any{map[string]any{"steps": []any{gate}}}}, 200, nil)
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/workflow/start", nil, 200, &st)
	c.do("POST", "/api/workflow-steps/"+itoa(st.Run.Steps[0].ID)+"/reject", map[string]any{"comment": "no"}, 200, &done)
	if done.Status != store.RunRejected {
		t.Fatalf("after reject = %+v", done)
	}
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/workflow/start", nil, 200, &st)
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/archive", nil, 200, nil)
	c.do("GET", "/api/tasks/"+itoa(task.ID)+"/workflow", nil, 200, &st)
	if st.Run.Status != store.RunStopped {
		t.Fatalf("after archive = %s", st.Run.Status)
	}

	c.do("DELETE", "/api/workflows/coding", nil, 204, nil)
	c.do("DELETE", "/api/workflows/coding", nil, 404, nil)
}

func TestWorkflowMCPTools(t *testing.T) {
	c := newClient(t)
	c.do("PUT", "/api/workflows/coding", map[string]any{"name": "Coding", "phases": []any{
		map[string]any{"steps": []any{map[string]any{"name": "OK?", "type": "gate"}}}}}, 200, nil)
	var task store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "x", "kind": "coding"}, 201, &task)

	if out, isErr := c.tool("list_workflows", nil); isErr || !strings.Contains(out, `"Coding"`) {
		t.Fatalf("list_workflows = %s", out)
	}
	if out, isErr := c.tool("start_workflow", map[string]any{"task_id": task.ID}); isErr || !strings.Contains(out, `"status":"needs_you"`) {
		t.Fatalf("start_workflow = %s", out)
	}
	if out, isErr := c.tool("get_workflow", map[string]any{"task_id": task.ID}); isErr || !strings.Contains(out, `"available":true`) {
		t.Fatalf("get_workflow = %s", out)
	}
	if out, isErr := c.tool("get_task", map[string]any{"task_id": task.ID}); isErr || !strings.Contains(out, `"workflow":{"run"`) {
		t.Fatalf("get_task lacks the workflow: %s", out)
	}
	if out, isErr := c.tool("report_step", map[string]any{"session_id": 1, "verdict": "pass", "summary": "x"}); !isErr {
		t.Fatalf("report_step from no step = %s", out)
	}
	if out, isErr := c.tool("stop_workflow", map[string]any{"task_id": task.ID}); isErr || !strings.Contains(out, `"status":"stopped"`) {
		t.Fatalf("stop_workflow = %s", out)
	}
	if out, isErr := c.tool("stop_workflow", map[string]any{"task_id": task.ID}); !isErr || !strings.HasPrefix(out, "409") {
		t.Fatalf("stop again = %s", out)
	}
}

// A plain task made ready on create talks it through: the user finishes the
// conversation, then approves the task. ⌥P (a session in a new task, ready)
// is the conversation of a ready task; MCP's create_task can make it ready.
func TestConversationAPI(t *testing.T) {
	c := newClient(t)
	var task struct {
		store.Task
		ReadyError string `json:"ready_error"`
	}
	c.do("POST", "/api/tasks", map[string]any{"title": "Talk", "ready": true}, 201, &task)
	if task.Status != store.TaskRunning || task.ReadyError != "" {
		t.Fatalf("created = %+v", task)
	}
	c.app.Wait()
	var st struct {
		Run *store.WorkflowRun `json:"run"`
	}
	c.do("GET", "/api/tasks/"+itoa(task.ID)+"/workflow", nil, 200, &st)
	if st.Run.Status != store.RunNeedsYou || st.Run.Steps[0].Status != store.StepWaiting {
		t.Fatalf("after the turn = %+v", st.Run)
	}
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/approve", nil, 409, nil)
	var run store.WorkflowRun
	c.do("POST", "/api/workflow-steps/"+itoa(st.Run.Steps[0].ID)+"/finish", nil, 200, &run)
	if run.Status != store.RunDone {
		t.Fatalf("finished = %+v", run)
	}
	var out struct {
		Task store.Task `json:"task"`
	}
	c.do("POST", "/api/tasks/"+itoa(task.ID)+"/approve", nil, 200, &out)
	if out.Task.Status != store.TaskDone {
		t.Fatalf("approved = %+v", out.Task)
	}

	var sess store.Session
	c.do("POST", "/api/sessions", map[string]any{"prompt": "a quick question", "ready": true}, 201, &sess)
	c.app.Wait()
	if sess.Trigger != app.WorkflowTrigger {
		t.Fatalf("⌥P session = %+v", sess)
	}
	if got, _ := c.app.Store.Task(t.Context(), sess.TaskID); got.Status != store.TaskNeedsYou {
		t.Fatalf("⌥P task = %+v", got)
	}

	text, isErr := c.tool("create_task", map[string]any{"title": "From an agent", "ready": true})
	if isErr || !strings.Contains(text, `"status":"running"`) {
		t.Fatalf("create_task ready = %s", text)
	}
	c.app.Wait()
}

// Only the user starts a workflow in Channels: an agent's start_workflow or
// create_task ready: true on a channel's thread is refused, the user's
// own start goes on (task #586).
func TestAgentStartsNoWorkflowInChannels(t *testing.T) {
	c := newClient(t)
	c.do("PUT", "/api/workflows/coding", map[string]any{"name": "Coding", "phases": []any{
		map[string]any{"steps": []any{map[string]any{"name": "OK?", "type": "gate"}}}}}, 200, nil)
	var ch, th, loose store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "ops"}, 201, &ch)
	c.do("POST", "/api/tasks", map[string]any{"title": "Fix it", "kind": "coding", "parent_id": ch.ID}, 201, &th)
	c.do("POST", "/api/tasks", map[string]any{"title": "Loose", "kind": "coding"}, 201, &loose)

	for _, id := range []int64{th.ID, ch.ID} {
		if out, isErr := c.tool("start_workflow", map[string]any{"task_id": id}); !isErr || !strings.Contains(out, "only Jean starts a workflow in Channels") {
			t.Fatalf("start_workflow on %d = %s", id, out)
		}
	}
	out, isErr := c.tool("create_task", map[string]any{"title": "Another", "kind": "coding", "parent_id": ch.ID, "ready": true})
	if isErr || !strings.Contains(out, "only Jean starts a workflow in Channels") || !strings.Contains(out, `"status":"backlog"`) {
		t.Fatalf("create_task ready = %s", out)
	}
	// Elsewhere an agent still may; the user may anywhere.
	if out, isErr := c.tool("start_workflow", map[string]any{"task_id": loose.ID}); isErr {
		t.Fatalf("start_workflow on a plain task = %s", out)
	}
	var st struct {
		Run *store.WorkflowRun `json:"run"`
	}
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/ready", nil, 200, nil)
	c.do("GET", "/api/tasks/"+itoa(th.ID)+"/workflow", nil, 200, &st)
	if st.Run == nil {
		t.Fatal("the user's start made no run")
	}
}
