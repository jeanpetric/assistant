package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// The status migration gives every task, archived ones included, a status
// from its lane by name (the archive lane is done), from its run if it is in
// a workflow, and review for one In progress that nothing runs on. It
// backs the database up first and keeps every row of every table.
func TestStatusMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "ADD COLUMN status TEXT NOT NULL DEFAULT 'backlog'")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	// Lanes 1-5: Backlog, Todo, In progress, Review, Done; 6 is the user's own,
	// 7 the archive lane under another name.
	task := func(id, lane int, archived bool) string {
		arch := "NULL"
		if archived {
			arch = "1"
		}
		return fmt.Sprintf(`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at, lane_changed_at, archived_at)
			VALUES (%d, 't%d', 'task', %d, 0, 1, 0, 0, 42, %s)`, id, id, lane, arch)
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO lanes (id, name, position) VALUES (6, 'Ideas', 5), (7, 'Shipped', 6)`,
		`UPDATE settings SET archive_lane_id = 7 WHERE id = 1`,
		task(1, 1, false), task(2, 2, false), task(3, 3, false), task(4, 4, false), task(5, 5, false), task(6, 6, false), task(7, 7, false),
		task(8, 3, false), task(9, 3, false), task(10, 2, false), task(11, 5, true), task(12, 3, true), task(13, 4, true),
		// 8 has a session running, 9 a run that needs the user, 10 one running.
		`INSERT INTO sessions (id, task_id, title, mode, workdir, status, created_at, updated_at) VALUES (1, 8, 's', 'auto', '/tmp', 'running', 0, 0),
			(2, 3, 's', 'auto', '/tmp', 'idle', 0, 0)`,
		`INSERT INTO messages (session_id, role, kind, content, created_at) VALUES (1, 'user', 'text', 'hi', 0), (2, 'user', 'text', 'yo', 0)`,
		`INSERT INTO task_messages (task_id, body, created_at) VALUES (3, 'did it', 0)`,
		`INSERT INTO workflow_runs (id, task_id, definition, status, node_id, created_at, updated_at) VALUES
			(1, 9, '{}', 'needs_you', 1, 0, 0), (2, 10, '{}', 'running', 1, 0, 0), (3, 4, '{}', 'done', 1, 0, 0)`,
		`INSERT INTO transition_rules (id, name, to_lane_id, prompt) VALUES (2, 'Start', 3, 'go')`,
		`INSERT INTO skills (id, name, body, created_at, updated_at) VALUES (4, 'Gate', 'check', 0, 0)`,
		`INSERT INTO skill_automations (id, skill_id, kind, enabled) VALUES (6, 4, 'coding', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	counts := func(db *sql.DB) map[string]int {
		rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
		if err != nil {
			t.Fatal(err)
		}
		var tables []string
		for rows.Next() {
			var name string
			rows.Scan(&name)
			tables = append(tables, name)
		}
		rows.Close()
		out := map[string]int{}
		for _, tbl := range tables {
			var c int
			if err := db.QueryRow(`SELECT COUNT(*) FROM "` + tbl + `"`).Scan(&c); err != nil {
				t.Fatal(err)
			}
			out[tbl] = c
		}
		return out
	}
	before := counts(db)
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	after := counts(s.db)
	before["field_defs"]++                   // the bots migration adds the bot field
	before["task_kinds"]++                   // the channels migration adds channel
	before["channel_reads"] = after["tasks"] // and a read state for every task
	for tbl, c := range before {
		if after[tbl] != c {
			t.Errorf("%s: %d rows, had %d", tbl, after[tbl], c)
		}
	}
	want := map[int64]string{
		1: TaskBacklog, 2: TaskBacklog, 3: TaskReview, 4: TaskReview, 5: TaskDone, 6: TaskBacklog, 7: TaskDone,
		8: TaskRunning, 9: TaskNeedsYou, 10: TaskRunning, 11: TaskDone, 12: TaskReview, 13: TaskReview,
	}
	ctx := context.Background()
	for id, status := range want {
		task, err := s.Task(ctx, id)
		if err != nil || task.Status != status {
			t.Errorf("task %d: status %q, %v; want %q", id, task.Status, err, status)
		}
		if task.LaneChangedAt.UnixMilli() != 42 {
			t.Errorf("task %d: lane_changed_at %v", id, task.LaneChangedAt)
		}
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "backups", fmt.Sprintf("assistant-*-before-migration-%d.db", n+1)))
	if len(backups) != 1 {
		t.Fatalf("backups = %v", backups)
	}
	old, err := sql.Open("sqlite", "file:"+backups[0]+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	var version int
	old.QueryRow(`PRAGMA user_version`).Scan(&version)
	if c := counts(old); version != n || c["tasks"] != before["tasks"] || c["messages"] != before["messages"] {
		t.Fatalf("backup: version %d, counts %v", version, c)
	}
}

// A new database has nothing to back up; one at the latest version neither.
func TestNoBackupWithoutMigrations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !os.IsNotExist(err) {
		t.Fatalf("backups dir: %v", err)
	}
}

