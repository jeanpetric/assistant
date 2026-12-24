package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/jeanpetric/assistant/internal/store"
)

// The router (channels phase 4): each channel has a long-lived @lead
// session that gets the user's top-level messages of the channel; it
// answers small things itself and starts threads (sub-tasks of the channel)
// for work. The user's message in a thread goes to that thread's session.

// LeadTrigger marks a channel's @lead sessions; LeadTitle is their title.
const (
	LeadTrigger = store.LeadTrigger
	LeadTitle   = "@lead"
)

// DefaultLeadContextLimit is how many tokens of context a @lead session may
// hold before it is handed off to a fresh one (see App.LeadContextLimit); a
// model with a smaller window hands off at half of it.
const DefaultLeadContextLimit = 100_000

// Routed says where the user's message went besides the task's thread: the
// session that got it (started for it, or queued while it works), or why
// none did.
type Routed struct {
	SessionID int64  `json:"session_id,omitempty"`
	Started   bool   `json:"started,omitempty"`
	Queued    bool   `json:"queued,omitempty"`
	Members   bool   `json:"members,omitempty"` // left to the thread's members, who follow it
	Held      bool   `json:"held,omitempty"`    // goes on in a moment, once the user doesn't type (see passOn)
	Error     string `json:"error,omitempty"`
	// answered: the message answered this question (a reply thread's root's).
	answered int64
}

// The messages a router gives sessions: the user's top-level message of a
// channel to its @lead (the channel, the message's id, the body), the
// user's message in a thread to its session (the channel, the body), and a
// thread's workflow event to the channel's @lead (channel, thread id,
// title, what happened).
const (
	LeadMessage   = "[#%s] Jean — task_message %d:\n\n%s"
	ThreadMessage = "[#%s thread] Jean wrote in this task's thread:\n\n%s"
	ThreadEvent   = "[#%s] Thread #%d %q: %s"
)

// ReplyMessage gives the channel's @lead the user's reply in a reply thread
// (one made by replying in thread to a message of the channel) that has no
// session of its own: %[1]s the channel, %[2]d the thread, %[3]d the message
// replied to, %[4]d the reply, %[5]s its body, %[6]s the replied message's
// author, %[7]s its body (quoted), %[8]d @lead's session.
const ReplyMessage = "[#%[1]s] Jean in thread #%[2]d (reply to task_message %[3]d) — task_message %[4]d:\n\n%[5]s\n\n" +
	"He replied to this message of %[6]s:\n\n%[7]s\n\n" +
	"The thread has no session of its own, so his replies in it come to you. Give this one to whoever it concerns: " +
	"answer it yourself in the thread (post_task_message with task_id %[2]d, session_id %[8]d); " +
	"pass it to the agent it concerns: send_message to its session (the one that wrote the message, or one working on what it is about), or name a member with its @handle in the thread; " +
	"or start work on the thread (start_session on task %[2]d with report_to %[8]d; only Jean starts a workflow in Channels). " +
	"If no agent can answer it, ask Jean: write @jean in your post on the thread (post_task_message with task_id %[2]d, session_id %[8]d), so he is notified; nothing waits for his answer, and his reply there comes back to you."

// LeadStart opens the first prompt of a channel's first @lead session.
const LeadStart = "You are the new @lead of the channel #%s. Its first message for you follows."

// LeadReplaces opens the first prompt of a @lead that takes over without a
// brief: the channel, and why (LeadMoved, LeadNeverStarted); the channel's
// digest and the message follow.
const (
	LeadReplaces     = "You are taking over as @lead of the channel #%s: %s. The channel so far and its open threads follow, then your first message."
	LeadMoved        = "its folder changed, and the previous @lead's session stays in the old one"
	LeadNeverStarted = "the previous @lead could not start, so its messages may be unanswered"
)

