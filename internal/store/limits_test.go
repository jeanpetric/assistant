package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

// The limits migration keeps the members and wakes it finds.
func TestLimitsMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE task_limits")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'feature', 'channel', 1, 0, 1, 0, 0)`,
		`INSERT INTO agents (id, handle, name, role, instructions, model, created_at, updated_at) VALUES (7, '@qa', 'QA', '', '', '', 0, 0)`,
		`INSERT INTO channel_members (channel_id, agent_id, joined_at) VALUES (5, 7, 0)`,
		`INSERT INTO member_wakes (id, agent_id, task_id, channel_id, upto_message_id, reason, engage, why, cost_usd, created_at) VALUES (3, 7, 5, 5, 1, 'attention', 0, 'no', 0.25, 0)`,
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
	if ms, err := s.ChannelMembers(ctx, 5); err != nil || len(ms) != 1 {
		t.Fatalf("members = %+v, %v", ms, err)
	}
	if c, err := s.ThreadCost(ctx, 5); err != nil || c != 0.25 {
		t.Fatalf("cost = %v, %v", c, err)
	}
	if l, err := s.Limits(ctx, 5); err != nil || l.MaxRounds != 0 || l.Held {
		t.Fatalf("limits = %+v, %v", l, err)
	}
}

// Pairs count rounds only for an open finding answered later; limits,
// pairs, rounds and decisions sync.
func TestPairsAndSync(t *testing.T) {
	ctx := context.Background()
	ns := nodes(t, 2)
	a, b := ns[0], ns[1]
	ch := mustChannel(t, a, "feature")
	th, err := a.CreateTask(ctx, Task{Title: "T", ParentID: &ch.ID})
	if err != nil {
		t.Fatal(err)
	}
	rev, dev := mustAgent(t, a, "rev"), mustAgent(t, a, "dev")
	if _, ok, err := a.CloseRound(ctx, th.ID, rev.ID, dev.ID, 5); ok || err != nil {
		t.Fatalf("a round without a finding: %v %v", ok, err)
	}
	a.OpenFinding(ctx, th.ID, rev.ID, dev.ID, 10)
	a.OpenFinding(ctx, th.ID, rev.ID, dev.ID, 12) // keeps 10
	if _, ok, _ := a.CloseRound(ctx, th.ID, rev.ID, dev.ID, 9); ok {
		t.Fatal("an earlier message closed the finding")
	}
	p, ok, err := a.CloseRound(ctx, th.ID, rev.ID, dev.ID, 13)
	if !ok || err != nil || p.Rounds != 1 || p.OpenFindingID != nil {
		t.Fatalf("round = %+v %v %v", p, ok, err)
	}
	p.Asked = true
	if err := a.SetPair(ctx, p); err != nil {
		t.Fatal(err)
	}
	if h, _ := a.AgentHeld(ctx, th.ID, dev.ID); !h {
		t.Fatal("an asked pair's fixer isn't held")
	}
	if _, err := a.SetLimits(ctx, TaskLimits{TaskID: ch.ID, MaxRounds: -1}); err == nil {
		t.Fatal("negative limits taken")
	}
	if _, err := a.SetLimits(ctx, TaskLimits{TaskID: ch.ID, MaxRounds: 5, CostLimit: 7}); err != nil {
		t.Fatal(err)
	}
	if err := a.Hold(ctx, th.ID, true, "why"); err != nil {
		t.Fatal(err)
	}
	d, err := a.AddDecision(ctx, LeadDecision{ThreadID: th.ID, ReviewerID: &rev.ID, FixerID: &dev.ID, Rounds: 1, Decision: DecisionLoop, Reason: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if d, err = a.OverrideDecision(ctx, d.ID, "progress +2"); err != nil || d.OverriddenAt == nil {
		t.Fatalf("override = %+v, %v", d, err)
	}
	exchange(t, a, b)
	same(t, a, b)
	if l, _ := b.Limits(ctx, th.ID); !l.Held || l.HeldReason != "why" {
		t.Fatalf("hold on b = %+v", l)
	}
	if l, _ := b.Limits(ctx, ch.ID); l.MaxRounds != 5 || l.CostLimit != 7 {
		t.Fatalf("limits on b = %+v", l)
	}
	if p, err := b.Pair(ctx, th.ID, rev.ID, dev.ID); err != nil || p.Rounds != 1 || !p.Asked {
		t.Fatalf("pair on b = %+v, %v", p, err)
	}
	if ds, _ := b.Decisions(ctx, ch.ID); len(ds) != 1 || ds[0].Override != "progress +2" {
		t.Fatalf("decisions on b = %+v", ds)
	}
}
