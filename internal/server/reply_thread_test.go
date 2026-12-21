package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// POST /api/task-messages/{id}/thread and the MCP reply_in_thread: the first
// reply makes the thread with the message as its root, the next goes there;
// bad requests are 400, an unknown message 404.
func TestReplyInThreadAPI(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	var ch store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "general"}, 201, &ch)
	var msg store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/messages", map[string]any{"body": "**Ship** it"}, 201, &msg)
	c.app.Wait()

	type reply struct {
		TaskID  int64 `json:"task_id"`
		Message struct {
			store.TaskMessage
			Routed *struct {
				SessionID int64 `json:"session_id"`
			} `json:"routed"`
		} `json:"message"`
	}
	var first reply
	c.do("POST", "/api/task-messages/"+itoa(msg.ID)+"/thread", map[string]any{"body": "when?"}, 201, &first)
	c.app.Wait()
	if first.TaskID == 0 || first.Message.TaskID != first.TaskID || first.Message.Body != "when?" || first.Message.Routed == nil || first.Message.Routed.SessionID == 0 {
		t.Fatalf("first = %+v", first)
	}
	th, err := c.app.Store.Task(ctx, first.TaskID)
	if err != nil || th.Title != "Ship it" || th.ParentID == nil || *th.ParentID != ch.ID || th.Kind != "task" {
		t.Fatalf("thread = %+v, %v", th, err)
	}
	var page struct {
		Messages []store.ChannelMessage `json:"messages"`
	}
	c.do("GET", "/api/channels/"+itoa(ch.ID)+"/messages", nil, 200, &page)
	var root *store.ChannelMessage
	for i := range page.Messages {
		if page.Messages[i].ID == msg.ID {
			root = &page.Messages[i]
		}
	}
	if root == nil || !root.Anchored || root.Thread == nil || root.Thread.TaskID == 0 || root.Thread.ReplyCount != 1 {
		t.Fatalf("root = %+v", root)
	}
	var again reply
	c.do("POST", "/api/task-messages/"+itoa(msg.ID)+"/thread", map[string]any{"body": "and how?"}, 201, &again)
	c.app.Wait()
	if again.TaskID != first.TaskID || again.Message.TaskID != first.TaskID {
		t.Fatalf("again = %+v", again)
	}

	// The refusals.
	reply1 := first.Message.ID
	c.do("POST", "/api/task-messages/"+itoa(reply1)+"/thread", map[string]any{"body": "nested"}, 400, nil)
	c.do("POST", "/api/task-messages/"+itoa(msg.ID)+"/thread", map[string]any{"body": " "}, 400, nil)
	c.do("POST", "/api/task-messages/99999/thread", map[string]any{"body": "x"}, 404, nil)
	var loose store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "loose"}, 201, &loose)
	var inInbox store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(loose.ID)+"/messages", map[string]any{"body": "note"}, 201, &inInbox)
	c.do("POST", "/api/task-messages/"+itoa(inInbox.ID)+"/thread", map[string]any{"body": "x"}, 400, nil)
	var closing store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/messages", map[string]any{"body": "last words"}, 201, &closing)
	c.app.Wait()
	if _, err := c.app.Store.SetTaskStatus(ctx, ch.ID, store.TaskDone); err != nil {
		t.Fatal(err)
	}
	c.do("POST", "/api/task-messages/"+itoa(closing.ID)+"/thread", map[string]any{"body": "x"}, 400, nil)

	// MCP: a session's reply, which needs its session_id.
	var other store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "other"}, 201, &other)
	sess, err := c.app.Store.CreateSession(ctx, store.Session{TaskID: other.ID, Status: store.StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	var plain store.TaskMessage
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/messages", map[string]any{"body": "plain", "session_id": sess.ID}, 201, &plain)
	text, isErr := c.tool("reply_in_thread", map[string]any{"task_message_id": plain.ID, "session_id": sess.ID, "body": "on it"})
	var got reply
	if isErr || json.Unmarshal([]byte(text), &got) != nil || got.TaskID == 0 || got.Message.SessionID == nil || *got.Message.SessionID != sess.ID || got.Message.Body != "on it" {
		t.Fatalf("reply_in_thread = %s", text)
	}
	if _, isErr := c.tool("reply_in_thread", map[string]any{"task_message_id": plain.ID, "body": "x"}); !isErr {
		t.Fatal("reply_in_thread without session_id")
	}
	if text, isErr := c.tool("reply_in_thread", map[string]any{"task_message_id": got.Message.ID, "session_id": sess.ID, "body": "x"}); !isErr || !strings.HasPrefix(text, "400") {
		t.Fatalf("reply_in_thread inside a thread = %s", text)
	}
}
