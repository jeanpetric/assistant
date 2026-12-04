package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// The bots migration adds its tables and the bot field, and switches every
// schedule off; schedules, tasks and the rest stay.
func TestBotsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE bots")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, lane_id, position, project_id, status, created_at, updated_at, node_id) VALUES (5, 'Digest', 1, 0, 1, 'review', 0, 0, 1)`,
		`INSERT INTO task_fields (task_id, key, value) VALUES (5, 'slack', 'https://a.slack.com/archives/C1')`,
		`INSERT INTO schedules (id, task_id, cron, action, prompt, enabled, next_run_at, node_id) VALUES (7, 5, '0 8 * * *', 'agent', 'Read it', 1, 2000, 1)`,
		`INSERT INTO schedules (id, task_id, cron, action, prompt, enabled, node_id) VALUES (8, 5, '0 9 * * *', 'remind', 'Ping', 0, 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	s := openAt(t, path)
	ctx := context.Background()
	task, err := s.Task(ctx, 5)
	if err != nil || task.Title != "Digest" || task.Status != TaskReview || task.Fields["slack"] == "" {
		t.Fatalf("task = %+v, %v", task, err)
	}
	xs, err := s.Schedules(ctx, 5)
	if err != nil || len(xs) != 2 {
		t.Fatalf("schedules = %+v, %v", xs, err)
	}
	for _, x := range xs {
		if x.Enabled {
			t.Fatalf("schedule still on: %+v", x)
		}
	}
	if xs[0].Cron != "0 8 * * *" || xs[0].Prompt != "Read it" || xs[0].NextRunAt == nil || xs[1].Prompt != "Ping" {
		t.Fatalf("schedules changed: %+v", xs)
	}
	defs, _ := s.FieldDefs(ctx)
	found := false
	for _, f := range defs {
		found = found || (f.Key == "bot" && f.Label == "Bot" && f.Type == "text")
	}
	if !found {
		t.Fatalf("no bot field: %+v", defs)
	}
	for _, tbl := range []string{"bots", "bot_runs", "bot_findings"} {
		var c int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&c); err != nil || c != 0 {
			t.Fatalf("%s: %d, %v", tbl, c, err)
		}
	}
}

// The bot tools migration keeps bots and runs as they were: no tools
// allowed, no closing tasks, nothing marked done.
func TestBotToolsMigrationKeepsBots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "ADD COLUMN allowed_tools")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO bots (id, name, prompt, cron, model, project_id, kind, ready, timeout_minutes, enabled, last_error, node_id, created_at, updated_at)
			VALUES (3, 'Beta', 'Read Slack', '0 8 * * 1-5', 'sonnet', 1, 'task', 1, 20, 1, 'boom', 1, 0, 0)`,
		`INSERT INTO bot_runs (id, bot_id, status, started_at, new_count, resolved_count, cost_usd) VALUES (9, 3, 'ok', 1000, 2, 1, 0.5)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()

	s := openAt(t, path)
	ctx := context.Background()
	b, err := s.Bot(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "Beta" || b.Prompt != "Read Slack" || b.Cron != "0 8 * * 1-5" || b.Model != "sonnet" || !b.Ready || b.TimeoutMinutes != 20 ||
		!b.Enabled || b.LastError != "boom" || len(b.AllowedTools) != 0 || b.CloseTasks {
		t.Fatalf("bot = %+v", b)
	}
	r, err := s.BotRun(ctx, 9)
	if err != nil || r.Status != BotRunOK || r.NewCount != 2 || r.ResolvedCount != 1 || r.DoneCount != 0 || r.CostUSD != 0.5 {
		t.Fatalf("run = %+v, %v", r, err)
	}
}

// A bot's allowed tools and close_tasks are saved and read back.
func TestBotAllowedToolsRoundTrip(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	b, err := s.SaveBot(ctx, Bot{Name: "PRs", Prompt: "p", Cron: "0 8 * * *", ProjectID: 1, Kind: "task", TimeoutMinutes: 30, Enabled: true,
		AllowedTools: []string{"Bash(gh pr view:*)", "mcp__assistant__get_board"}, CloseTasks: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.AllowedTools) != 2 || b.AllowedTools[0] != "Bash(gh pr view:*)" || b.AllowedTools[1] != "mcp__assistant__get_board" || !b.CloseTasks {
		t.Fatalf("bot = %+v", b)
	}
	b.AllowedTools, b.CloseTasks = nil, false
	if b, err = s.SaveBot(ctx, b); err != nil || len(b.AllowedTools) != 0 || b.CloseTasks {
		t.Fatalf("bot = %+v, %v", b, err)
	}
}

func TestBotTablesSync(t *testing.T) {
	for _, tbl := range []string{"bots", "bot_runs", "bot_findings"} {
		if _, ok := syncTables[tbl]; !ok || !idTables[tbl] {
			t.Errorf("%s: synced %v, ids %v", tbl, ok, idTables[tbl])
		}
	}
}

func newBot(t *testing.T, s *Store, name string) Bot {
	t.Helper()
	next := time.UnixMilli(5000)
	b, err := s.SaveBot(context.Background(), Bot{Name: name, Prompt: "Look", Cron: "0 8 * * *", ProjectID: 1, Kind: "task",
		TimeoutMinutes: DefaultBotTimeout, Enabled: true, NextRunAt: &next})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBotCRUD(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	b := newBot(t, s, "Budgeting")
	if b.ID == 0 || b.NodeID != 1 || b.Prompt != "Look" || !b.Enabled || b.TimeoutMinutes != 30 || b.LastRun != nil {
		t.Fatalf("bot = %+v", b)
	}
	b.Name, b.Ready, b.Enabled = "Budget", true, false
	if b, _ = s.SaveBot(ctx, b); b.Name != "Budget" || !b.Ready || b.Enabled {
		t.Fatalf("saved = %+v", b)
	}
	if err := s.SetBotError(ctx, b.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Bot(ctx, b.ID); got.LastError != "boom" {
		t.Fatalf("error = %q", got.LastError)
	}
	if bots, _ := s.Bots(ctx); len(bots) != 1 || bots[0].ID != b.ID {
		t.Fatalf("bots = %+v", bots)
	}
	// Disabled: never due. Enabled: due once its time has come.
	if due, _ := s.DueBots(ctx, time.UnixMilli(6000)); len(due) != 0 {
		t.Fatalf("due = %+v", due)
	}
	b.Enabled = true
	s.SaveBot(ctx, b)
	if due, _ := s.DueBots(ctx, time.UnixMilli(4000)); len(due) != 0 {
		t.Fatalf("due early = %+v", due)
	}
	if due, _ := s.DueBots(ctx, time.UnixMilli(6000)); len(due) != 1 {
		t.Fatalf("due = %+v", due)
	}
	// Another node's bot is never due here.
	exec(t, s, fmt.Sprintf(`UPDATE bots SET node_id = 2 WHERE id = %d`, b.ID))
	if due, _ := s.DueBots(ctx, time.UnixMilli(6000)); len(due) != 0 {
		t.Fatalf("foreign due = %+v", due)
	}

	run, err := s.StartBotRun(ctx, b.ID)
	if err != nil || run.Status != BotRunRunning {
		t.Fatalf("run = %+v, %v", run, err)
	}
	if _, err := s.StartBotRun(ctx, b.ID); !errors.Is(err, ErrBotRunning) {
		t.Fatalf("second run: %v", err)
	}
	if got, _ := s.Bot(ctx, b.ID); got.LastRun == nil || got.LastRun.ID != run.ID {
		t.Fatalf("last run = %+v", got.LastRun)
	}
	run.Status, run.NewCount = BotRunOK, 2
	if err := s.FinishBotRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if at, _ := s.LastOKBotRunStart(ctx, b.ID); at == nil || !at.Equal(run.StartedAt) {
		t.Fatalf("last ok = %v", at)
	}
	task, _ := s.CreateTask(ctx, Task{Title: "Found"})
	if _, err := s.AddBotFinding(ctx, BotFinding{BotID: b.ID, Key: "k", TaskID: &task.ID, RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Bot(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted bot: %v", err)
	}
	if runs, _ := s.BotRuns(ctx, b.ID); len(runs) != 0 {
		t.Fatalf("runs left: %+v", runs)
	}
	if fs, _ := s.BotFindings(ctx, b.ID); len(fs) != 0 {
		t.Fatalf("findings left: %+v", fs)
	}
	if _, err := s.Task(ctx, task.ID); err != nil {
		t.Fatalf("the bot's task went with it: %v", err)
	}
}

func TestBotFindingKeysUnique(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	b := newBot(t, s, "A")
	other := newBot(t, s, "B")
	if _, err := s.AddBotFinding(ctx, BotFinding{BotID: b.ID, Key: "k"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddBotFinding(ctx, BotFinding{BotID: b.ID, Key: "k"}); err == nil {
		t.Fatal("same key twice")
	}
	if _, err := s.AddBotFinding(ctx, BotFinding{BotID: other.ID, Key: "k"}); err != nil {
		t.Fatalf("another bot's key: %v", err)
	}
}

// A finding is open while its task is there, not archived and not done.
func TestOpenBotFindings(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	b := newBot(t, s, "A")
	add := func(key string) Task {
		task, _ := s.CreateTask(ctx, Task{Title: key})
		if _, err := s.AddBotFinding(ctx, BotFinding{BotID: b.ID, Key: key, Title: key, TaskID: &task.ID}); err != nil {
			t.Fatal(err)
		}
		return task
	}
	open := func() []string {
		fs, err := s.OpenBotFindings(ctx, b.ID)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, f := range fs {
			keys = append(keys, f.Key)
		}
		return keys
	}
	backlog := add("backlog")
	done := add("done")
	archived := add("archived")
	deleted := add("deleted")
	s.SetTaskStatus(ctx, done.ID, TaskDone)
	s.ArchiveTask(ctx, archived.ID)
	s.DeleteTask(ctx, deleted.ID)
	if got := fmt.Sprint(open()); got != "[backlog]" {
		t.Fatalf("open = %s", got)
	}
	// A deleted task's finding stays reported, without a task.
	fs, _ := s.BotFindings(ctx, b.ID)
	if len(fs) != 4 || fs[3].TaskID != nil {
		t.Fatalf("findings = %+v", fs)
	}
	// Back from done: open again.
	s.SetTaskStatus(ctx, done.ID, TaskBacklog)
	if got := fmt.Sprint(open()); got != "[backlog done]" {
		t.Fatalf("open = %s", got)
	}
	if started, _ := s.TaskStarted(ctx, backlog.ID); started {
		t.Fatal("a fresh backlog task started")
	}
	s.CreateSession(ctx, Session{TaskID: backlog.ID, Title: "x"})
	if started, _ := s.TaskStarted(ctx, backlog.ID); !started {
		t.Fatal("a task with a session not started")
	}
}

// On start, this node's runs still marked running were interrupted.
func TestInterruptedBotRuns(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	mine := newBot(t, s, "mine")
	theirs := newBot(t, s, "theirs")
	exec(t, s, fmt.Sprintf(`UPDATE bots SET node_id = 2 WHERE id = %d`, theirs.ID))
	r1, _ := s.StartBotRun(ctx, mine.ID)
	s.StartBotRun(ctx, theirs.ID)
	runs, err := s.InterruptedBotRuns(ctx)
	if err != nil || len(runs) != 1 || runs[0].ID != r1.ID {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
}
