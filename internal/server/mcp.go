package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// MCP (Model Context Protocol) over the Streamable HTTP transport: clients POST
// JSON-RPC messages to /mcp and get plain JSON back (no SSE streams, no sessions).
// Every tool is a call into the JSON API below, so it gets the same validation
// and behaviour (workflows, statuses, etc.) as the web UI.

const mcpLatestVersion = "2025-06-18"

var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"` // absent: a notification
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// mcpTool describes a tool and maps its arguments to an API request.
type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	call        func(a mcpArgs) (method, path string, body any, err error)
	// post shapes the API response for the agent; nil passes it through.
	post func(raw []byte) ([]byte, error)
}

type mcpArgs map[string]json.RawMessage

func (a mcpArgs) id(key string) (int64, error) {
	var id int64
	if err := json.Unmarshal(a[key], &id); err != nil || id <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return id, nil
}

// without returns the arguments minus the given keys, as an API body.
func (a mcpArgs) without(keys ...string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range a {
		out[k] = v
	}
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

// query builds a query string from the given integer/string arguments that are present.
func (a mcpArgs) query(keys ...string) (string, error) {
	q := url.Values{}
	for _, k := range keys {
		if a[k] == nil {
			continue
		}
		var v any
		if err := json.Unmarshal(a[k], &v); err != nil {
			return "", fmt.Errorf("invalid %s", k)
		}
		switch v := v.(type) {
		case float64:
			q.Set(k, strconv.FormatInt(int64(v), 10))
		case string:
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return "", nil
	}
	return "?" + q.Encode(), nil
}

func schema(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

const sessionPromptFields = "{{.Project.Name}}, {{.Project.ID}}, {{.Task.ID}}, {{.Task.Title}}, {{.Session.ID}}, {{.Session.Workdir}}"

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

var (
	pTaskID    = prop("integer", "Task id")
	pProjectID = prop("integer", "Project id (see get_board); every project has its own tasks")
	pFields    = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Custom fields by key, e.g. {\"pull_request\": \"https://…\"}; see get_board for the keys. An empty value removes a field. Empty productive, pull_request and slack fields fill themselves from such a link in the description, and pull_request from a PR an agent opens (gh pr create)."}
	pDueAt     = prop("string", "Due time, RFC 3339 (e.g. 2026-10-21T09:00:00+02:00); a notification fires when it's reached")
	pKind      = prop("string", "Task kind: one of kinds in get_board or list_kinds (default task)")
	pWorkdir   = prop("string", "Absolute working directory for agent sessions on this computer; a channel's is its threads' too, unless they have their own")
	pReportTo  = prop("integer", "Session id told how each of this session's turns ends: its final reply, its error, the question it asked on its task's thread, "+
		"or that it was cancelled, as that session's next message (queued while it works). Use it to hear back from sessions you start")
	pWorkspace      = prop("string", "The workspace the project belongs to, by name (e.g. Work, Private): Channels shows one workspace's channels at a time; left out keeps it (Work for a new project)")
	pProjectWorkdir = prop("string", "Default working directory on this computer for agent sessions on the project's tasks; empty means the app default")
	pSkillBody      = prop("string", "Instructions for the agent (Markdown), e.g. how a summary should look and where to write it. "+
		"A prompt template: {{.Task.Title}}, {{.Task.ID}}, {{.Fields.pull_request}}, {{.Context}}")
	pSessionPrompt  = prop("string", "Go template, e.g. Project {{.Project.Name}}; fields: "+sessionPromptFields)
	pAllProjects    = prop("boolean", "Applies to every project (default true); false: only to project_ids")
	pPromptProjects = map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Projects it applies to when all_projects is false"}
	pSkillModel     = prop("string", "Model the skill's turn runs with, e.g. fable; empty keeps the session's model")
	pMemories       = map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Ids of memories (see list_memories) linked to the task: " +
		"its agents read them with the task context and update them after each turn. On create, left out links those of the tasks it builds on; [] links none. " +
		"Use search_memories to find the memories on the task's topic."}
	pMemoryID          = prop("integer", "Memory id (see list_memories)")
	pMemoryDescription = prop("string", "What the memory is about; it tells agents what belongs in it")
	pParentID          = prop("integer", "Channel id (see list_channels): the task becomes a thread of that open channel, started by a message there. A channel can't be a thread")
	pRootSession       = prop("integer", "Your session's id, when you make it a thread: the message starting the thread is yours")
	pChannelTask       = prop("integer", "Task id of a channel or a thread")
	pContextFrom       = map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Ids of earlier tasks this task builds on, e.g. the research it follows from. Summaries of their agent sessions (or the final replies, where a session has no up-to-date summary) go into the context of this task's agents (include_context and workflows using {{.Context}}). Empty: the task starts from scratch."}
)

func (s *Server) mcpTools() []mcpTool {
	byID := func(method, format, key string, body bool) func(mcpArgs) (string, string, any, error) {
		return func(a mcpArgs) (string, string, any, error) {
			id, err := a.id(key)
			if err != nil {
				return "", "", nil, err
			}
			var b any
			if body {
				b = a.without(key)
			}
			return method, fmt.Sprintf(format, id), b, nil
		}
	}
	fixed := func(method, path string, body bool) func(mcpArgs) (string, string, any, error) {
		return func(a mcpArgs) (string, string, any, error) {
			if body {
				return method, path, a, nil
			}
			return method, path, nil, nil
		}
	}
	// list is a GET whose arguments are query parameters.
	list := func(path string, keys ...string) func(mcpArgs) (string, string, any, error) {
		return func(a mcpArgs) (string, string, any, error) {
			q, err := a.query(keys...)
			return "GET", path + q, nil, err
		}
	}
	return []mcpTool{
		{
			Name: "get_board",
			Description: "The task list of one project (the first if project_id is left out): every project, the project's tasks that are not archived, in the order of statuses (the groups the list shows: needs_you, review, running, backlog in its manual order, done), " +
				"custom field definitions, the task kinds, how many agent sessions run per task, per task id agent_status: what its agents are up to (" + agentStatusDoc + "), and workflows: per task in a workflow its phase. " +
				taskStatusDoc + " Start here to find project and task ids.",
			InputSchema: schema(nil, map[string]any{"project_id": pProjectID}),
			call:        list("/api/board", "project_id"),
			post:        boardSummary,
		},
		{
			Name: "get_task",
			Description: "One task with its agent sessions (without transcripts; use get_session for those), the tasks it builds on (builds_on), the tasks that build on it (used_by), its memories, its PR reviews (reviews, newest first, with status; see get_review), " +
				"its activity thread (activity: short messages from its sessions, session_id, and the user, session_id null, oldest first; a question is open while answered_at is null), " +
				"agent_status (null if none; " + agentStatusDoc + ") " +
				"folder (where its agents start: dir, and from: task, channel, project or app) " +
				"and, in task, slack: its Slack connections here (see list_slack_connections), [] if none.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("GET", "/api/tasks/%d", "task_id", false),
			post:        taskWithoutTranscripts,
		},
		{
			Name: "create_task",
			Description: "Add a task to the end of a project's backlog (the first project if project_id is left out). With ready: true it is made ready at once: its kind's workflow starts; " +
				"ready_error in the result says why it could not, and the task stays in the backlog then. Make a task ready only when the user asked for the work to start; " +
				"a thread of a channel is never made ready by an agent (only the user starts a workflow in Channels).",
			InputSchema: schema([]string{"title"}, map[string]any{
				"title": prop("string", "Short title"), "description": prop("string", "Markdown description"), "project_id": pProjectID,
				"kind": pKind, "workdir": pWorkdir, "due_at": pDueAt, "fields": pFields, "context_from": pContextFrom,
				"memories":  pMemories,
				"watched":   prop("boolean", "Watch the task: the project picker counts watched tasks; once it is done it is no longer watched"),
				"ready":     prop("boolean", "Start the task's workflow at once (default false: it waits in the backlog)"),
				"parent_id": pParentID, "session_id": pRootSession,
				"reply_to": prop("integer", "Channels: the task_message id of the user's message at the top of the channel that this work is taken up from. The task becomes that message's thread, and no message is posted in the channel; "+
					"a thread the message already has becomes the task while it is only talk, and is refused once it has work of its own. Leave it out for work that doesn't answer a message: its thread gets a message of its own in the channel"),
			}),
			call: fixed("POST", "/api/tasks", true),
		},
		{
			Name:        "update_task",
			Description: "Change a task's title, description, kind, workdir, due time, custom fields, the tasks it builds on (context_from replaces the list), its memories (memories replaces the list), whether the user watches it, or project (it goes to the end of the backlog there). Only the given keys change; due_at null clears it. Its status changes through its workflow (start_workflow), not here.",
			InputSchema: schema([]string{"task_id"}, map[string]any{
				"task_id": pTaskID, "project_id": pProjectID, "title": prop("string", "New title"), "description": prop("string", "New description (replaces the old one)"),
				"kind": pKind, "workdir": pWorkdir, "due_at": map[string]any{"type": []string{"string", "null"}, "description": pDueAt["description"]}, "fields": pFields,
				"context_from": pContextFrom, "memories": pMemories,
				"watched":    prop("boolean", "Watch the task: the project picker counts watched tasks; moving it to Done stops watching"),
				"parent_id":  map[string]any{"type": []string{"integer", "null"}, "description": pParentID["description"].(string) + "; null takes it out of its channel, back to #inbox"},
				"session_id": pRootSession,
			}),
			call: byID("PATCH", "/api/tasks/%d", "task_id", true),
		},
		{
			Name:        "move_task",
			Description: "Move a task of the backlog to a position in it (0 = top): only the backlog has a manual order; a task elsewhere is refused.",
			InputSchema: schema([]string{"task_id"}, map[string]any{
				"task_id": pTaskID, "index": prop("integer", "Position in the project's backlog, 0 = top (default)"),
			}),
			call: byID("POST", "/api/tasks/%d/move", "task_id", true),
		},
		{
			Name:        "delete_task",
			Description: "Delete a task for good, with its sessions; running agents are stopped. Prefer archive_task unless asked to delete.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("DELETE", "/api/tasks/%d", "task_id", false),
		},
		{
			Name:        "archive_task",
			Description: "Take a task off the board into the Archive; it can be restored.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("POST", "/api/tasks/%d/archive", "task_id", false),
		},
		{
			Name:        "unarchive_task",
			Description: "Restore an archived task to the board.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("POST", "/api/tasks/%d/unarchive", "task_id", false),
		},
		{
			Name:        "search_tasks",
			Description: "Find tasks of every project, archived ones included, whose title or description holds each word of query, or whose id it is (\"12\" or \"#12\"). Tasks on a board first, then the most recently updated. An empty query lists the most recently updated tasks.",
			InputSchema: schema(nil, map[string]any{"q": prop("string", "Words to look for, or a task id"), "limit": prop("integer", "At most this many tasks (default 20, max 100)")}),
			call:        list("/api/tasks", "q", "limit"),
		},
		{
			Name: "search",
			Description: "Search everything as in Slack: tasks (title, description), channels, activity messages (private channels, and company Slack messages that reached a task), session summaries and memories. " +
				"q is words (each matches a word starting with it; accents ignored: cokolada finds čokolada) and filters, all of which must hold: \"exact phrase\", -word, " +
				"in:#channel (or in:#inbox), from:me / from:agent / from:@Name (a Slack author), before:/after:/on: YYYY-MM-DD (or today, yesterday), during: a month (december, prosinac), YYYY-MM or YYYY, " +
				"is:thread, is:open / is:done, has:pr, #123 (only in task 123). " +
				"Returns {query, messages, tasks, channels, summaries, memories}, each hit {type, id, task_id, title, kind, status, channel_id, channel (its name or inbox), thread_id, author, session_id, snippet, marks, created_at}, " +
				"best first, or latest first with sort recent or when q has filters only.",
			InputSchema: schema([]string{"q"}, map[string]any{
				"q":     prop("string", "Words, phrases and filters"),
				"limit": prop("integer", "At most this many hits a group (default 50, max 200)"),
				"sort":  prop("string", "relevance (default) or recent"),
			}),
			call: list("/api/search", "q", "limit", "sort"),
		},
		{
			Name:        "list_watched_tasks",
			Description: "Watched tasks that are not archived, of every project: by project, then by status (needs_you, review, running, backlog, done), each with its status and its agent_status if it has one. A task that becomes done is no longer watched.",
			InputSchema: schema(nil, map[string]any{}),
			call:        list("/api/watched"),
		},
		{
			Name:        "list_archived_tasks",
			Description: "Archived tasks of one project, or of all projects if project_id is left out.",
			InputSchema: schema(nil, map[string]any{"project_id": pProjectID}),
			call:        list("/api/archive", "project_id"),
		},
		{
			Name: "list_channels",
			Description: "The channels (tasks of kind channel; name = title, topic = description), by name: the open ones, all of them with all: true. " +
				"Each with notify (default, all, mentions or muted) and its own new top-level messages: unread (they show) and hard (they notify: questions, @jean, every message with notify all); " +
				"replies in threads count in their threads (list_threads). inbox has the counts of #inbox: tasks with no channel that are not channels, each a thread.",
			InputSchema: schema(nil, map[string]any{"all": prop("boolean", "Include done and archived channels")}),
			call: func(a mcpArgs) (string, string, any, error) {
				var all bool
				json.Unmarshal(a["all"], &all)
				if all {
					return "GET", "/api/channels?all=1", nil, nil
				}
				return "GET", "/api/channels", nil, nil
			},
		},
		{
			Name: "archive_channel",
			Description: "Archive a channel, as in Slack, when its work is done: it leaves the channel list (list_channels with all: true still has it) and its threads leave the board with it. " +
				"It keeps every message and thread, is read-only until unarchived (posting is refused) and wakes no agent; its Slack connections end.",
			InputSchema: schema([]string{"channel_id"}, map[string]any{"channel_id": prop("integer", "The channel's task id")}),
			call:        byID("POST", "/api/channels/%d/archive", "channel_id", false),
		},
		{
			Name:        "unarchive_channel",
			Description: "Reopen an archived channel, with the threads archived with it. Refused (409) while another open channel has its name.",
			InputSchema: schema([]string{"channel_id"}, map[string]any{"channel_id": prop("integer", "The channel's task id")}),
			call:        byID("POST", "/api/channels/%d/unarchive", "channel_id", false),
		},
		{
			Name: "create_channel",
			Description: "Create a channel: a task of kind channel named name (made lowercase, spaces and _ become -: \"Budget Forecast\" is budget-forecast; letters a-z, digits and dashes, at most 80), " +
				"unique among open channels. Its project is project_id, else project 1.",
			InputSchema: schema([]string{"name"}, map[string]any{"name": prop("string", "Channel name"), "topic": prop("string", "What the channel is about"), "project_id": pProjectID}),
			call:        fixed("POST", "/api/channels", true),
		},
		{
			Name: "get_channel_messages",
			Description: "A channel's messages, oldest first: the latest limit (default 100) before message before. A message starting a thread has thread: {task_id, title, kind, status, reply_count, last_reply_at, unread, hard}. " +
				"channel \"inbox\" lists #inbox: each task with no channel as the message starting its thread. last_read_id: the latest message the user has read.",
			InputSchema: schema([]string{"channel"}, map[string]any{
				"channel": map[string]any{"type": []string{"integer", "string"}, "description": "Channel id, or \"inbox\""},
				"before":  prop("integer", "Only messages before this message id"), "limit": prop("integer", "At most this many (default 100, max 500)"),
			}),
			call: func(a mcpArgs) (string, string, any, error) {
				var ch any
				if err := json.Unmarshal(a["channel"], &ch); err != nil {
					return "", "", nil, fmt.Errorf("channel must be a channel id or \"inbox\"")
				}
				path := ""
				switch v := ch.(type) {
				case float64:
					path = fmt.Sprintf("/api/channels/%d/messages", int64(v))
				case string:
					path = "/api/channels/" + url.PathEscape(v) + "/messages"
				default:
					return "", "", nil, fmt.Errorf("channel must be a channel id or \"inbox\"")
				}
				q, err := a.query("before", "limit")
				return "GET", path + q, nil, err
			},
		},
		{
			Name: "get_thread",
			Description: "A task as a thread: task {id, title, kind, status, parent_id}, root (the message starting it in its channel; null in #inbox), replies (its activity thread, oldest first), " +
				"notify, followed and last_read_id (the latest reply the user has read).",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("GET", "/api/threads/%d", "task_id", false),
		},
		{
			Name: "list_threads",
			Description: "The Threads view: threads the user follows (they wrote in them, or chose Follow) with new replies or an open question, the latest first, each with its channel, " +
				"unread and hard (replies that notify: in a followed thread every reply, unless the thread or its channel is muted; questions always).",
			InputSchema: schema(nil, map[string]any{}),
			call:        list("/api/threads"),
		},
		{
			Name:        "mark_read",
			Description: "Mark read for the user: one channel or thread (task_id, up to last_read_id, else its latest message), every task of #inbox (channel: \"inbox\"), or everything (all: true).",
			InputSchema: schema(nil, map[string]any{
				"task_id": pChannelTask, "last_read_id": prop("integer", "Read up to this message id (never goes back)"),
				"channel": prop("string", "\"inbox\" for every task of #inbox"), "all": prop("boolean", "Every channel, thread and #inbox"),
			}),
			call: func(a mcpArgs) (string, string, any, error) {
				var all bool
				var ch string
				json.Unmarshal(a["all"], &all)
				json.Unmarshal(a["channel"], &ch)
				switch {
				case all:
					return "POST", "/api/channels/read-all", nil, nil
				case ch == "inbox":
					return "POST", "/api/channels/inbox/read", nil, nil
				case ch != "":
					return "", "", nil, fmt.Errorf("channel can only be \"inbox\"; give a channel's task_id")
				}
				return byID("POST", "/api/tasks/%d/read", "task_id", true)(a)
			},
		},
		{
			Name: "set_notify",
			Description: "How a channel or thread notifies the user: default (new messages show; questions, @jean and replies in followed threads notify), all (every message notifies), " +
				"mentions (only questions, @jean and followed replies, which notify) or muted (a channel: only questions and @jean; a thread: only questions).",
			InputSchema: schema([]string{"task_id", "notify"}, map[string]any{
				"task_id": pChannelTask, "notify": map[string]any{"type": "string", "enum": []string{"default", "all", "mentions", "muted"}, "description": "The level"},
			}),
			call: byID("PUT", "/api/tasks/%d/notify", "task_id", true),
		},
		{
			Name:        "follow_thread",
			Description: "Follow (or unfollow) a thread for the user: every reply in a followed thread notifies them. Writing in a thread follows it.",
			InputSchema: schema([]string{"task_id", "followed"}, map[string]any{"task_id": pTaskID, "followed": prop("boolean", "Follow (true) or unfollow (false)")}),
			call:        byID("PUT", "/api/tasks/%d/follow", "task_id", true),
		},
		{
			Name: "move_to_channel",
			Description: "Move a task to a channel: it becomes a thread of channel_id, or of a new channel made by this move (new_channel; in the task's project unless it names one); " +
				"channel_id null puts it back in #inbox. The message starting the thread moves with it.",
			InputSchema: schema([]string{"task_id"}, map[string]any{
				"task_id":    pTaskID,
				"channel_id": map[string]any{"type": []string{"integer", "null"}, "description": "An open channel's id; null: back to #inbox"},
				"new_channel": map[string]any{"type": "object", "description": "A channel to create: {name, topic, project_id}", "properties": map[string]any{
					"name": prop("string", "Channel name"), "topic": prop("string", "Topic"), "project_id": pProjectID}},
				"session_id": pRootSession,
			}),
			call: byID("POST", "/api/tasks/%d/channel", "task_id", true),
		},
		{
			Name: "list_agents",
			Description: "The agents channels can have as members (see invite_member), @lead (the router, in every channel) first: handle, name, role, instructions (how they work and when they step in), " +
				"model, skills (skill ids they run), can_start_work (may start threads and workflows on its own; else it proposes them), paused, max_rounds (soft limit of rounds a reviewer-fixer pair; 0: the default, 3), " +
				"daily_turns (0: the default), and how many channels, sessions and how much cost they have.",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/agents", false),
		},
		{
			Name: "create_agent",
			Description: "Make an agent at once. In a channel, when the user describes an agent they want, use propose_agent instead: the user confirms a card. " +
				"It is saved as a file in agents_dir, with its history in git.",
			InputSchema: schema([]string{"handle"}, agentProps(map[string]any{"session_id": pRootSession})),
			call:        fixed("POST", "/api/agents", true),
		},
		{
			Name:        "update_agent",
			Description: "Change an agent at once: only the fields given change, in its file (git keeps the history). In a channel, a change the user asks for in conversation goes through propose_agent instead.",
			InputSchema: schema([]string{"agent_id"}, agentProps(map[string]any{"agent_id": prop("integer", "Agent id (see list_agents)"), "session_id": pRootSession})),
			call:        byID("PATCH", "/api/agents/%d", "agent_id", true),
		},
		{
			Name: "propose_agent",
			Description: "Propose a new agent (no agent_id) or a change to one (agent_id; agent has only the fields that change, instructions in full) as a card in a task's thread: " +
				"it posts body (or a default line) with the card, and the user creates, edits or dismisses it; you hear their decision as your next message. Nothing changes until they confirm.",
			InputSchema: schema([]string{"task_id", "session_id", "agent"}, map[string]any{
				"task_id": pTaskID, "session_id": prop("integer", "Your session's id"),
				"agent_id": prop("integer", "The agent to change (list_agents); left out: a new agent"),
				"agent":    map[string]any{"type": "object", "description": "The agent's fields", "properties": agentProps(map[string]any{})},
				"reason":   prop("string", "Why, in a line (e.g. what the user asked)"),
				"body":     prop("string", "The message the card goes with"),
			}),
			call: byID("POST", "/api/tasks/%d/proposals", "task_id", true),
		},
		{
			Name:        "list_teams",
			Description: "The teams: named groups of agents (agents: their ids, in the playbook's order) with a playbook, invited at once with invite_member.",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/teams", false),
		},
		{
			Name: "create_team",
			Description: "Make a team: handle, name, playbook (Markdown: who does what, in roughly which order) and agents (agent ids). " +
				"With template: true and the handle @coding or @review, it is made from the built-in template, with the agents it needs (made from the user's skills of those names when missing).",
			InputSchema: schema([]string{"handle"}, teamProps(map[string]any{"template": prop("boolean", "Make the built-in team of this handle (@coding, @review)")})),
			call:        fixed("POST", "/api/teams", true),
		},
		{
			Name:        "update_team",
			Description: "Replace a team's handle, name, playbook, max_rounds and agents.",
			InputSchema: schema([]string{"team_id", "handle"}, teamProps(map[string]any{"team_id": prop("integer", "Team id (list_teams)")})),
			call:        byID("PUT", "/api/teams/%d", "team_id", true),
		},
		{
			Name:        "list_members",
			Description: "The members of a channel or a thread: first the user, Jean ({handle: \"@jean\", user: true}; write @jean to reach him, he can't be invited or removed), then the agents, with the team each came with; @lead is in every channel and not listed.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pChannelTask}),
			call:        byID("GET", "/api/tasks/%d/members", "task_id", false),
		},
		{
			Name: "list_wakes",
			Description: "Why members of a channel or thread stepped in or stayed quiet, newest first (100): reason (attention: its attention call decided; mention; followed: Jean answered it, or wrote in a thread where it is the only member; capped: past a daily cap), " +
				"engage, why, its share of the attention call's cost_usd, the session that worked, upto_message_id. A channel's include its threads'.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pChannelTask, "agent_id": prop("integer", "Only this agent's")}),
			call: func(a mcpArgs) (string, string, any, error) {
				id, err := a.id("task_id")
				if err != nil {
					return "", "", nil, err
				}
				q, err := a.query("agent_id")
				return "GET", fmt.Sprintf("/api/tasks/%d/wakes%s", id, q), nil, err
			},
		},
		{
			Name: "get_limits",
			Description: "A channel's or thread's soft limits: own (its own numbers: max_rounds, cost_limit, held), max_rounds and cost_limit in force (thread, else channel, else the reviewer's or its team's, else 3 rounds and $20), " +
				"cost so far, a thread's reviewer-fixer pairs (rounds, limit, backstop, paused, asked: waiting for @lead) and the decisions taken at limits (a channel's include its threads').",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pChannelTask}),
			call: func(a mcpArgs) (string, string, any, error) {
				id, err := a.id("task_id")
				return "GET", fmt.Sprintf("/api/tasks/%d/limits", id), nil, err
			},
		},
		{
			Name:        "set_limits",
			Description: "Set a channel's or thread's own numbers (0: inherit) or hold a thread / let it go (held false). Only the fields given change.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pChannelTask, "max_rounds": prop("integer", "Rounds a reviewer-fixer pair may go before @lead decides"),
				"cost_limit": prop("number", "Dollars a thread may cost before it is held"), "held": prop("boolean", "Hold the thread (agents' messages wake nobody), or let it go")}),
			call: func(a mcpArgs) (string, string, any, error) {
				id, err := a.id("task_id")
				return "PUT", fmt.Sprintf("/api/tasks/%d/limits", id), a.without("task_id"), err
			},
		},
		{
			Name: "decide_limit",
			Description: "@lead's decision when a reviewer-fixer pair of a thread reached its soft limit: progress (it converges; more_rounds, default the limit), loop (going in circles: the pair is paused and Jean asked) " +
				"or out_of_scope (the rest is other work: follow_up is the title of a new thread in the channel, building on this one). Logged; the thread is told.",
			InputSchema: schema([]string{"thread_id", "reviewer", "fixer", "decision", "reason"}, map[string]any{"thread_id": prop("integer", "The thread's task id"),
				"reviewer": prop("string", "The reviewer's handle"), "fixer": prop("string", "The fixer's handle"),
				"decision": map[string]any{"type": "string", "enum": []string{"progress", "loop", "out_of_scope"}}, "more_rounds": prop("integer", "progress: rounds more"),
				"reason": prop("string", "Why, in a sentence"), "follow_up": prop("string", "out_of_scope: the new thread's title"), "session_id": prop("integer", "Your session's id")}),
			call: func(a mcpArgs) (string, string, any, error) {
				id, err := a.id("thread_id")
				return "POST", fmt.Sprintf("/api/tasks/%d/limit-decisions", id), a.without("thread_id"), err
			},
		},
		{
			Name: "override_decision",
			Description: "Jean's override of a decision at a limit (get_limits lists them): progress (more_rounds; on a hold, lets the thread go), loop (pause the pair) or out_of_scope (follow_up). " +
				"@lead is asked to propose an edit of its instructions.",
			InputSchema: schema([]string{"decision_id", "decision"}, map[string]any{"decision_id": prop("integer", "The decision's id"),
				"decision": map[string]any{"type": "string", "enum": []string{"progress", "loop", "out_of_scope"}}, "more_rounds": prop("integer", "progress: rounds more"),
				"reason": prop("string", "Why"), "follow_up": prop("string", "out_of_scope: the new thread's title")}),
			call: func(a mcpArgs) (string, string, any, error) {
				id, err := a.id("decision_id")
				return "POST", fmt.Sprintf("/api/lead-decisions/%d/override", id), a.without("decision_id"), err
			},
		},
		{
			Name: "invite_member",
			Description: "Add an agent or a team to a channel or a thread, as the user's /invite does: a team adds each of its agents on its own (again: only the missing ones). " +
				"A line in the channel says who joined.",
			InputSchema: schema([]string{"task_id", "handle"}, map[string]any{"task_id": pChannelTask, "handle": prop("string", "@handle of an agent or a team"), "session_id": pRootSession}),
			call:        byID("POST", "/api/tasks/%d/members", "task_id", true),
		},
		{
			Name:        "kick_member",
			Description: "Remove an agent, or all the agents a team brought, from a channel or a thread, as the user's /kick does. A line in the channel says who left.",
			InputSchema: schema([]string{"task_id", "handle"}, map[string]any{"task_id": pChannelTask, "handle": prop("string", "@handle of an agent or a team"), "session_id": pRootSession}),
			call: func(a mcpArgs) (string, string, any, error) {
				id, err := a.id("task_id")
				if err != nil {
					return "", "", nil, err
				}
				var h string
				if err := json.Unmarshal(a["handle"], &h); err != nil || h == "" {
					return "", "", nil, fmt.Errorf("handle is required")
				}
				return "DELETE", fmt.Sprintf("/api/tasks/%d/members/%s", id, url.PathEscape(h)), a.without("task_id", "handle"), nil
			},
		},
		{
			Name:        "create_project",
			Description: "Add a project: a separate list of tasks.",
			InputSchema: schema([]string{"name"}, map[string]any{"name": prop("string", "Project name"), "color": prop("string", "CSS colour, e.g. #3b82f6"),
				"workdir": pProjectWorkdir, "workspace": pWorkspace}),
			call: fixed("POST", "/api/projects", true),
		},
		{
			Name:        "update_project",
			Description: "Rename or recolour a project, or change its default workdir or its workspace (left out keeps them).",
			InputSchema: schema([]string{"project_id", "name"}, map[string]any{"project_id": pProjectID, "name": prop("string", "Project name"), "color": prop("string", "CSS colour"),
				"workdir": pProjectWorkdir, "workspace": pWorkspace}),
			call: byID("PATCH", "/api/projects/%d", "project_id", true),
		},
		{
			Name:        "delete_project",
			Description: "Delete a project; it must have no tasks.",
			InputSchema: schema([]string{"project_id"}, map[string]any{"project_id": pProjectID}),
			call:        byID("DELETE", "/api/projects/%d", "project_id", false),
		},
		{
			Name: "sync_status",
			Description: "How this computer takes part in syncing the assistant's database between computers: role is off (not synced), hub (the shared database the others sync with; it runs no bots or reminders) " +
				"or client (syncs with the hub). A client also gives server, online (the hub answered the latest request), pending (changed rows not pushed yet), synced_at (last exchange) and error (why the latest request failed).",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/sync/status", false),
		},
		{
			Name: "start_session",
			Description: "Start an agent session (Claude Code or Gemini CLI) on a task, running prompt in the task's working directory. " +
				"With skill_id the session's first turn applies that skill to the task instead (see list_skills), given the task's context; " +
				"prompt, optional then, goes with it as more context. That turn ends like any other: the skill's artifact is kept. " +
				"A session started this way is not the task's workflow: a task in the backlog stays there (it shows as running meanwhile); one for review or done is running while the turn runs, then for review again.",
			InputSchema: schema([]string{"task_id"}, map[string]any{
				"task_id": pTaskID, "prompt": prop("string", "What the agent should do; required unless skill_id is given"), "title": prop("string", "Session title (default: the prompt's first line, or the skill's name)"),
				"skill_id":        prop("integer", "Start the session by applying this skill to the task"),
				"include_context": prop("boolean", "Prepend the task's title, description and fields, its memories, and the results of the tasks it builds on, to the prompt (a skill gets them anyway)"),
				"mode":            prop("string", "Permission mode, e.g. bypassPermissions or plan (default: the app's)"),
				"agent":           prop("string", "CLI the session runs on: claude or gemini (default: the app's)"),
				"model":           prop("string", "Model, e.g. opus for claude or flash for gemini (default: the CLI's)"),
				"workdir":         pWorkdir,
				"report_to":       pReportTo,
			}),
			call: byID("POST", "/api/tasks/%d/sessions", "task_id", true),
		},
		{
			Name: "list_skills",
			Description: "The user's skills: instructions an agent applies, as a step of a workflow (see list_workflows) or by hand (run_skill, start_session with skill_id). " +
				"A skill with artifact on keeps the agent's reply on the task (see get_task).",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/skills", false),
		},
		{
			Name:        "create_skill",
			Description: "Add a skill.",
			InputSchema: schema([]string{"name", "body"}, map[string]any{
				"name": prop("string", "Unique name"), "description": prop("string", "What it is for"), "body": pSkillBody,
				"artifact": prop("boolean", "Keep the agent's reply as an artifact on the task"),
				"model":    pSkillModel,
			}),
			call: fixed("POST", "/api/skills", true),
		},
		{
			Name:        "update_skill",
			Description: "Change a skill; only the given keys change.",
			InputSchema: schema([]string{"skill_id"}, map[string]any{
				"skill_id": prop("integer", "Skill id"), "name": prop("string", "Unique name"), "description": prop("string", "What it is for"),
				"body": pSkillBody, "artifact": prop("boolean", "Keep the agent's reply as an artifact on the task"), "model": pSkillModel,
			}),
			call: byID("PATCH", "/api/skills/%d", "skill_id", true),
		},
		{
			Name: "list_kinds",
			Description: "The task kinds, in order: each with built_in (task and reminder can't be deleted) and how many tasks (archived ones included) " +
				"have it (rules and automations: switched-off ones from before workflows). Each kind has a workflow (see list_workflows).",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/kinds", false),
		},
		{
			Name:        "add_kind",
			Description: "Add a task kind at the end of the list. Returns the list.",
			InputSchema: schema([]string{"name"}, map[string]any{"name": prop("string", "Lowercase letters, digits, _ or -, starting with a letter; at most 31")}),
			call:        fixed("POST", "/api/kinds", true),
		},
		{
			Name: "delete_kind",
			Description: "Delete a task kind; its tasks become kind task, its workflow goes. Refused for task and reminder, and while switched-off rules or automations from before workflows have it. " +
				"Returns the list.",
			InputSchema: schema([]string{"name"}, map[string]any{"name": prop("string", "The kind")}),
			call: func(a mcpArgs) (string, string, any, error) {
				var name string
				if err := json.Unmarshal(a["name"], &name); err != nil || name == "" {
					return "", "", nil, fmt.Errorf("name must be a non-empty string")
				}
				return "DELETE", "/api/kinds/" + url.PathEscape(name), nil, nil
			},
		},
		{
			Name: "list_session_prompts",
			Description: "The session prompts: templates added, in this order, to the system prompt of every agent turn in a session of their projects " +
				"(all_projects, or the projects in project_ids). Template fields: " + sessionPromptFields + ".",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/session-prompts", false),
		},
		{
			Name:        "create_session_prompt",
			Description: "Add a session prompt (see list_session_prompts). It applies to every project unless all_projects is false.",
			InputSchema: schema([]string{"name", "prompt"}, map[string]any{
				"name": prop("string", "What it is for"), "prompt": pSessionPrompt,
				"all_projects": pAllProjects, "project_ids": pPromptProjects,
			}),
			call: fixed("POST", "/api/session-prompts", true),
		},
		{
			Name:        "update_session_prompt",
			Description: "Change a session prompt; only the given keys change (project_ids, if given, replaces the list).",
			InputSchema: schema([]string{"session_prompt_id"}, map[string]any{
				"session_prompt_id": prop("integer", "Session prompt id"), "name": prop("string", "What it is for"), "prompt": pSessionPrompt,
				"all_projects": pAllProjects, "project_ids": pPromptProjects,
			}),
			call: byID("PATCH", "/api/session-prompts/%d", "session_prompt_id", true),
		},
		{
			Name:        "delete_session_prompt",
			Description: "Delete a session prompt.",
			InputSchema: schema([]string{"session_prompt_id"}, map[string]any{"session_prompt_id": prop("integer", "Session prompt id")}),
			call:        byID("DELETE", "/api/session-prompts/%d", "session_prompt_id", false),
		},
		{
			Name:        "delete_skill",
			Description: "Delete a skill; artifacts it made stay.",
			InputSchema: schema([]string{"skill_id"}, map[string]any{"skill_id": prop("integer", "Skill id")}),
			call:        byID("DELETE", "/api/skills/%d", "skill_id", false),
		},
		{
			Name:        "run_skill",
			Description: "Apply a skill to an idle agent session now, as its next turn.",
			InputSchema: schema([]string{"session_id", "skill_id"}, map[string]any{"session_id": prop("integer", "Session id"), "skill_id": prop("integer", "Skill id")}),
			call:        byID("POST", "/api/sessions/%d/skill", "session_id", true),
		},
		{
			Name:        "list_sessions",
			Description: "Agent sessions, newest first, with status and latest message; needs_input, if set, says why the agent waits for the user. Summaries are left out (get_session has them); summary_at says a session has one and summary_stale that newer messages came after it.",
			InputSchema: schema(nil, map[string]any{
				"task_id": prop("integer", "Only this task's sessions"),
				"status":  map[string]any{"type": "string", "enum": []string{"running", "idle", "error", "cancelled", "interrupted"}},
				"q":       prop("string", "Only sessions whose task's title or description holds every word of this (case-insensitive)"),
			}),
			call: list("/api/sessions", "task_id", "status", "q"),
			post: sessionsWithoutSummaries,
		},
		{
			Name: "get_session",
			Description: "One agent session with its whole transcript and its summary (summary: empty if none; summary_stale: messages came after it; " +
				"summarizing: one is being written) and how full its context is (context_tokens of context_window; 0: not known yet). " +
				"Tasks that build on the session's task get the summary instead of the transcript. terminal: the shell command that opens its tmux session, if it runs in one (see open_terminal).",
			InputSchema: schema([]string{"session_id"}, map[string]any{"session_id": prop("integer", "Session id")}),
			call:        byID("GET", "/api/sessions/%d", "session_id", false),
		},
		{
			Name: "open_terminal",
			Description: "Open a session's tmux session in a terminal window on the user's machine, where its claude CLI runs interactively " +
				"(claude sessions on a task run in tmux; a stopped CLI is resumed first). The result's command (tmux attach -t …) opens it by hand; " +
				"opened says whether the terminal app opened it, error why not. A session not in tmux is a 400.",
			InputSchema: schema([]string{"session_id"}, map[string]any{"session_id": prop("integer", "Session id")}),
			call:        byID("POST", "/api/sessions/%d/terminal", "session_id", false),
		},
		{
			Name: "summarize_session",
			Description: "Write or rewrite a session's summary of what was done, found and decided, for the agents of tasks that build on its task. " +
				"It is written in the background by a fork of the session's agent (the session itself is not continued); see get_session for the result.",
			InputSchema: schema([]string{"session_id"}, map[string]any{"session_id": prop("integer", "Session id")}),
			call:        byID("POST", "/api/sessions/%d/summary", "session_id", false),
		},
		{
			Name: "list_memories",
			Description: "The user's memories: Markdown documents of lasting knowledge kept across tasks. Agents of the tasks linked to a memory read it, " +
				"and after each of their turns a fork of the agent rewrites it with what the session found out. A memory is a topic, not tied to a project. " +
				"The most recently used first (last_used: its latest revision or session of a linked task). Bodies are left out; get_memory has them.",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/memories", false),
		},
		{
			Name: "search_memories",
			Description: "Find the memories on a topic: those whose name, description or body has any of the query's words (inflected forms too), " +
				"best first (score), then the most recently used. Pass e.g. a task's title and description to find the memories its agents should read; " +
				"link them with update_task (memories).",
			InputSchema: schema([]string{"q"}, map[string]any{"q": prop("string", "Words to look for")}),
			call:        list("/api/memories", "q"),
		},
		{
			Name:        "get_memory",
			Description: "One memory with its body, its revisions (newest first, without bodies) and the tasks linked to it.",
			InputSchema: schema([]string{"memory_id"}, map[string]any{"memory_id": pMemoryID}),
			call:        byID("GET", "/api/memories/%d", "memory_id", false),
		},
		{
			Name:        "create_memory",
			Description: "Add a memory on a topic. Link it to tasks with task_id here, or with create_task or update_task (memories).",
			InputSchema: schema([]string{"name"}, map[string]any{
				"name": prop("string", "Unique name, e.g. the topic"), "description": pMemoryDescription,
				"body":    prop("string", "Initial Markdown body"),
				"task_id": prop("integer", "Link the new memory to this task"),
				"fill":    prop("boolean", "With task_id: write the memory from the task's agent sessions so far, in the background"),
			}),
			call: fixed("POST", "/api/memories", true),
		},
		{
			Name: "update_memory",
			Description: "Change a memory; only the given keys change. body replaces the whole document as a new revision: read it with get_memory first " +
				"and pass its revision as base_revision, so a change made meanwhile is not overwritten. To add a single fact, use remember.",
			InputSchema: schema([]string{"memory_id"}, map[string]any{
				"memory_id": pMemoryID, "name": prop("string", "Unique name"), "description": pMemoryDescription,
				"body": prop("string", "The whole new Markdown body"), "base_revision": prop("integer", "The revision body is based on (see get_memory)"),
			}),
			call: byID("PATCH", "/api/memories/%d", "memory_id", true),
		},
		{
			Name:        "remember",
			Description: "Add a note to the end of a memory, e.g. a fact or decision the user wants kept. The next update from an agent session works it into the document.",
			InputSchema: schema([]string{"memory_id", "text"}, map[string]any{"memory_id": pMemoryID, "text": prop("string", "What to remember, self-contained")}),
			call:        byID("POST", "/api/memories/%d/notes", "memory_id", true),
		},
		{
			Name:        "delete_memory",
			Description: "Delete a memory with its revisions; tasks linked to it lose it.",
			InputSchema: schema([]string{"memory_id"}, map[string]any{"memory_id": pMemoryID}),
			call:        byID("DELETE", "/api/memories/%d", "memory_id", false),
		},
		{
			Name: "update_memories_from_session",
			Description: "Update the memories of a session's task with what the session found out, now. It also happens by itself after each successful turn. " +
				"Runs in the background in a fork of the session's agent; get_memory shows the result.",
			InputSchema: schema([]string{"session_id"}, map[string]any{"session_id": prop("integer", "Session id")}),
			call:        byID("POST", "/api/sessions/%d/memory", "session_id", false),
		},
		{
			Name:        "dismiss_needs_input",
			Description: "Dismiss a session: clear its needs_input and mark how its last turn ended as seen, so its task's agent_status (finished, done, failed, cancelled) goes away; sending a message clears needs_input too.",
			InputSchema: schema([]string{"session_id"}, map[string]any{"session_id": prop("integer", "Session id")}),
			call:        byID("DELETE", "/api/sessions/%d/needs-input", "session_id", false),
		},
		{
			Name:        "send_message",
			Description: "Continue an agent session with a new message. While its agent works, the message is queued (the result says queued: true) and starts the next turn once the current one ends.",
			InputSchema: schema([]string{"session_id", "text"}, map[string]any{"session_id": prop("integer", "Session id"), "text": prop("string", "Message")}),
			call:        byID("POST", "/api/sessions/%d/messages", "session_id", true),
		},
		{
			Name: "post_task_message",
			Description: "Post a short message (1-3 sentences, like on Slack) on a task's activity thread, the user's overview of what its agent sessions do: " +
				"what you did, decided or handed over to another session. The details stay in your session, which the message links to. " +
				"Pass your own session_id (your system prompt names it). With question: true it asks the user for a decision: they get a notification, " +
				"your session shows it needs them, and their answer arrives as your next message, so end your turn after asking. " +
				"In channels and their threads there are no questions (except from a workflow's step or fixer): question is ignored and the message tags @jean instead (added if missing), so the user is notified but nothing waits on him. " +
				"On a channel your message answers the user's latest message there and goes into that message's thread (made if it has none; the result's task_id is the thread), unless top_level. " +
				"Not in Channels (a channel or its thread): there write @jean in the message instead, which notifies him; a question there is posted as such a message. " +
				"On a task connected to Slack the message is posted there too: a Slack connection's session's to its connection (a thread's in its thread; a channel's by default in the thread of the latest Slack message you were given, " +
				"else at the top of the channel), anyone else's only if the task has a single connection; reply_to (a Slack message's task_message id) or top_level choose otherwise. The result's slack says where it went, or its error; its note, if any, is for you to act on.",
			InputSchema: schema([]string{"task_id", "session_id", "body"}, map[string]any{
				"task_id": pTaskID, "session_id": prop("integer", "Your session's id"),
				"body":      prop("string", "The message, Markdown, 1-3 sentences (longer for an answer posted to Slack)"),
				"question":  prop("boolean", "Ask the user for a decision and wait for the answer"),
				"reply_to":  prop("integer", "Slack: post in the thread of this task message (the task_message id of a Slack message you were given)"),
				"top_level": prop("boolean", "Post at the top of the channel (and of its Slack channel), not in a thread; only when asked to (not for a thread's connection)"),
			}),
			call: func(a mcpArgs) (string, string, any, error) {
				if _, err := a.id("session_id"); err != nil {
					return "", "", nil, err
				}
				return byID("POST", "/api/tasks/%d/messages", "task_id", true)(a)
			},
		},
		{
			Name: "give_go",
			Description: "Channels: give the go for the work of a thread. Posts your one line there (what is being done and who does it, with the @handle of the member, which wakes it) and records the go: " +
				"until a thread has one, its members only read and discuss. @lead gives it once a request is finished and says enough; a member only for itself, when the user addressed it himself. " +
				"On a channel the line goes into the thread of the user's latest message, which gets the go. \"čekaj\" from the user takes it back.",
			InputSchema: schema([]string{"task_id", "session_id", "message"}, map[string]any{
				"task_id": prop("integer", "The thread's task id (or the channel's, see above)"), "session_id": prop("integer", "Your session's id"),
				"message": prop("string", "One line: what is being done and who does it"),
			}),
			call: byID("POST", "/api/tasks/%d/go", "task_id", true),
		},
		{
			Name: "wait_for_more",
			Description: "Channels: the user's message sounds unfinished, so wait. End your turn without posting after it: you are woken when he writes more, " +
				"or once he has been quiet for a few minutes, to judge again.",
			InputSchema: schema([]string{"task_id", "session_id"}, map[string]any{
				"task_id": prop("integer", "The channel or thread he wrote in"), "session_id": prop("integer", "Your session's id"),
			}),
			call: byID("POST", "/api/tasks/%d/wait", "task_id", true),
		},
		{
			Name: "set_reminder",
			Description: "Remind the user (Jean) of a message, as Slack's \"Remind me about this\": at remind_at he gets a notification linking to it, and Channels lists it under Reminders until he marks it done. " +
				"Only when he asks for a reminder; work out the time from what he wrote, in his time zone.",
			InputSchema: schema([]string{"message_id", "remind_at"}, map[string]any{
				"message_id": prop("integer", "The task message's id (a channel's or a thread's message)"),
				"remind_at":  prop("string", "When, RFC 3339 with the offset (e.g. 2026-12-22T09:00:00+01:00)"),
			}),
			call: byID("POST", "/api/task-messages/%d/reminders", "message_id", true),
		},
		{
			Name:        "list_reminders",
			Description: "The user's reminders about messages that are not done: those that fired (fired_at) first, then the pending ones by remind_at, each with its message and where it is.",
			InputSchema: schema(nil, map[string]any{}),
			call:        list("/api/reminders"),
		},
		{
			Name:        "cancel_reminder",
			Description: "Cancel one of the user's reminders about a message (see list_reminders), when he asks.",
			InputSchema: schema([]string{"reminder_id"}, map[string]any{"reminder_id": prop("integer", "The reminder's id")}),
			call:        byID("DELETE", "/api/reminders/%d", "reminder_id", false),
		},
		{
			Name: "edit_task_message",
			Description: "Change the text of a message on a task's activity thread that you posted (your session_id); the user edits theirs from the Channels app. " +
				"Slack messages and the message starting a thread can't be edited, and an edit does not reach Slack.",
			InputSchema: schema([]string{"message_id", "session_id", "body"}, map[string]any{
				"message_id": prop("integer", "The task message's id"), "session_id": prop("integer", "Your session's id"),
				"body": prop("string", "The new text, Markdown"),
			}),
			call: func(a mcpArgs) (string, string, any, error) {
				if _, err := a.id("session_id"); err != nil {
					return "", "", nil, err
				}
				return byID("PATCH", "/api/task-messages/%d", "message_id", true)(a)
			},
		},
		{
			Name: "reply_in_thread",
			Description: "Reply in thread to a message of a channel (its task_message id), as in Slack: a message without a thread gets one, a task of the channel " +
				"(kind task, the channel's project, building on the channel, titled by the message) with the message as its root and your reply as its first message; " +
				"a message with a thread gets the reply there. Not for a reply inside a thread (threads don't nest), a task's message in #inbox, nor a closed channel. " +
				"Nothing goes to Slack. The result is the thread's task_id and the message.",
			InputSchema: schema([]string{"task_message_id", "body", "session_id"}, map[string]any{
				"task_message_id": prop("integer", "The channel message's id"),
				"body":            prop("string", "The reply, Markdown"),
				"session_id":      prop("integer", "Your session's id"),
			}),
			call: func(a mcpArgs) (string, string, any, error) {
				if _, err := a.id("session_id"); err != nil {
					return "", "", nil, err
				}
				return byID("POST", "/api/task-messages/%d/thread", "task_message_id", true)(a)
			},
		},
		{
			Name: "connect_slack",
			Description: "Connect a task to Slack on this computer, as one of its connections, each with its own session (and tmux session). " +
				"scope thread (the default): one thread of the channel; its session gets every message of that thread and only those, and what it posts on the task's thread goes there. " +
				"Give the thread's link (Copy link on any of its messages), or none: the bot starts a new thread in the channel with text (default: the task's number and title). " +
				"scope channel: the whole channel; its session gets every message, top-level and in threads (but for threads connected on their own), like a member of the team, and decides itself whether and where to answer. " +
				"From then on the messages come to the task's activity thread too; earlier ones are not taken in (a thread's go to its session as context). The bot must be in the channel. " +
				"The session is session_id, one of the task's here not already connected, else a new one; either is told it is connected. " +
				"A channel has one connection to the whole of it and one to each thread at most, of any tasks. A task's connections end when it is done or archived. " +
				"The result is the connection (id, channel_id, channel_name, scope, thread_ts, session_id, url) and slack, all the task's.",
			InputSchema: schema([]string{"task_id"}, map[string]any{
				"task_id":    pTaskID,
				"channel":    prop("string", "The channel's id (C…) or link (https://….slack.com/archives/C…); may be left out with a thread's link"),
				"scope":      map[string]any{"type": "string", "enum": []string{"thread", "channel"}, "description": "thread (default) or channel"},
				"thread":     prop("string", "Scope thread: a link to a message of the thread (or its root's ts); none starts a new thread"),
				"text":       prop("string", "Scope thread without a thread: the new thread's first message"),
				"session_id": prop("integer", "The task's session to take the messages, on this computer; none: a new one is started"),
			}),
			call: byID("POST", "/api/tasks/%d/slack", "task_id", true),
		},
		{
			Name:        "disconnect_slack",
			Description: "End a Slack connection (its id from list_slack_connections or get_task's slack): it is no longer read nor posted to. Its session and the task's activity thread stay.",
			InputSchema: schema([]string{"connection_id"}, map[string]any{"connection_id": prop("integer", "The connection's id")}),
			call:        byID("DELETE", "/api/slack/%d", "connection_id", false),
		},
		{
			Name: "list_slack_connections",
			Description: "A task's Slack connections on this computer, oldest first: id, channel_id, channel_name, scope (thread or channel), thread_ts, " +
				"session_id (the session that takes their messages), url, last_sync_at and error (how the last poll or post went).",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("GET", "/api/tasks/%d/slack", "task_id", false),
		},
		{
			Name:        "delete_queued_message",
			Description: "Drop a message queued for an agent session's next turn before it is sent (ids are in the session's queued list).",
			InputSchema: schema([]string{"queued_message_id"}, map[string]any{"queued_message_id": prop("integer", "Queued message id")}),
			call:        byID("DELETE", "/api/queued-messages/%d", "queued_message_id", false),
		},
		{
			Name: "generate_review",
			Description: "Start a review of the pull request in the task's pull_request field: a new review (older ones stay) and a new \"PR review\" session on the task " +
				"that fetches the PR with gh, ranks its files, annotates their lines and saves that (save_review). Returns review_id and session_id. " +
				"The user reads it on the review page; questions on its lines (ask_review) go to that session.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("POST", "/api/tasks/%d/reviews", "task_id", false),
		},
		{
			Name: "save_review",
			Description: "Save what you made of a pull request on the review you were asked to make (replacing an earlier save): notes as the PR review notes object " +
				"(title, url, repo, head, summary, files [{path, rank or unimportant, why}], annotations {path: [{line, side new|old, kind class|method|line, text}]}, concepts {Name: Croatian explanation} for a PR with .plain specs) " +
				"and diff_path, the absolute path of the `gh pr diff` output on this computer (2 MB at most). Returns warnings: each path or annotated line " +
				"not in the diff; fix the notes and save again until there are none.",
			InputSchema: schema([]string{"review_id", "notes", "diff_path"}, map[string]any{
				"review_id": prop("integer", "Review id (from your prompt)"),
				"notes":     prop("object", "The notes object (not a JSON string)"),
				"diff_path": prop("string", "Absolute path of the PR's diff file"),
			}),
			call: byID("PUT", "/api/reviews/%d/notes", "review_id", true),
		},
		{
			Name: "get_review",
			Description: "A PR review: review (status generating, failed or ready; session_id answers its questions), summary, its files in reading order " +
				"(group ranked, unimportant, hidden or other; rank, why, annotations; no diff) and the questions asked on it with their answers.",
			InputSchema: schema([]string{"review_id"}, map[string]any{"review_id": prop("integer", "Review id (see get_task's reviews)")}),
			call:        byID("GET", "/api/reviews/%d", "review_id", false),
			post:        reviewWithoutDiff,
		},
		{
			Name: "ask_review",
			Description: "Ask the session of a ready review about a line of its diff (side new for a + or context line, old for a - line, with its line number) " +
				"or about a whole file (no side, line 0). The question goes to the session with the diff around the line; queued while it works. " +
				"The answer shows on the question in get_review (short_answer, full_answer) once its turn ends.",
			InputSchema: schema([]string{"review_id", "path", "question"}, map[string]any{
				"review_id": prop("integer", "Review id"),
				"path":      prop("string", "File path as in the diff"),
				"side":      prop("string", "new or old; empty for the whole file"),
				"line":      prop("integer", "Line number on that side; 0 for the whole file"),
				"question":  prop("string", "The question"),
			}),
			call: byID("POST", "/api/reviews/%d/questions", "review_id", true),
		},
		{
			Name: "submit_review",
			Description: "Post a review of a review's pull request on GitHub as the user gh is logged in as: approve, comment or request_changes, with body as its message " +
				"(required but for approve). It is public and cannot be taken back: only when the user asked for exactly this verdict and message.",
			InputSchema: schema([]string{"review_id", "event"}, map[string]any{
				"review_id": prop("integer", "Review id"),
				"event":     prop("string", "approve, comment or request_changes"),
				"body":      prop("string", "The review's message (Markdown)"),
			}),
			call: byID("POST", "/api/reviews/%d/submit", "review_id", true),
		},
		{
			Name: "list_workflows",
			Description: "The workflows, at most one per task kind: phases in order, each with steps that run side by side " +
				"(type skill with skill_id, command with a shell command template and fail_codes, the exit codes that fail it (others need the user; empty: any non-zero), gate for the user's approval, " +
				"or conversation: a session the user talks with turn by turn, with an optional skill_id, which passes when the user finishes it; fixer_skill_id fixes a failed step, " +
				"up to max_rounds per phase). Every kind is listed: one without its own has the built-in Conversation (builtin: true). start_lane_id and done_lane_id are no longer used.",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/workflows", false),
		},
		{
			Name: "get_workflow",
			Description: "A task's workflow: run, its latest run (status running, needs_you with reason, done, stopped or rejected; phase, round, " +
				"its copy of the workflow and per step status, session_id, session_duration_ms (how long its session worked, finished turns summed; 0 without one), fixer_session_id, summary, findings, a command's output and exit_code), " +
				"null if it never ran one; workflow, the name of the one start_workflow starts (the kind's, else the built-in Conversation).",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("GET", "/api/tasks/%d/workflow", "task_id", false),
		},
		{
			Name: "start_workflow",
			Description: "Make the task ready: the workflow of its kind (the built-in Conversation if it has none) starts on it, the task is running and the first phase's steps start; " +
				"prompt, if given, is the first message of its conversation. While it runs, the workflow alone sets the task's status: needs_you when it waits for the user, review once it is done. " +
				"Only when the user asked for it. Not on a channel or one of its threads: only the user starts a workflow in Channels (an agent's call is refused).",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID, "prompt": prop("string", "The first message of the workflow's conversation (default: the task with its context)")}),
			call:        byID("POST", "/api/tasks/%d/ready", "task_id", true),
		},
		{
			Name:        "stop_workflow",
			Description: "Stop the task's workflow: its running step and fixer sessions are cancelled and its commands killed, and the task is back in the backlog. Only when the user asked for it.",
			InputSchema: schema([]string{"task_id"}, map[string]any{"task_id": pTaskID}),
			call:        byID("POST", "/api/tasks/%d/workflow/stop", "task_id", false),
		},
		{
			Name: "report_step",
			Description: "Report the outcome of the workflow step your session runs: verdict pass, fail or needs_you, a short summary and, on fail, " +
				"findings: what is wrong, for the session that fixes it. It counts when your turn ends; the latest report of a turn wins. " +
				"Only a session that runs a step can report.",
			InputSchema: schema([]string{"session_id", "verdict", "summary"}, map[string]any{
				"session_id": prop("integer", "Your session's id"),
				"verdict":    prop("string", "pass, fail or needs_you"),
				"summary":    prop("string", "Why, in a sentence or two"),
				"findings":   prop("string", "On fail: what is wrong and where, for the fixer"),
			}),
			call: byID("POST", "/api/sessions/%d/report-step", "session_id", true),
		},
		{
			Name: "list_bots",
			Description: "The user's bots: each runs its prompt (or skill) on a cron in a session without a task and reports findings; the app turns each finding " +
				"with a key the bot never reported into a task of its kind in its project (ready at once if ready is set, else in the backlog with a notification). " +
				"Per bot its settings, next_run_at, last_error (the last failed run's, until one succeeds) and last_run.",
			InputSchema: schema(nil, map[string]any{}),
			call:        fixed("GET", "/api/bots", false),
		},
		{
			Name:        "create_bot",
			Description: "Add a bot. Exactly one of prompt and skill_id. Only when the user asked for it.",
			InputSchema: schema([]string{"name", "cron", "project_id"}, botProps(false)),
			call:        fixed("POST", "/api/bots", true),
		},
		{
			Name:        "update_bot",
			Description: "Change a bot; only the given keys change (to switch to a prompt pass skill_id null, to a skill pass an empty prompt). A new project or kind applies to new findings only.",
			InputSchema: schema([]string{"bot_id"}, botProps(true)),
			call:        byID("PATCH", "/api/bots/%d", "bot_id", true),
		},
		{
			Name:        "delete_bot",
			Description: "Delete a bot with its runs and findings; a run under way is cancelled. The tasks it made and its sessions stay. Only when the user asked for it.",
			InputSchema: schema([]string{"bot_id"}, map[string]any{"bot_id": pBotID}),
			call:        byID("DELETE", "/api/bots/%d", "bot_id", false),
		},
		{
			Name:        "run_bot",
			Description: "Run a bot now, enabled or not (Run now); an error while a run of it is under way. The run's session_id shows how it goes.",
			InputSchema: schema([]string{"bot_id"}, map[string]any{"bot_id": pBotID}),
			call:        byID("POST", "/api/bots/%d/run", "bot_id", false),
		},
		{
			Name: "report_findings",
			Description: "End a bot run: report what it found, once, with your session's id. findings are new findings, each with a key (it names the finding in every later run), " +
				"title, summary and link; resolved_keys are keys of the run's open findings that are resolved now. A key reported before is never reported again. " +
				"done_tasks (only a bot with close_tasks) are tasks to mark done, each with a reason that goes on the task's thread. " +
				"It counts when your turn ends; the latest report of a turn wins. Only a bot run's session can report.",
			InputSchema: schema([]string{"session_id", "findings"}, map[string]any{
				"session_id": prop("integer", "Your session's id"),
				"findings": map[string]any{"type": "array", "description": "New findings", "items": schema([]string{"key", "title"}, map[string]any{
					"key":     prop("string", "Names the finding across runs, e.g. the message's link"),
					"title":   prop("string", "The task's title"),
					"summary": prop("string", "What it is about; the task's description"),
					"link":    prop("string", "Where it is"),
				})},
				"resolved_keys": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Keys of open findings that are resolved now"},
				"done_tasks": map[string]any{"type": "array", "description": "Tasks to mark done (a bot with close_tasks only)", "items": schema([]string{"task_id", "reason"}, map[string]any{
					"task_id": pTaskID,
					"reason":  prop("string", "Why it is done, e.g. its PR was merged; it goes on the task's thread"),
				})},
			}),
			call: byID("POST", "/api/sessions/%d/report-findings", "session_id", true),
		},
	}
}

