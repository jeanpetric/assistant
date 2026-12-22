package server

import (
	"slices"
	"testing"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

// The API of the go, waiting, typing and Stop; a thread shows its go and who
// works on it.
func TestGoWaitTypingStop(t *testing.T) {
	c := newClient(t)
	var ch, th store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "ops"}, 201, &ch)
	c.do("POST", "/api/tasks", map[string]any{"title": "T", "parent_id": ch.ID}, 201, &th)
	var lead app.PostedMessage
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/messages", map[string]any{"body": "hi"}, 201, &lead)
	c.app.Wait()
	id := lead.Routed.SessionID

	var got struct {
		Working []string  `json:"working"`
		Go      *store.Go `json:"go"`
	}
	c.do("GET", "/api/threads/"+itoa(th.ID), nil, 200, &got)
	if got.Working == nil || len(got.Working) != 0 || got.Go != nil {
		t.Fatalf("thread = %+v", got)
	}
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/go", map[string]any{"session_id": id}, 400, nil)
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/go", map[string]any{"session_id": 999, "message": "x"}, 400, nil)
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/go", map[string]any{"session_id": id, "message": "Fixing it."}, 201, nil)
	c.do("GET", "/api/threads/"+itoa(th.ID), nil, 200, &got)
	if got.Go == nil || got.Go.Message != "Fixing it." {
		t.Fatalf("go = %+v", got.Go)
	}
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/wait", map[string]any{"session_id": id}, 200, nil)
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/typing", map[string]any{"typing": true}, 204, nil)
	c.do("POST", "/api/tasks/999/typing", map[string]any{"typing": true}, 404, nil)
	var stop struct {
		Stopped []string `json:"stopped"`
	}
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/stop", nil, 200, &stop)
	if !slices.Equal(stop.Stopped, []string{}) {
		t.Fatalf("stopped = %+v", stop)
	}
	var after struct {
		Go *store.Go `json:"go"`
	}
	c.do("GET", "/api/threads/"+itoa(th.ID), nil, 200, &after)
	if after.Go != nil {
		t.Fatalf("Stop left the go: %+v", after.Go)
	}
}
