package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

// First agree, then work (task #607). Whoever takes up the user's message
// judges whether it is finished and says enough (ReadyRule: the model's
// part). The app does the rest: it passes nothing on while the user types
// (hold), wakes an agent that waits once he has been quiet (RunWaits),
// records a thread's go and tells its members while it has none (GiveGo,
// goNote), and stops the work on "čekaj" (stop.go).

const (
	DefaultQuietWait = 4 * time.Minute  // how long the user is quiet before a waiting agent judges again
	typingFor        = 10 * time.Second // how long after a key press he counts as typing
	typingPoll       = 200 * time.Millisecond
)

// ReadyRule is the part of every Channels agent's system prompt on when work
// may start; leadGo, memberGo or threadGo follows it.
const ReadyRule = `

## Before work starts

As among people: first agree, then work. This comes before your own instructions, also where they say to start at once, not to ask or not to wait. ` +
	`Work is anything that changes something or makes what was asked for: code, documents, tasks, a report. Reading, looking things up, asking and discussing are always fine. ` +
	`Whoever takes up a message of Jean's first judges whether it is ready:
1. **Has he finished?** If it sounds as if more is coming ("više u threadu", "imam još detalja", a thought that breaks off), post nothing: call wait_for_more (task_id where he wrote, your session_id) and end your turn. You are woken when he writes more, or when he has been quiet for a few minutes, to judge again.
2. **Is there enough to start?** It is clear what he wants, what it applies to and what the result should be. Look up first what you can find out yourself. If something only he knows is missing, ask him that one thing (@jean) and end your turn. A small, clear request needs none of this: don't slow it down.
3. **The go.** Work starts with it, not before. `

const readyEnd = ` New messages can reach you in the middle of your work: take them into account at once. When Jean stops the work ("čekaj"), it is off until the next go.`

const (
	leadGo = `You conduct: decide from the members and their roles (list_members) who is needed. Ask one for an opinion first when it helps (@handle in the thread, saying it is only for an opinion), but nobody is a step that must be waited for. ` +
		`When it is ready, call give_go (task_id the thread, your session_id, message one line: what is being done and who does it, with the @handle). It posts the line, which wakes them, and records the go; until then the members are told only to read and discuss. ` +
		`Write a member's @handle only when you want it woken; naming it in a post_task_message is no go: work is handed over with give_go.` + readyEnd
	memberGo = `@lead gives it. When Jean addressed you himself, you judge for yourself, without @lead: a mention of your handle in passing is not a request, and when it is ready, call give_go (task_id, your session_id, message one line: what you will do), which posts that line (your "started" message) and records the go, then work. ` +
		`Each time you are woken while there is no go, the message says so and which of the two it is.` + readyEnd
	threadGo = `This session was started to do the work, so it has its go; the first two hold for each new request of his.` + readyEnd
)

// NoGo and DirectNoGo end the message that wakes a member while there is no
// go: @lead conducts, or the user addressed the member himself. A member's
// turn whose prompt ends with NoGo can't edit files (see launchTurn).
const (
	NoGo = "\n\nThere is no go for work here yet, and @lead gives it. Until then only read and discuss: change nothing, start nothing, " +
		"and post only if you have something the others need for agreeing on it (a question, a risk, an opinion you were asked for); otherwise end your turn silently."
	DirectNoGo = "\n\nThere is no go for work here yet. Jean addressed you himself, so judge whether it is ready: is he finished, and is there enough to start? " +
		"If so, give_go (task_id %d, session_id %d) with one line on what you will do, then work. If not, wait_for_more or ask him one thing. If it was no request for work, just answer."
)

// NoGoMessage gives @lead the user's message in a thread of its channel that
// has no go: channel, thread, its title, the message's id and body, the
// thread, @lead's session.
const NoGoMessage = "[#%s] Jean in thread #%d %q, which has no go yet — task_message %d:\n\n%s\n\n" +
	"You conduct it: judge whether it is ready, and give_go (task_id %d, session_id %d) once it is. Its members only read and discuss until then."

