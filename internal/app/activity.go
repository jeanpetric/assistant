package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jeanpetric/assistant/internal/store"
)

// ErrBadMessage: a task message the thread cannot take, e.g. an answer to
// something that is not an open question of the task.
var ErrBadMessage = errors.New("bad task message")

// ActivityNote follows the session prompt on every turn of a session on a
// task: how its agent keeps the task's activity thread.
const ActivityNote = activityHead +
	`When you need the user's decision, post it as a question (question: true) and end your turn instead of guessing: their answer comes as your next message.`

// ChannelsActivityNote is the ActivityNote of a session in Channels (a
// channel or one of its threads; see InChannels): there no question waits on
// the user, who is asked by name (@jean), as in Slack.
const ChannelsActivityNote = activityHead + JeanNote

// JeanNote is how a session in Channels asks the user.
const JeanNote = `When you need the user's decision, ask him by name in a normal message: write @jean in it (post_task_message without question), which pings him, and end your turn instead of guessing; nothing waits on him, and his reply in the thread comes as your next message.`

const activityHead = `This task has an activity thread: a short chat between its agent sessions and the user, which get_task returns as activity; read it before you start. ` +
	`At the end of every turn, and whenever you hand work over to another session, post one short message on it with post_task_message (task_id %d, session_id %d): ` +
	`what you did or passed on, in 1-3 sentences like on Slack; the details stay in this session. `

// AnswerPrompt continues the session that asked a question on the thread
// with the user's answer.
const AnswerPrompt = "The user answered your question on the task's activity thread (%q):\n\n%s"

// PostedMessage is a message added to a task's thread and, for the user's,
// the question it answered and whether the answer waits in the asking
// session's queue. Slack is how it went to the task's Slack connection, if
// the task has one.
type PostedMessage struct {
	store.TaskMessage
	AnsweredID *int64     `json:"answered_id"`
	Queued     bool       `json:"queued"`
	Slack      *SlackSent `json:"slack,omitempty"`
	// Routed: where the user's message on a channel or a thread went (see route).
	Routed *Routed `json:"routed,omitempty"`
	// Stop: the user's message stopped the work ("čekaj"); Stopped: whose.
	Stop    bool     `json:"stop,omitempty"`
	Stopped []string `json:"stopped,omitempty"`
	// Note: what the session that posted should know (see NoGoNote).
	Note string `json:"note,omitempty"`
}

// PostOpts are a task message's options: the question the user's answers
// (0: the task's latest open one), and where in Slack it goes (see
// slackTarget for which connection): in the thread of the task message
// ReplyTo, or TopLevel. Neither: a thread connection's thread; for a
// channel's, the thread of the latest Slack message that went to the posting
// session, else top level.
type PostOpts struct {
	AnswerTo int64
	ReplyTo  int64
	TopLevel bool
	pinged   bool // the message in Channels was settled and Jean pinged already
}

// PostTaskMessage adds a message to the task's activity thread.
//
// From a session (SessionID set), a question flags the session as waiting
// for the user and notifies them. From the user, the message answers the
// question o.AnswerTo (0: the task's latest open one, if any): it goes to
// the session that asked as its next message, queued while it works, and
// the question is answered. With no open question it only stays on the
// thread.
//
// The user's message on a channel or a thread that answers no question goes
// to the session that takes it (see route): the channel's @lead, the
// thread's session.
//
// A session's message on a channel that goes to no Slack connection answers
// the user's latest message there: it goes into that message's thread (see
// answerInThread), unless o.TopLevel.
//
// On a task connected to Slack the message goes there too, unless it came
// from Slack (Author set); see PostOpts for where. Failing to post it leaves
// it on the thread and shows in the connection's Slack status.
func (a *App) PostTaskMessage(ctx context.Context, m store.TaskMessage, o PostOpts) (PostedMessage, error) {
	if m.SessionID == nil {
		a.posting.Add(1)
		defer a.posting.Add(-1)
	}
	m.Body = strings.TrimSpace(m.Body)
	if m.Body == "" {
		return PostedMessage{}, fmt.Errorf("%w: body is required", ErrBadMessage)
	}
	task, err := a.Store.Task(ctx, m.TaskID)
	if err != nil {
		return PostedMessage{}, err
	}
	// In Channels a session asks the user by name, as in Slack: its question
	// is a plain message that names him (a workflow's step or fixer still
	// asks), and any of its messages that names him pings him once (the
	// first post, not again on the way to a thread).
	ping := false
	if m.SessionID != nil && !o.pinged && a.InChannels(ctx, task) {
		if m.Question && !a.workflowSession(ctx, *m.SessionID) {
			m.Question, m.Body = false, tagJean(m.Body)
		}
		ping, o.pinged = store.MentionsJean(m.Body), true
	}
	x, err := a.postTaskMessageIn(ctx, task, m, o)
	if err == nil && ping {
		a.pingJean(ctx, *m.SessionID, m.Body)
	}
	if err == nil {
		x.Note = a.noGoNote(ctx, x.TaskMessage)
	}
	return x, err
}