// leadWork is how a @lead works: %[1]s the channel, %[2]d its task, %[3]d
// the session, %[4]d the channel's project.
const leadWork = `Answer short things yourself: a question, a status, a quick fact, what a thread found. ` +
	`A piece of work (reading or changing code, research, a review, anything of more than a few steps) gets a thread of its own, so that your long-lived context stays small: ` +
	`(1) create_task with parent_id %[2]d, reply_to the task_message id of the message of Jean's in the channel that asks for it, context_from [%[2]d], session_id %[3]d, a short title, its kind (list_kinds; coding for a change to code), ` +
	`project_id the project the work belongs to (get_board lists them; %[4]d is the channel's) and a description of what was asked, by whom, and what it needs to know from the channel. ` +
	`With reply_to the work lives in the thread of his message, where the talk goes on, and nothing new is posted in the channel; don't announce it there either. ` +
	`Leave reply_to out only for work that needs a thread of its own: it answers no message of his (it came from Slack, or follows from other work), or it is a second, separate piece of work from a message whose thread already has one. The app then posts its root message ("#<id> <title>") in the channel for you. ` +
	`Work he asks for in a thread stays in that thread: if it has no description yet, give it its title, kind and description with update_task instead of create_task. ` +
	`(2) Hand the work to the channel's members: the agents of the channel follow its threads too (list_members). ` +
	`Once it is ready (see "Before work starts"), give the go in that thread (give_go on it, session_id %[3]d): one short line that writes the handle of the member whose job it is and what to do ("@coder build what this thread's description asks"), which wakes it. ` +
	`You can't start a workflow in Channels (start_workflow, ready: true): only Jean starts one there; when the message asks for one, say in the thread which workflow should run, and he starts it. ` +
	`With no member fit for the work, start_session on the thread with report_to %[3]d (skill_id when one of the user's skills fits, list_skills; a skill the message names is the one to use), and say in the channel in one line which agent was missing, so the user can invite one. ` +
	`The thread's members and sessions post in the thread and the user's replies there go to them, not to you. ` +
	`You get "Session #N … finished:", "failed:" or "asks:" from sessions you started with report_to, and "[#%[1]s] Thread #N …" when a thread's workflow is done or needs the user. ` +
	`Don't repeat them in the channel: post there only what the channel should know (the work is done, or blocked on something only the channel can settle). ` +
	`In channels and threads nobody asks the user questions that wait on him: whoever needs Jean writes @jean in the message, and he replies in the thread when he can. To reach him yourself, write @jean. ` +
	`When a thread's session tags @jean about something plainly answered in the channel, send_message the answer to that session. ` +
	`A follow-up in the channel on work that has a thread goes to that thread: send_message to its session (get_task lists them), or start_session on it with report_to %[3]d once that one is done. ` +
	`Keep track of your threads: get_task on one gives its state, search (in:#%[1]s) finds earlier talk in the channel. ` +
	`The user can reply in thread to any message of the channel; while such a thread has no session of its own, the user's replies in it come to you as "[#%[1]s] Jean in thread #N (reply to task_message M)", saying what to do with them. ` + ReadyRule + leadGo + "\n\n"

// LeadNote follows the ActivityNote in the system prompt of a channel's
// @lead session; the verbs are leadWork's.
const LeadNote = `You are @lead, the agent of the channel #%[1]s (task %[2]d) in the user's Channels app, a private Slack-like place where the user, Jean, works with agents. ` +
	`Every top-level message the user writes in the channel comes to you, starting with "[#%[1]s]" and its task_message id. ` +
	`The channel's activity thread is the channel itself: what you post with post_task_message on task %[2]d is a message in it. ` +
	`So the rule above to post at the end of every turn is not yours: post only what the channel should read, and nothing when a message needs nothing from you. ` +
	leadWork

// SlackLeadNote follows the ActivityNote of the session of a Slack channel
// connection on a channel task: slackChannelHead, then leadWork's way of
// starting threads.
const SlackLeadNote = slackChannelHead + `You are also this channel's @lead in the user's Channels app: the user's own messages there come to you as "[#<channel>] Jean — task_message N" (answer one with reply_to N). ` +
	leadWork +
	`Work that came from Slack: say in its Slack thread that it started (naming the thread's #id), and post its outcome there once a report comes.`

// ThreadNote follows the ActivityNote in the system prompt of a session on
// a thread: %[1]s the channel, %[2]d its task.
const ThreadNote = `This task is a thread of the channel #%[1]s (task %[2]d) in the user's Channels app: what you post on the task's thread is what the user reads there, and their replies in it come to you as your next messages. ` +
	`If one of the user's skills fits what is asked (list_skills), follow it; a skill the user names is the one to use.`

// LeadHandoffIntro opens the first prompt of a @lead session that takes
// over from one whose context filled up: the channel's digest and the old
// session's brief follow.
const LeadHandoffIntro = "You are taking over as @lead of the channel #%s from a previous @lead session whose context filled up. The channel so far and its open threads, then that session's brief, follow."

// LeadHandoffEnd closes it.
const LeadHandoffEnd = "Nothing to do now unless a message below asks for it: reply in a word and end your turn without posting."

// route hands the user's message on a channel or a thread to the session
// that takes it; nil for any other task, and on a hub (it runs no sessions).
func (a *App) route(ctx context.Context, m store.TaskMessage) *Routed {
	r := a.routeTo(ctx, m)
	if r != nil && r.SessionID != 0 && r.Error == "" {
		a.gave(r.SessionID, r.Queued, m)
		a.routedAway(ctx, m)
	}
	return r
}

