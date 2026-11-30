package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

// The workflows migration only adds its tables: a populated database keeps
// its rules, automations, tasks and sessions.
func TestWorkflowsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE workflows")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'Code it', 'coding', 1, 0, 1, 0, 0)`,
		`INSERT INTO sessions (id, task_id, title, mode, workdir, status, created_at, updated_at) VALUES (3, 5, 's', 'auto', '/tmp', 'idle', 0, 0)`,
		`INSERT INTO transition_rules (id, name, to_lane_id, prompt, kind) VALUES (2, 'Start', 3, 'go', 'coding')`,
		`INSERT INTO skills (id, name, body, created_at, updated_at) VALUES (4, 'Gate', 'check', 0, 0)`,
		`INSERT INTO skill_automations (id, skill_id, kind, enabled) VALUES (6, 4, 'coding', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if task, err := s.Task(ctx, 5); err != nil || task.Kind != "coding" {
		t.Fatalf("task = %+v, %v", task, err)
	}
	if sess, err := s.Session(ctx, 3); err != nil || sess.TaskID != 5 {
		t.Fatalf("session = %+v, %v", sess, err)
	}
	if rules, _ := s.Rules(ctx); len(rules) != 1 || rules[0].Kind != "coding" {
		t.Fatalf("rules = %+v", rules)
	}
	if sk, err := s.Skill(ctx, 4); err != nil || len(sk.Automations) != 1 || !sk.Automations[0].Enabled {
		t.Fatalf("skill = %+v, %v", sk, err)
	}
	w, err := s.SaveWorkflow(ctx, Workflow{Kind: "coding", Name: "Coding", Phases: []WorkflowPhase{{Name: "p", Steps: []WorkflowStep{{ID: "a", Type: StepGate}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWorkflowRun(ctx, 5, w); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowsCRUD(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	lane := int64(2)
	skill := int64(7)
	w, err := s.SaveWorkflow(ctx, Workflow{Kind: "coding", Name: "Coding", StartLaneID: &lane, Phases: []WorkflowPhase{
		{Name: "Spec", Steps: []WorkflowStep{{ID: "s1", Name: "Guard", Type: StepSkill, SkillID: &skill, MaxRounds: 3}}},
		{Name: "Checks", Steps: []WorkflowStep{{ID: "s2", Type: StepCommand, Command: "true"}, {ID: "s3", Type: StepGate}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if w.ID == 0 || len(w.Phases) != 2 || *w.Phases[0].Steps[0].SkillID != 7 || *w.StartLaneID != 2 || w.DoneLaneID != nil {
		t.Fatalf("workflow = %+v", w)
	}
	// Saving the kind's workflow again replaces it.
	w.Name = "Coding v2"
	w2, err := s.SaveWorkflow(ctx, w)
	if err != nil || w2.ID != w.ID || w2.Name != "Coding v2" {
		t.Fatalf("resave = %+v, %v", w2, err)
	}
	if list, _ := s.Workflows(ctx); len(list) != 1 {
		t.Fatalf("workflows = %+v", list)
	}
	if _, err := s.WorkflowByKind(ctx, "research"); err != ErrNotFound {
		t.Fatalf("missing: %v", err)
	}

	task, _ := s.CreateTask(ctx, Task{Title: "t", Kind: "coding"})
	run, err := s.CreateWorkflowRun(ctx, task.ID, w2)
	if err != nil {
		t.Fatal(err)
	}
	if !run.Owned || run.Status != RunRunning || len(run.Steps) != 3 || len(run.PhaseSteps(1)) != 2 || run.Workflow.Name != "Coding v2" {
		t.Fatalf("run = %+v", run)
	}
	if in, _ := s.InWorkflow(ctx, task.ID); !in {
		t.Fatal("not in workflow")
	}
	st := run.Steps[0]
	code := 2
	st.Status, st.Summary, st.ExitCode, st.Output = StepFail, "bad", &code, "out"
	if err := s.UpdateWorkflowRunStep(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WorkflowRunStep(ctx, st.ID); got.Status != StepFail || *got.ExitCode != 2 || got.Output != "out" {
		t.Fatalf("step = %+v", got)
	}
	run.Status, run.Reason = RunDone, ""
	if err := s.UpdateWorkflowRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LatestWorkflowRun(ctx, task.ID); got.FinishedAt == nil || got.Status != RunDone {
		t.Fatalf("latest = %+v", got)
	}
	if _, err := s.ActiveWorkflowRun(ctx, task.ID); err != ErrNotFound {
		t.Fatalf("active after done: %v", err)
	}
	if m, _ := s.LatestWorkflowRuns(ctx); m[task.ID].ID != run.ID {
		t.Fatalf("latest runs = %+v", m)
	}

	// Deleting the kind deletes its workflow; runs keep their copy.
	if err := s.DeleteKind(ctx, "coding"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkflowByKind(ctx, "coding"); err != ErrNotFound {
		t.Fatalf("workflow after kind delete: %v", err)
	}
	if got, _ := s.WorkflowRun(ctx, run.ID); got.WorkflowID != nil || got.Workflow.Name != "Coding v2" || len(got.Workflow.Phases) != 2 {
		t.Fatalf("run after delete = %+v", got)
	}
	// A deleted task takes its runs.
	if err := s.DeleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkflowRun(ctx, run.ID); err != ErrNotFound {
		t.Fatalf("run after task delete: %v", err)
	}
}

// Workflows, runs and steps are shared with the other nodes.
func TestWorkflowsSync(t *testing.T) {
	s := openSynced(t)
	ctx := context.Background()
	w, err := s.SaveWorkflow(ctx, Workflow{Kind: "coding", Phases: []WorkflowPhase{{Steps: []WorkflowStep{{ID: "a", Type: StepGate}}}}})
	if err != nil {
		t.Fatal(err)
	}
	task, _ := s.CreateTask(ctx, Task{Title: "t", Kind: "coding"})
	run, err := s.CreateWorkflowRun(ctx, task.ID, w)
	if err != nil {
		t.Fatal(err)
	}
	got := outbox(t, s)
	for _, want := range []string{fmt.Sprintf("insert workflows [%d]", w.ID), fmt.Sprintf("insert workflow_runs [%d]", run.ID),
		fmt.Sprintf("insert workflow_steps [%d]", run.Steps[0].ID)} {
		if !slices.Contains(got, want) {
			t.Fatalf("outbox %v lacks %q", got, want)
		}
	}
}