var pBotID = prop("integer", "Bot id (see list_bots)")

// botProps are a bot's settings as tool arguments; withID adds bot_id.
func botProps(withID bool) map[string]any {
	p := map[string]any{
		"name": prop("string", "The bot's name; its tasks carry it in the bot field"),
		"prompt": prop("string", "What a run does, a template: {{.Bot.Name}}, {{.Now}}, {{.LastRunAt}} (when the last successful run started, empty if none, "+
			"e.g. {{if .LastRunAt}}since {{.LastRunAt}}{{else}}the last 7 days{{end}}), {{.OpenFindings}} (one per line: key | title | link | task). "+
			"The app adds how to report anyway. Empty when skill_id is set"),
		"skill_id":        prop("integer", "A skill whose instructions are the prompt, instead of prompt (see list_skills)"),
		"cron":            prop("string", "When it runs: 5-field cron, e.g. 0 8 * * 1-5"),
		"model":           prop("string", "Claude model of its runs, e.g. sonnet; empty: the default"),
		"workdir":         prop("string", "Working directory of its runs; empty: the project's, else the app's"),
		"project_id":      prop("integer", "Project its tasks go to (see get_board)"),
		"kind":            pKind,
		"ready":           prop("boolean", "Make its tasks ready at once: their kind's workflow starts (default false: backlog and a notification)"),
		"timeout_minutes": prop("integer", "A run still going after this many minutes is cancelled and fails (default 30)"),
		"enabled":         prop("boolean", "Runs on its cron (default true); Run now works either way"),
		"allowed_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
			"description": "Tools its runs may use past a bot's denials (the app's other tools, Bash, Write, Edit): a tool's name, e.g. mcp__assistant__get_board, " +
				"or a rule, e.g. Bash(gh pr view:*). With any set, a run uses only read-only tools, these and report_findings (permission mode dontAsk): " +
				"list the other MCP tools it needs too, e.g. mcp__claude_ai_Slack__slack_read_channel. Empty: as before"},
		"close_tasks": prop("boolean", "Its runs may mark tasks done (report_findings done_tasks); default false"),
	}
	if withID {
		p["bot_id"] = pBotID
	}
	return p
}

