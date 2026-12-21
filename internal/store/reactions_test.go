package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// The user's emoji go on a message in the order put on; the same one again
// takes it off. A message starts with none; a blank or spaced emoji is
// refused.
func TestToggleReaction(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	c, err := s.CreateChannel(ctx, NewChannel{Name: "general"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.AddTaskMessage(ctx, TaskMessage{TaskID: c.ID, Author: "Ana", Body: "hi"})
	if err != nil || m.Reactions == nil || len(m.Reactions) != 0 {
		t.Fatalf("new message = %+v, %v", m, err)
	}
	for _, c := range []struct {
		emoji string
		added bool
		want  []string
	}{
		{"👍", true, []string{"👍"}},
		{" ✅ ", true, []string{"👍", "✅"}},
		{"👍", false, []string{"✅"}},
		{"❤️", true, []string{"✅", "❤️"}},
	} {
		got, added, err := s.ToggleReaction(ctx, m.ID, c.emoji)
		if err != nil || added != c.added || !reflect.DeepEqual(got.Reactions, c.want) {
			t.Fatalf("toggle %q = %v, %v, %v; want %v, %v", c.emoji, got.Reactions, added, err, c.want, c.added)
		}
	}
	if got, _ := s.TaskMessage(ctx, m.ID); !reflect.DeepEqual(got.Reactions, []string{"✅", "❤️"}) {
		t.Fatalf("stored = %v", got.Reactions)
	}
	for _, bad := range []string{"", "  ", "a b"} {
		if _, _, err := s.ToggleReaction(ctx, m.ID, bad); err == nil {
			t.Fatalf("emoji %q accepted", bad)
		}
	}
	if _, _, err := s.ToggleReaction(ctx, 999, "👍"); err != ErrNotFound {
		t.Fatalf("unknown message: %v", err)
	}
}

// Upgrading keeps every message, with no reactions.
func TestReactionsMigrationKeepsMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "ADD COLUMN reactions")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'general', 'channel', 1, 0, 1, 0, 0)`,
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at, parent_id) VALUES (6, 'Work', 'task', 1, 1, 1, 0, 0, 5)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at, thread_task_id, anchored) VALUES
			(10, 5, NULL, '', 'hello', 0, 0, NULL, 0), (11, 5, NULL, '', '#6 Work', 0, 0, 6, 1), (12, 6, NULL, 'Ana', 'reply', 0, 0, NULL, 0)`,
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
	for id, body := range map[int64]string{10: "hello", 11: "#6 Work", 12: "reply"} {
		m, err := s.TaskMessage(ctx, id)
		if err != nil || m.Body != body || m.Reactions == nil || len(m.Reactions) != 0 {
			t.Fatalf("message %d = %+v, %v", id, m, err)
		}
	}
	if m, _ := s.TaskMessage(ctx, 11); !m.Anchored || m.ThreadTaskID == nil || *m.ThreadTaskID != 6 {
		t.Fatalf("root = %+v", m)
	}
}
