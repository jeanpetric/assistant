package app

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/jeanpetric/assistant/internal/store"
)

// Reaction is a message after the user's reaction, and the task a ✅
// retired or brought back, if any.
type Reaction struct {
	Message store.TaskMessage `json:"message"`
	// Retired: the ✅ put on marked this task done and archived it.
	Retired *int64 `json:"retired,omitempty"`
	// Restored: the ✅ taken off put this task back on the board.
	Restored *int64 `json:"restored,omitempty"`
}

// React toggles the user's emoji on a message. ✅ (store.Done) put on retires
// the message's task: a thread's or an ordinary task's message its task, a
// channel's message the thread it starts (a channel itself is never
// retired). The task is marked done, which stops a workflow under way, and
// archived. Taking ✅ off brings the task back on the board, still done.
//
// An archived channel and its threads take no reactions (read-only, see
// checkNotArchived).
func (a *App) React(ctx context.Context, msgID int64, emoji string) (Reaction, error) {
	if old, err := a.Store.TaskMessage(ctx, msgID); err == nil {
		if err := a.checkNotArchived(ctx, old.TaskID); err != nil {
			return Reaction{}, err
		}
	}
	m, added, err := a.Store.ToggleReaction(ctx, msgID, emoji)
	if err != nil || strings.TrimSpace(emoji) != store.Done {
		return Reaction{Message: m}, err
	}
	out := Reaction{Message: m}
	taskID, err := a.reactionTask(ctx, m)
	if err != nil || taskID == 0 {
		return out, err
	}
	if !added {
		if err := a.Store.UnarchiveTask(ctx, taskID); err != nil {
			return out, err
		}
		out.Restored = &taskID
		return out, nil
	}
	if err := a.SetStatus(ctx, taskID, store.TaskDone); err != nil {
		return out, err
	}
	if err := a.Store.ArchiveTask(ctx, taskID); err != nil {
		return out, err
	}
	out.Retired = &taskID
	return out, nil
}

// reactionTask is the task a ✅ on the message retires; 0 for a channel's
// message that starts no thread.
func (a *App) reactionTask(ctx context.Context, m store.TaskMessage) (int64, error) {
	if m.ThreadTaskID != nil {
		return *m.ThreadTaskID, nil
	}
	t, err := a.Store.Task(ctx, m.TaskID)
	if err != nil || t.Kind == store.KindChannel {
		return 0, err
	}
	return t.ID, nil
}

// lookedAt puts 👀 (store.Looked) on the user's message x from the session
// it went to, so the user sees that an agent has taken it up: the session
// whose question it answers, else the one the router gave it to (the
// channel's @lead, the thread's session). A message left to a thread's
// members gets theirs as each is woken (see work). x shows the reaction.
func (a *App) lookedAt(ctx context.Context, x *PostedMessage) {
	var sid int64
	switch {
	case x.AnsweredID != nil:
		q, err := a.Store.TaskMessage(ctx, *x.AnsweredID)
		if err != nil || q.SessionID == nil {
			return
		}
		sid = *q.SessionID
	case x.Routed != nil && x.Routed.Error == "" && x.Routed.SessionID != 0:
		sid = x.Routed.SessionID
	default:
		return
	}
	sess, err := a.Store.Session(ctx, sid)
	if err != nil {
		return
	}
	// @lead routes every message of its channel; it takes up only the ones
	// no member is called to: a member takes the one naming it, and puts
	// its own 👀 when woken.
	if isLead(sess) && x.AnsweredID == nil && a.mentionsMember(ctx, x.TaskMessage) {
		return
	}
	if m, ok := a.look(ctx, x.ID, reactorName(sess)); ok {
		x.Reactions = m.Reactions
	}
}

func isLead(sess store.Session) bool {
	return sess.Trigger == LeadTrigger || sess.Title == LeadTitle
}

// mentionsMember: the message names a member of its channel or thread
// (or a member's team), @lead aside.
func (a *App) mentionsMember(ctx context.Context, m store.TaskMessage) bool {
	_, members, err := a.Store.Membership(ctx, m.TaskID)
	if err != nil {
		return false
	}
	for _, mb := range members {
		if mb.Handle != LeadTitle && mentions([]store.TaskMessage{m}, mb.Handle, mb.TeamHandle) {
			return true
		}
	}
	return false
}

// look puts by's 👀 on the message; ok when the message was read back.
func (a *App) look(ctx context.Context, msgID int64, by string) (store.TaskMessage, bool) {
	m, _, err := a.Store.AddReaction(ctx, msgID, store.Looked, by)
	if err != nil {
		log.Printf("message %d: 👀 by %s: %v", msgID, by, err)
		return m, false
	}
	return m, true
}

// reactorName names a session as the one who reacted: an agent's handle
// (its sessions are titled by it, as "@lead"), else "session #N".
func reactorName(sess store.Session) string {
	if strings.HasPrefix(sess.Title, "@") {
		return sess.Title
	}
	return fmt.Sprintf("session #%d", sess.ID)
}

// MarkWorking sets Working on each message: the agents whose 👀 is on it and
// whose session on the message's task (channel or thread) is running a turn,
// so the user sees an agent at work on a message that has no thread of its
// own (and so no "running" status). An agent that has posted since in the
// same task has said something already: it is not marked. msgs are in order,
// oldest first.
func (a *App) MarkWorking(ctx context.Context, msgs ...*store.TaskMessage) error {
	running := map[int64]map[string]int64{} // task → reactor name → session
	for _, m := range msgs {
		if m == nil || m.Author != "" || m.SessionID != nil || !hasLooked(m) {
			continue
		}
		if _, ok := running[m.TaskID]; ok {
			continue
		}
		ss, err := a.Store.Sessions(ctx, m.TaskID, store.StatusRunning)
		if err != nil {
			return err
		}
		byName := map[string]int64{}
		for _, s := range ss {
			byName[reactorName(s)] = s.ID
		}
		running[m.TaskID] = byName
	}
	for i, m := range msgs {
		if m == nil {
			continue
		}
		m.Working = nil
		byName := running[m.TaskID]
		if len(byName) == 0 || m.Author != "" || m.SessionID != nil {
			continue
		}
		for _, r := range m.Reactions {
			if r.Emoji != store.Looked {
				continue
			}
			for _, by := range r.By {
				sid, ok := byName[by]
				if ok && !postedAfter(msgs[i+1:], m.TaskID, sid) {
					m.Working = append(m.Working, by)
				}
			}
		}
	}
	return nil
}

func hasLooked(m *store.TaskMessage) bool {
	for _, r := range m.Reactions {
		if r.Emoji == store.Looked && len(r.By) > 0 {
			return true
		}
	}
	return false
}

// postedAfter: the session wrote one of later in the task.
func postedAfter(later []*store.TaskMessage, taskID, sid int64) bool {
	for _, m := range later {
		if m != nil && m.TaskID == taskID && m.SessionID != nil && *m.SessionID == sid {
			return true
		}
	}
	return false
}
