package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

var (
	ErrSlackOff = errors.New("Slack is off: no bot token")
	// ErrNotOnTask: the session named is not one of the task's.
	ErrNotOnTask = errors.New("the session is not one of the task's")
)

// SlackStatus is how the last poll of a Slack connection went; in memory only.
type SlackStatus struct {
	LastSyncAt *time.Time `json:"last_sync_at"`
	Error      string     `json:"error"`
	// Undelivered: why the latest messages could not go to the session.
	Undelivered string `json:"undelivered,omitempty"`
	// PostError: why the latest task message could not go to Slack.
	PostError string `json:"post_error,omitempty"`
}

// SlackStatus returns the status of the last poll of the connection.
func (a *App) SlackStatus(connID int64) SlackStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.slackStatus[connID]
}

// KickSlack asks the polling loop for a poll now instead of at its next tick.
func (a *App) KickSlack() {
	select {
	case a.slackKick <- struct{}{}:
	default:
	}
}

// SlackConnect says what ConnectSlack connects.
type SlackConnect struct {
	TaskID int64
	// Channel is the channel's id or link; with a Thread link it may be "".
	Channel string
	// Scope is store.SlackThread (the default) or store.SlackChannel.
	Scope string
	// Thread is the link to a message of the thread (or its root's ts) to
	// connect to; "" with scope thread: the bot starts a new thread with Text
	// (default: the task's number and title).
	Thread string
	Text   string
	// SessionID is the task's session that takes the messages; nil: a new
	// one, started for it.
	SessionID *int64
}

