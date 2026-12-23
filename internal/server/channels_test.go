package server

import (
	"encoding/json"
	"fmt"
	"github.com/jeanpetric/assistant/internal/app"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

type channelList struct {
	Channels []store.Channel `json:"channels"`
	Inbox    store.Counts    `json:"inbox"`
}

type channelPage struct {
	LastReadID int64                  `json:"last_read_id"`
	Messages   []store.ChannelMessage `json:"messages"`
}

func TestChannelsAPI(t *testing.T) {
	c := newClient(t)
	var ch store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "Budget Forecast", "topic": "numbers"}, 201, &ch)
	if ch.Title != "budget-forecast" || ch.Kind != "channel" || ch.Description != "numbers" || ch.ProjectID != 1 {
		t.Fatalf("channel = %+v", ch)
	}
	c.do("POST", "/api/channels", map[string]any{"name": "budget_forecast"}, 409, nil)
	c.do("POST", "/api/channels", map[string]any{"name": "čokolada"}, 400, nil)
	c.do("POST", "/api/channels", map[string]any{"name": "x", "project_id": 99}, 400, nil)
	c.do("POST", "/api/tasks", map[string]any{"title": "Budget Forecast", "kind": "channel"}, 409, nil)

	// A thread through POST /api/tasks, its root message by the session.
	var other store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "host"}, 201, &other)
	sess, err := c.app.Store.CreateSession(t.Context(), store.Session{TaskID: other.ID, Status: store.StatusIdle, Mode: "plan"})
	if err != nil {
		t.Fatal(err)
	}
	var th store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "Split it", "parent_id": ch.ID, "session_id": sess.ID}, 201, &th)
	if th.ParentID == nil || *th.ParentID != ch.ID {
		t.Fatalf("thread = %+v", th)
	}
	c.do("POST", "/api/tasks", map[string]any{"title": "x", "parent_id": other.ID}, 400, nil)
	c.do("POST", "/api/tasks", map[string]any{"title": "x", "parent_id": 999}, 400, nil)
	c.do("POST", "/api/tasks", map[string]any{"title": "x", "parent_id": ch.ID, "session_id": 999}, 400, nil)
	var got store.Task
	c.do("GET", "/api/tasks/"+itoa(th.ID), nil, 200, &struct{ Task *store.Task }{&got})
	if got.ParentID == nil || *got.ParentID != ch.ID {
		t.Fatalf("GET thread = %+v", got)
	}
	var found []store.Task
	c.do("GET", "/api/tasks?q=Split", nil, 200, &found)
	if len(found) != 1 || found[0].ParentID == nil {
		t.Fatalf("search = %+v", found)
	}

	// The channel's messages.
	var page channelPage
	c.do("GET", "/api/channels/"+itoa(ch.ID)+"/messages", nil, 200, &page)
	if len(page.Messages) != 1 || page.Messages[0].Body != fmt.Sprintf("#%d Split it", th.ID) || *page.Messages[0].SessionID != sess.ID ||
		page.Messages[0].Thread == nil || page.Messages[0].Thread.TaskID != th.ID || page.Messages[0].Thread.Status != "backlog" {
		t.Fatalf("page = %+v", page)
	}
	c.do("GET", "/api/channels/"+itoa(other.ID)+"/messages", nil, 404, nil)
	c.do("GET", "/api/channels/999/messages", nil, 404, nil)
	c.do("GET", "/api/channels/nope/messages", nil, 400, nil)
	c.do("GET", "/api/channels/"+itoa(ch.ID)+"/messages?before=x", nil, 400, nil)

	// Replies, the list and #inbox.
	// The user's message in a thread goes to its session: a new one here (the router, phase 4).
	var posted app.PostedMessage
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/messages", map[string]any{"body": "my take"}, 201, &posted)
	if posted.Routed == nil || !posted.Routed.Started || posted.Routed.SessionID == 0 {
		t.Fatalf("posted = %+v", posted)
	}
	c.app.Wait()
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/messages", map[string]any{"body": "done", "session_id": sess.ID}, 201, nil)
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/messages", map[string]any{"body": "which?", "session_id": sess.ID, "question": true}, 201, nil)
	var list channelList
	c.do("GET", "/api/channels", nil, 200, &list)
	if len(list.Channels) != 1 || list.Channels[0].Name != "budget-forecast" || list.Channels[0].Counts != (store.Counts{Unread: 1}) ||
		list.Inbox != (store.Counts{Unread: 1, Hard: 1}) {
		t.Fatalf("list = %+v", list)
	}
	var inbox channelPage
	c.do("GET", "/api/channels/inbox/messages", nil, 200, &inbox)
	if len(inbox.Messages) != 1 || *inbox.Messages[0].ThreadTaskID != other.ID || inbox.Messages[0].Thread.Hard != 1 {
		t.Fatalf("inbox = %+v", inbox)
	}
	var thread store.Thread
	c.do("GET", "/api/threads/"+itoa(th.ID), nil, 200, &thread)
	if thread.Task.ID != th.ID || thread.Root == nil || len(thread.Replies) != 2 || !thread.Followed || thread.Notify != "default" {
		t.Fatalf("thread = %+v", thread)
	}
	c.do("GET", "/api/threads/999", nil, 404, nil)
	var threads []store.FollowedThread
	c.do("GET", "/api/threads", nil, 200, &threads)
	// The thread, and #inbox's "host", not followed but with a question that notifies.
	byID := map[int64]store.FollowedThread{}
	for _, x := range threads {
		byID[x.TaskID] = x
	}
	if x := byID[th.ID]; len(threads) != 2 || x.Counts != (store.Counts{Unread: 1, Hard: 1}) || x.Channel != "budget-forecast" ||
		!byID[other.ID].OpenQuestion || byID[other.ID].Channel != "inbox" {
		t.Fatalf("threads = %+v", threads)
	}
	// The Threads view: cards with their root and latest replies.
	var cards []store.ThreadCard
	c.do("GET", "/api/threads?view=1", nil, 200, &cards)
	carded := false
	for _, x := range cards {
		if x.TaskID == th.ID {
			carded = x.Root != nil && x.ReplyCount == 2 && len(x.Latest) == 2
		}
	}
	if !carded {
		t.Fatalf("cards = %+v", cards)
	}

	// Read state.
	var st store.ReadState
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/read", nil, 200, &st)
	if st.LastReadID != thread.Replies[1].ID || st.ReadAt == nil {
		t.Fatalf("read = %+v", st)
	}
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/read", map[string]any{"last_read_id": 1}, 200, &st)
	if st.LastReadID != thread.Replies[1].ID {
		t.Fatalf("read went back: %+v", st)
	}
	c.do("POST", "/api/tasks/999/read", nil, 404, nil)
	c.do("PUT", "/api/tasks/"+itoa(ch.ID)+"/notify", map[string]any{"notify": "muted"}, 200, &st)
	if st.Notify != "muted" {
		t.Fatalf("notify = %+v", st)
	}
	c.do("PUT", "/api/tasks/"+itoa(ch.ID)+"/notify", map[string]any{"notify": "loud"}, 400, nil)
	c.do("PUT", "/api/tasks/999/notify", map[string]any{"notify": "all"}, 404, nil)
	c.do("PUT", "/api/tasks/"+itoa(th.ID)+"/follow", map[string]any{"followed": false}, 200, &st)
	if st.Followed {
		t.Fatalf("follow = %+v", st)
	}
	c.do("PUT", "/api/tasks/"+itoa(th.ID)+"/follow", map[string]any{}, 400, nil)
	c.do("PUT", "/api/tasks/999/follow", map[string]any{"followed": true}, 404, nil)
	c.do("POST", "/api/channels/inbox/read", nil, 204, nil)
	c.do("GET", "/api/channels", nil, 200, &list)
	if list.Inbox != (store.Counts{}) || list.Channels[0].Unread != 0 || list.Channels[0].Notify != "muted" {
		t.Fatalf("after inbox read = %+v", list)
	}
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/messages", map[string]any{"body": "fyi", "session_id": sess.ID}, 201, nil)
	c.do("PUT", "/api/tasks/"+itoa(ch.ID)+"/notify", map[string]any{"notify": "default"}, 200, nil)
	c.do("GET", "/api/channels", nil, 200, &list)
	// The session's root message and its fyi.
	if list.Channels[0].Unread != 2 {
		t.Fatalf("before read-all = %+v", list)
	}
	c.do("POST", "/api/channels/read-all", nil, 204, nil)
	c.do("GET", "/api/channels", nil, 200, &list)
	if list.Channels[0].Unread != 0 {
		t.Fatalf("after read-all = %+v", list)
	}

	// Move to channel.
	var moved store.Task
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/channel", map[string]any{"channel_id": ch.ID}, 200, &moved)
	if moved.ParentID == nil || *moved.ParentID != ch.ID {
		t.Fatalf("moved = %+v", moved)
	}
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/channel", map[string]any{"new_channel": map[string]any{"name": "Fresh"}}, 200, &moved)
	var fresh store.Task
	c.do("GET", "/api/tasks/"+itoa(*moved.ParentID), nil, 200, &struct{ Task *store.Task }{&fresh})
	if fresh.Title != "fresh" || fresh.Kind != "channel" {
		t.Fatalf("new channel = %+v", fresh)
	}
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/channel", map[string]any{"new_channel": map[string]any{"name": "fresh"}}, 409, nil)
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/channel", map[string]any{"channel_id": ch.ID, "new_channel": map[string]any{"name": "y"}}, 400, nil)
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/channel", map[string]any{}, 400, nil)
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/channel", map[string]any{"channel_id": th.ID}, 400, nil)
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/channel", map[string]any{"channel_id": fresh.ID}, 400, nil)
	c.do("POST", "/api/tasks/999/channel", map[string]any{"channel_id": ch.ID}, 404, nil)
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/channel", map[string]any{"channel_id": nil}, 200, &moved)
	if moved.ParentID != nil {
		t.Fatalf("back to inbox = %+v", moved)
	}

	// PATCH parent_id: set, refused, cleared; a refused change changes nothing.
	c.do("PATCH", "/api/tasks/"+itoa(other.ID), map[string]any{"parent_id": ch.ID}, 200, &moved)
	if moved.ParentID == nil || *moved.ParentID != ch.ID {
		t.Fatalf("patched = %+v", moved)
	}
	c.do("PATCH", "/api/tasks/"+itoa(other.ID), map[string]any{"parent_id": th.ID, "title": "renamed"}, 400, nil)
	c.do("PATCH", "/api/tasks/"+itoa(other.ID), map[string]any{"parent_id": "x"}, 400, nil)
	c.do("PATCH", "/api/tasks/"+itoa(ch.ID), map[string]any{"kind": "task"}, 400, nil)
	c.do("PATCH", "/api/tasks/"+itoa(fresh.ID), map[string]any{"title": "budget-forecast"}, 409, nil)
	c.do("PATCH", "/api/tasks/"+itoa(fresh.ID), map[string]any{"title": "Fresh Two"}, 200, &moved)
	if moved.Title != "fresh-two" {
		t.Fatalf("renamed channel = %+v", moved)
	}
	c.do("PATCH", "/api/tasks/"+itoa(other.ID), map[string]any{"parent_id": nil}, 200, &moved)
	if moved.ParentID != nil || moved.Title != "host" {
		t.Fatalf("cleared = %+v", moved)
	}

	// Reopening a channel whose name is taken.
	c.do("POST", "/api/tasks/"+itoa(fresh.ID)+"/archive", nil, 200, nil)
	c.do("POST", "/api/channels", map[string]any{"name": "fresh-two"}, 201, nil)
	c.do("POST", "/api/tasks/"+itoa(fresh.ID)+"/unarchive", nil, 409, nil)
	c.do("GET", "/api/channels?all=1", nil, 200, &list)
	if len(list.Channels) != 3 {
		t.Fatalf("all channels = %+v", list.Channels)
	}
}