// postTaskMessageIn is PostTaskMessage once a message in Channels is settled.
func (a *App) postTaskMessageIn(ctx context.Context, task store.Task, m store.TaskMessage, o PostOpts) (PostedMessage, error) {
	if isUsers(m) {
		if err := a.checkNotArchived(ctx, m.TaskID); err != nil {
			return PostedMessage{}, err
		}
	}
	to, err := a.slackTarget(ctx, m, o)
	if err != nil {
		return PostedMessage{}, err
	}
	// An archived channel gets no new threads: a session's message there
	// stays at the top.
	if m.SessionID != nil && task.Kind == store.KindChannel && to == nil && !o.TopLevel && task.ArchivedAt == nil {
		root, err := a.Store.LatestUserMessage(ctx, task.ID)
		if err == nil {
			return a.answerInThread(ctx, root, m)
		}
		if !errors.Is(err, store.ErrNotFound) {
			return PostedMessage{}, err
		}
	}
	x, err := a.postTaskMessage(ctx, m, o.AnswerTo)
	if err == nil && to != nil {
		x.Slack = a.postSlack(ctx, *to, x.TaskMessage)
	}
	// The user's message that answers no question goes to the channel's
	// @lead, or the thread's session.
	switch {
	case err != nil || m.SessionID != nil || m.Author != "":
	case x.AnsweredID != nil:
		a.routedAway(ctx, x.TaskMessage)
		a.lookedAt(ctx, &x)
	default:
		a.passOn(ctx, &x)
	}
	return x, err
}

// answerInThread posts a session's message on a channel in the thread of
// root, the user's message it answers, so the channel keeps one message per
// idea and the talk about it goes on in its thread: a message without a
// thread gets one (see Store.StartReplyThread), with this as its first
// message.
func (a *App) answerInThread(ctx context.Context, root store.TaskMessage, m store.TaskMessage) (PostedMessage, error) {
	if root.ThreadTaskID != nil {
		m.TaskID = *root.ThreadTaskID
		return a.PostTaskMessage(ctx, m, PostOpts{pinged: true})
	}
	sess, err := a.Store.Session(ctx, *m.SessionID)
	if errors.Is(err, store.ErrNotFound) {
		return PostedMessage{}, fmt.Errorf("%w: unknown session_id", ErrBadMessage)
	} else if err != nil {
		return PostedMessage{}, err
	}
	r, err := a.Store.StartReplyThread(ctx, root.ID, store.TaskMessage{SessionID: m.SessionID, Body: m.Body, Question: m.Question})
	if err != nil {
		return PostedMessage{}, err
	}
	if r.Reply == nil {
		m.TaskID = r.TaskID
		return a.PostTaskMessage(ctx, m, PostOpts{pinged: true})
	}
	out := PostedMessage{TaskMessage: *r.Reply}
	if m.Question {
		return out, a.askedBy(ctx, sess, m.Body)
	}
	return out, nil
}

// routed records where the router passed the user's message on; one that
// answered the open question of a reply thread's root (see toThread) is an
// answer.
func (x *PostedMessage) routed(r *Routed) {
	if r != nil && r.answered != 0 && r.Error == "" {
		x.AnsweredID, x.Queued = &r.answered, r.Queued
		return
	}
	x.Routed = r
}

// ThreadReply is a reply in thread to a channel's message: the thread it
// went to and the reply as posted there.
type ThreadReply struct {
	TaskID  int64         `json:"task_id"`
	Message PostedMessage `json:"message"`
}

