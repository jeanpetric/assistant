package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

// fakeSlack is a workspace with channels the bot is in and one it is not;
// nothing is ever posted in them.
type fakeSlack struct {
	historyErr error
}

var slackChannels = map[string]slack.Channel{
	"C1": {ID: "C1", Name: "help", IsMember: true},
	"C2": {ID: "C2", Name: "ops", IsMember: true},
	"C9": {ID: "C9", Name: "random"},
}

func (fakeSlack) AuthTest(context.Context) (slack.Identity, error) {
	return slack.Identity{UserID: "UBOT", BotID: "BBOT", URL: "https://acme.slack.com/"}, nil
}

func (fakeSlack) ConversationInfo(_ context.Context, channel string) (slack.Channel, error) {
	c, ok := slackChannels[channel]
	if !ok {
		return c, fmt.Errorf("slack: conversations.info: %w", slack.ErrChannelNotFound)
	}
	return c, nil
}

func (f fakeSlack) History(context.Context, string, string, int) ([]slack.Message, error) {
	return nil, f.historyErr
}

func (fakeSlack) Replies(context.Context, string, string, string) ([]slack.Message, error) {
	return nil, nil
}

func (fakeSlack) PostMessage(context.Context, string, string, string) (string, error) {
	return "1793351453.000100", nil
}

func (fakeSlack) AddReaction(context.Context, string, string, string) error { return nil }

func (fakeSlack) UserName(context.Context, string) (string, error) { return "Ana", nil }

type slackTaskResp struct {
	ID    int64             `json:"id"`
	Slack []store.TaskSlack `json:"slack"`
}

type slackResp struct {
	Connection *store.TaskSlack  `json:"connection"`
	Slack      []store.TaskSlack `json:"slack"`
}

// foreign makes the session one another node runs.
func foreign(t *testing.T, c *client, sess store.Session) {
	t.Helper()
	row, _ := json.Marshal(map[string]any{"id": sess.ID, "task_id": sess.TaskID, "status": sess.Status, "mode": sess.Mode,
		"created_at": sess.CreatedAt.UnixMilli(), "updated_at": sess.UpdatedAt.UnixMilli(), "node_id": 2, "node_name": "office-mac"})
	if err := c.app.Store.ApplyChanges(context.Background(), []store.Change{{Table: "sessions", Key: json.RawMessage(fmt.Sprintf("[%d]", sess.ID)),
		ChangedAtMs: time.Now().Add(time.Hour).UnixMilli(), NodeID: 2, Row: row}}); err != nil {
		t.Fatal(err)
	}
}