func TestChannelsMCP(t *testing.T) {
	c := newClient(t)
	call := func(name string, args map[string]any) string {
		t.Helper()
		text, isErr := c.tool(name, args)
		if isErr {
			t.Fatalf("%s: %s", name, text)
		}
		return text
	}
	var ch store.Task
	json.Unmarshal([]byte(call("create_channel", map[string]any{"name": "Ideas"})), &ch)
	if ch.Title != "ideas" {
		t.Fatalf("create_channel = %+v", ch)
	}
	if text, isErr := c.tool("create_channel", map[string]any{"name": "ideas"}); !isErr || !strings.HasPrefix(text, "409") {
		t.Fatalf("duplicate: %s", text)
	}
	sess, _ := c.app.Store.CreateSession(t.Context(), store.Session{TaskID: ch.ID, Status: store.StatusIdle, Mode: "plan"})
	var th store.Task
	json.Unmarshal([]byte(call("create_task", map[string]any{"title": "Try it", "parent_id": ch.ID, "session_id": sess.ID})), &th)
	if th.ParentID == nil || *th.ParentID != ch.ID {
		t.Fatalf("create_task = %+v", th)
	}
	if text := call("get_task", map[string]any{"task_id": th.ID}); !strings.Contains(text, fmt.Sprintf(`"parent_id":%d`, ch.ID)) {
		t.Fatalf("get_task: %s", text)
	}
	var list channelList
	json.Unmarshal([]byte(call("list_channels", nil)), &list)
	if len(list.Channels) != 1 || list.Channels[0].ID != ch.ID {
		t.Fatalf("list_channels = %+v", list)
	}
	if text := call("list_channels", map[string]any{"all": true}); !strings.Contains(text, `"ideas"`) {
		t.Fatalf("list_channels all: %s", text)
	}
	var page channelPage
	json.Unmarshal([]byte(call("get_channel_messages", map[string]any{"channel": ch.ID, "limit": 10})), &page)
	if len(page.Messages) != 1 || page.Messages[0].Thread == nil || page.Messages[0].Thread.TaskID != th.ID {
		t.Fatalf("get_channel_messages = %+v", page)
	}
	if text := call("get_channel_messages", map[string]any{"channel": "inbox"}); !strings.Contains(text, `"messages":[]`) {
		t.Fatalf("inbox: %s", text)
	}
	if text, isErr := c.tool("get_channel_messages", map[string]any{"channel": true}); !isErr {
		t.Fatalf("bad channel: %s", text)
	}
	if text := call("get_thread", map[string]any{"task_id": th.ID}); !strings.Contains(text, `"root":{`) {
		t.Fatalf("get_thread: %s", text)
	}
	if text := call("follow_thread", map[string]any{"task_id": th.ID, "followed": true}); !strings.Contains(text, `"followed":true`) {
		t.Fatalf("follow_thread: %s", text)
	}
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/messages", map[string]any{"body": "news", "session_id": sess.ID}, 201, nil)
	if text := call("list_threads", nil); !strings.Contains(text, fmt.Sprintf(`"task_id":%d`, th.ID)) {
		t.Fatalf("list_threads: %s", text)
	}
	if text := call("mark_read", map[string]any{"task_id": th.ID}); !strings.Contains(text, `"last_read_id"`) {
		t.Fatalf("mark_read: %s", text)
	}
	if text := call("mark_read", map[string]any{"channel": "inbox"}); text != "ok" {
		t.Fatalf("mark_read inbox: %s", text)
	}
	if text := call("mark_read", map[string]any{"all": true}); text != "ok" {
		t.Fatalf("mark_read all: %s", text)
	}
	if text, isErr := c.tool("mark_read", map[string]any{"channel": "ideas"}); !isErr {
		t.Fatalf("mark_read by name: %s", text)
	}
	if text := call("set_notify", map[string]any{"task_id": ch.ID, "notify": "all"}); !strings.Contains(text, `"notify":"all"`) {
		t.Fatalf("set_notify: %s", text)
	}
	if text, isErr := c.tool("set_notify", map[string]any{"task_id": ch.ID, "notify": "x"}); !isErr || !strings.HasPrefix(text, "400") {
		t.Fatalf("set_notify bad: %s", text)
	}
	var plain, moved store.Task
	json.Unmarshal([]byte(call("create_task", map[string]any{"title": "loose"})), &plain)
	json.Unmarshal([]byte(call("move_to_channel", map[string]any{"task_id": plain.ID, "new_channel": map[string]any{"name": "loose-ends"}})), &moved)
	if moved.ParentID == nil {
		t.Fatalf("move_to_channel = %+v", moved)
	}
	json.Unmarshal([]byte(call("move_to_channel", map[string]any{"task_id": plain.ID, "channel_id": nil})), &moved)
	if moved.ParentID != nil {
		t.Fatalf("move_to_channel inbox = %+v", moved)
	}
	json.Unmarshal([]byte(call("update_task", map[string]any{"task_id": plain.ID, "parent_id": ch.ID, "session_id": sess.ID})), &moved)
	if moved.ParentID == nil || *moved.ParentID != ch.ID {
		t.Fatalf("update_task parent_id = %+v", moved)
	}
	json.Unmarshal([]byte(call("update_task", map[string]any{"task_id": plain.ID, "parent_id": nil})), &moved)
	if moved.ParentID != nil {
		t.Fatalf("update_task parent_id null = %+v", moved)
	}
}