// ReplyInThread replies in thread to the channel's message msgID, as in
// Slack: the user's reply (m.SessionID nil) or a session's. A message
// without a thread gets one, with the reply as its first message (see
// Store.StartReplyThread): the user's goes where the router sends it (see
// toThread), and nothing goes to Slack. On a message with a thread the reply
// is posted there as any (see PostTaskMessage).
func (a *App) ReplyInThread(ctx context.Context, msgID int64, m store.TaskMessage) (ThreadReply, error) {
	if m.SessionID == nil {
		a.posting.Add(1)
		defer a.posting.Add(-1)
	}
	m.Body = strings.TrimSpace(m.Body)
	if m.Body == "" {
		return ThreadReply{}, fmt.Errorf("%w: body is required", ErrBadMessage)
	}
	if m.SessionID != nil {
		if _, err := a.Store.Session(ctx, *m.SessionID); errors.Is(err, store.ErrNotFound) {
			return ThreadReply{}, fmt.Errorf("%w: unknown session_id", ErrBadMessage)
		} else if err != nil {
			return ThreadReply{}, err
		}
	}
	if root, err := a.Store.TaskMessage(ctx, msgID); err == nil {
		if err := a.checkNotArchived(ctx, root.TaskID); err != nil {
			return ThreadReply{}, err
		}
	}
	r, err := a.Store.StartReplyThread(ctx, msgID, store.TaskMessage{SessionID: m.SessionID, Body: m.Body})
	if err != nil {
		return ThreadReply{}, err
	}
	out := ThreadReply{TaskID: r.TaskID}
	if r.Reply == nil {
		out.Message, err = a.PostTaskMessage(ctx, store.TaskMessage{TaskID: r.TaskID, SessionID: m.SessionID, Body: m.Body}, PostOpts{})
		return out, err
	}
	out.Message.TaskMessage = *r.Reply
	out.Message.Note = a.noGoNote(ctx, *r.Reply)
	if m.SessionID != nil && store.MentionsJean(m.Body) {
		if task, err := a.Store.Task(ctx, r.TaskID); err == nil && a.InChannels(ctx, task) {
			a.pingJean(ctx, *m.SessionID, m.Body)
		}
	}
	if m.SessionID == nil {
		a.passOn(ctx, &out.Message)
	}
	return out, nil
}

// checkNotArchived refuses a message to an archived channel or one of its
// threads: read-only until the channel is unarchived, as in Slack.
func (a *App) checkNotArchived(ctx context.Context, taskID int64) error {
	name, archived, err := a.Store.ArchivedChannel(ctx, taskID)
	if err != nil || !archived {
		return err
	}
	return fmt.Errorf("%w: #%s is archived: unarchive it to post", ErrBadMessage, name)
}

// JeanHandle is the user's handle in Channels: writing it notifies him.
const JeanHandle = store.JeanHandle

func (a *App) postTaskMessage(ctx context.Context, m store.TaskMessage, answerTo int64) (PostedMessage, error) {
	if m.SessionID != nil {
		if answerTo != 0 {
			return PostedMessage{}, fmt.Errorf("%w: only the user answers questions", ErrBadMessage)
		}
		sess, err := a.Store.Session(ctx, *m.SessionID)
		if errors.Is(err, store.ErrNotFound) {
			return PostedMessage{}, fmt.Errorf("%w: unknown session_id", ErrBadMessage)
		} else if err != nil {
			return PostedMessage{}, err
		}
		x, err := a.Store.AddTaskMessage(ctx, m)
		if err != nil || !m.Question {
			return PostedMessage{TaskMessage: x}, err
		}
		return PostedMessage{TaskMessage: x}, a.askedBy(ctx, sess, m.Body)
	}

	m.Question = false // only agents ask
	var q store.TaskMessage
	var err error
	if answerTo != 0 {
		q, err = a.Store.TaskMessage(ctx, answerTo)
		if err == nil && (q.TaskID != m.TaskID || !q.Question || q.AnsweredAt != nil) {
			err = store.ErrNotFound
		}
		if errors.Is(err, store.ErrNotFound) {
			return PostedMessage{}, fmt.Errorf("%w: answer_to is not an open question of the task", ErrBadMessage)
		}
	} else if q, err = a.Store.OpenQuestion(ctx, m.TaskID); errors.Is(err, store.ErrNotFound) {
		if err := a.Store.AnswerQuestionsWithoutSession(ctx, m.TaskID); err != nil {
			return PostedMessage{}, err
		}
		x, err := a.Store.AddTaskMessage(ctx, m)
		return PostedMessage{TaskMessage: x}, err
	}
	if err != nil {
		return PostedMessage{}, err
	}
	out := PostedMessage{AnsweredID: &q.ID}
	if out.Queued, err = a.answer(ctx, q, m.Body); err != nil {
		return PostedMessage{}, err
	}
	// A question no session asked (a held thread's) is answered by any
	// reply of the user's, though the reply goes to no one there.
	if err := a.Store.AnswerQuestionsWithoutSession(ctx, m.TaskID); err != nil {
		return out, err
	}
	out.TaskMessage, err = a.Store.AddTaskMessage(ctx, m)
	return out, err
}