func (a *App) routeTo(ctx context.Context, m store.TaskMessage) *Routed {
	if a.SyncRole == RoleHub {
		return nil
	}
	task, err := a.Store.Task(ctx, m.TaskID)
	if err != nil {
		return &Routed{Error: err.Error()}
	}
	if _, archived, err := a.Store.ArchivedChannel(ctx, task.ID); err != nil || archived {
		return nil // an archived channel wakes no one
	}
	switch {
	case task.Kind == store.KindChannel:
		return a.toLead(ctx, task, m)
	case task.ParentID != nil:
		return a.toThread(ctx, task, m)
	}
	return nil
}

// leadSession is the channel's @lead: its Slack channel connection's
// session, if it has one, else its latest lead session; ErrNotFound if none.
func (a *App) leadSession(ctx context.Context, channelID int64) (store.Session, error) {
	conns, err := a.Store.SlackConnections(ctx, channelID)
	if err != nil {
		return store.Session{}, err
	}
	for _, c := range conns {
		if c.Scope == store.SlackChannel && c.SessionID != nil {
			return a.Store.Session(ctx, *c.SessionID)
		}
	}
	return a.Store.LeadSession(ctx, channelID)
}

// toLead gives the channel's @lead the user's message, starting a @lead if
// the channel has none (or its last one can't go on).
func (a *App) toLead(ctx context.Context, channel store.Task, m store.TaskMessage) *Routed {
	return a.leadText(ctx, channel, fmt.Sprintf(LeadMessage, channel.Title, m.ID, m.Body))
}

// leadText gives the channel's @lead a message, starting a @lead if the
// channel has none (or its last one can't go on).
func (a *App) leadText(ctx context.Context, channel store.Task, text string) *Routed {
	return a.leadMessage(ctx, channel, func(int64) string { return text })
}

// leadMessage is leadText with the message made for the @lead session that
// gets it (its id).
func (a *App) leadMessage(ctx context.Context, channel store.Task, text func(lead int64) string) *Routed {
	o := StartOpts{TaskID: channel.ID, Title: LeadTitle, Trigger: LeadTrigger}
	start := fmt.Sprintf(LeadStart, channel.Title)
	replaces := func(why string) string {
		return fmt.Sprintf(LeadReplaces, channel.Title, why) + "\n\n---\n\n" + a.channelDigest(ctx, channel) + "\n\n---"
	}
	lead, err := a.leadSession(ctx, channel.ID)
	if err == nil && a.leftBehind(ctx, channel, lead) {
		o.ParentID, o.Mode, o.Agent, o.Model, o.ReportTo = &lead.ID, lead.Mode, lead.Agent, lead.Model, lead.ReportTo
		start = replaces(LeadMoved)
	} else if err == nil {
		if lead.Owned {
			a.adoptSlackLead(ctx, channel.ID, lead.ID)
		}
		queued, err := a.SendMessage(ctx, lead.ID, text(lead.ID))
		if err == nil {
			return &Routed{SessionID: lead.ID, Queued: queued}
		}
		if !errors.Is(err, ErrNoResume) {
			return &Routed{SessionID: lead.ID, Error: err.Error()}
		}
		start = replaces(LeadNeverStarted)
	} else if !errors.Is(err, store.ErrNotFound) {
		return &Routed{Error: err.Error()}
	}
	o.Prompt = start + "\n\n" + text(0)
	o.prompt = func(sess store.Session, _ string) string {
		// Its first turn already knows it is the Slack channel's.
		if o.ParentID != nil {
			a.moveSlackSession(ctx, *o.ParentID, sess.ID)
		}
		a.adoptSlackLead(ctx, channel.ID, sess.ID)
		return start + "\n\n" + text(sess.ID)
	}
	sess, err := a.StartSession(ctx, o)
	if err != nil {
		return &Routed{Error: err.Error()}
	}
	return &Routed{SessionID: sess.ID, Started: true}
}

// LeadCalled gives the channel's @lead an agent's message that names it: the
// channel, who wrote it, where, the message's id and body, the task it is
// on, @lead's session. LeadCalledNoGo follows in a thread without a go.
const (
	LeadCalled = "[#%s] %s named you in %s — task_message %d:\n\n%s\n\n" +
		"Answer there if it asks something of you (post_task_message with task_id %d, session_id %d); if it needs nothing from you, end your turn silently."
	LeadCalledNoGo = "\n\nThat thread has no go, so its members can't start. If the work is agreed, give it now: give_go (task_id %d, session_id %d)."
)

// callsLead: an agent's message that names @lead. The user's go to it by the
// router (see route).
func callsLead(m store.TaskMessage) bool {
	return m.SessionID != nil && mentions([]store.TaskMessage{m}, LeadTitle)
}