// QuietPrompt wakes an agent that waits for more: where, how long he has
// been quiet, the task it waited on.
const QuietPrompt = "[%s] Jean has written nothing more for %s. Read the conversation again (get_thread or get_channel_messages, task %d; he may have gone on in a thread) and judge it as it stands: " +
	"ready, so the go; or ask him (@jean) the one thing that is missing; or nothing, if someone else has taken it up. Don't wait again for the same message."

// ---- messages held while the user types ----

// Typing notes that the user is typing on a channel or thread (on), or has
// stopped. A thread's typing holds its channel's messages too: he may be
// adding to the one just sent.
func (a *App) Typing(ctx context.Context, taskID int64, on bool) error {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.typing == nil {
		a.typing = map[int64]time.Time{}
	}
	ids := []int64{taskID}
	if task.ParentID != nil {
		ids = append(ids, *task.ParentID)
	}
	for _, id := range ids {
		if on {
			a.typing[id] = time.Now()
		} else {
			delete(a.typing, id)
		}
	}
	return nil
}

func (a *App) isTyping(taskID int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	at, ok := a.typing[taskID]
	return ok && time.Since(at) < typingFor
}

// gather adds to the task's batch (add runs under a.mu), starting one if
// there is none. The batch is released after AttentionDelay, once the user
// is not typing there.
func (a *App) gather(taskID int64, add func(*attention)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopping {
		return
	}
	if b, ok := a.attn[taskID]; ok {
		add(b)
		return
	}
	b := &attention{}
	add(b)
	a.attn[taskID] = b
	delay := a.AttentionDelay
	if delay <= 0 {
		delay = DefaultAttentionDelay
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		time.Sleep(delay)
		for a.isTyping(taskID) && !a.isStopping() {
			time.Sleep(typingPoll)
		}
		for a.posting.Load() > 0 && !a.isStopping() {
			time.Sleep(time.Millisecond)
		}
		a.mu.Lock()
		b := a.attn[taskID]
		delete(a.attn, taskID)
		stopping := a.stopping
		a.mu.Unlock()
		if stopping || b == nil {
			return // what waits to be routed is in held_messages (RecoverHeld)
		}
		ctx := context.Background()
		// @lead's part first: members wait for its turn (see work).
		for _, m := range b.route {
			a.release(ctx, m)
		}
		if len(b.msgs) > 0 {
			a.callLead(ctx, taskID, b.msgs)
			a.wakeMembers(ctx, taskID, b.msgs)
		}
	}()
}

// passOn gives the user's message to whoever takes it (see route): at once,
// or with HoldMessages when its batch is released. One that stops the work
// ("čekaj") stops it first, and goes on only if it says more.
func (a *App) passOn(ctx context.Context, x *PostedMessage) {
	task, err := a.Store.Task(ctx, x.TaskID)
	if err != nil || a.SyncRole == RoleHub || !a.InChannels(ctx, task) {
		x.routed(a.route(ctx, x.TaskMessage))
		a.lookedAt(ctx, x)
		return
	}
	if stop, more := stopWord(x.Body); stop {
		upto := x.ID
		if more {
			upto--
		}
		x.Stopped, x.Stop = a.stopWork(ctx, task, x.Body, upto), true
		for _, who := range x.Stopped {
			if m, _, err := a.Store.AddReaction(ctx, x.ID, StopEmoji, who); err == nil {
				x.Reactions = m.Reactions
			}
		}
		if !more {
			return
		}
		a.memberMessage(x.TaskMessage) // its batch was dropped with the rest
	}
	if !a.HoldMessages {
		x.routed(a.route(ctx, x.TaskMessage))
		a.lookedAt(ctx, x)
		return
	}
	if err := a.Store.HoldMessage(ctx, x.ID); err != nil {
		log.Printf("message %d: hold: %v", x.ID, err)
	}
	m := x.TaskMessage
	a.gather(m.TaskID, func(b *attention) { b.route = append(b.route, m) })
	x.Routed = &Routed{Held: true}
}