// Setting a status restarts the auto-archive clock; done stops watching the
// task and archives its notifications. A lane move sets the lane's status.
func TestSetTaskStatus(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.UnixMilli(1000)
	s.SetClock(func() time.Time { return now })
	task, err := s.CreateTask(ctx, Task{Title: "x", Watched: true})
	if err != nil || task.Status != TaskBacklog {
		t.Fatalf("task = %+v, %v", task, err)
	}
	id := task.ID
	if err := s.Notify(ctx, &id, "hello"); err != nil {
		t.Fatal(err)
	}
	now = time.UnixMilli(2000)
	if changed, err := s.SetTaskStatus(ctx, id, TaskReview); err != nil || !changed {
		t.Fatalf("changed %v, %v", changed, err)
	}
	if task, _ = s.Task(ctx, id); task.Status != TaskReview || task.LaneChangedAt.UnixMilli() != 2000 || !task.Watched {
		t.Fatalf("task = %+v", task)
	}
	now = time.UnixMilli(3000)
	if changed, _ := s.SetTaskStatus(ctx, id, TaskReview); changed {
		t.Fatal("same status changed")
	}
	if task, _ = s.Task(ctx, id); task.LaneChangedAt.UnixMilli() != 2000 {
		t.Fatalf("lane_changed_at = %v", task.LaneChangedAt)
	}
	if _, err := s.SetTaskStatus(ctx, id, "later"); err == nil {
		t.Fatal("unknown status accepted")
	}
	if _, err := s.SetTaskStatus(ctx, id, TaskDone); err != nil {
		t.Fatal(err)
	}
	if task, _ = s.Task(ctx, id); task.Status != TaskDone || task.Watched {
		t.Fatalf("task = %+v", task)
	}
	var open int
	s.db.QueryRow(`SELECT COUNT(*) FROM notifications WHERE task_id = ? AND archived_at IS NULL`, id).Scan(&open)
	if open != 0 {
		t.Fatalf("%d open notifications", open)
	}

	// Back in the backlog, it goes to the end.
	other, _ := s.CreateTask(ctx, Task{Title: "other"})
	if _, err := s.SetTaskStatus(ctx, id, TaskBacklog); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Tasks(ctx, 0); len(got) != 2 || got[0].ID != other.ID || got[1].ID != id {
		t.Fatalf("backlog = %+v", got)
	}
}

