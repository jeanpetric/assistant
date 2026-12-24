package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

// Where a Folder comes from.
const (
	FolderTask    = "task"    // the task's own
	FolderChannel = "channel" // the channel's own, for it and its threads
	FolderProject = "project"
	FolderApp     = "app"
)

// Folder is where a task's agents work, and what sets it.
type Folder struct {
	Dir  string `json:"dir"`
	From string `json:"from"`
}

// Folder is where agents on the task start: its own folder, else (a
// thread's) its channel's, else its project's, else the app's.
func (a *App) Folder(ctx context.Context, task store.Task) (Folder, error) {
	if task.Workdir != "" {
		if task.Kind == store.KindChannel {
			return Folder{task.Workdir, FolderChannel}, nil
		}
		return Folder{task.Workdir, FolderTask}, nil
	}
	if task.ParentID != nil {
		ch, err := a.Store.Task(ctx, *task.ParentID)
		if err != nil {
			return Folder{}, err
		}
		if ch.Workdir != "" {
			return Folder{ch.Workdir, FolderChannel}, nil
		}
	}
	if task.ProjectID != 0 {
		p, err := a.Store.Project(ctx, task.ProjectID)
		if err != nil {
			return Folder{}, err
		}
		if p.Workdir != "" {
			return Folder{p.Workdir, FolderProject}, nil
		}
	}
	return Folder{a.DefaultWorkdir, FolderApp}, nil
}

// DefaultFolder is the task's Folder once its own on this computer is cleared.
func (a *App) DefaultFolder(ctx context.Context, task store.Task) (Folder, error) {
	task.Workdir = task.WorkdirDefault
	return a.Folder(ctx, task)
}

// leftBehind: the channel's folder is another than the one its long-lived
// session (its @lead, a member) works in. A CLI's conversation stays in the
// folder it started in, so the channel's next message starts a new session
// in the new one. Not while the session works or has messages waiting: it
// finishes those first. Sessions on threads go on where their work is.
func (a *App) leftBehind(ctx context.Context, channel store.Task, sess store.Session) bool {
	if channel.Kind != store.KindChannel || sess.TaskID != channel.ID || (sess.Trigger != LeadTrigger && !IsMemberSession(sess)) || !sess.Owned ||
		sess.ClaudeSessionID == "" || len(sess.Queued) > 0 || a.isRunning(sess.ID) {
		return false
	}
	f, err := a.Folder(ctx, channel)
	return err == nil && f.Dir != sess.Workdir
}

// StartFailed is the app's line in a thread when an agent could not start:
// who, and why.
const StartFailed = "%s could not start: %s."

// FolderHint follows it when the folder is why.
const FolderHint = " Its folder is chosen in the channel's ⋯ menu; then write again."

// sayNotStarted says, in every thread the session was given a message of,
// that it could not start and why. It wakes no one: a member whose job it
// seems could fail the same way, again and again.
func (a *App) sayNotStarted(ctx context.Context, sess store.Session, cause error) {
	task, err := a.Store.Task(ctx, sess.TaskID)
	if err != nil || !a.InChannels(ctx, task) || IsBotSession(sess) {
		return
	}
	reason := strings.TrimRight(startReason(cause), ".")
	body := fmt.Sprintf(StartFailed, reactorName(sess), reason)
	if sess.Workdir != "" && strings.Contains(reason, sess.Workdir) {
		body += FolderHint
	}
	m := store.TaskMessage{Author: SystemAuthor, Body: body, Quiet: true}
	if task.Kind != store.KindChannel {
		a.addLine(ctx, task.ID, m)
		return
	}
	var said []int64
	for _, b := range a.givenTo(sess.ID) {
		on := b.taskID
		if on == task.ID {
			r, err := a.Store.StartReplyThread(ctx, b.msgID, m)
			if err != nil { // gone, or the channel is closed
				log.Printf("message %d: %s could not start: %v", b.msgID, sess.Title, err)
				continue
			}
			on = r.TaskID
			if r.Reply != nil {
				said = append(said, on)
			}
		}
		if !slices.Contains(said, on) {
			said = append(said, on)
			a.addLine(ctx, on, m)
		}
	}
	if len(said) == 0 {
		a.addLine(ctx, task.ID, m)
	}
}

func (a *App) addLine(ctx context.Context, taskID int64, m store.TaskMessage) {
	m.TaskID = taskID
	if _, err := a.Store.AddTaskMessage(ctx, m); err != nil {
		log.Printf("task %d: %v", taskID, err)
	}
}

// givenTo is what the session was given to work on (see gave). That is noted
// just after its turn is launched, which may have failed at once: it waits a
// moment for it.
func (a *App) givenTo(sessionID int64) []busyWith {
	for i := 0; ; i++ {
		a.mu.Lock()
		out := slices.Clone(a.busy[sessionID])
		a.mu.Unlock()
		if len(out) > 0 || i == 50 {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// startReason is a failed start's cause in a line for the user, without the
// terminal's screen.
func startReason(err error) string {
	var e *agent.StartError
	if errors.As(err, &e) {
		return e.Reason
	}
	return firstLine(strings.TrimSpace(err.Error()), 200)
}