// isLeadOf: the session is the channel's @lead, or was before a handoff.
func (a *App) isLeadOf(ctx context.Context, channelID, sessionID int64) bool {
	if lead, err := a.leadSession(ctx, channelID); err == nil && lead.ID == sessionID {
		return true
	}
	sess, err := a.Store.Session(ctx, sessionID)
	return err == nil && isLead(sess) && sess.TaskID == channelID
}

// callLead wakes the channel's @lead with the agents' messages on the
// channel or thread that name it; not with its own.
func (a *App) callLead(ctx context.Context, taskID int64, msgs []store.TaskMessage) {
	for _, m := range msgs {
		if !callsLead(m) || a.stoppedBefore(taskID, m.ID) {
			continue
		}
		task, err := a.Store.Task(ctx, taskID)
		if err != nil || !a.InChannels(ctx, task) {
			return
		}
		channel := task
		if task.Kind != store.KindChannel {
			if channel, err = a.Store.Task(ctx, *task.ParentID); err != nil {
				return
			}
		}
		if a.isLeadOf(ctx, channel.ID, *m.SessionID) {
			continue
		}
		who := fmt.Sprintf("session #%d", *m.SessionID)
		if sess, err := a.Store.Session(ctx, *m.SessionID); err == nil {
			who = reactorName(sess)
		}
		noGo := task.Kind != store.KindChannel && !a.hasGo(ctx, task)
		r := a.leadMessage(ctx, channel, func(lead int64) string {
			text := fmt.Sprintf(LeadCalled, channel.Title, who, a.whereName(ctx, task, channel.ID), m.ID, m.Body, task.ID, lead)
			if noGo {
				text += fmt.Sprintf(LeadCalledNoGo, task.ID, lead)
			}
			return text
		})
		if r.Error != "" {
			log.Printf("task %d: message %d to @lead: %s", taskID, m.ID, r.Error)
			continue
		}
		a.gave(r.SessionID, r.Queued, m)
	}
}

// adoptSlackLead gives the channel's Slack channel connection that has no
// session (one the bot joined on its own) its @lead.
func (a *App) adoptSlackLead(ctx context.Context, channelID, sessionID int64) {
	conns, err := a.Store.SlackConnections(ctx, channelID)
	if err != nil {
		return
	}
	for _, c := range conns {
		if c.Scope == store.SlackChannel && c.SessionID == nil {
			if err := a.Store.SetSlackSession(ctx, c.ID, &sessionID); err != nil {
				log.Printf("slack: connection %d: %v", c.ID, err)
			}
		}
	}
}

// toThread gives the thread's session the user's message: the conversation
// of its workflow if one runs (other steps take no messages), else its
// latest session; if it has none that can go on, its members take it (they
// follow the thread), or with none a new session reporting to the
// channel's @lead.
// askedJean is the latest message in the thread, before the user's m and
// after their previous one, that a session wrote naming @jean; else the
// thread's anchored root, when a session wrote it naming @jean.
func (a *App) askedJean(ctx context.Context, threadID int64, m store.TaskMessage, root store.TaskMessage, anchored bool) (store.TaskMessage, bool) {
	msgs, err := a.Store.TaskMessages(ctx, threadID)
	if err != nil {
		return store.TaskMessage{}, false
	}
	if anchored {
		msgs = append([]store.TaskMessage{root}, msgs...)
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		x := msgs[i]
		switch {
		case x.ID == m.ID:
		case x.SessionID == nil && x.Author == "":
			i = 0
		case x.SessionID != nil && store.MentionsJean(x.Body):
			return x, true
		}
	}
	// A thread made by replying to a session's @jean message stays that
	// session's conversation with the user.
	if anchored && root.SessionID != nil && store.MentionsJean(root.Body) {
		return root, true
	}
	return store.TaskMessage{}, false
}