// A task connects to a channel or threads of it, each connection with its
// own session, a new one or one of the task's here; the task's JSON and
// GET …/slack show the connections and how polling goes, until they
// disconnect, which leaves the sessions alone.
func TestSlackConnectAPI(t *testing.T) {
	c := newClient(t)
	ctx := context.Background()
	var task, other store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "t"}, 201, &task)
	c.do("POST", "/api/tasks", map[string]any{"title": "other"}, 201, &other)
	path := "/api/tasks/" + itoa(task.ID) + "/slack"

	// Without a token: refused, whatever else.
	var e struct{ Error string }
	c.do("POST", path, map[string]any{"channel": "C1"}, 409, &e)
	if !strings.Contains(e.Error, "Slack is off") {
		t.Fatalf("no token: %q", e.Error)
	}
	c.do("POST", "/api/tasks/999/slack", map[string]any{"channel": "C1"}, 404, nil)
	c.do("GET", "/api/tasks/999/slack", nil, 404, nil)
	c.do("DELETE", "/api/slack/999", nil, 404, nil)

	c.app.Slack = fakeSlack{}
	c.do("POST", path, map[string]any{"channel": " "}, 400, nil)
	c.do("POST", path, map[string]any{"channel": "C1", "scope": "dm"}, 400, nil)
	c.do("POST", path, map[string]any{"channel": "C1", "thread": "nonsense"}, 400, nil)
	c.do("POST", path, map[string]any{"channel": "C9"}, 400, &e)
	if !strings.Contains(e.Error, "bot is not in #random") {
		t.Fatalf("bot not in channel: %q", e.Error)
	}
	c.do("POST", path, map[string]any{"channel": "C404"}, 400, &e)
	if !strings.Contains(e.Error, "not found") {
		t.Fatalf("no channel: %q", e.Error)
	}
	if ss, _ := c.app.Store.Sessions(ctx, task.ID, ""); len(ss) != 0 {
		t.Fatalf("sessions = %+v", ss)
	}
	elsewhere, _ := c.app.Store.CreateSession(ctx, store.Session{TaskID: other.ID, Title: "elsewhere"})
	c.do("POST", path, map[string]any{"channel": "C1", "session_id": elsewhere.ID}, 400, nil)
	c.do("POST", path, map[string]any{"channel": "C1", "session_id": 999}, 400, nil)

	// The whole channel, a new session told it is connected.
	var got slackResp
	c.do("POST", path, map[string]any{"channel": "https://acme.slack.com/archives/C1", "scope": "channel"}, 200, &got)
	c.app.Wait()
	ss, _ := c.app.Store.Sessions(ctx, task.ID, "")
	if x := got.Connection; x == nil || x.ChannelID != "C1" || x.ChannelName != "help" || x.Scope != "channel" || x.SessionID == nil || len(ss) != 1 ||
		*x.SessionID != ss[0].ID || ss[0].Title != "Slack #help" || x.URL != "https://slack.com/app_redirect?channel=C1" || x.LastSyncAt != nil || len(got.Slack) != 1 {
		t.Fatalf("connected = %+v, sessions = %+v", got, ss)
	}
	if msgs, _ := c.app.Store.Messages(ctx, ss[0].ID, 0); len(msgs) == 0 || msgs[0].Content != fmt.Sprintf(app.SlackChannelStart, "help") {
		t.Fatalf("messages = %+v", msgs)
	}
	channelConn := got.Connection.ID
	// Another task can't take the channel, but a thread of it.
	c.do("POST", "/api/tasks/"+itoa(other.ID)+"/slack", map[string]any{"channel": "C1", "scope": "channel"}, 409, nil)
	// A new thread, with a session of the task's.
	mine, _ := c.app.Store.CreateSession(ctx, store.Session{TaskID: task.ID, Title: "mine"})
	c.app.Store.SetClaudeSessionID(ctx, mine.ID, "c-1")
	c.do("POST", path, map[string]any{"channel": "C1", "session_id": mine.ID}, 200, &got)
	if x := got.Connection; x == nil || x.Scope != "thread" || x.ThreadTS != "1793351453.000100" || *x.SessionID != mine.ID || len(got.Slack) != 2 {
		t.Fatalf("thread = %+v", got)
	}
	threadConn := got.Connection.ID
	// A session is one connection's.
	c.do("POST", path, map[string]any{"channel": "C2", "scope": "channel", "session_id": mine.ID}, 409, nil)

	// A poll: the links go to the workspace, the task shows when it went.
	if err := c.app.SyncSlack(ctx); err != nil {
		t.Fatal(err)
	}
	var page struct{ Task slackTaskResp }
	c.do("GET", "/api/tasks/"+itoa(task.ID), nil, 200, &page)
	if s := page.Task.Slack; len(s) != 2 || s[0].URL != "https://acme.slack.com/archives/C1" || s[1].URL != "https://acme.slack.com/archives/C1/p1793351453000100" ||
		s[0].LastSyncAt == nil || s[0].Error != "" {
		t.Fatalf("after a poll = %+v", page.Task.Slack)
	}
	c.app.Slack = fakeSlack{historyErr: errors.New("slack: conversations.history: ratelimited")}
	c.app.SyncSlack(ctx)
	var b struct{ Tasks []slackTaskResp }
	c.do("GET", "/api/board", nil, 200, &b)
	var onBoard []store.TaskSlack
	for _, x := range b.Tasks {
		if x.ID == task.ID {
			onBoard = x.Slack
		} else if len(x.Slack) != 0 {
			t.Fatalf("task %d has slack %+v", x.ID, x.Slack)
		}
	}
	if len(onBoard) != 2 || !strings.Contains(onBoard[1].Error, "ratelimited") {
		t.Fatalf("on the board = %+v", onBoard)
	}
	var list slackResp
	c.do("GET", path, nil, 200, &list)
	if len(list.Slack) != 2 || list.Slack[0].ID != channelConn || list.Connection != nil {
		t.Fatalf("list = %+v", list)
	}

	// Another computer's session can't be one.
	foreign(t, c, mine)
	c.do("POST", path, map[string]any{"channel": "C2", "scope": "channel", "session_id": mine.ID}, 409, &e)
	if !strings.Contains(e.Error, "office-mac") {
		t.Fatalf("foreign session: %q", e.Error)
	}

	c.do("DELETE", "/api/slack/"+itoa(channelConn), nil, 200, &got)
	if len(got.Slack) != 1 || got.Slack[0].ID != threadConn {
		t.Fatalf("disconnected = %+v", got.Slack)
	}
	c.do("DELETE", "/api/slack/"+itoa(channelConn), nil, 404, nil)
	if ss, _ := c.app.Store.Sessions(ctx, task.ID, ""); len(ss) != 2 {
		t.Fatalf("sessions = %d", len(ss))
	}
}

