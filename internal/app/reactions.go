package app

import (
	"context"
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
func (a *App) React(ctx context.Context, msgID int64, emoji string) (Reaction, error) {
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