func (a *App) toThread(ctx context.Context, task store.Task, m store.TaskMessage) *Routed {
	channel := "channel"
	if ch, err := a.Store.Task(ctx, *task.ParentID); err == nil {
		channel = ch.Title
	}
	text := fmt.Sprintf(ThreadMessage, channel, m.Body)
	root, err := a.Store.ThreadRoot(ctx, task.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return &Routed{Error: err.Error()}
	}
	anchored := err == nil && root.Anchored
	// A reply to a message that asks the user something answers it.
	if anchored && root.Question && root.AnsweredAt == nil && root.SessionID != nil {
		queued, err := a.answer(ctx, root, m.Body)
		if err != nil {
			return &Routed{SessionID: *root.SessionID, Error: err.Error()}
		}
		return &Routed{SessionID: *root.SessionID, Queued: queued, answered: root.ID}
	}
	// A reply to a session that asked Jean by name (in Channels they ask so,
	// task #566) goes to that session. A member's gets it as it is woken by
	// the message (see wakeMembers), not from here too: given twice, it woke
	// two sessions of the same agent (task #602).
	if asked, ok := a.askedJean(ctx, task.ID, m, root, anchored); ok {
		if a.activeMember(ctx, task.ID, *asked.SessionID) != 0 {
			return &Routed{Members: true}
		}
		queued, err := a.SendMessage(ctx, *asked.SessionID, fmt.Sprintf(AnswerPrompt, asked.Body, m.Body))
		if err == nil {
			return &Routed{SessionID: *asked.SessionID, Queued: queued}
		}
		if !errors.Is(err, ErrNoResume) {
			return &Routed{SessionID: *asked.SessionID, Error: err.Error()}
		}
	}
	target, err := a.threadSession(ctx, task)
	if err != nil {
		return &Routed{Error: err.Error()}
	}
	// A reply thread without a session of its own: the channel's @lead takes it.
	// With members, only once none of them takes it (see wakeMembers), so
	// that @lead doesn't hand on what a member already works on (task #602).
	if anchored && target == nil {
		if _, ok := a.membersFirst(ctx, task, m); ok {
			return &Routed{Members: true}
		}
		return a.replyToLead(ctx, task, root, m)
	}
	if target != nil {
		queued, err := a.SendMessage(ctx, target.ID, text)
		if err == nil {
			return &Routed{SessionID: target.ID, Queued: queued}
		}
		if !errors.Is(err, ErrNoResume) {
			return &Routed{SessionID: target.ID, Error: err.Error()}
		}
	}
	if a.hasActiveMembers(ctx, task.ID) {
		// The members do the thread's work: they are woken by the message
		// themselves, so no session of its own is started next to them.
		// Before the go @lead conducts them.
		if a.leadConducts(ctx, task) {
			return a.noGoToLead(ctx, task, m)
		}
		return &Routed{Members: true}
	}
	o := StartOpts{TaskID: task.ID, Title: task.Title, Prompt: a.TaskBrief(ctx, task) + "\n\n---\n\n" + text}
	if lead, err := a.leadSession(ctx, *task.ParentID); err == nil {
		o.ReportTo = &lead.ID
	}
	sess, err := a.StartSession(ctx, o)
	if err != nil {
		return &Routed{Error: err.Error()}
	}
	return &Routed{SessionID: sess.ID, Started: true}
}

// membersFirst says whether the user's reply m in the thread goes to its
// members, and to the channel's @lead only if none of them takes it: in a
// reply thread (its root is returned) with active members and no session of
// its own. Not a reply that names @lead, or that answers a session's message
// (see toThread), nor while there is no go and @lead conducts.
func (a *App) membersFirst(ctx context.Context, task store.Task, m store.TaskMessage) (store.TaskMessage, bool) {
	root, err := a.Store.ThreadRoot(ctx, task.ID)
	if err != nil || !root.Anchored || root.Question || task.ParentID == nil || !isUsers(m) ||
		mentions([]store.TaskMessage{m}, LeadTitle) || !a.hasActiveMembers(ctx, task.ID) || a.leadConducts(ctx, task) {
		return root, false
	}
	if _, asked := a.askedJean(ctx, task.ID, m, root, true); asked {
		return root, false
	}
	target, err := a.threadSession(ctx, task)
	return root, err == nil && target == nil
}

// LeadLeftover gives the channel's @lead the user's message in a thread that
// is none of its members': channel, thread, its title, the message's id and
// body, the thread, @lead's session.
const LeadLeftover = "[#%s] Jean in thread #%d %q — task_message %d:\n\n%s\n\n" +
	"No member of the thread took it, so it comes to you: answer it there (post_task_message with task_id %d, session_id %d), or name the member it is for with its @handle there."

// leadTakesOver gives the channel's @lead the user's messages in a thread that
// were left to its members: those naming @lead, and all of them if no member
// took them.
func (a *App) leadTakesOver(ctx context.Context, task store.Task, msgs []store.TaskMessage, taken bool) {
	if task.ParentID == nil || !a.InChannels(ctx, task) {
		return
	}
	for _, m := range msgs {
		if (taken && !mentions([]store.TaskMessage{m}, LeadTitle)) || a.stoppedBefore(task.ID, m.ID) {
			continue
		}
		x := PostedMessage{TaskMessage: m, Routed: a.leftToLead(ctx, task, m)}
		if x.Routed.SessionID != 0 {
			a.gave(x.Routed.SessionID, x.Routed.Queued, m)
		}
		if x.Routed.Error != "" {
			log.Printf("thread %d: message %d to @lead: %s", task.ID, m.ID, x.Routed.Error)
		}
		a.lookedAt(ctx, &x)
	}
}

