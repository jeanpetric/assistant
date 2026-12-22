package app

import (
	"context"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jeanpetric/assistant/internal/store"
)

// StopEmoji is what an agent that "čekaj" stopped puts on that message.
const StopEmoji = "✋"

// The words that stop the agents, at the start of the user's message, after
// names and a word like "ma" or "ne". "Pričekaj" and the English ones
// only alone or before punctuation: "stop the server" is a request.
var (
	stopRE     = regexp.MustCompile(`(?is)^\s*(?:(?:@[\w-]+|ma|ej|hej|ne|no|ok|hey)[\s,.!:]+)*(čekajte|čekaj|cekajte|cekaj|pričekajte|pričekaj|pricekajte|pricekaj|stanite|stani|stop|wait|hold on)(.*)$`)
	stopFiller = regexp.MustCompile(`(?i)@[\w-]+|malo|molim te|please|čekaj|cekaj|stani|stop|wait|svi`)
	waitFor    = regexp.MustCompile(`(?i)^\s+(na|dok)(\s|$)`)
)

// stopWord tells whether the message stops the agents, and whether it says
// more than that.
func stopWord(body string) (stop, more bool) {
	m := stopRE.FindStringSubmatch(body)
	if m == nil {
		return false, false
	}
	word, rest := strings.ToLower(m[1]), []rune(m[2])
	if len(rest) > 0 && (unicode.IsLetter(rest[0]) || unicode.IsDigit(rest[0]) || rest[0] == '-' || rest[0] == '_') {
		return false, false // the start of another word
	}
	if strings.HasPrefix(word, "pri") || word == "stop" || word == "wait" || word == "hold on" {
		if r := []rune(strings.TrimSpace(m[2])); len(r) > 0 && (unicode.IsLetter(r[0]) || unicode.IsDigit(r[0])) {
			return false, false
		}
	}
	if waitFor.MatchString(m[2]) {
		return false, false // "čekaj na review": what to wait for
	}
	left := stopFiller.ReplaceAllString(m[2], "")
	return true, strings.ContainsFunc(left, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// busyWith is what a session on a channel was given to work on: the task
// the user's message is on, and the message.
type busyWith struct{ taskID, msgID int64 }

// gave notes that the session was given the message; not queued, it is what
// its turn is about.
func (a *App) gave(sessionID int64, queued bool, m store.TaskMessage) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy == nil {
		a.busy = map[int64][]busyWith{}
	}
	if !queued {
		a.busy[sessionID] = nil
	}
	a.busy[sessionID] = append(a.busy[sessionID], busyWith{m.TaskID, m.ID})
}

// Working are the sessions whose turn runs for the channel or thread: its
// own, and for a thread those of its channel (@lead, a member) that were
// given a message of it. A workflow's, a review's and a bot's are not among
// them: they are stopped where they run.
func (a *App) Working(ctx context.Context, task store.Task) []store.Session {
	var out []store.Session
	add := func(taskID int64, ours func(store.Session) bool) {
		xs, err := a.Store.Sessions(ctx, taskID, store.StatusRunning)
		if err != nil {
			log.Printf("task %d: sessions: %v", taskID, err)
		}
		for _, s := range xs {
			if s.Owned && s.Trigger != WorkflowTrigger && s.Trigger != ReviewTrigger && !IsBotSession(s) && a.isRunning(s.ID) && ours(s) {
				out = append(out, s)
			}
		}
	}
	add(task.ID, func(store.Session) bool { return true })
	if task.Kind != store.KindChannel && task.ParentID != nil && a.InChannels(ctx, task) {
		root, err := a.Store.ThreadRoot(ctx, task.ID)
		anchored := err == nil && root.Anchored
		add(*task.ParentID, func(s store.Session) bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return slices.ContainsFunc(a.busy[s.ID], func(b busyWith) bool {
				return b.taskID == task.ID || (anchored && b.msgID == root.ID)
			})
		})
	}
	return out
}

