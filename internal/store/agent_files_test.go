package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

// Upgrading to agent files keeps the agents, teams and members; nothing is
// synced with files yet.
func TestAgentFilesMigrationKeepsAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE agent_files")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'feature', 'channel', 1, 0, 1, 0, 0)`,
		`INSERT INTO agents (id, handle, name, created_at, updated_at) VALUES (7, '@qa', 'QA', 0, 0)`,
		`INSERT INTO teams (id, handle, name, created_at, updated_at) VALUES (8, '@crew', 'Crew', 0, 0)`,
		`INSERT INTO team_members (team_id, agent_id) VALUES (8, 7)`,
		`INSERT INTO channel_members (channel_id, agent_id, joined_at) VALUES (5, 7, 0)`,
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
	if a, err := s.Agent(ctx, 7); err != nil || a.Handle != "@qa" || a.Channels != 1 {
		t.Fatalf("agent = %+v, %v", a, err)
	}
	if tm, err := s.Team(ctx, 8); err != nil || len(tm.Agents) != 1 {
		t.Fatalf("team = %+v, %v", tm, err)
	}
	if st, err := s.AgentFileStates(ctx); err != nil || len(st) != 0 {
		t.Fatalf("states = %v, %v", st, err)
	}
}

func TestAgentFileStates(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for _, x := range []AgentFileState{{"qa.md", "f1", "d1"}, {"qa.md", "f2", "d2"}, {"teams/crew.md", "f", "d"}} {
		if err := s.PutAgentFileState(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteAgentFileState(ctx, "teams/crew.md"); err != nil {
		t.Fatal(err)
	}
	st, err := s.AgentFileStates(ctx)
	if err != nil || len(st) != 1 || st["qa.md"] != (AgentFileState{"qa.md", "f2", "d2"}) {
		t.Fatalf("states = %v, %v", st, err)
	}
}

// The hook hears of every agent, team or skill saved or deleted.
func TestAgentsHook(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	n := 0
	s.SetAgentsHook(func() { n++ })
	a := mustAgent(t, s, "qa")
	a.Role = "tests"
	if _, err := s.UpdateAgent(ctx, a, AgentByUser, nil); err != nil {
		t.Fatal(err)
	}
	tm, err := s.SaveTeam(ctx, Team{Handle: "crew", Agents: []int64{a.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTeam(ctx, tm.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	sk, err := s.SaveSkill(ctx, Skill{Name: "Fix", Body: "fix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSkill(ctx, sk.ID); err != nil {
		t.Fatal(err)
	}
	if n != 7 {
		t.Fatalf("hook heard %d changes, want 7", n)
	}
	// A failed save is no change.
	if _, err := s.CreateAgent(ctx, Agent{Handle: "@lead"}, AgentByUser, nil); err == nil || n != 7 {
		t.Fatalf("err %v, hook heard %d", err, n)
	}
}