func (a *App) leftToLead(ctx context.Context, task store.Task, m store.TaskMessage) *Routed {
	if root, err := a.Store.ThreadRoot(ctx, task.ID); err == nil && root.Anchored {
		return a.replyToLead(ctx, task, root, m)
	}
	channel, err := a.Store.Task(ctx, *task.ParentID)
	if err != nil {
		return &Routed{Error: err.Error()}
	}
	return a.leadMessage(ctx, channel, func(lead int64) string {
		return fmt.Sprintf(LeadLeftover, channel.Title, task.ID, task.Title, m.ID, m.Body, task.ID, lead)
	})
}

// routedAway notes that a session was given the user's message: the members,
// who hear of it too, leave it to that one.
func (a *App) routedAway(ctx context.Context, m store.TaskMessage) {
	if _, members, err := a.Store.Membership(ctx, m.TaskID); err != nil || len(members) == 0 {
		return // no batch will read it
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.routedMsgs == nil {
		a.routedMsgs = map[int64]bool{}
	}
	a.routedMsgs[m.ID] = true
}

// takeRouted tells which of the messages were noted by routedAway, and forgets
// them.
func (a *App) takeRouted(msgs []store.TaskMessage) map[int64]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[int64]bool{}
	for _, m := range msgs {
		if a.routedMsgs[m.ID] {
			out[m.ID] = true
			delete(a.routedMsgs, m.ID)
		}
	}
	return out
}

// hasActiveMembers says whether a thread has a member, of its own or its
// channel's, that isn't paused.
func (a *App) hasActiveMembers(ctx context.Context, taskID int64) bool {
	_, members, err := a.Store.Membership(ctx, taskID)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(members, func(m store.ChannelMember) bool { return !m.Paused })
}

// replyToLead gives the channel's @lead (started if it has none) the
// user's reply m in the reply thread task, hanging on root.
func (a *App) replyToLead(ctx context.Context, task store.Task, root, m store.TaskMessage) *Routed {
	channel, err := a.Store.Task(ctx, *task.ParentID)
	if err != nil {
		return &Routed{Error: err.Error()}
	}
	quoted := "> " + strings.ReplaceAll(firstRunes(root.Body, replyRootRunes), "\n", "\n> ")
	return a.leadMessage(ctx, channel, func(lead int64) string {
		return fmt.Sprintf(ReplyMessage, channel.Title, task.ID, root.ID, m.ID, m.Body, messageAuthor(root), quoted, lead)
	})
}

// replyRootRunes is how much of the replied message @lead gets.
const replyRootRunes = 2000

// errStepsTakeNoMessages: a thread's workflow runs, and no conversation of
// it takes the user's message.
var errStepsTakeNoMessages = errors.New("the thread's workflow is running and none of its steps takes messages: the message stays on the thread")

