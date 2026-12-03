package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

// synced applies row as table's row key changed on node 2, as a sync pull would.
func synced(t *testing.T, s *store.Store, table string, id int64, row map[string]any) {
	t.Helper()
	b, _ := json.Marshal(row)
	err := s.ApplyChanges(context.Background(), []store.Change{{Table: table, Key: json.RawMessage(fmt.Sprintf("[%d]", id)),
		ChangedAtMs: time.Now().Add(time.Hour).UnixMilli(), NodeID: 2, Row: b}})
	if err != nil {
		t.Fatal(err)
	}
}

func taskRow(task store.Task, laneID, node int64) map[string]any {
	row := map[string]any{"id": task.ID, "title": task.Title, "description": task.Description, "kind": task.Kind,
		"project_id": task.ProjectID, "lane_id": laneID, "position": task.Position, "lane_changed_at": task.LaneChangedAt.UnixMilli(),
		"created_at": task.CreatedAt.UnixMilli(), "updated_at": task.UpdatedAt.UnixMilli(), "node_id": node}
	if task.DueAt != nil {
		row["due_at"] = task.DueAt.UnixMilli()
	}
	return row
}

// A bot runs only on the node that made it: another node's is seen here,
// but neither runs nor has its next run changed.
func TestForeignBotNotRun(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 20, 8, 59, 30, 0, time.Local)
	a.Now = func() time.Time { return now }
	mine, _ := a.SaveBot(ctx, store.Bot{Name: "mine", Prompt: "mine", Cron: "0 9 * * *", ProjectID: 1, Enabled: true})
	theirs, _ := a.SaveBot(ctx, store.Bot{Name: "theirs", Prompt: "theirs", Cron: "0 9 * * *", ProjectID: 1, Enabled: true})
	synced(t, a.Store, "bots", theirs.ID, map[string]any{"id": theirs.ID, "name": theirs.Name, "prompt": theirs.Prompt, "cron": theirs.Cron,
		"project_id": 1, "kind": "task", "enabled": 1, "timeout_minutes": 30, "next_run_at": theirs.NextRunAt.UnixMilli(), "node_id": 2,
		"created_at": 0, "updated_at": 0})

	now = now.Add(2 * time.Minute)
	if err := a.RunDueBots(ctx); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if reqs := r.requests(); len(reqs) != 1 || !strings.HasPrefix(reqs[0].Prompt, "mine") {
		t.Fatalf("reqs = %+v", reqs)
	}
	if got, _ := a.Store.Bot(ctx, mine.ID); got.LastRun == nil || !got.NextRunAt.After(now) {
		t.Fatalf("mine after run = %+v", got)
	}
	got, _ := a.Store.Bot(ctx, theirs.ID)
	if got.NodeID != 2 || got.LastRun != nil || !got.NextRunAt.Equal(*theirs.NextRunAt) {
		t.Fatalf("theirs = %+v", got)
	}

	// Run now is refused too: no run, no session here.
	if _, err := a.RunBot(ctx, theirs.ID); !errors.Is(err, ErrForeignSession) || err.Error() != "the bot runs on node 2; run it there" {
		t.Fatalf("RunBot(theirs) = %v", err)
	}
	a.Wait()
	if runs, _ := a.Store.BotRuns(ctx, theirs.ID); len(runs) != 0 {
		t.Fatalf("runs of theirs = %+v", runs)
	}
	if reqs := r.requests(); len(reqs) != 1 {
		t.Fatalf("reqs = %+v", reqs)
	}
}

// The node that made a task sends its due reminder; another node's task is
// reminded of there.
func TestForeignTaskNoDueReminder(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	due := time.Now().Add(-time.Minute)
	mine, _ := a.Store.CreateTask(ctx, store.Task{Title: "Mine", DueAt: &due})
	theirs, _ := a.Store.CreateTask(ctx, store.Task{Title: "Theirs", DueAt: &due})
	synced(t, a.Store, "tasks", theirs.ID, taskRow(theirs, theirs.LaneID, 2))

	if err := a.RunDueReminders(ctx); err != nil {
		t.Fatal(err)
	}
	n, _ := a.Store.Notifications(ctx, true)
	if len(n) != 1 || n[0].Message != "Due: Mine" || *n[0].TaskID != mine.ID {
		t.Fatalf("notifications = %+v", n)
	}
	if got, _ := a.Store.Task(ctx, theirs.ID); got.RemindedAt != nil {
		t.Fatalf("theirs reminded: %+v", got)
	}
}

