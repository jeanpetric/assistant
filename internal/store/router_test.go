package store

import (
	"context"
	"errors"
	"testing"
)

// A channel's lead is its latest lead session not handed off; its open
// threads leave out the done and archived ones.
func TestLeadSessionAndOpenThreads(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	ch, err := s.CreateChannel(ctx, NewChannel{Name: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LeadSession(ctx, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no lead: %v", err)
	}
	other, _ := s.CreateSession(ctx, Session{TaskID: ch.ID, Title: "manual", Trigger: "manual"})
	first, _ := s.CreateSession(ctx, Session{TaskID: ch.ID, Title: "@lead", Trigger: LeadTrigger})
	if got, err := s.LeadSession(ctx, ch.ID); err != nil || got.ID != first.ID {
		t.Fatalf("lead = %+v, %v (other %d)", got, err, other.ID)
	}
	next, _ := s.CreateSession(ctx, Session{TaskID: ch.ID, Title: "@lead", Trigger: LeadTrigger, ParentID: &first.ID})
	if got, err := s.LeadSession(ctx, ch.ID); err != nil || got.ID != next.ID {
		t.Fatalf("lead = %+v, %v", got, err)
	}

	open := mustTask(t, s, Task{Title: "open", ParentID: &ch.ID})
	done := mustTask(t, s, Task{Title: "done", ParentID: &ch.ID})
	if _, err := s.SetTaskStatus(ctx, done.ID, TaskDone); err != nil {
		t.Fatal(err)
	}
	gone := mustTask(t, s, Task{Title: "archived", ParentID: &ch.ID})
	if err := s.ArchiveTask(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	mustTask(t, s, Task{Title: "inbox"})
	ts, err := s.OpenThreads(ctx, ch.ID)
	if err != nil || len(ts) != 1 || ts[0].ID != open.ID {
		t.Fatalf("open threads = %+v, %v", ts, err)
	}
}