// ConnectSlack connects the task to a Slack channel, or one thread of it:
// from now on their messages come to the task's thread and go to the
// connection's session, and what that session posts on the task's thread
// goes there. The session is told so; a new one is started if none is
// given. The bot must be in the channel. Earlier messages are not taken in;
// a thread's go to its session as context.
func (a *App) ConnectSlack(ctx context.Context, o SlackConnect) (store.SlackConnection, error) {
	var none store.SlackConnection
	if a.Slack == nil {
		return none, ErrSlackOff
	}
	task, err := a.Store.Task(ctx, o.TaskID)
	if err != nil {
		return none, err
	}
	scope := cmp.Or(o.Scope, store.SlackThread)
	if scope != store.SlackThread && scope != store.SlackChannel {
		return none, fmt.Errorf("%w: scope is thread or channel, not %q", ErrBadSlack, o.Scope)
	}
	id := slack.ChannelID(o.Channel)
	var thread string
	if o.Thread != "" {
		if scope != store.SlackThread {
			return none, fmt.Errorf("%w: a thread goes with scope thread", ErrBadSlack)
		}
		ch, ts, err := slack.Thread(o.Thread)
		if err != nil {
			return none, fmt.Errorf("%w: %v", ErrBadSlack, err)
		}
		if ch != "" && id != "" && ch != id {
			return none, fmt.Errorf("%w: the thread is in %s, not %s", ErrBadSlack, ch, id)
		}
		id, thread = cmp.Or(id, ch), ts
	}
	if id == "" {
		return none, fmt.Errorf("%w: no channel", ErrBadSlack)
	}
	if o.SessionID != nil {
		sess, err := a.Store.Session(ctx, *o.SessionID)
		if err != nil {
			return none, err
		}
		if sess.TaskID != o.TaskID {
			return none, ErrNotOnTask
		}
	}
	info, err := a.Slack.ConversationInfo(ctx, id)
	switch {
	case errors.Is(err, slack.ErrChannelNotFound):
		return none, fmt.Errorf("Slack channel %s not found, or the bot can't see it: %w", id, err)
	case err != nil:
		return none, err
	case !info.IsMember:
		return none, fmt.Errorf("the bot is not in #%s: invite it to the channel first: %w", info.Name, slack.ErrNotInChannel)
	}

	a.slackMu.Lock() // not in the middle of a poll of the channel
	defer a.slackMu.Unlock()
	c := store.SlackConnection{TaskID: o.TaskID, ChannelID: id, ChannelName: info.Name, Scope: scope, ThreadTS: thread, SessionID: o.SessionID}
	var start, lastReply string
	switch {
	case scope == store.SlackChannel:
		c.Cursor = slackTS(a.Now())
		start = fmt.Sprintf(SlackChannelStart, info.Name)
	case thread != "":
		// The thread so far is the session's context; its replies from now on come in.
		msgs, err := a.Slack.Replies(ctx, id, thread, "")
		if err != nil {
			return none, fmt.Errorf("reading the thread: %w", err)
		}
		var lines []string
		last := thread
		for _, m := range msgs {
			if tsAfter(m.TS, last) {
				last = m.TS
			}
			if slackWritten[m.Subtype] {
				lines = append(lines, a.slackAuthor(ctx, m)+": "+a.slackText(ctx, m.Text))
			}
		}
		lastReply = last
		start = fmt.Sprintf(SlackThreadStart, info.Name, strings.Join(lines, "\n"))
	default:
		text := cmp.Or(strings.TrimSpace(o.Text), fmt.Sprintf("🧵 Task #%d: %s", task.ID, task.Title))
		ts, err := a.Slack.PostMessage(ctx, id, text, "")
		if err != nil {
			return none, fmt.Errorf("starting a thread: %w", err)
		}
		if err := a.Store.AddSlackSent(context.WithoutCancel(ctx), store.SlackMessage{ChannelID: id, TS: ts, LastReplyTS: ts}); err != nil {
			return none, err
		}
		c.ThreadTS = ts
		start = fmt.Sprintf(SlackNewThreadStart, info.Name, text)
	}
	before, err := a.Store.SlackConnections(ctx, o.TaskID)
	if err != nil {
		return none, err
	}
	c, err = a.Store.AddSlackConnection(ctx, c)
	if err != nil {
		return c, err
	}
	if lastReply != "" {
		if err := a.Store.SetSlackLastReply(ctx, id, thread, lastReply); err != nil {
			return c, err
		}
	}
	a.mu.Lock()
	delete(a.slackStatus, c.ID)
	a.mu.Unlock()
	lead := scope == store.SlackChannel && task.Kind == store.KindChannel
	if o.SessionID == nil && lead {
		// A channel's connection is its @lead's.
		if sess, err := a.Store.LeadSession(ctx, o.TaskID); err == nil && sess.Owned && sess.ClaudeSessionID != "" {
			o.SessionID = &sess.ID
			if err := a.Store.SetSlackSession(ctx, c.ID, o.SessionID); err != nil {
				return c, err
			}
		}
	}
	if o.SessionID != nil {
		_, err = a.SendMessage(ctx, *o.SessionID, start)
	} else {
		title, trigger := "Slack #"+info.Name, ""
		if scope == store.SlackThread {
			title += " 🧵"
		}
		if lead {
			title, trigger = LeadTitle, LeadTrigger
		}
		_, err = a.StartSession(ctx, StartOpts{TaskID: o.TaskID, Title: title, Prompt: start, Trigger: trigger,
			prompt: func(sess store.Session, p string) string {
				// Its first turn already knows it is the connection's.
				if err := a.Store.SetSlackSession(ctx, c.ID, &sess.ID); err != nil {
					log.Printf("slack: connection %d: %v", c.ID, err)
				}
				c.SessionID = &sess.ID
				return p
			}})
	}
	if err != nil {
		if !slices.ContainsFunc(before, func(x store.SlackConnection) bool { return x.ID == c.ID }) {
			if e := a.Store.DeleteSlackConnection(context.WithoutCancel(ctx), c.ID); e != nil {
				log.Printf("slack: connection %d: %v", c.ID, e)
			}
		}
		return c, err
	}
	a.KickSlack()
	return a.Store.SlackConnection(ctx, c.ID)
}

// ErrBadSlack: what to connect to doesn't add up.
var ErrBadSlack = errors.New("bad Slack connection")

// The first prompts of a connection's session: for a whole channel (%s its
// name), an existing thread (the channel, then the thread so far) and a
// thread the bot started (the channel, then its first message).
const (
	SlackChannelStart = "You are now connected to the Slack channel #%s as a member of its team: its messages come to you as your next messages. " +
		"Nothing to do yet: don't post on the task's thread (it goes to the channel), reply in a word and end your turn."
	SlackThreadStart = "You are now connected to a thread of the Slack channel #%s: its next messages come to you, and what you post on the task's thread goes to it. " +
		"The thread so far, for context:\n\n%s\n\n" +
		"Nothing to do yet unless its last message asks you something still unanswered: otherwise don't post on the task's thread, reply in a word and end your turn."
	SlackNewThreadStart = "You are now connected to a thread you started in the Slack channel #%s with: %s\n" +
		"Its replies come to you, and what you post on the task's thread goes to it. Nothing to do yet: don't post on the task's thread, reply in a word and end your turn."
)