// release passes a held message on, as it reads now, with what was parked
// there by a "čekaj" before it.
func (a *App) release(ctx context.Context, m store.TaskMessage) {
	if cur, err := a.Store.TaskMessage(ctx, m.ID); err == nil {
		m = cur
	} else if errors.Is(err, store.ErrNotFound) {
		return
	}
	a.mu.Lock()
	parked := a.parked[m.TaskID]
	delete(a.parked, m.TaskID)
	a.mu.Unlock()
	x := PostedMessage{TaskMessage: m}
	if len(parked) > 0 {
		m.Body = "(Before this he wrote, and then stopped it before it reached you: " + strings.Join(parked, "\n\n") + ")\n\n" + m.Body
	}
	x.routed(a.route(ctx, m))
	if x.Routed != nil && x.Routed.Error != "" {
		a.Store.Notify(ctx, &m.TaskID, "Your message was not passed on: "+x.Routed.Error)
	}
	a.lookedAt(ctx, &x)
	if err := a.Store.ReleaseMessage(ctx, m.ID); err != nil {
		log.Printf("message %d: release: %v", m.ID, err)
	}
}

// RecoverHeld takes up the messages that were still held when the app stopped.
func (a *App) RecoverHeld(ctx context.Context) {
	msgs, err := a.Store.HeldMessages(ctx)
	if err != nil {
		log.Printf("held messages: %v", err)
	}
	for _, m := range msgs {
		a.memberMessage(m)
		a.gather(m.TaskID, func(b *attention) { b.route = append(b.route, m) })
	}
}

// ---- waiting for the user to finish ----

// WaitForMore has the session wait for the user to finish what he is
// writing on the channel or thread: its next turn ends the wait, else
// RunWaits wakes it once he has been quiet.
func (a *App) WaitForMore(ctx context.Context, taskID, sessionID int64) error {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if !a.InChannels(ctx, task) {
		return fmt.Errorf("%w: wait_for_more is for channels and their threads", ErrBadMessage)
	}
	if _, err := a.Store.Session(ctx, sessionID); errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: unknown session_id", ErrBadMessage)
	} else if err != nil {
		return err
	}
	return a.Store.SetWait(ctx, sessionID, taskID)
}

// RunWaits wakes the sessions that wait for the user where he has been quiet
// for QuietWait.
func (a *App) RunWaits(ctx context.Context) error {
	waits, err := a.Store.Waits(ctx)
	if err != nil {
		return err
	}
	quiet := a.QuietWait
	if quiet <= 0 {
		quiet = DefaultQuietWait
	}
	for _, w := range waits {
		last, err := a.Store.LastUserMessageAt(ctx, w.TaskID)
		if err != nil {
			return err
		}
		if w.Since.After(last) {
			last = w.Since
		}
		if a.Now().Sub(last) < quiet || a.isTyping(w.TaskID) || a.isRunning(w.SessionID) {
			continue
		}
		if err := a.Store.ClearWait(ctx, w.SessionID); err != nil {
			return err
		}
		task, err := a.Store.Task(ctx, w.TaskID)
		if err != nil {
			continue
		}
		if _, archived, err := a.Store.ArchivedChannel(ctx, task.ID); err != nil || archived {
			continue
		}
		channelID := task.ID
		if task.ParentID != nil {
			channelID = *task.ParentID
		}
		text := fmt.Sprintf(QuietPrompt, a.whereName(ctx, task, channelID), quiet, task.ID)
		if _, err := a.sendMessage(ctx, w.SessionID, text, false); err != nil {
			log.Printf("session %d: waking it after the wait: %v", w.SessionID, err)
		}
	}
	return nil
}

// ---- the go ----

