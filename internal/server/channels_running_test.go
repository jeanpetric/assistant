package server

import (
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// GET /api/channels counts the sessions that run a turn, with a task or not;
// idle ones are not among them.
func TestChannelsRunning(t *testing.T) {
	c := newClient(t)
	running := func() int {
		var out struct {
			Running *int `json:"running"`
		}
		c.do("GET", "/api/channels", nil, 200, &out)
		if out.Running == nil {
			t.Fatal("no running")
		}
		return *out.Running
	}
	if n := running(); n != 0 {
		t.Fatalf("running = %d, want 0", n)
	}
	var ids []int64
	for range 2 { // a new session starts running
		sess, err := c.app.Store.CreateSession(t.Context(), store.Session{Title: "s"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, sess.ID)
	}
	if n := running(); n != 2 {
		t.Fatalf("running = %d, want 2", n)
	}
	if err := c.app.Store.SetSessionStatus(t.Context(), ids[0], store.StatusIdle, ""); err != nil {
		t.Fatal(err)
	}
	if n := running(); n != 1 {
		t.Fatalf("running = %d after one went idle, want 1", n)
	}
}