// slackDelegation is how a connection's session keeps its own context
// small: %[2]d is the task's project, %[3]d the task, %[4]d the session
// (%[1]s, the channel, is the note's).
const slackDelegation = `Answer short things yourself: a question, a status, a quick fact, what your sub-tasks found. ` +
	`Anything bigger (reading or changing code, research, a review, work of more than a few steps) goes to a sub-agent, so that your long-lived context stays small: ` +
	`create a sub-task (create_task in project %[2]d, with context_from [%[3]d] and a description of what is asked, by whom and in which Slack thread) and start a session on it (start_session with report_to %[4]d, your session id); ` +
	`post in the request's thread that the work has started, naming the sub-task, and end your turn. ` +
	`A follow-up on that work goes to the same sub-task: send_message to its session, or start_session on it with report_to %[4]d once that one is done. ` +
	`Keep track of your sub-tasks: what each was asked, its thread, what it reported; get_task on one gives its state. ` +
	`When "Session #N … finished:", "failed:" or "asks:" comes, post the result in the request's thread, as the sub-agent gave it, shortened only if long; ` +
	`a sub-agent's question goes to that thread too, and the answer back to it with send_message. `

// SlackThreadNote follows the ActivityNote in the system prompt of a
// thread connection's session: %[1]s the channel, the rest slackDelegation's.
const SlackThreadNote = `You are connected to one thread of the Slack channel #%[1]s: every message in it comes to you, starting with "[Slack #%[1]s]", a line each with the author, its task_message id, ts and thread, and the text. You see nothing else of the channel. ` +
	`What you post on the task's thread with post_task_message goes to that thread: it is your reply there, so post nothing else (no summaries). ` +
	slackDelegation +
	`A message that asks nothing of you (people talking to each other, a thanks) gets nothing: end your turn without posting.`

// SlackChannelNote follows the ActivityNote in the system prompt of a
// channel connection's session: %[1]s the channel, the rest slackDelegation's.
const SlackChannelNote = slackChannelHead + slackDelegation

// slackChannelHead opens the note of a channel connection's session: %[1]s
// the channel.
const slackChannelHead = `You are a member of the team in the Slack channel #%[1]s: every message in it and its threads comes to you (but for threads connected to a session of their own), starting with "[Slack #%[1]s]", a line each with the author, its task_message id, ts and thread, and the text. ` +
	`Take part as a colleague would: you decide whether and where to answer. Most messages need nothing from you (people talking to each other, a thanks, something someone else is handling): then end your turn without posting. ` +
	`Answer when you are asked (mentioned, or a question to the channel you can help with) or have something the conversation needs. ` +
	`What you post with post_task_message goes to the channel: reply in the thread of the message you answer (reply_to its task_message id); post at the top of the channel (top_level) only when that is what fits, e.g. someone asks for it. Post nothing else (no summaries). `