// GiveGo posts the session's one line on what is being done and by whom,
// and records it as the go of the thread it lands in. @lead gives it, a
// member only when the user addressed it himself.
func (a *App) GiveGo(ctx context.Context, taskID, sessionID int64, message string) (PostedMessage, error) {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return PostedMessage{}, err
	}
	if !a.InChannels(ctx, task) {
		return PostedMessage{}, fmt.Errorf("%w: a go is for a channel's threads", ErrBadMessage)
	}
	if strings.TrimSpace(message) == "" {
		return PostedMessage{}, fmt.Errorf("%w: message is required: one line on what is being done and who does it", ErrBadMessage)
	}
	sess, err := a.Store.Session(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return PostedMessage{}, fmt.Errorf("%w: unknown session_id", ErrBadMessage)
	} else if err != nil {
		return PostedMessage{}, err
	}
	if id := store.AgentOfSession(sess); id != 0 && !a.hasGo(ctx, task) && !a.directed(ctx, task, id) {
		return PostedMessage{}, fmt.Errorf("%w: Jean didn't address you here, so @lead gives the go: until then only read and discuss", ErrBadMessage)
	}
	// Recorded first: the message wakes the members it names.
	before := a.hasGo(ctx, task)
	if task.Kind != store.KindChannel {
		if err := a.setGo(ctx, store.Go{TaskID: task.ID, SessionID: &sess.ID, Message: message}); err != nil {
			return PostedMessage{}, err
		}
	}
	x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: task.ID, SessionID: &sess.ID, Body: message}, PostOpts{})
	x.Note = "" // on a channel the go comes after the message
	if err != nil {
		if !before {
			a.Store.ClearGo(ctx, task.ID)
		}
		return x, err
	}
	// On a channel it answers the user's message, in that message's thread.
	if task.Kind == store.KindChannel && x.TaskID != task.ID {
		err = a.setGo(ctx, store.Go{TaskID: x.TaskID, SessionID: &sess.ID, Message: message})
	}
	return x, err
}

// NoGoNote comes back to @lead when its message names a member in a thread
// that has no go: the members, the thread, @lead's session.
const NoGoNote = "%s was woken, but thread #%[2]d has no go, so there only reading and discussing is allowed. " +
	"If you handed over work, call give_go now (task_id %[2]d, session_id %[3]d, one line with the @handle, pointing to this message). If you only asked for an opinion, do nothing."

// noGoNote is NoGoNote for the session's message as posted; "" when it isn't
// @lead's, names no member, or the thread has its go.
func (a *App) noGoNote(ctx context.Context, m store.TaskMessage) string {
	if m.SessionID == nil {
		return ""
	}
	task, err := a.Store.Task(ctx, m.TaskID)
	if err != nil || task.Kind == store.KindChannel || !a.InChannels(ctx, task) || a.hasGo(ctx, task) || !a.isLeadOf(ctx, *task.ParentID, *m.SessionID) {
		return ""
	}
	_, members, err := a.Store.Membership(ctx, task.ID)
	if err != nil {
		return ""
	}
	var named []string
	for _, mb := range members {
		if !mb.Paused && mb.Handle != LeadTitle && mentions([]store.TaskMessage{m}, mb.Handle, mb.TeamHandle) {
			named = append(named, mb.Handle)
		}
	}
	if len(named) == 0 {
		return ""
	}
	return fmt.Sprintf(NoGoNote, strings.Join(named, ", "), task.ID, *m.SessionID)
}

// GuardReason is what an agent hears when it edits a file without a go.
const GuardReason = "There is no go for work here yet, so files can't be changed: only read and discuss. @lead gives the go (give_go); you can edit from then on."

// setGo records the go; the members at work on the thread may edit files at once.
func (a *App) setGo(ctx context.Context, g store.Go) error {
	if err := a.Store.SetGo(ctx, g); err != nil {
		return err
	}
	task, err := a.Store.Task(ctx, g.TaskID)
	if err != nil {
		return err
	}
	for _, s := range a.Working(ctx, task) {
		a.unguard(s)
	}
	return nil
}