// The MCP tools connect, list and disconnect as the API does, errors as
// tool errors.
func TestSlackConnectMCP(t *testing.T) {
	c := newClient(t)
	ctx := context.Background()
	var task store.Task
	c.do("POST", "/api/tasks", map[string]any{"title": "t"}, 201, &task)

	if text, isErr := c.tool("connect_slack", map[string]any{"task_id": task.ID, "channel": "C1"}); !isErr || !strings.Contains(text, "Slack is off") {
		t.Fatalf("no token: %v %s", isErr, text)
	}
	c.app.Slack = fakeSlack{}
	if text, isErr := c.tool("connect_slack", map[string]any{"task_id": 999, "channel": "C1"}); !isErr {
		t.Fatalf("no task: %s", text)
	}
	if text, isErr := c.tool("connect_slack", map[string]any{"task_id": task.ID, "channel": "C9"}); !isErr || !strings.Contains(text, "invite it") {
		t.Fatalf("bot not in channel: %v %s", isErr, text)
	}
	text, isErr := c.tool("connect_slack", map[string]any{"task_id": task.ID, "thread": "https://acme.slack.com/archives/C1/p1793351400000100"})
	var got slackResp
	if isErr || json.Unmarshal([]byte(text), &got) != nil || got.Connection == nil || got.Connection.Scope != "thread" ||
		got.Connection.ThreadTS != "1793351400.000100" || got.Connection.ChannelName != "help" {
		t.Fatalf("connect a thread: %v %s", isErr, text)
	}
	c.app.Wait()
	sess, _ := c.app.Store.CreateSession(ctx, store.Session{TaskID: task.ID, Title: "member"})
	c.app.Store.SetClaudeSessionID(ctx, sess.ID, "c-1")
	text, isErr = c.tool("connect_slack", map[string]any{"task_id": task.ID, "channel": "C2", "scope": "channel", "session_id": sess.ID})
	if isErr || json.Unmarshal([]byte(text), &got) != nil || got.Connection == nil || *got.Connection.SessionID != sess.ID || len(got.Slack) != 2 {
		t.Fatalf("connect a channel: %v %s", isErr, text)
	}
	text, _ = c.tool("get_task", map[string]any{"task_id": task.ID})
	if !strings.Contains(text, `"channel_name":"ops"`) || !strings.Contains(text, `"scope":"thread"`) {
		t.Fatalf("get_task: %s", text)
	}
	text, isErr = c.tool("list_slack_connections", map[string]any{"task_id": task.ID})
	if isErr || json.Unmarshal([]byte(text), &got) != nil || len(got.Slack) != 2 {
		t.Fatalf("list: %v %s", isErr, text)
	}
	text, isErr = c.tool("disconnect_slack", map[string]any{"connection_id": got.Slack[0].ID})
	if isErr || json.Unmarshal([]byte(text), &got) != nil || len(got.Slack) != 1 || got.Slack[0].ChannelID != "C2" {
		t.Fatalf("disconnect: %v %s", isErr, text)
	}
	if _, isErr := c.tool("disconnect_slack", map[string]any{"connection_id": 999}); !isErr {
		t.Fatal("disconnect of no connection")
	}
}