// The list goes by status: needs you, review, running (a backlog task a
// session runs on with them, though it stays in the backlog), the backlog
// in its manual order, done. Only the backlog can be reordered.
func TestTasksByStatus(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	mk := func(title, status string) int64 {
		task, err := s.CreateTask(ctx, Task{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if status != TaskBacklog {
			s.SetTaskStatus(ctx, task.ID, status)
		}
		return task.ID
	}
	b1, done, b2, review, running, needs, b3 := mk("b1", TaskBacklog), mk("done", TaskDone), mk("b2", TaskBacklog), mk("review", TaskReview),
		mk("running", TaskRunning), mk("needs", TaskNeedsYou), mk("b3", TaskBacklog)
	if _, err := s.CreateSession(ctx, Session{TaskID: b3, Mode: "default"}); err != nil { // running
		t.Fatal(err)
	}
	order := func() []int64 {
		tasks, _ := s.Tasks(ctx, 0)
		var ids []int64
		for _, x := range tasks {
			ids = append(ids, x.ID)
		}
		return ids
	}
	if got, want := order(), []int64{needs, review, running, b3, b1, b2, done}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if task, _ := s.Task(ctx, b3); task.Status != TaskRunning || task.StoredStatus != TaskBacklog {
		t.Fatalf("b3 = %s (stored %s)", task.Status, task.StoredStatus)
	}
	if err := s.MoveInBacklog(ctx, b2, 0); err != nil {
		t.Fatal(err)
	}
	if got, want := order(), []int64{needs, review, running, b3, b2, b1, done}; !slices.Equal(got, want) {
		t.Fatalf("after the move: %v, want %v", got, want)
	}
	if err := s.MoveInBacklog(ctx, review, 0); !errors.Is(err, ErrNotInBacklog) {
		t.Fatalf("moved a task for review: %v", err)
	}
	if err := s.MoveInBacklog(ctx, 999, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown task: %v", err)
	}
}

// SettleRunningTasks puts tasks running with nothing on them up for review.
func TestSettleRunningTasks(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	idle, _ := s.CreateTask(ctx, Task{Title: "idle"})
	busy, _ := s.CreateTask(ctx, Task{Title: "busy"})
	for _, x := range []Task{idle, busy} {
		s.SetTaskStatus(ctx, x.ID, TaskRunning)
	}
	s.CreateSession(ctx, Session{TaskID: busy.ID, Mode: "default"})
	if n, err := s.SettleRunningTasks(ctx); err != nil || n != 1 {
		t.Fatalf("settled %d, %v", n, err)
	}
	if got, _ := s.Task(ctx, idle.ID); got.Status != TaskReview {
		t.Fatalf("idle = %s", got.Status)
	}
	if got, _ := s.Task(ctx, busy.ID); got.Status != TaskRunning {
		t.Fatalf("busy = %s", got.Status)
	}
}

// A workflow run sets its task's status: running, needs_you, review once
// done, backlog once stopped or rejected.
func TestRunSetsTaskStatus(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	task, _ := s.CreateTask(ctx, Task{Title: "x", Kind: "task"})
	w := Workflow{Kind: "task", Name: "W", Phases: []WorkflowPhase{{Name: "p", Steps: []WorkflowStep{{ID: "a", Type: StepGate}}}}}
	run, err := s.CreateWorkflowRun(ctx, task.ID, w)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ run, task string }{
		{"", TaskRunning}, {RunNeedsYou, TaskNeedsYou}, {RunRunning, TaskRunning}, {RunDone, TaskReview},
	} {
		if c.run != "" {
			run.Status = c.run
			if err := s.UpdateWorkflowRun(ctx, run); err != nil {
				t.Fatal(err)
			}
		}
		if got, _ := s.Task(ctx, task.ID); got.Status != c.task {
			t.Errorf("run %q: task %q, want %q", c.run, got.Status, c.task)
		}
	}
	for _, end := range []string{RunStopped, RunRejected} {
		run, _ := s.CreateWorkflowRun(ctx, task.ID, w)
		run.Status = end
		s.UpdateWorkflowRun(ctx, run)
		if got, _ := s.Task(ctx, task.ID); got.Status != TaskBacklog {
			t.Errorf("%s: task %q", end, got.Status)
		}
	}
}

// Workflows replace transition rules and skill automations: the migration
// switches them off and keeps them, with every other row.
func TestRulesOffMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "UPDATE transition_rules SET enabled = 0")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO transition_rules (id, name, to_lane_id, prompt, enabled) VALUES (1, 'Start', 3, 'go', 1), (2, 'Off', 3, 'x', 0)`,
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
	rules, _ := s.Rules(ctx)
	if len(rules) != 2 || rules[0].Enabled || rules[1].Enabled || rules[0].Name != "Start" || rules[0].Prompt != "go" {
		t.Fatalf("rules = %+v", rules)
	}
	if sk, err := s.Skill(ctx, 4); err != nil || len(sk.Automations) != 2-1 || sk.Automations[0].Enabled || sk.Automations[0].Kind != "coding" {
		t.Fatalf("skill = %+v, %v", sk, err)
	}
}
