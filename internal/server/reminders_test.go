package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

// Reminders about messages over the API: set one on a message, list it (and
// in /api/channels, which Channels polls), change its time, mark it done,
// cancel one. No time is 400, an unknown message or reminder 404. The MCP
// tools set, list and cancel them.
func TestRemindersAPI(t *testing.T) {
	c := newClient(t)
	var ch store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "general"}, 201, &ch)
	var msg store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/messages", map[string]any{"body": "look at this"}, 201, &msg)
	c.app.Wait()

	at := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	var r store.MessageReminder
	c.do("POST", "/api/task-messages/"+itoa(msg.ID)+"/reminders", map[string]any{"remind_at": at.Format(time.RFC3339Nano)}, 201, &r)
	if r.MessageID != msg.ID || !r.RemindAt.Equal(at) || r.Channel != "general" || r.Body != "look at this" {
		t.Fatalf("reminder = %+v", r)
	}
	c.do("POST", "/api/task-messages/"+itoa(msg.ID)+"/reminders", map[string]any{}, 400, nil)
	c.do("POST", "/api/task-messages/999999/reminders", map[string]any{"remind_at": at}, 404, nil)

	var lists struct {
		Reminders []store.MessageReminder `json:"reminders"`
	}
	c.do("GET", "/api/channels", nil, 200, &lists)
	if len(lists.Reminders) != 1 || lists.Reminders[0].ID != r.ID {
		t.Fatalf("channels' reminders = %+v", lists.Reminders)
	}

	later := at.Add(24 * time.Hour)
	c.do("PATCH", "/api/reminders/"+itoa(r.ID), map[string]any{"remind_at": later}, 200, &r)
	if !r.RemindAt.Equal(later) {
		t.Fatalf("rescheduled = %+v", r)
	}
	c.do("PATCH", "/api/reminders/999999", map[string]any{"remind_at": later}, 404, nil)
	c.do("POST", "/api/reminders/"+itoa(r.ID)+"/done", nil, 204, nil)
	var xs []store.MessageReminder
	c.do("GET", "/api/reminders", nil, 200, &xs)
	if len(xs) != 0 {
		t.Fatalf("after done = %+v", xs)
	}

	// Through MCP, as an agent would when Jean asks for one.
	text, isErr := c.tool("set_reminder", map[string]any{"message_id": msg.ID, "remind_at": at.Format(time.RFC3339)})
	var set store.MessageReminder
	if isErr || json.Unmarshal([]byte(text), &set) != nil || set.MessageID != msg.ID {
		t.Fatalf("set_reminder = %s", text)
	}
	if text, isErr = c.tool("list_reminders", map[string]any{}); isErr || !strings.Contains(text, `"look at this"`) {
		t.Fatalf("list_reminders = %s", text)
	}
	if text, isErr = c.tool("cancel_reminder", map[string]any{"reminder_id": set.ID}); isErr {
		t.Fatalf("cancel_reminder = %s", text)
	}
	c.do("DELETE", "/api/reminders/"+itoa(set.ID), nil, 404, nil)
}
