package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

// Terminals runs sessions' turns in tmux sessions (agent.TmuxRunner); the
// app's Runner must send turns with a Request.Tmux there.
type Terminals interface {
	// Open has the CLI run the session in its tmux session, resuming it if
	// it was stopped.
	Open(ctx context.Context, req agent.Request) error
	AttachCommand(name string) string
	Sessions() ([]string, error)
	Kill(name string) error
	// Pending is a prompt typed in the terminal that no turn has read yet.
	Pending(name string) (string, bool)
	// Running reports whether the CLI runs in the tmux session.
	Running(name string) bool
	StopIdle(idle time.Duration) error
	// Offer gives the turn that runs in the tmux session a message, which it
	// takes in after its next tool call (a "delivered" event, with id);
	// Withdraw takes back an offer not taken yet, or with id 0 all of them.
	Offer(name string, id int64, text string) error
	Withdraw(name string, id int64) error
	// Guard keeps the tmux session's turns from the tools that edit files,
	// telling the agent why; an empty reason lets them again.
	Guard(name, reason string) error
}

// ErrNoTerminal: the session does not run in tmux.
var ErrNoTerminal = errors.New("the session has no terminal: only claude sessions on a task, bots' aside, run in tmux")

// TmuxName names a session's tmux session.
func TmuxName(taskID, sessionID int64) string {
	return fmt.Sprintf("%st%d-s%d", agent.TmuxPrefix, taskID, sessionID)
}

// parseTmuxName reads the ids back from a TmuxName.
func parseTmuxName(name string) (taskID, sessionID int64, ok bool) {
	var rest string
	n, _ := fmt.Sscanf(name, agent.TmuxPrefix+"t%d-s%d%s", &taskID, &sessionID, &rest)
	return taskID, sessionID, n == 2 && TmuxName(taskID, sessionID) == name
}

// tmuxName is the tmux session the session's turns run in, empty if they
// run in print mode: sessions not on a task, bots' and gemini's do, and all
// do without Terminals.
func (a *App) tmuxName(sess store.Session) string {
	if a.Terminals == nil || sess.TaskID == 0 || IsBotSession(sess) || (sess.Agent != "" && sess.Agent != agent.Claude) {
		return ""
	}
	return TmuxName(sess.TaskID, sess.ID)
}

// TerminalCommand is the shell command that opens the session's tmux
// session, empty if it has none.
func (a *App) TerminalCommand(sess store.Session) string {
	name := a.tmuxName(sess)
	if name == "" || !sess.Owned {
		return ""
	}
	return a.Terminals.AttachCommand(name)
}

// TerminalOpened says how opening a session's terminal went: Command opens
// it by hand, in case the terminal app could not (Error).
type TerminalOpened struct {
	Command string `json:"command"`
	Opened  bool   `json:"opened"`
	Error   string `json:"error,omitempty"`
}

// OpenTerminal has the session's CLI run in its tmux session, resumed if it
// was stopped, and opens that in a terminal window (OpenCommand).
func (a *App) OpenTerminal(ctx context.Context, sessionID int64) (TerminalOpened, error) {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return TerminalOpened{}, err
	}
	if err := own(sess); err != nil {
		return TerminalOpened{}, err
	}
	name := a.tmuxName(sess)
	if name == "" {
		return TerminalOpened{}, ErrNoTerminal
	}
	if sess.ClaudeSessionID == "" {
		return TerminalOpened{}, ErrNoResume
	}
	system, err := a.sessionPrompt(ctx, sess)
	if err != nil {
		log.Printf("session %d: session prompt: %v", sess.ID, err)
	}
	req := agent.Request{Agent: sess.Agent, Workdir: sess.Workdir, Mode: sess.Mode, Model: sess.Model,
		ResumeID: sess.ClaudeSessionID, SystemPrompt: system, Tmux: name}
	if err := a.Terminals.Open(ctx, req); err != nil {
		return TerminalOpened{}, err
	}
	out := TerminalOpened{Command: a.Terminals.AttachCommand(name)}
	if a.OpenCommand == nil {
		out.Error = "no terminal app configured"
		return out, nil
	}
	if err := a.OpenCommand(out.Command); err != nil {
		out.Error = err.Error()
	} else {
		out.Opened = true
	}
	return out, nil
}

// RecoverTerminals picks up the turns that ran on in tmux while the app was
// away: each interrupted session whose CLI still runs is read again until
// its turn ends (which may have happened already).
func (a *App) RecoverTerminals(ctx context.Context) {
	if a.Terminals == nil {
		return
	}
	names, err := a.Terminals.Sessions()
	if err != nil {
		log.Printf("tmux: %v", err)
		return
	}
	for _, name := range names {
		_, id, ok := parseTmuxName(name)
		if !ok {
			continue
		}
		sess, err := a.Store.Session(ctx, id)
		if err != nil || !sess.Owned || sess.Status != store.StatusInterrupted || a.tmuxName(sess) != name || !a.Terminals.Running(name) {
			continue
		}
		if err := a.launchTurn(sess, "", sess.ClaudeSessionID, true, nil); err != nil {
			log.Printf("session %d: pick up its tmux turn: %v", id, err)
		}
	}
}

// RunTerminals looks after the tmux sessions: those of sessions gone, or of
// tasks done or archived, are killed once no turn runs in them; a prompt the
// user typed in a terminal starts a turn the app reads; and CLIs idle for
// IdleTimeout are stopped.
func (a *App) RunTerminals(ctx context.Context) error {
	if a.Terminals == nil {
		return nil
	}
	names, err := a.Terminals.Sessions()
	if err != nil {
		return err
	}
	for _, name := range names {
		a.tendTerminal(ctx, name)
	}
	if a.IdleTimeout > 0 {
		return a.Terminals.StopIdle(a.IdleTimeout)
	}
	return nil
}

func (a *App) tendTerminal(ctx context.Context, name string) {
	taskID, id, ok := parseTmuxName(name)
	if !ok {
		return
	}
	a.mu.Lock()
	_, busy := a.running[id]
	a.mu.Unlock()
	if busy {
		return
	}
	sess, err := a.Store.Session(ctx, id)
	var keep bool
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return // can't tell
	default:
		keep = sess.TaskID == taskID
	}
	if keep {
		task, err := a.Store.Task(ctx, taskID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			keep = false
		case err != nil:
			return
		default:
			keep = task.ArchivedAt == nil && task.StoredStatus != store.TaskDone
		}
	}
	if !keep {
		if err := a.Terminals.Kill(name); err != nil {
			log.Printf("tmux %s: %v", name, err)
		}
		return
	}
	if prompt, ok := a.Terminals.Pending(name); ok && sess.Owned {
		a.answered(ctx, sess)
		if err := a.launchTurn(sess, prompt, sess.ClaudeSessionID, true, nil); err != nil && !errors.Is(err, ErrBusy) {
			log.Printf("session %d: turn typed in its terminal: %v", id, err)
		}
	}
}
