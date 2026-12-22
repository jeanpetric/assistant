package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// Upgrading keeps threads and messages, and the threads there already have
// their go; other tasks have none.
func TestGoMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE thread_gos")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'feature', 'channel', 1, 0, 1, 0, 0)`,
		`INSERT INTO tasks (id, title, lane_id, position, project_id, parent_id, created_at, updated_at) VALUES (6, 'thread', 1, 1, 1, 5, 0, 0)`,
		`INSERT INTO tasks (id, title, lane_id, position, project_id, created_at, updated_at) VALUES (7, 'plain', 1, 2, 1, 0, 0)`,
		`INSERT INTO task_messages (id, task_id, body, created_at) VALUES (9, 6, 'build it', 0)`,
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
	if _, err := s.Go(ctx, 6); err != nil {
		t.Fatalf("an old thread has no go: %v", err)
	}
	for _, id := range []int64{5, 7} {
		if _, err := s.Go(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("task %d: %v", id, err)
		}
	}
	if m, err := s.TaskMessage(ctx, 9); err != nil || m.Body != "build it" {
		t.Fatalf("message = %+v, %v", m, err)
	}
}

func TestHeldMessagesAndWaits(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	ch := mustChannel(t, s, "feature")
	m, err := s.AddTaskMessage(ctx, TaskMessage{TaskID: ch.ID, Body: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	s.HoldMessage(ctx, m.ID)
	s.HoldMessage(ctx, m.ID)
	if ms, err := s.HeldMessages(ctx); err != nil || len(ms) != 1 || ms[0].Body != "hi" {
		t.Fatalf("held = %+v, %v", ms, err)
	}
	s.ReleaseMessage(ctx, m.ID)
	if ms, _ := s.HeldMessages(ctx); len(ms) != 0 {
		t.Fatalf("held = %+v", ms)
	}
	if at, err := s.LastUserMessageAt(ctx, ch.ID); err != nil || at.IsZero() {
		t.Fatalf("last message at %v, %v", at, err)
	}
	sess, err := s.CreateSession(ctx, Session{TaskID: ch.ID, Title: "@lead"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetWait(ctx, sess.ID, ch.ID); err != nil {
		t.Fatal(err)
	}
	if ws, err := s.Waits(ctx); err != nil || len(ws) != 1 || ws[0].TaskID != ch.ID {
		t.Fatalf("waits = %+v, %v", ws, err)
	}
	s.ClearWait(ctx, sess.ID)
	if ws, _ := s.Waits(ctx); len(ws) != 0 {
		t.Fatalf("waits = %+v", ws)
	}
}
