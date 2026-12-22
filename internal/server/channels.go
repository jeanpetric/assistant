package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/jeanpetric/assistant/internal/store"
)

// Channels (see store/channels.go and docs/channels.md): channels, threads,
// #inbox, what the user has read and how each notifies.

// decodeOptional decodes a body that may be empty.
func decodeOptional(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return badRequest{"invalid JSON: " + err.Error()}
	}
	return nil
}

// listChannels lists the open channels (?all=1: the done and archived ones
// too) with their new messages and workspaces, #inbox's, the projects, and how
// many agent sessions run.
func (s *Server) listChannels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	chans, inbox, err := s.app.Store.Channels(ctx, r.URL.Query().Get("all") == "1")
	if err != nil {
		writeErr(w, err)
		return
	}
	// A channel connected to company Slack carries the link to its Slack
	// channel (the sidebar marks it); the connections are this computer's.
	type channel struct {
		store.Channel
		Slack string `json:"slack"`
	}
	out := make([]channel, len(chans))
	for i, c := range chans {
		out[i].Channel = c
		conns, err := s.taskSlack(ctx, c.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		for _, x := range conns {
			if out[i].Slack == "" || x.Scope == store.SlackChannel {
				out[i].Slack = x.URL
			}
		}
	}
	// The projects, in order, give the workspaces and where a new channel goes.
	projects, err := s.app.Store.Projects(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	type project struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		Workspace string `json:"workspace"`
	}
	ps := make([]project, len(projects))
	for i, p := range projects {
		ps[i] = project{p.ID, p.Name, p.Workspace}
	}
	// The reminders not done: Channels lists them and notifies of the fired.
	reminders, err := s.app.Store.MessageReminders(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	// The status bar's number of agents at work.
	running, err := s.app.Store.RunningSessions(ctx)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"channels": out, "inbox": inbox, "projects": ps, "reminders": reminders, "running": running})
}