// slackNote is the note for sess if it is a Slack connection's session,
// else "".
func (a *App) slackNote(ctx context.Context, sess store.Session) (string, error) {
	c, err := a.Store.SlackConnectionOf(ctx, sess.ID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	task, err := a.Store.Task(ctx, sess.TaskID)
	if err != nil {
		return "", err
	}
	switch {
	case c.Scope == store.SlackThread:
		return fmt.Sprintf(SlackThreadNote, c.ChannelName, task.ProjectID, task.ID, sess.ID), nil
	case task.Kind == store.KindChannel:
		// The channel's @lead: leadWork's verbs, the Slack channel's name first.
		return fmt.Sprintf(SlackLeadNote, c.ChannelName, task.ID, sess.ID, task.ProjectID), nil
	}
	return fmt.Sprintf(SlackChannelNote, c.ChannelName, task.ProjectID, task.ID, sess.ID), nil
}

// DisconnectSlack ends a Slack connection: it is no longer polled. Its
// session and the task's thread stay.
func (a *App) DisconnectSlack(ctx context.Context, connID int64) error {
	a.slackMu.Lock() // not in the middle of a poll of it
	defer a.slackMu.Unlock()
	return a.endSlackConnection(ctx, connID)
}

// slackHistory is how many of a channel's latest top-level messages a poll
// reads: the new ones, and the latest reply of their threads.
const slackHistory = 100

// slackThreadsPerPoll caps the threads whose new replies one poll of a
// channel reads (Slack allows some 50 calls a minute); the rest wait for
// the next.
const slackThreadsPerPoll = 10

// slackOldThreadEvery is how often a poll reads a connected thread whose
// root is too old to be among the channel's latest messages, whose new
// replies it can't see coming.
const slackOldThreadEvery = 30 * time.Second

// SyncSlack polls every connected channel once: their new messages,
// top-level and in threads, come to the tasks' threads, and each
// connection's go to its session in one message. Connections of tasks done
// or archived end first. It does nothing without a client, and on a hub. A
// channel's failure doesn't stop the others; only the first failure in a
// row of a connection notifies.
func (a *App) SyncSlack(ctx context.Context) error {
	if a.Slack == nil || a.SyncRole == RoleHub {
		return nil
	}
	a.slackMu.Lock()
	defer a.slackMu.Unlock()
	conns, err := a.liveSlackConnections(ctx)
	if err != nil || len(conns) == 0 {
		return err
	}
	if err := a.slackIdentity(ctx); err != nil {
		for _, c := range conns {
			a.setSlackStatus(ctx, c, err, nil)
		}
		return err
	}
	var channels []string
	byChannel := map[string][]store.SlackConnection{}
	for _, c := range conns {
		if byChannel[c.ChannelID] == nil {
			channels = append(channels, c.ChannelID)
		}
		byChannel[c.ChannelID] = append(byChannel[c.ChannelID], c)
	}
	var errs []error
	for _, ch := range channels {
		cs := byChannel[ch]
		delivery, err := a.pollSlack(ctx, cs)
		if err != nil {
			errs = append(errs, fmt.Errorf("#%s: %w", cs[0].ChannelName, err))
		}
		for _, c := range cs {
			a.setSlackStatus(ctx, c, err, delivery[c.ID])
		}
	}
	return errors.Join(errs...)
}

// liveSlackConnections ends the connections of tasks done or archived and
// returns the others. Under slackMu.
func (a *App) liveSlackConnections(ctx context.Context) ([]store.SlackConnection, error) {
	all, err := a.Store.SlackConnections(ctx, 0)
	if err != nil {
		return nil, err
	}
	var conns []store.SlackConnection
	for _, c := range all {
		task, err := a.Store.Task(ctx, c.TaskID)
		if err != nil {
			return nil, err
		}
		if task.ArchivedAt == nil && task.StoredStatus != store.TaskDone {
			conns = append(conns, c)
			continue
		}
		if err := a.endSlackConnection(ctx, c.ID); err != nil {
			return nil, err
		}
	}
	return conns, nil
}

// endSlackConnection deletes the connection and forgets its state. Under
// slackMu.
func (a *App) endSlackConnection(ctx context.Context, id int64) error {
	if err := a.Store.DeleteSlackConnection(ctx, id); err != nil {
		return err
	}
	delete(a.slackOldRead, id)
	a.mu.Lock()
	delete(a.slackStatus, id)
	a.mu.Unlock()
	return nil
}

// slackIdentity learns who the bot is, once. Under slackMu.
func (a *App) slackIdentity(ctx context.Context) error {
	if a.slackMe != nil {
		return nil
	}
	me, err := a.Slack.AuthTest(ctx)
	if err != nil {
		return err
	}
	a.slackMe = &me
	a.mu.Lock()
	a.slackURL = me.URL
	a.mu.Unlock()
	return nil
}

// slackName names the connection for the user: #channel, or a thread of it.
func slackName(c store.SlackConnection) string {
	if c.Scope == store.SlackThread {
		return "a thread of #" + c.ChannelName
	}
	return "#" + c.ChannelName
}

// setSlackStatus records how the connection's poll went and how passing its
// messages to its session did (delivery nil: none came; "": they went),
// notifying of the first failure of either in a row.
func (a *App) setSlackStatus(ctx context.Context, c store.SlackConnection, err error, delivery *string) {
	now := a.Now()
	st := SlackStatus{LastSyncAt: &now}
	if err != nil {
		st.Error = err.Error()
	}
	a.mu.Lock()
	prev := a.slackStatus[c.ID]
	st.Undelivered, st.PostError = prev.Undelivered, prev.PostError
	if delivery != nil {
		st.Undelivered = *delivery
	}
	undelivered := st.Undelivered
	a.slackStatus[c.ID] = st
	a.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if err != nil && prev.Error == "" {
		a.Store.Notify(ctx, &c.TaskID, fmt.Sprintf("Slack polling of %s failed: %v", slackName(c), err))
	}
	if undelivered != "" && prev.Undelivered == "" {
		a.Store.Notify(ctx, &c.TaskID, fmt.Sprintf("Messages from Slack %s wait on the task's thread: %s", slackName(c), undelivered))
	}
}

// slackIn is a message new to a poll, for the connection to: a top-level
// one has no thread.
type slackIn struct {
	msg    slack.Message
	thread string
	to     *store.SlackConnection
}

// pollSlack takes in the new messages of a channel with the connections cs:
// a thread's go to its own connection if it has one, the others to the
// channel's (none: they are left out). They come to the connection's task's
// thread and go to its session. It returns how passing them went, by
// connection: nil if none came, else why they could not go ("": they did).
func (a *App) pollSlack(ctx context.Context, cs []store.SlackConnection) (map[int64]*string, error) {
	channel := cs[0].ChannelID
	var whole *store.SlackConnection
	threads := map[string]*store.SlackConnection{}
	for i := range cs {
		if cs[i].Scope == store.SlackChannel {
			whole = &cs[i]
		} else {
			threads[cs[i].ThreadTS] = &cs[i]
		}
	}
	cursor := ""
	if whole != nil {
		cursor = whole.Cursor
	}
	roots, err := a.Slack.History(ctx, channel, "", slackHistory)
	if err != nil {
		return nil, err
	}
	// More new messages than one read takes, after a pause: all of them.
	if whole != nil && len(roots) >= slackHistory && slices.IndexFunc(roots, func(m slack.Message) bool { return !tsAfter(m.TS, cursor) }) < 0 {
		if roots, err = a.Slack.History(ctx, channel, cursor, 0); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(roots, func(x, y slack.Message) int { return tsCmp(x.TS, y.TS) })
	seen, err := a.Store.SlackThreads(ctx, channel)
	if err != nil {
		return nil, err
	}
	var in []slackIn
	lastReply := map[string]string{} // root ts → its thread's latest reply now seen
	newCursor := cursor
	var errs []error
	read := 0
	// readThread takes in the replies of the thread rooted at root after last.
	readThread := func(root string, last string, to *store.SlackConnection) {
		replies, err := a.Slack.Replies(ctx, channel, root, last)
		if err != nil {
			errs = append(errs, err) // the thread is read again next time
			return
		}
		newest := last
		for _, r := range replies {
			if r.TS == root || !tsAfter(r.TS, last) {
				continue
			}
			in = append(in, slackIn{msg: r, thread: root, to: to})
			if tsAfter(r.TS, newest) {
				newest = r.TS
			}
		}
		lastReply[root] = newest
	}
	inView := map[string]bool{}
	for _, m := range roots {
		if m.ThreadTS != "" && m.ThreadTS != m.TS {
			continue // a reply also sent to the channel: it comes with its thread
		}
		inView[m.TS] = true
		to, own := threads[m.TS]
		if !own {
			to = whole
		}
		if to == nil {
			continue // no connection takes it
		}
		isNew := !own && tsAfter(m.TS, cursor)
		if isNew && tsAfter(m.TS, newCursor) {
			newCursor = m.TS
		}
		root, known := seen[m.TS]
		last := root.LastReplyTS
		switch {
		case !known && isNew:
			in = append(in, slackIn{msg: m, to: to})
			last = m.TS
		case !known:
			// Replies of a thread not seen are new from the time of connecting.
			last = slackTS(to.ConnectedAt)
		}
		if m.LatestReply == "" || !tsAfter(m.LatestReply, last) {
			continue
		}
		if read++; read > slackThreadsPerPoll {
			continue
		}
		readThread(m.TS, last, to)
	}
	// Connected threads whose root is out of view: read now and then.
	now := a.Now()
	for _, c := range cs {
		if c.Scope != store.SlackThread || inView[c.ThreadTS] || now.Sub(a.slackOldRead[c.ID]) < slackOldThreadEvery {
			continue
		}
		a.slackOldRead[c.ID] = now
		last := seen[c.ThreadTS].LastReplyTS
		if last == "" {
			last = slackTS(c.ConnectedAt)
		}
		readThread(c.ThreadTS, last, threads[c.ThreadTS])
	}

	delivery, err := a.takeInSlack(ctx, channel, cs, in, lastReply, whole, newCursor)
	return delivery, errors.Join(append(errs, err)...)
}

// takeInSlack takes in the new messages of the channel with the connections
// cs: each to its connection's task's thread, and each connection's to its
// session in one message. Then the threads' latest replies (by root ts) and
// the channel connection whole's cursor move on. It returns how passing them
// went, by connection (see pollSlack).
func (a *App) takeInSlack(ctx context.Context, channel string, cs []store.SlackConnection, in []slackIn, lastReply map[string]string, whole *store.SlackConnection, newCursor string) (map[int64]*string, error) {
	var errs []error
	// Recorded before the thread's latest reply and the cursor move past
	// them, so a poll cut short takes nothing in twice and loses nothing.
	slices.SortStableFunc(in, func(x, y slackIn) int { return tsCmp(x.msg.TS, y.msg.TS) })
	lines := map[int64][]string{}
	taken := map[int64][]string{}
	seenBy := map[int64][]string{} // the messages to react to
	for _, x := range in {
		sm := store.SlackMessage{ChannelID: channel, TS: x.msg.TS, ThreadTS: x.thread}
		if x.thread == "" {
			sm.LastReplyTS = x.msg.TS
		}
		var tm *store.TaskMessage
		if a.slackTakesIn(x.msg) {
			tm = &store.TaskMessage{TaskID: x.to.TaskID, Author: a.slackAuthor(ctx, x.msg), Body: a.slackText(ctx, x.msg.Text)}
		} else if x.thread != "" {
			continue // nothing to keep of it
		}
		added, err := a.Store.AddSlackMessage(ctx, sm, tm)
		if err != nil {
			return nil, err
		}
		if added == nil {
			continue
		}
		id := x.to.ID
		taken[id] = append(taken[id], x.msg.TS)
		// A channel's session sees everything: :eyes: only on what asks it.
		if x.to.Scope == store.SlackThread || a.slackMentionsMe(x.msg.Text) {
			seenBy[id] = append(seenBy[id], x.msg.TS)
		}
		lines[id] = append(lines[id], fmt.Sprintf("[Slack #%s] %s — task_message %d, ts %s, thread %s: %s",
			x.to.ChannelName, added.Author, added.ID, x.msg.TS, cmp.Or(x.thread, x.msg.TS), added.Body))
	}
	for ts, last := range lastReply {
		if err := a.Store.SetSlackLastReply(ctx, channel, ts, last); err != nil {
			return nil, err
		}
	}
	if whole != nil && newCursor != whole.Cursor {
		if err := a.Store.SetSlackCursor(ctx, whole.ID, newCursor); err != nil {
			return nil, err
		}
		whole.Cursor = newCursor
	}
	delivery := map[int64]*string{}
	for i := range cs {
		c := &cs[i]
		if len(lines[c.ID]) == 0 {
			continue
		}
		why := a.deliverSlack(ctx, c, strings.Join(lines[c.ID], "\n"))
		delivery[c.ID] = &why
		if why != "" {
			continue
		}
		// The session's next messages go to the latest one's thread.
		if err := a.Store.SetSlackDelivered(ctx, channel, taken[c.ID], *c.SessionID); err != nil {
			errs = append(errs, err)
		}
		a.slackSeen(ctx, channel, seenBy[c.ID])
	}
	return delivery, errors.Join(errs...)
}

// deliverSlack passes a poll's new messages to the connection's session as
// one message, queued while it works. A channel task's connection without a
// session (one the bot joined on its own) gets its channel's @lead, started
// for them if there is none. It returns why they could not go ("": they
// did).
func (a *App) deliverSlack(ctx context.Context, c *store.SlackConnection, text string) string {
	if c.SessionID == nil && c.Scope == store.SlackChannel {
		if task, err := a.Store.Task(ctx, c.TaskID); err == nil && task.Kind == store.KindChannel {
			r := a.leadText(ctx, task, text)
			if r.Error != "" {
				return r.Error
			}
			c.SessionID = &r.SessionID
			return ""
		}
	}
	if c.SessionID == nil {
		return "the connection has no session"
	}
	if _, err := a.SendMessage(ctx, *c.SessionID, text); err != nil {
		return fmt.Sprintf("session %d can't take them: %v", *c.SessionID, err)
	}
	return ""
}

// slackSeenEmoji is the reaction that shows on a Slack message once a
// session has it.
const slackSeenEmoji = "eyes"

// slackSeen reacts to the messages a session was given, so the channel
// sees they were picked up. A failure (an app installed without
// reactions:write, a message deleted …) is only logged, once a poll: the
// messages went to the session all the same.
func (a *App) slackSeen(ctx context.Context, channel string, taken []string) {
	for _, ts := range taken {
		if err := a.Slack.AddReaction(ctx, channel, ts, slackSeenEmoji); err != nil {
			log.Printf("slack: reacting to %s in %s: %v", ts, channel, err)
			return
		}
	}
}

// slackWritten are the subtypes of messages someone wrote; the others (a
// member joining, a topic changed …) are the channel's own.
var slackWritten = map[string]bool{"": true, "thread_broadcast": true, "file_share": true, "me_message": true, "bot_message": true}

// slackTakesIn reports whether the message is someone's, not the channel's
// own or the bot's (the bot writes what the task's thread already has).
func (a *App) slackTakesIn(m slack.Message) bool {
	return slackWritten[m.Subtype] && !a.slackMine(m)
}

// slackMine reports whether the bot wrote the message.
func (a *App) slackMine(m slack.Message) bool {
	return a.slackMe != nil && (m.User != "" && m.User == a.slackMe.UserID || m.BotID != "" && m.BotID == a.slackMe.BotID)
}

// slackMentionsMe reports whether Slack markup text mentions the bot.
func (a *App) slackMentionsMe(text string) bool {
	if a.slackMe == nil || a.slackMe.UserID == "" {
		return false
	}
	me := "<@" + a.slackMe.UserID
	return strings.Contains(text, me+">") || strings.Contains(text, me+"|")
}

func (a *App) slackAuthor(ctx context.Context, m slack.Message) string {
	if m.User == "" {
		return "bot " + m.BotID
	}
	name, err := a.Slack.UserName(ctx, m.User)
	if err != nil {
		log.Printf("slack: user %s: %v", m.User, err)
		return m.User
	}
	return name
}

var slackRef = regexp.MustCompile(`<([@#!])?([^<>|]*)(?:\|([^<>]*))?>`)

// slackText is Slack's message markup as plain text: <@U…> as @Name, a
// channel as #name, a link as its URL after any label, and &amp; &lt; &gt; as
// the characters.
func (a *App) slackText(ctx context.Context, text string) string {
	text = slackRef.ReplaceAllStringFunc(text, func(ref string) string {
		m := slackRef.FindStringSubmatch(ref)
		kind, id, label := m[1], m[2], m[3]
		switch kind {
		case "@":
			if name, err := a.Slack.UserName(ctx, id); err == nil {
				return "@" + name
			}
			return "@" + id
		case "#":
			return "#" + cmp.Or(label, id)
		case "!":
			return "@" + cmp.Or(label, strings.TrimPrefix(id, "subteam^"))
		}
		if label == "" || label == id {
			return id
		}
		return label + " (" + id + ")"
	})
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(text)
}

// slackTS is t as a Slack ts.
func slackTS(t time.Time) string {
	return fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000)
}

// tsCmp orders Slack timestamps ("seconds.micros") by time.
func tsCmp(x, y string) int {
	xs, xf, _ := strings.Cut(x, ".")
	ys, yf, _ := strings.Cut(y, ".")
	xi, _ := strconv.ParseInt(xs, 10, 64)
	yi, _ := strconv.ParseInt(ys, 10, 64)
	if xi != yi {
		if xi < yi {
			return -1
		}
		return 1
	}
	xf, yf = (xf + "000000")[:6], (yf + "000000")[:6]
	return strings.Compare(xf, yf)
}

// tsAfter reports whether ts is later than since (empty: always).
func tsAfter(ts, since string) bool { return since == "" || tsCmp(ts, since) > 0 }

// RunSlackSync polls every interval, and when kicked, until ctx is done.
func (a *App) RunSlackSync(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := a.SyncSlack(ctx); err != nil && ctx.Err() == nil {
			log.Printf("slack: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.slackKick:
		}
	}
}