// archive_channel / unarchive_channel (POST /api/channels/{id}/archive,
// /unarchive): only a channel; it leaves the list with its threads, refuses
// the user's messages and comes back with them.
func TestArchiveChannelAPI(t *testing.T) {
	c := newClient(t)
	var ch, th store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "done-work"}, 201, &ch)
	c.do("POST", "/api/tasks", map[string]any{"title": "a thread", "parent_id": ch.ID}, 201, &th)
	c.do("POST", "/api/channels/"+itoa(th.ID)+"/archive", nil, 400, nil)
	if text, isErr := c.tool("archive_channel", map[string]any{"channel_id": ch.ID}); isErr || !strings.Contains(text, `"archived_at":"`) {
		t.Fatalf("archive_channel: %s", text)
	}
	var list channelList
	c.do("GET", "/api/channels", nil, 200, &list)
	if len(list.Channels) != 0 {
		t.Fatalf("channels = %+v", list.Channels)
	}
	c.do("GET", "/api/channels?all=1", nil, 200, &list)
	if len(list.Channels) != 1 || !list.Channels[0].Archived {
		t.Fatalf("all channels = %+v", list.Channels)
	}
	c.do("POST", "/api/tasks/"+itoa(ch.ID)+"/messages", map[string]any{"body": "hi"}, 400, nil)
	c.do("POST", "/api/tasks/"+itoa(th.ID)+"/unarchive", nil, 400, nil)
	if text, isErr := c.tool("unarchive_channel", map[string]any{"channel_id": ch.ID}); isErr || !strings.Contains(text, `"archived_at":null`) {
		t.Fatalf("unarchive_channel: %s", text)
	}
	var got store.Task
	c.do("GET", "/api/tasks/"+itoa(th.ID), nil, 200, &struct {
		Task *store.Task `json:"task"`
	}{&got})
	if got.ArchivedAt != nil {
		t.Fatalf("thread = %+v", got)
	}
}