// A hub is only the shared database: its scheduler runs no bot,
// reminder or auto-archive. The same node off sync runs them all.
func TestHubSchedulerRunsNothing(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	now := time.Now()
	a.Store.SetClock(func() time.Time { return now.Add(-2 * time.Hour) })
	lanes := lanesByName(t, a)
	past := now.Add(-time.Minute)
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "Due", DueAt: &past})
	stale, _ := a.Store.CreateTask(ctx, store.Task{Title: "Old", LaneID: lanes["Done"]})
	a.Store.SetTaskStatus(ctx, stale.ID, store.TaskDone)
	a.Store.SetClock(time.Now)
	a.Store.SaveSettings(ctx, store.Settings{ArchiveLaneID: ptr(lanes["Done"]), ArchiveAfterMinutes: 60})
	x, _ := a.SaveBot(ctx, store.Bot{Name: "go", Prompt: "go", Cron: "* * * * *", ProjectID: 1, Enabled: true})
	a.Now = func() time.Time { return now.Add(2 * time.Minute) }

	// run gives RunScheduler a round: on a hub it must return at once.
	run := func() {
		t.Helper()
		sctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { a.RunScheduler(sctx, time.Hour); close(done) }()
		if a.SyncRole != RoleHub {
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				if got, _ := a.Store.Task(ctx, stale.ID); got.ArchivedAt != nil {
					break
				}
			}
			cancel()
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("scheduler kept running")
		}
		cancel()
		a.Wait()
	}
	a.SyncRole = RoleHub
	run()
	if len(r.requests()) != 0 {
		t.Fatal("hub ran a bot")
	}
	if got, _ := a.Store.Bot(ctx, x.ID); got.LastRun != nil || !got.NextRunAt.Equal(*x.NextRunAt) {
		t.Fatalf("hub ran the bot: %+v", got)
	}
	if n, _ := a.Store.Notifications(ctx, true); len(n) != 0 {
		t.Fatalf("hub notified: %+v", n)
	}
	if got, _ := a.Store.Task(ctx, stale.ID); got.ArchivedAt != nil {
		t.Fatal("hub archived")
	}

	a.SyncRole = RoleOff
	run()
	if len(r.requests()) != 1 {
		t.Fatalf("reqs = %+v", r.requests())
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.RemindedAt == nil {
		t.Fatal("not reminded")
	}
	if got, _ := a.Store.Task(ctx, stale.ID); got.ArchivedAt == nil {
		t.Fatal("not archived")
	}
}

// The sync status gives the node's role, and a client's sync.
func TestSyncStatus(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	b := func(st SyncStatus) string { j, _ := json.Marshal(st); return string(j) }

	if st, err := a.SyncStatus(ctx); err != nil || b(st) != `{"role":"off"}` {
		t.Fatalf("off: %s, %v", b(st), err)
	}
	a.SyncRole = RoleHub
	if st, _ := a.SyncStatus(ctx); b(st) != `{"role":"hub"}` {
		t.Fatalf("hub: %s", b(st))
	}
	a.SyncRole, a.SyncServer = RoleClient, "https://hub.example"
	if st, _ := a.SyncStatus(ctx); st.ClientStatus == nil || st.Server != "https://hub.example" || st.Online || st.Error != errNotInSync {
		t.Fatalf("client not in sync: %s", b(st))
	}
	at := time.UnixMilli(1_700_000_000_000).UTC()
	a.SyncClient = func(context.Context) (ClientStatus, error) {
		return ClientStatus{Server: "https://hub.example", Online: true, Pending: 3, SyncedAt: &at}, nil
	}
	want := `{"role":"client","server":"https://hub.example","online":true,"pending":3,"synced_at":"2023-11-14T22:13:20Z"}`
	if st, _ := a.SyncStatus(ctx); b(st) != want {
		t.Fatalf("client: %s", b(st))
	}
}
