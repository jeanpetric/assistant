package server

import (
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// POST /api/task-messages/{id}/reactions toggles the emoji; ✅ on a
// task's message retires the task. A blank emoji is 400, an unknown message
// 404.
func TestReactionsAPI(t *testing.T) {
	c := newClient(t)
	var tk store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "Idea"}, 201, &tk)
	var msg store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(tk.ID)+"/messages", map[string]any{"body": "finished"}, 201, &msg)
	c.app.Wait()

	var x struct {
		Message  store.TaskMessage `json:"message"`
		Retired  *int64            `json:"retired"`
		Restored *int64            `json:"restored"`
	}
	c.do("POST", "/api/task-messages/"+itoa(msg.ID)+"/reactions", map[string]any{"emoji": "✅"}, 200, &x)
	if x.Retired == nil || *x.Retired != tk.ID || len(x.Message.Reactions) != 1 || x.Message.Reactions[0].Emoji != "✅" || len(x.Message.Reactions[0].By) != 1 || x.Message.Reactions[0].By[0] != "" {
		t.Fatalf("react = %+v", x)
	}
	got, err := c.app.Store.Task(t.Context(), tk.ID)
	if err != nil || got.ArchivedAt == nil || got.Status != store.TaskDone {
		t.Fatalf("task = %+v, %v", got, err)
	}
	c.do("POST", "/api/task-messages/"+itoa(msg.ID)+"/reactions", map[string]any{"emoji": " "}, 400, nil)
	c.do("POST", "/api/task-messages/999999/reactions", map[string]any{"emoji": "👍"}, 404, nil)
}