// editTaskMessage changes a message's body: the user's own (no
// session_id) or the session_id's own.
func (s *Server) editTaskMessage(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Body      string `json:"body"`
		SessionID *int64 `json:"session_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	m, err := s.app.Store.EditTaskMessage(r.Context(), id, in.SessionID, in.Body)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, m)
}

// react toggles the user's emoji on a message ({emoji}); ✅ retires the
// message's task (see app.React) → {message, retired?, restored?}. Reactions
// are the user's alone: no MCP tool puts one.
func (s *Server) react(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Emoji string `json:"emoji"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.app.React(r.Context(), id, in.Emoji)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

// replyInThread replies in thread to a channel's message: the thread it
// starts, made by this first reply if it has none (see app.ReplyInThread)
// → {task_id, message}.
func (s *Server) replyInThread(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Body      string `json:"body"`
		SessionID *int64 `json:"session_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.app.ReplyInThread(r.Context(), id, store.TaskMessage{SessionID: in.SessionID, Body: in.Body})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, x)
}

func (s *Server) createChannel(w http.ResponseWriter, r *http.Request) {
	var in store.NewChannel
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.checkProject(r.Context(), in.ProjectID); err != nil {
		writeErr(w, err)
		return
	}
	t, err := s.app.Store.CreateChannel(r.Context(), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, t)
}

// channelMessages is a page of a channel's messages, oldest first: the
// latest ?limit (default 100, at most 500) before message ?before. The
// channel "inbox" lists #inbox's tasks, each as the message starting its
// thread (no paging back: ?before is ignored).
func (s *Server) channelMessages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	before, err := queryID(r, "before")
	if err != nil {
		writeErr(w, err)
		return
	}
	limit, err := queryID(r, "limit")
	if err != nil {
		writeErr(w, err)
		return
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if r.PathValue("id") == store.InboxChannel {
		msgs, err := s.app.Store.InboxMessages(ctx, int(limit))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"last_read_id": 0, "messages": msgs})
		return
	}
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	msgs, read, err := s.app.Store.ChannelMessages(ctx, id, before, int(limit))
	if err == nil {
		ptrs := make([]*store.TaskMessage, len(msgs))
		for i := range msgs {
			ptrs[i] = &msgs[i].TaskMessage
		}
		err = s.withProposals(r, ptrs...)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"last_read_id": read.LastReadID, "messages": msgs})
}

func (s *Server) getThread(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	t, err := s.app.Store.Thread(r.Context(), id)
	if err == nil {
		ptrs := []*store.TaskMessage{t.Root}
		for i := range t.Replies {
			ptrs = append(ptrs, &t.Replies[i])
		}
		err = s.withProposals(r, ptrs...)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	task, err := s.app.Store.Task(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := struct {
		store.Thread
		Working []string  `json:"working"` // whose turns run for it (see app.Working)
		Go      *store.Go `json:"go"`      // null while its members only read and discuss
	}{Thread: t, Working: s.app.WorkingNames(r.Context(), task)}
	if g, err := s.app.Store.Go(r.Context(), id); err == nil {
		out.Go = &g
	} else if !errors.Is(err, store.ErrNotFound) {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

// listThreads lists followed threads with new replies or an open question,
// the latest first (the sidebar's and the badge's counts); with ?view=1 the
// Threads view's cards instead (of ?workspace= if given), read threads too, each with its root and
// latest replies (see store.ThreadsView).
func (s *Server) listThreads(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("view") == "1" {
		cards, err := s.app.Store.ThreadsView(r.Context(), r.URL.Query().Get("workspace"))
		if err == nil {
			var ptrs []*store.TaskMessage
			for i := range cards {
				ptrs = append(ptrs, cards[i].Root)
				for j := range cards[i].Latest {
					ptrs = append(ptrs, &cards[i].Latest[j])
				}
			}
			err = s.withProposals(r, ptrs...)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, cards)
		return
	}
	xs, err := s.app.Store.FollowedThreads(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, xs)
}

// markRead marks a channel or thread read up to last_read_id (left out:
// its latest message).
func (s *Server) markRead(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		LastReadID *int64 `json:"last_read_id"`
	}
	if err := decodeOptional(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	st, err := s.app.Store.MarkRead(r.Context(), id, in.LastReadID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) markInboxRead(w http.ResponseWriter, r *http.Request) {
	if err := s.app.Store.MarkInboxRead(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) markAllRead(w http.ResponseWriter, r *http.Request) {
	if err := s.app.Store.MarkAllRead(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) setNotify(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Notify string `json:"notify"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	st, err := s.app.Store.SetNotify(r.Context(), id, in.Notify)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) setFollow(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Followed *bool `json:"followed"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Followed == nil {
		writeErr(w, badRequest{"followed (true or false) is required"})
		return
	}
	st, err := s.app.Store.SetFollowed(r.Context(), id, *in.Followed)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, st)
}

// moveToChannel makes a task a thread of channel_id, of a new channel
// (new_channel) or, with channel_id null, puts it back in #inbox;
// session_id names the session moving it.
func (s *Server) moveToChannel(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		ChannelID  json.RawMessage   `json:"channel_id"`
		NewChannel *store.NewChannel `json:"new_channel"`
		SessionID  *int64            `json:"session_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	var channel *int64
	switch {
	case in.NewChannel != nil && in.ChannelID != nil:
		writeErr(w, badRequest{"give channel_id or new_channel, not both"})
		return
	case in.NewChannel != nil:
		if err := s.checkProject(r.Context(), in.NewChannel.ProjectID); err != nil {
			writeErr(w, err)
			return
		}
	case in.ChannelID == nil:
		writeErr(w, badRequest{"channel_id (null: back to #inbox) or new_channel is required"})
		return
	default:
		if channel, err = optionalID(in.ChannelID, "channel_id"); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := s.app.Store.MoveToChannel(r.Context(), id, channel, in.NewChannel, in.SessionID); err != nil {
		writeErr(w, err)
		return
	}
	t, err := s.app.Store.Task(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, t)
}

// optionalID reads a JSON id that may be null.
func optionalID(raw json.RawMessage, key string) (*int64, error) {
	var id *int64
	if err := json.Unmarshal(raw, &id); err != nil || id != nil && *id <= 0 {
		return nil, badRequest{key + " must be a positive integer or null"}
	}
	return id, nil
}

// search runs a query in Slack's syntax (docs/channels.md, Search): q, limit
// (a group's, default 50, max 200), sort (relevance, the default, or recent).
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, badRequest{"limit must be a positive number"})
			return
		}
		limit = min(n, 200)
	}
	sort := r.URL.Query().Get("sort")
	if sort != "" && sort != "relevance" && sort != "recent" {
		writeErr(w, badRequest{"sort is relevance or recent"})
		return
	}
	res, err := s.app.Store.Search(r.Context(), r.URL.Query().Get("q"), limit, sort == "recent")
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}
