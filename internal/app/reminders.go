package app

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

// RunReminderScheduler fires the reminders about messages (task #593) every
// interval until ctx is done. A hub runs none: each node fires its own (see
// DueMessageReminders).
func (a *App) RunReminderScheduler(ctx context.Context, interval time.Duration) {
	if a.SyncRole == RoleHub {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := a.RunMessageReminders(ctx); err != nil {
			log.Printf("message reminders: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunMessageReminders fires the reminders about messages whose time has
// come: a notification on the message's task that stays on the panel even
// when the task is done (the user asked for it), as Slack's reminders do.
// Channels shows the fired ones under Reminders until they are done.
func (a *App) RunMessageReminders(ctx context.Context) error {
	now := a.Now()
	due, err := a.Store.DueMessageReminders(ctx, now)
	if err != nil {
		return err
	}
	for _, r := range due {
		if err := a.Store.MarkReminderFired(ctx, r.ID, now); err != nil {
			return err
		}
		taskID := r.TaskID
		if err := a.Store.NotifyMention(ctx, &taskID, nil, ReminderText(r)); err != nil {
			return err
		}
	}
	return nil
}

// ReminderText is a fired reminder's notification: "Reminder: <who> in
// #<where>: <the message's start>".
func ReminderText(r store.MessageReminder) string {
	who := "you"
	switch {
	case r.SessionID != nil && r.SessionTitle != "":
		who = r.SessionTitle
	case r.SessionID != nil:
		who = fmt.Sprintf("session #%d", *r.SessionID)
	case r.Author != "":
		who = r.Author
	}
	where := "#" + r.Channel
	if r.ThreadID != nil {
		where = fmt.Sprintf("#%d %s", r.TaskID, r.Title)
	}
	body := strings.Join(strings.Fields(r.Body), " ")
	if rs := []rune(body); len(rs) > 120 {
		body = string(rs[:119]) + "…"
	}
	return fmt.Sprintf("Reminder: %s in %s: %s", who, where, body)
}