// WorkingNames names them, as reactions do.
func (a *App) WorkingNames(ctx context.Context, task store.Task) []string {
	out := []string{}
	for _, s := range a.Working(ctx, task) {
		if name := reactorName(s); !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// StopWork is the Stop button of a channel or thread: "čekaj" without a message.
func (a *App) StopWork(ctx context.Context, taskID int64) ([]string, error) {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return nil, err
	}
	upto := int64(0)
	if msgs, err := a.Store.TaskMessages(ctx, taskID); err != nil {
		return nil, err
	} else if len(msgs) > 0 {
		upto = msgs[len(msgs)-1].ID
	}
	return a.stopWork(ctx, task, "", upto), nil
}

// stopWork stops who works on the channel or thread (see Working), only the
// members the message names if it names any, and takes the thread's go back.
// Without names, what waits to be passed on up to message upto is dropped
// too: the user's own messages are given with his next one. It returns who
// was stopped, once their turns have ended, so that what is sent next starts
// a new one.
func (a *App) stopWork(ctx context.Context, task store.Task, body string, upto int64) []string {
	var named []string
	_, members, err := a.Store.Membership(ctx, task.ID)
	if err != nil {
		log.Printf("task %d: members: %v", task.ID, err)
	}
	msg := []store.TaskMessage{{Body: body}}
	for _, m := range members {
		if mentions(msg, m.Handle, m.TeamHandle) {
			named = append(named, m.Handle)
		}
	}
	if mentions(msg, LeadTitle) {
		named = append(named, LeadTitle)
	}
	if len(named) == 0 {
		a.dropPending(ctx, task, upto)
	}
	if err := a.Store.ClearGo(ctx, task.ID); err != nil {
		log.Printf("thread %d: go: %v", task.ID, err)
	}
	stopped := []string{}
	var ids []int64
	for _, s := range a.Working(ctx, task) {
		name := reactorName(s)
		if len(named) > 0 && !slices.Contains(named, name) {
			continue
		}
		a.mu.Lock()
		if a.hushed == nil {
			a.hushed = map[int64]bool{}
		}
		a.hushed[s.ID] = true // @lead isn't told of it as of a failure
		a.mu.Unlock()
		if err := a.Cancel(ctx, s.ID); err != nil {
			log.Printf("session %d: stop: %v", s.ID, err)
			continue
		}
		ids = append(ids, s.ID)
		if !slices.Contains(stopped, name) {
			stopped = append(stopped, name)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && slices.ContainsFunc(ids, a.isRunning); {
		time.Sleep(20 * time.Millisecond)
	}
	return stopped
}

// dropPending forgets what waits to wake agents on the task up to message
// upto, and on its channel for the message a thread hangs on. The user's
// messages not passed on yet are parked for his next one (see release).
func (a *App) dropPending(ctx context.Context, task store.Task, upto int64) {
	var rootID int64
	if task.Kind != store.KindChannel && task.ParentID != nil {
		if root, err := a.Store.ThreadRoot(ctx, task.ID); err == nil && root.Anchored {
			rootID = root.ID
		}
	}
	var parked []store.TaskMessage
	drop := func(taskID int64, hit func(store.TaskMessage) bool) {
		if b := a.attn[taskID]; b != nil {
			b.msgs = slices.DeleteFunc(b.msgs, hit)
			b.route = slices.DeleteFunc(b.route, func(m store.TaskMessage) bool {
				if hit(m) {
					parked = append(parked, m)
				}
				return hit(m)
			})
		}
	}
	a.mu.Lock()
	if a.stopMark == nil {
		a.stopMark = map[int64]int64{}
	}
	if a.parked == nil {
		a.parked = map[int64][]string{}
	}
	a.stopMark[task.ID] = max(a.stopMark[task.ID], upto)
	if rootID != 0 {
		a.stopMark[*task.ParentID] = max(a.stopMark[*task.ParentID], rootID)
		drop(*task.ParentID, func(m store.TaskMessage) bool { return m.ID == rootID })
	}
	drop(task.ID, func(m store.TaskMessage) bool { return m.ID <= upto })
	for _, m := range parked {
		a.parked[task.ID] = append(a.parked[task.ID], m.Body)
	}
	a.mu.Unlock()
	for _, m := range parked {
		if err := a.Store.ReleaseMessage(ctx, m.ID); err != nil {
			log.Printf("message %d: release: %v", m.ID, err)
		}
	}
	waits, err := a.Store.Waits(ctx)
	if err != nil {
		log.Printf("waits: %v", err)
	}
	for _, w := range waits {
		if w.TaskID == task.ID || (rootID != 0 && w.TaskID == *task.ParentID) {
			a.Store.ClearWait(ctx, w.SessionID)
		}
	}
}

// stoppedBefore: the user stopped the task's work after message upto came.
func (a *App) stoppedBefore(taskID, upto int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return upto <= a.stopMark[taskID]
}