// askedBy flags the session as waiting for the user's answer to its
// question and notifies them.
func (a *App) askedBy(ctx context.Context, sess store.Session, body string) error {
	if err := a.Store.SetSessionNeedsInput(ctx, sess.ID, "asked a question on the task"); err != nil {
		return err
	}
	a.notifySession(ctx, sess, fmt.Sprintf("Question from %q: %s", sess.Title, body))
	return nil
}

// answer marks the question q answered with body and gives the session
// that asked it the answer as its next message (queued: it waits while the
// session works). Answered before the session gets it, so its turn ends with
// nothing open; a session that cannot take the answer leaves the question
// open again.
func (a *App) answer(ctx context.Context, q store.TaskMessage, body string) (queued bool, err error) {
	var asker *store.Session
	if q.SessionID != nil {
		sess, err := a.Store.Session(ctx, *q.SessionID)
		if err == nil {
			err = own(sess)
		}
		if err != nil {
			return false, err
		}
		asker = &sess
	}
	if err := a.Store.SetQuestionAnswered(ctx, q.ID, true); err != nil {
		return false, err
	}
	if asker == nil {
		return false, nil
	}
	sess := *asker
	err = a.Store.SetSessionNeedsInput(ctx, sess.ID, "")
	if err == nil {
		if queued, err = a.SendMessage(ctx, sess.ID, fmt.Sprintf(AnswerPrompt, q.Body, body)); err != nil {
			a.Store.SetSessionNeedsInput(ctx, sess.ID, sess.NeedsInput)
		}
	}
	if err != nil {
		a.Store.SetQuestionAnswered(ctx, q.ID, false)
		return false, err
	}
	return queued, nil
}

// waitsForAnswer reports whether the session asked a question on its task's
// thread that the user has yet to answer.
func (a *App) waitsForAnswer(ctx context.Context, sessionID int64) bool {
	open, err := a.Store.HasOpenQuestion(ctx, sessionID)
	return err == nil && open
}

// InChannels reports whether the task is a channel or one of its threads,
// where the user is asked with @jean rather than with a question.
func (a *App) InChannels(ctx context.Context, task store.Task) bool {
	if task.Kind == store.KindChannel {
		return true
	}
	if task.ParentID == nil {
		return false
	}
	parent, err := a.Store.Task(ctx, *task.ParentID)
	return err == nil && parent.Kind == store.KindChannel
}

// inChannel reports whether the session is on a task in Channels and no
// workflow's step or fixer: there no question waits on the user (see
// PostTaskMessage), and a turn that ends asking leaves no needs_input. A
// workflow's session keeps its questions, which its run waits on by design.
func (a *App) inChannel(ctx context.Context, sess store.Session) bool {
	if sess.TaskID == 0 || sess.Trigger == WorkflowTrigger {
		return false
	}
	t, err := a.Store.Task(ctx, sess.TaskID)
	return err == nil && a.InChannels(ctx, t)
}

// workflowSession reports whether the session is a workflow's step or
// fixer, which asks the user with questions even in Channels.
func (a *App) workflowSession(ctx context.Context, id int64) bool {
	sess, err := a.Store.Session(ctx, id)
	return err == nil && sess.Trigger == WorkflowTrigger
}

// MentionedYou joins who named the user (@jean) and the message in the
// notification of a mention: "@coder mentioned you: …". The Channels app
// knows a mention's notification by it.
const MentionedYou = " mentioned you: "

// pingJean notifies the user of a session's message in Channels that names
// him (@jean), as Slack does a mention: also in a thread that is done.
func (a *App) pingJean(ctx context.Context, sessionID int64, body string) {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return
	}
	var taskID *int64
	if sess.TaskID != 0 {
		taskID = &sess.TaskID
	}
	a.Store.NotifyMention(ctx, taskID, &sess.ID, sess.Title+MentionedYou+body)
}

// tagJean makes sure the body tags the user, so a message that would have
// been a question still pings him.
func tagJean(body string) string {
	if store.MentionsJean(body) {
		return body
	}
	return JeanHandle + " " + body
}
