package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

// SlackSent is how a task message went to the task's Slack channel: the ts
// of its (first) Slack message and the thread it went to ("": top level).
type SlackSent struct {
	Channel  string `json:"channel"`
	TS       string `json:"ts,omitempty"`
	ThreadTS string `json:"thread_ts,omitempty"`
	Error    string `json:"error,omitempty"`
}

// SlackFromUser marks the user's messages in Slack, where the bot posts them.
const SlackFromUser = "_(iz assistenta)_"

// slackTo is where in Slack a task message goes: the connection's
// channel, and the thread's root ts ("": top level).
type slackTo struct {
	c      store.SlackConnection
	thread string
	member string // a channel member's handle, marking its message
}

// slackTarget is where in Slack m goes (see PostOpts): a session's message
// to its own connection, any other to the task's only one, a reply to the
// connection the message replied to came from; nil if it goes nowhere:
// Slack is off, m came from Slack, or none of the task's connections is
// m's.
func (a *App) slackTarget(ctx context.Context, m store.TaskMessage, o PostOpts) (*slackTo, error) {
	if o.ReplyTo != 0 && o.TopLevel {
		return nil, fmt.Errorf("%w: reply_to and top_level don't go together", ErrBadMessage)
	}
	if a.Slack == nil || m.Author != "" {
		return nil, nil
	}
	if m.SessionID != nil {
		if to, member, err := a.memberSlackTarget(ctx, m, o); member || err != nil {
			return to, err
		}
	}
	conns, err := a.Store.SlackConnections(ctx, m.TaskID)
	if err != nil || len(conns) == 0 {
		return nil, err
	}
	var own *store.SlackConnection
	if m.SessionID != nil {
		for i := range conns {
			if conns[i].SessionID != nil && *conns[i].SessionID == *m.SessionID {
				own = &conns[i]
			}
		}
	}
	if o.ReplyTo != 0 {
		var to *slackTo
		r, err := a.Store.TaskMessage(ctx, o.ReplyTo)
		if err == nil && r.TaskID == m.TaskID {
			var channel, thread string
			channel, thread, err = a.Store.SlackThreadOf(ctx, r.ID)
			if err == nil {
				to = replyTarget(conns, channel, thread)
			}
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if to == nil {
			return nil, fmt.Errorf("%w: reply_to is not a message of the task's Slack connections", ErrBadMessage)
		}
		if own != nil && to.c.ID != own.ID {
			return nil, fmt.Errorf("%w: reply_to is not a message of your Slack connection", ErrBadMessage)
		}
		return to, nil
	}
	c := own
	if c == nil {
		if len(conns) != 1 {
			return nil, nil // which one is not for us to guess
		}
		c = &conns[0]
	}
	if c.Scope == store.SlackThread {
		if o.TopLevel {
			return nil, fmt.Errorf("%w: a thread's connection posts only in its thread", ErrBadMessage)
		}
		return &slackTo{c: *c, thread: c.ThreadTS}, nil
	}
	to := &slackTo{c: *c}
	if !o.TopLevel && m.SessionID != nil {
		to.thread, err = a.Store.SlackLastThread(ctx, c.ChannelID, *m.SessionID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	return to, nil
}

// memberSlackTarget is where in Slack a channel member's message goes
// (member: m is one); nil if nowhere. Only a channel connected to Slack as a
// whole takes members' messages, marked with their handle: one on the
// channel goes to the thread of its latest Slack message (reply_to and
// top_level as for any), one in a thread of the channel to the Slack thread
// its work was asked in (see Store.SlackRequestThread), else nowhere. A
// private channel's never go to Slack.
func (a *App) memberSlackTarget(ctx context.Context, m store.TaskMessage, o PostOpts) (to *slackTo, member bool, err error) {
	sess, err := a.Store.Session(ctx, *m.SessionID)
	if err != nil {
		return nil, false, nil // postTaskMessage says why
	}
	agentID := store.AgentOfSession(sess)
	if agentID == 0 {
		return nil, false, nil
	}
	handle := "agent"
	if ag, err := a.Store.Agent(ctx, agentID); err == nil {
		handle = ag.Handle
	}
	task, err := a.Store.Task(ctx, m.TaskID)
	if err != nil {
		return nil, true, err
	}
	channel := task
	if task.Kind != store.KindChannel {
		if task.ParentID == nil {
			return nil, true, nil
		}
		if channel, err = a.Store.Task(ctx, *task.ParentID); err != nil {
			return nil, true, err
		}
	}
	conns, err := a.Store.SlackConnections(ctx, channel.ID)
	if err != nil {
		return nil, true, err
	}
	i := slices.IndexFunc(conns, func(c store.SlackConnection) bool { return c.Scope == store.SlackChannel })
	if i < 0 {
		return nil, true, nil
	}
	to = &slackTo{c: conns[i], member: handle}
	if task.ID != channel.ID {
		to.thread, err = a.Store.SlackRequestThread(ctx, to.c.ChannelID, task.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, true, nil
		}
		return to, true, err
	}
	switch {
	case o.ReplyTo != 0:
		var ch string
		r, err := a.Store.TaskMessage(ctx, o.ReplyTo)
		if err == nil && r.TaskID == task.ID {
			ch, to.thread, err = a.Store.SlackThreadOf(ctx, r.ID)
		} else if err == nil {
			err = store.ErrNotFound
		}
		if errors.Is(err, store.ErrNotFound) || err == nil && ch != to.c.ChannelID {
			return nil, true, fmt.Errorf("%w: reply_to is not a message of the channel's Slack connection", ErrBadMessage)
		}
		return to, true, err
	case o.TopLevel:
		return to, true, nil
	}
	to.thread, err = a.Store.SlackLatestThread(ctx, to.c.ChannelID, task.ID, 0)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return to, true, err
}

// replyTarget is the connection of conns a reply in the channel's thread
// goes to: the thread's own, else the channel's; nil if none.
func replyTarget(conns []store.SlackConnection, channel, thread string) *slackTo {
	var whole *store.SlackConnection
	for i, c := range conns {
		if c.ChannelID != channel {
			continue
		}
		if c.Scope == store.SlackThread && c.ThreadTS == thread {
			return &slackTo{c: conns[i], thread: thread}
		}
		if c.Scope == store.SlackChannel {
			whole = &conns[i]
		}
	}
	if whole == nil {
		return nil
	}
	return &slackTo{c: *whole, thread: thread}
}

// postSlack posts the task message to Slack, in parts if it is long: the
// first where to says, the rest in its thread. Each part is recorded as the
// message's, so polling follows the replies and doesn't take it in. A
// failure stops there and shows in the task's Slack status.
func (a *App) postSlack(ctx context.Context, to slackTo, x store.TaskMessage) *SlackSent {
	ctx = context.WithoutCancel(ctx) // what Slack took is recorded
	out := &SlackSent{Channel: to.c.ChannelID, ThreadTS: to.thread}
	thread := to.thread
	var err error
	body := slackBody(x)
	if to.member != "" {
		body = "*" + to.member + ":* " + body
	}
	for _, part := range splitSlack(body, slack.MaxMarkdown) {
		var ts string
		if ts, err = a.Slack.PostMessage(ctx, to.c.ChannelID, part, thread); err != nil {
			break
		}
		sm := store.SlackMessage{ChannelID: to.c.ChannelID, TS: ts, ThreadTS: thread, TaskMessageID: &x.ID}
		if thread == "" {
			sm.LastReplyTS = ts
		}
		if err = a.Store.AddSlackSent(ctx, sm); err != nil {
			break
		}
		if out.TS == "" {
			out.TS = ts
		}
		if thread == "" {
			thread = ts
		}
	}
	if err != nil {
		out.Error = err.Error()
	}
	a.setSlackPostStatus(ctx, to.c, err)
	return out
}

// setSlackPostStatus records how posting to the connection last went,
// notifying of the first failure in a row.
func (a *App) setSlackPostStatus(ctx context.Context, c store.SlackConnection, err error) {
	a.mu.Lock()
	st := a.slackStatus[c.ID]
	prev := st.PostError
	st.PostError = ""
	if err != nil {
		st.PostError = err.Error()
	}
	a.slackStatus[c.ID] = st
	a.mu.Unlock()
	if err != nil && prev == "" {
		a.Store.Notify(ctx, &c.TaskID, fmt.Sprintf("Posting to Slack %s failed: %v", slackName(c), err))
	}
}

// slackBody is the task message as it shows in Slack: a question marked,
// the user's marked as coming from the assistant.
func slackBody(x store.TaskMessage) string {
	body := x.Body
	if x.Question {
		body = "❓ " + body
	}
	if x.SessionID == nil {
		sep := " "
		if strings.Contains(body, "\n") {
			sep = "\n"
		}
		body = SlackFromUser + sep + body
	}
	return body
}

// splitSlack splits text into parts of at most max characters, at a blank
// line, else a line end, else a space in the later half of a part. A code
// block cut in two is closed at the end of one part and opened again in
// the next.
func splitSlack(text string, max int) []string {
	const fence = "```"
	var parts []string
	rest := []rune(text)
	open := false // the part starts inside a code block
	for {
		prefix := ""
		if open {
			if r := string(rest); r == fence || strings.HasPrefix(r, fence+"\n") {
				rest = rest[min(len(rest), len(fence)+1):] // it ends right where the part starts
				open = false
				continue
			}
			prefix = fence + "\n"
		}
		room := max - len([]rune(prefix))
		if len(rest) == 0 && len(parts) > 0 {
			return parts
		}
		if len(rest) <= room {
			return append(parts, prefix+string(rest))
		}
		part, skip := cutSlack(rest, room)
		ends := open != (strings.Count(part, fence)%2 == 1) // inside a code block
		if ends && len([]rune(part))+len(fence)+1 > room {
			part, skip = cutSlack(rest, room-len(fence)-1)
			ends = open != (strings.Count(part, fence)%2 == 1)
		}
		rest = rest[len([]rune(part))+skip:]
		if ends {
			part += "\n" + fence
		}
		open = ends
		parts = append(parts, prefix+part)
	}
}

// cutSlack gives the first part of text that fits in room characters, cut
// where splitSlack says, and how many characters after it the cut takes.
func cutSlack(text []rune, room int) (string, int) {
	window := string(text[:room])
	for _, sep := range []string{"\n\n", "\n", " "} {
		if i := strings.LastIndex(window, sep); i > 0 && len([]rune(window[:i])) > room/2 {
			return window[:i], len([]rune(sep))
		}
	}
	return window, 0
}