// create_task with reply_to: work taken up from the user's message is that
// message's thread, once.
func TestCreateTaskReplyToMCP(t *testing.T) {
	c := newClient(t)
	call := func(name string, args map[string]any) string {
		t.Helper()
		text, isErr := c.tool(name, args)
		if isErr {
			t.Fatalf("%s: %s", name, text)
		}
		return text
	}
	home, err := c.app.Store.CreateChannel(t.Context(), store.NewChannel{Name: "home"})
	if err != nil {
		t.Fatal(err)
	}
	ask, err := c.app.Store.AddTaskMessage(t.Context(), store.TaskMessage{TaskID: home.ID, Body: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	var onAsk store.Task
	args := map[string]any{"title": "Do it", "description": "d", "parent_id": home.ID, "reply_to": ask.ID}
	json.Unmarshal([]byte(call("create_task", args)), &onAsk)
	var page channelPage
	json.Unmarshal([]byte(call("get_channel_messages", map[string]any{"channel": home.ID})), &page)
	if len(page.Messages) != 1 || page.Messages[0].ID != ask.ID || page.Messages[0].Thread == nil || page.Messages[0].Thread.TaskID != onAsk.ID {
		t.Fatalf("channel after reply_to = %+v", page)
	}
	if text, isErr := c.tool("create_task", args); !isErr || !strings.HasPrefix(text, "400") {
		t.Fatalf("a second reply_to: %s", text)
	}
}