// mcpNoStream answers GET (server stream) and DELETE (end session): neither is offered.
func mcpNoStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "POST")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error: " + err.Error()}})
		return
	}
	if req.ID == nil { // notifications and responses need no answer
		w.WriteHeader(http.StatusAccepted)
		return
	}
	res := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		version := mcpLatestVersion
		for _, v := range mcpVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		res.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "assistant", "version": "1"},
			"instructions": "The user's personal task list. Each project has its own tasks, each with a status set by its workflow " +
				"(backlog, running, needs_you, review, done); call get_board first for project and task ids. " +
				"Memories keep lasting knowledge across tasks; use remember to add to one. " +
				"Agent sessions run Claude Code on a task. Archive rather than delete unless told otherwise.",
		}
	case "ping":
		res.Result = map[string]any{}
	case "tools/list":
		res.Result = map[string]any{"tools": s.mcpTools()}
	case "tools/call":
		var p struct {
			Name      string  `json:"name"`
			Arguments mcpArgs `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			res.Error = &rpcError{-32602, "invalid params: " + err.Error()}
			break
		}
		result, err := s.callTool(r, p.Name, p.Arguments)
		if err != nil {
			res.Error = &rpcError{-32602, err.Error()}
			break
		}
		res.Result = result
	default:
		res.Error = &rpcError{-32601, "method not found: " + req.Method}
	}
	writeJSON(w, 200, res)
}

// callTool runs a tool through the API. Unknown tools are a protocol error;
// everything the API rejects is a tool result with isError so the agent sees why.
func (s *Server) callTool(r *http.Request, name string, args mcpArgs) (map[string]any, error) {
	var tool *mcpTool
	for _, t := range s.mcpTools() {
		if t.Name == name {
			tool = &t
			break
		}
	}
	if tool == nil {
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
	if args == nil {
		args = mcpArgs{}
	}
	text := func(msg string, isErr bool) map[string]any {
		return map[string]any{"content": []map[string]any{{"type": "text", "text": msg}}, "isError": isErr}
	}
	method, path, body, err := tool.call(args)
	if err != nil {
		return text(err.Error(), true), nil
	}
	var buf bytes.Buffer
	if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	sub, err := http.NewRequestWithContext(context.WithValue(r.Context(), agentCall{}, true), method, path, &buf)
	if err != nil {
		return nil, err
	}
	sub.Header.Set("Content-Type", "application/json")
	rec := &recorder{header: http.Header{}, status: 200}
	s.mux.ServeHTTP(rec, sub)
	out := bytes.TrimSpace(rec.body.Bytes())
	if rec.status >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(out, &e) == nil && e.Error != "" {
			out = []byte(e.Error)
		}
		return text(fmt.Sprintf("%d: %s", rec.status, out), true), nil
	}
	if len(out) == 0 {
		return text("ok", false), nil
	}
	if tool.post != nil {
		if out, err = tool.post(out); err != nil {
			return nil, err
		}
	}
	return text(string(out), false), nil
}

// recorder captures a handler's response for callTool.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(status int)      { r.status = status }

// agentStatusDoc explains a task's agent_status to agents using the tools.
const agentStatusDoc = `{status, session_id, reason}; status is running, needs_you (reason says why), finished (the last turn ended; its result wants a look), done (it ended well and the task is for review or done), failed (reason has the error) or cancelled. Outcomes show until the user dismisses the session, acts on the task (Ready, Approve, a status) or a new turn starts`

// taskStatusDoc says what a task's status is.
const taskStatusDoc = `Each task has a status: backlog (an idea, nothing happens; a task in the backlog shows as running while a session runs on it, stored_status stays backlog), ` +
	`running (its workflow or an agent works on it), needs_you (its workflow waits for the user), review (the work is done and waits for the user's Approve) or done. ` +
	`A task leaves the backlog when it is made ready: its kind's workflow starts (a kind without its own goes through the built-in Conversation: a session the user talks with until they finish it). ` +
	`A turn on a task for review or done makes it running, then for review again. Approve and setting a status by hand are the user's alone.`

// boardSummary drops UI-only data (usage limits) from the board.
func boardSummary(raw []byte) ([]byte, error) {
	var b map[string]json.RawMessage
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	delete(b, "running_limits")
	return json.Marshal(b)
}

// sessionsWithoutSummaries keeps list_sessions small; get_session has the summary.
func sessionsWithoutSummaries(raw []byte) ([]byte, error) {
	var xs []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &xs); err != nil {
		return nil, err
	}
	for _, x := range xs {
		delete(x, "summary")
	}
	return json.Marshal(xs)
}

// taskWithoutTranscripts keeps get_task small; get_session has the transcript.
func taskWithoutTranscripts(raw []byte) ([]byte, error) {
	var t struct {
		Task      json.RawMessage              `json:"task"`
		Folder    json.RawMessage              `json:"folder"`
		Sessions  []map[string]json.RawMessage `json:"sessions"`
		BuildsOn  json.RawMessage              `json:"builds_on"`
		UsedBy    json.RawMessage              `json:"used_by"`
		Artifacts json.RawMessage              `json:"artifacts"`
		Reviews   json.RawMessage              `json:"reviews"`
		Activity  json.RawMessage              `json:"activity"`
		Memories  json.RawMessage              `json:"memories"`
		Status    json.RawMessage              `json:"agent_status"`
		Workflow  json.RawMessage              `json:"workflow"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	for _, x := range t.Sessions {
		delete(x, "messages")
		delete(x, "limits")
	}
	return json.Marshal(t)
}

// agentProps are an agent's fields as tool arguments, plus extra.
func agentProps(extra map[string]any) map[string]any {
	p := map[string]any{
		"handle":         prop("string", "@handle, lowercase with dashes, e.g. @qa"),
		"name":           prop("string", "Display name"),
		"role":           prop("string", "One line: their job"),
		"instructions":   prop("string", "Markdown: how they work and behave, when they step in and when not"),
		"model":          prop("string", "Model of their sessions; empty: the default"),
		"skills":         map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Skill ids they run (list_skills)"},
		"can_start_work": prop("boolean", "May start threads and workflows on its own (default false: it proposes them for the user to confirm)"),
		"paused":         prop("boolean", "Woken nowhere while true"),
		"max_rounds":     prop("integer", "Soft limit of rounds of a reviewer-fixer pair with this agent in a thread; 0: the default (3)"),
		"daily_turns":    prop("integer", "Full turns a day across channels; 0: the default"),
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// teamProps are a team's fields as tool arguments, plus extra.
func teamProps(extra map[string]any) map[string]any {
	p := map[string]any{
		"handle":     prop("string", "@handle, e.g. @coding"),
		"name":       prop("string", "Display name"),
		"playbook":   prop("string", "Markdown: who does what, in roughly which order; a guide every member reads"),
		"max_rounds": prop("integer", "Soft limit of rounds of its pairs; 0: the agents' or the default"),
		"agents":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Agent ids, in the playbook's order"},
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// agentCall marks a request an agent made through a tool, not the user.
type agentCall struct{}

// byAgent reports whether an agent made the request through a tool.
func byAgent(ctx context.Context) bool { v, _ := ctx.Value(agentCall{}).(bool); return v }

// errAgentWorkflowInChannels refuses an agent's start of a workflow in
// Channels: only the user starts one there.
var errAgentWorkflowInChannels = badRequest{"only Jean starts a workflow in Channels (a channel or one of its threads): say in the thread what should start, and he starts it"}

// agentMayStart refuses an agent's start of the task's workflow when the
// task is in Channels.
func (s *Server) agentMayStart(ctx context.Context, taskID int64) error {
	if !byAgent(ctx) {
		return nil
	}
	t, err := s.app.Store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if s.app.InChannels(ctx, t) {
		return errAgentWorkflowInChannels
	}
	return nil
}
