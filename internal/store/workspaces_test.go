package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

// Upgrading keeps every project: the private ones go to Private, the rest
// to Work.
func TestWorkspacesMigrationKeepsProjects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "ADD COLUMN workspace")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO projects (id, name, color, position, workdir) VALUES (2, 'Productive', '#f00', 1, '/w'), (3, 'Private', '', 2, ''), (4, 'Fina', '', 3, '')`,
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'general', 'channel', 1, 0, 2, 0, 0)`,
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
	ps, err := s.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range ps {
		got[p.Name] = p.Workspace
	}
	want := map[string]string{"Assistant": "Work", "Productive": "Work", "Private": "Private", "Fina": "Private"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("workspaces = %v, want %v", got, want)
	}
	if p, _ := s.Project(ctx, 2); p.Color != "#f00" || p.WorkdirDefault != "/w" {
		t.Fatalf("project 2 = %+v", p)
	}
	chans, _, err := s.Channels(ctx, false)
	if err != nil || len(chans) != 1 || chans[0].Workspace != "Work" {
		t.Fatalf("channels = %+v, %v", chans, err)
	}
}

// A project's workspace is saved trimmed, Work when empty; its channels and
// threads carry it.
func TestProjectWorkspace(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	p, err := s.CreateProject(ctx, Project{Name: "Home", Workspace: " Private "})
	if err != nil || p.Workspace != "Private" {
		t.Fatalf("created %+v, %v", p, err)
	}
	q, err := s.CreateProject(ctx, Project{Name: "Job"})
	if err != nil || q.Workspace != DefaultWorkspace {
		t.Fatalf("created %+v, %v", q, err)
	}
	q.Workspace = "Side"
	if err := s.UpdateProject(ctx, q); err != nil {
		t.Fatal(err)
	}
	if q, _ = s.Project(ctx, q.ID); q.Workspace != "Side" {
		t.Fatalf("updated %+v", q)
	}
	q.Workspace = ""
	if err := s.UpdateProject(ctx, q); err != nil {
		t.Fatal(err)
	}
	if q, _ = s.Project(ctx, q.ID); q.Workspace != DefaultWorkspace {
		t.Fatalf("emptied %+v", q)
	}

	c, err := s.CreateChannel(ctx, NewChannel{Name: "garden", ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	chans, _, err := s.Channels(ctx, false)
	if err != nil || len(chans) != 1 || chans[0].Workspace != "Private" {
		t.Fatalf("channels = %+v, %v", chans, err)
	}
	th, err := s.CreateTask(ctx, Task{Title: "Plant", ProjectID: p.ID, ParentID: &c.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetFollowed(ctx, th.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskMessage(ctx, TaskMessage{TaskID: th.ID, Author: "Ana", Body: "hi"}); err != nil {
		t.Fatal(err)
	}
	ft, err := s.FollowedThreads(ctx)
	if err != nil || len(ft) != 1 || ft[0].Workspace != "Private" {
		t.Fatalf("threads = %+v, %v", ft, err)
	}
}