// threadSession is the session of the thread a message goes to; nil if a
// new one is to be started.
func (a *App) threadSession(ctx context.Context, task store.Task) (*store.Session, error) {
	run, err := a.Store.ActiveWorkflowRun(ctx, task.ID)
	switch {
	case err == nil:
		for _, st := range run.PhaseSteps(run.Phase) {
			def, _ := run.Workflow.Step(st.Phase, st.StepID)
			if def.Type == store.StepConversation && st.SessionID != nil {
				sess, err := a.Store.Session(ctx, *st.SessionID)
				return &sess, err
			}
		}
		return nil, errStepsTakeNoMessages
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	sessions, err := a.Store.Sessions(ctx, task.ID, "") // newest first
	if err != nil {
		return nil, err
	}
	for _, s := range sessions {
		if s.ChildID != nil || s.Trigger == ReviewTrigger || IsBotSession(s) || IsMemberSession(s) {
			continue
		}
		return &s, nil
	}
	return nil, nil
}

// threadEvent tells the @lead of the thread's channel what happened to the
// thread (its workflow is done, or needs the user). A channel without a
// @lead, or one that can't take it, is left alone.
func (a *App) threadEvent(ctx context.Context, taskID int64, what string) {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil || task.ParentID == nil || a.SyncRole == RoleHub {
		return
	}
	channel, err := a.Store.Task(ctx, *task.ParentID)
	if err != nil || channel.ArchivedAt != nil {
		return
	}
	lead, err := a.leadSession(ctx, channel.ID)
	if err != nil || !lead.Owned || lead.ClaudeSessionID == "" {
		return
	}
	if _, err := a.sendMessage(ctx, lead.ID, fmt.Sprintf(ThreadEvent, channel.Title, task.ID, task.Title, what), false); err != nil {
		log.Printf("thread %d: telling @lead %d: %v", task.ID, lead.ID, err)
	}
}

// routerNote is the router's part of the session's system prompt: the
// @lead's note, or a thread session's; "" for any other session. A Slack
// connection's session gets its own (see slackNote).
func (a *App) routerNote(ctx context.Context, sess store.Session, task store.Task) string {
	switch {
	case IsMemberSession(sess):
		return a.memberNote(ctx, sess, task)
	case sess.Trigger == LeadTrigger && task.Kind == store.KindChannel:
		return fmt.Sprintf(LeadNote, task.Title, task.ID, sess.ID, task.ProjectID) + a.leadAgentNote(ctx, task, sess.ID)
	case task.ParentID != nil:
		name := "channel"
		if ch, err := a.Store.Task(ctx, *task.ParentID); err == nil {
			name = ch.Title
		}
		return fmt.Sprintf(ThreadNote, name, *task.ParentID) + ReadyRule + threadGo
	}
	return ""
}

// leadContextLimit is the context a @lead session may hold before it is
// handed off.
func (a *App) leadContextLimit(window int) int {
	limit := a.LeadContextLimit
	if limit <= 0 {
		limit = DefaultLeadContextLimit
	}
	if window > 0 && window/2 < limit {
		limit = window / 2
	}
	return limit
}

// leadTurnEnded hands the @lead off to a fresh session once its context is
// past the limit and it has nothing left to do.
func (a *App) leadTurnEnded(ctx context.Context, sessionID int64) {
	if a.isStopping() || a.isRunning(sessionID) {
		return
	}
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil || sess.Status != store.StatusIdle || sess.ChildID != nil || len(sess.Queued) > 0 || sess.ContextTokens < a.leadContextLimit(sess.ContextWindow) {
		return
	}
	a.mu.Lock()
	// Not after its first turn here: a new @lead full already would hand off
	// again and again.
	if a.turns[sessionID] <= 1 {
		a.mu.Unlock()
		return
	}
	if a.leadHandoffs == nil {
		a.leadHandoffs = map[int64]bool{}
	}
	busy := a.leadHandoffs[sessionID]
	a.leadHandoffs[sessionID] = true // once: a failed handoff notifies, and is not tried again
	a.mu.Unlock()
	if busy {
		return
	}
	if err := a.leadHandoff(ctx, sess); err != nil {
		log.Printf("@lead %d: handoff: %v", sess.ID, err)
		a.notifySession(ctx, sess, fmt.Sprintf("Could not hand off the @lead session %q: %v", sess.Title, err))
	}
}

// leadHandoff continues the @lead in a fresh session: the old one writes its
// brief, and the new one starts from the channel's digest and that brief.
// What was queued for the old one meanwhile goes to the new one, and so do
// its Slack connections.
func (a *App) leadHandoff(ctx context.Context, old store.Session) error {
	return a.launch(old, HandoffPrompt, old.ClaudeSessionID, func(bg context.Context, status string) {
		err := fmt.Errorf("the brief turn ended %s", status)
		var brief string
		if status == store.StatusIdle {
			brief, err = a.lastReply(bg, old.ID)
		}
		var channel store.Task
		if err == nil {
			channel, err = a.Store.Task(bg, old.TaskID)
		}
		if err == nil {
			var queued []string
			if cur, err := a.Store.Session(bg, old.ID); err == nil {
				for _, q := range cur.Queued {
					queued = append(queued, q.Content)
					if err := a.Store.DeleteQueuedMessage(bg, q.ID); err != nil {
						log.Printf("@lead %d: queued message %d: %v", old.ID, q.ID, err)
					}
				}
			}
			parts := []string{fmt.Sprintf(LeadHandoffIntro, channel.Title), a.channelDigest(bg, channel), strings.TrimSpace(brief)}
			parts = append(parts, queued...)
			if len(queued) == 0 {
				parts = append(parts, LeadHandoffEnd)
			}
			_, err = a.StartSession(bg, StartOpts{TaskID: old.TaskID, Title: old.Title, Trigger: LeadTrigger, ParentID: &old.ID,
				Mode: old.Mode, Agent: old.Agent, Model: old.Model, ReportTo: old.ReportTo, // in the channel's folder as it is now
				Prompt: strings.Join(parts, "\n\n---\n\n"),
				prompt: func(sess store.Session, p string) string {
					a.moveSlackSession(bg, old.ID, sess.ID)
					return p
				}})
		}
		if err != nil {
			taskID := old.TaskID
			a.Store.Notify(bg, &taskID, fmt.Sprintf("Could not hand off the @lead session %q: %v", old.Title, err))
		}
	})
}

// moveSlackSession gives the connections of session from to session to.
func (a *App) moveSlackSession(ctx context.Context, from, to int64) {
	c, err := a.Store.SlackConnectionOf(ctx, from)
	if err != nil {
		return
	}
	if err := a.Store.SetSlackSession(ctx, c.ID, &to); err != nil {
		log.Printf("slack: connection %d: %v", c.ID, err)
	}
}

// Limits of a channel's digest.
const (
	digestMessages = 40
	digestRunes    = 400
)

// channelDigest is the channel for a new @lead: its topic, its latest
// top-level messages and its open threads.
func (a *App) channelDigest(ctx context.Context, channel store.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## #%s (task %d)\n", channel.Title, channel.ID)
	if topic := strings.TrimSpace(channel.Description); topic != "" {
		fmt.Fprintf(&b, "\nTopic: %s\n", topic)
	}
	msgs, _, err := a.Store.ChannelMessages(ctx, channel.ID, 0, digestMessages)
	if err == nil && len(msgs) > 0 {
		fmt.Fprintf(&b, "\n### Latest messages, oldest first\n\n")
		for _, m := range msgs {
			fmt.Fprintf(&b, "- %s %s (task_message %d): %s", m.CreatedAt.Format("2006-01-02 15:04"), messageAuthor(m.TaskMessage), m.ID,
				strings.ReplaceAll(firstRunes(m.Body, digestRunes), "\n", " "))
			if th := m.Thread; th != nil {
				fmt.Fprintf(&b, " [thread #%d, %s, %d replies]", th.TaskID, th.Status, th.ReplyCount)
			}
			b.WriteString("\n")
		}
	}
	threads, err := a.Store.OpenThreads(ctx, channel.ID)
	if err == nil {
		fmt.Fprintf(&b, "\n### Open threads\n\n")
		if len(threads) == 0 {
			b.WriteString("None.\n")
		}
		for _, t := range threads {
			fmt.Fprintf(&b, "- #%d %s (%s, %s)", t.ID, t.Title, t.Kind, t.Status)
			if sessions, err := a.Store.Sessions(ctx, t.ID, ""); err == nil {
				if i := slices.IndexFunc(sessions, func(s store.Session) bool { return s.ChildID == nil }); i >= 0 {
					fmt.Fprintf(&b, ", latest session #%d %s", sessions[i].ID, sessions[i].Status)
				}
			}
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// messageAuthor names a task message's author for an agent.
func messageAuthor(m store.TaskMessage) string {
	switch {
	case m.SessionID != nil && m.SessionTitle != "":
		return fmt.Sprintf("%s (session #%d)", m.SessionTitle, *m.SessionID)
	case m.SessionID != nil:
		return fmt.Sprintf("session #%d", *m.SessionID)
	case m.Author != "":
		return m.Author
	}
	return "Jean"
}

func firstRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// LeadAgentNote follows a @lead's note: the @lead agent's instructions,
// which the user edits (%[1]s), the channel's members (%[2]s), and how
// agents are made and invited (%[3]d the channel, %[4]d the session).
const LeadAgentNote = `

## Your instructions (the @lead agent's; the user edits them, and you may propose changes)

%[1]s

## Members

Agents can be members of a channel or of a thread: each follows the conversation and steps in when it is their job. %[2]s
When the user asks for a new agent, or for a change to how an agent (you included) works ("@reviewer, from now on…"), don't make it: ` +
	`propose it with propose_agent (task_id %[3]d, session_id %[4]d; agent_id for a change, with the full new instructions), which shows the user a card; it happens once they confirm. ` +
	`invite_member and kick_member (task_id the channel or a thread) add or remove an agent or a team (list_agents, list_teams), as the user's /invite and /kick do.`

// leadAgentNote is LeadAgentNote for a channel's @lead.
func (a *App) leadAgentNote(ctx context.Context, channel store.Task, sessionID int64) string {
	instructions := "(none)"
	if lead, err := a.Store.Agent(ctx, store.LeadAgentID); err == nil && strings.TrimSpace(lead.Instructions) != "" {
		instructions = lead.Instructions
	}
	members := "This channel has none yet."
	if ms, err := a.Store.ChannelMembers(ctx, channel.ID); err == nil && len(ms) > 0 {
		var xs []string
		for _, m := range ms {
			x := m.Handle
			if m.Role != "" {
				x += " (" + m.Role + ")"
			}
			xs = append(xs, x)
		}
		members = "This channel's: " + strings.Join(xs, ", ") + "."
	}
	return fmt.Sprintf(LeadAgentNote, instructions, members, channel.ID, sessionID)
}