// unguard lets the member's running turn edit files.
func (a *App) unguard(sess store.Session) {
	name := a.tmuxName(sess)
	if name == "" || !IsMemberSession(sess) {
		return
	}
	if err := a.Terminals.Guard(name, ""); err != nil {
		log.Printf("session %d: guard: %v", sess.ID, err)
	}
}

func (a *App) hasGo(ctx context.Context, task store.Task) bool {
	_, err := a.Store.Go(ctx, task.ID)
	return err == nil
}

// startsWork records the go of a thread on which work was started outright:
// a session or a workflow.
func (a *App) startsWork(ctx context.Context, task store.Task, what string) {
	if task.ParentID == nil || !a.InChannels(ctx, task) {
		return
	}
	if err := a.setGo(ctx, store.Go{TaskID: task.ID, Message: what}); err != nil {
		log.Printf("thread %d: go: %v", task.ID, err)
	}
}

// directed tells whether the user addressed the agent himself: he named it
// (or its team) in the thread or the message it hangs on, or answered its
// message that names him. On a channel, his latest message there counts.
func (a *App) directed(ctx context.Context, task store.Task, agentID int64) bool {
	ag, err := a.Store.Agent(ctx, agentID)
	if err != nil {
		return false
	}
	team := ""
	if _, members, err := a.Store.Membership(ctx, task.ID); err == nil {
		for _, m := range members {
			if m.AgentID == agentID {
				team = m.TeamHandle
			}
		}
	}
	var msgs []store.TaskMessage
	if task.Kind == store.KindChannel {
		m, err := a.Store.LatestUserMessage(ctx, task.ID)
		if err != nil {
			return false
		}
		msgs = []store.TaskMessage{m}
	} else {
		if msgs, err = a.Store.TaskMessages(ctx, task.ID); err != nil {
			return false
		}
		if root, err := a.Store.ThreadRoot(ctx, task.ID); err == nil && root.Anchored {
			msgs = append([]store.TaskMessage{root}, msgs...)
		}
	}
	asked := false // the agent's @jean waits for his next message
	for _, m := range msgs {
		switch {
		case isUsers(m):
			if asked || mentions([]store.TaskMessage{m}, ag.Handle, team) {
				return true
			}
		case m.SessionID != nil && store.MentionsJean(m.Body):
			asked = a.byAgent(ctx, m, agentID)
		}
	}
	return false
}

// leadConducts: the thread has no go, and the user addressed none of its
// members himself, so his messages there are @lead's to judge.
func (a *App) leadConducts(ctx context.Context, task store.Task) bool {
	if a.hasGo(ctx, task) {
		return false
	}
	_, members, err := a.Store.Membership(ctx, task.ID)
	if err != nil {
		return false
	}
	for _, m := range members {
		if !m.Paused && a.directed(ctx, task, m.AgentID) {
			return false
		}
	}
	return true
}

// noGoToLead gives the channel's @lead the user's message in a thread it
// conducts.
func (a *App) noGoToLead(ctx context.Context, task store.Task, m store.TaskMessage) *Routed {
	channel, err := a.Store.Task(ctx, *task.ParentID)
	if err != nil {
		return &Routed{Error: err.Error()}
	}
	return a.leadMessage(ctx, channel, func(lead int64) string {
		return fmt.Sprintf(NoGoMessage, channel.Title, task.ID, task.Title, m.ID, m.Body, task.ID, lead)
	})
}

// goNote is what a member's session, woken on the task, is told while there
// is no go; "" once there is.
func (a *App) goNote(ctx context.Context, task store.Task, agentID, sessionID int64) string {
	if a.hasGo(ctx, task) {
		return ""
	}
	if a.directed(ctx, task, agentID) {
		return fmt.Sprintf(DirectNoGo, task.ID, sessionID)
	}
	return NoGo
}
