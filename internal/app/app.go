// Package app holds the behaviour that ties the store to agents:
// starting/continuing sessions, kanban transition rules and schedules.
package app

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

var (
	ErrBusy     = errors.New("session is running")
	ErrNoResume = errors.New("session has no agent session to resume")
	ErrBadCron  = errors.New("invalid cron expression")
	ErrStopping = errors.New("the app is shutting down")
	// ErrBadReportTo: a new session's report_to names no session.
	ErrBadReportTo = errors.New("report_to is not a session")
	// ErrForeignSession: the session runs on another node, the only one that
	// can go on with it (see ForeignSessionError).
	ErrForeignSession = errors.New("session runs on another node")
)

// ForeignSessionError is ErrForeignSession naming the session's node.
type ForeignSessionError struct{ Node string }

func (e ForeignSessionError) Error() string { return "session runs on " + e.Node + "; open it there" }

func (e ForeignSessionError) Is(target error) bool { return target == ErrForeignSession }

// BotDeniedBuiltins are claude's tools a bot's session may not use: a shell
// could reach the app's API on localhost past the denied MCP tools, and a bot
// only reads and reports.
var BotDeniedBuiltins = []string{"Bash", "Write", "Edit", "MultiEdit", "NotebookEdit"}

// ForeignBotError refuses to run another node's bot: its session and MCP
// servers live there. It is an ErrForeignSession.
type ForeignBotError struct{ NodeID int64 }

func (e ForeignBotError) Error() string {
	return fmt.Sprintf("the bot runs on node %d; run it there", e.NodeID)
}

func (e ForeignBotError) Is(target error) bool { return target == ErrForeignSession }

// own refuses a session another node runs: its agent and conversation live there.
func own(sess store.Session) error {
	if !sess.Owned {
		return ForeignSessionError{Node: sess.Node()}
	}
	return nil
}

type App struct {
	Store          *store.Store
	Runner         agent.Runner
	DefaultWorkdir string
	DefaultMode    string
	DefaultAgent   string // for sessions that name none; empty is claude
	Now            func() time.Time

	mu       sync.Mutex
	running  map[int64]context.CancelCauseFunc
	turns    map[int64]int64 // per session, how many turns this process started (see report)
	stopping bool            // set by Shutdown: cancelled turns end as interrupted, not cancelled
	wg       sync.WaitGroup
	limits   map[int64]agent.RateLimits // per session, last reported; in memory only
	// summarizing holds the sessions whose summary is being written (see Summarize).
	summarizing map[int64]context.CancelFunc
	// memorizing holds the sessions whose task's memories are being updated
	// (see UpdateMemories); memorizeAgain those to update once more after.
	memorizing    map[int64]context.CancelFunc
	memorizeAgain map[int64]bool
	memoryLocks   map[int64]*sync.Mutex        // one update of a memory at a time
	filling       map[int64]context.CancelFunc // memories being written from a task's sessions (see FillMemory)

	Slack SlackClient // nil: Slack off
	// SlackSocket brings Slack's events over Socket Mode (see
	// RunSlackSocket); nil: the channels are polled.
	SlackSocket *slack.Socket
	// SlackBatch is how long a Socket Mode event waits for others to be
	// taken in with it.
	SlackBatch     time.Duration
	slackSocketErr string     // the latest Socket Mode failure since a connection; under mu
	slackMu        sync.Mutex // one poll at a time
	slackKick      chan struct{}
	slackStatus    map[int64]SlackStatus // by connection id
	slackOldRead   map[int64]time.Time   // when a connected thread out of view was read, by connection id; under slackMu
	slackMe        *slack.Identity       // the bot, once known
	slackURL       string                // the workspace's URL, once known; under mu

	// SyncRole is this node's part in sync: RoleOff, RoleHub or RoleClient.
	// A hub is only the shared database: it runs no bots, reminders or
	// auto-archive.
	SyncRole string
	// SyncServer is the hub a client syncs with, SyncClient how that goes,
	// nil while the database is not in sync yet.
	SyncServer string
	SyncClient func(context.Context) (ClientStatus, error)

	// Workflows (see workflow.go): a lock per run, the command steps' processes
	// by step id, and one start at a time.
	wfLocks   map[int64]*sync.Mutex
	commands  map[int64]runningCommand
	cmdGen    int64
	wfStartMu sync.Mutex
	wfOpening map[int64]StartOpts // by run: how its first conversation starts (see StartWorkflow)

	// GH runs the GitHub CLI with these arguments, returning its stdout;
	// nil runs gh on the PATH (see App.gh).
	GH func(ctx context.Context, args ...string) ([]byte, error)

	// BotDisallowedTools are the MCP tools a bot's session may not use: every
	// tool of the app's MCP server but report_findings (the server sets it).
	// BotDeniedBuiltins are denied as well.
	BotDisallowedTools []string
	botMinute          time.Duration  // a bot's timeout unit; tests shorten it
	botTimedOut        map[int64]bool // bot runs' sessions cancelled for their timeout; under mu

	// Terminals, when set, runs the turns of claude sessions on tasks in
	// tmux sessions (see terminal.go); IdleTimeout stops a CLI that long
	// without a turn, OpenCommand opens a shell command in a terminal window.
	Terminals   Terminals
	IdleTimeout time.Duration
	OpenCommand func(command string) error

	// ShowPath shows a file or folder in the file manager: opens the folder, or
	// with reveal selects it in the folder it is in (see OpenLocalPath).
	ShowPath func(path string, reveal bool) error

	// LeadContextLimit is the context (tokens) a channel's @lead session may
	// hold before it is handed off; 0 is DefaultLeadContextLimit (see router.go).
	LeadContextLimit int
	leadHandoffs     map[int64]bool // @lead sessions handed off (or tried); under mu

	// Members' attention (members.go): the model it calls, how long messages
	// gather into a batch, and the daily caps of full turns (0: the defaults).
	AttentionModel    string
	AttentionDelay    time.Duration
	MemberDailyTurns  int
	ChannelDailyTurns int
	attn              map[int64]*attention // batches waiting, by task; under mu
	posting           atomic.Int32         // the user's messages being posted: batches wait until they are routed
	routedMsgs        map[int64]bool       // the user's messages route gave a session, until their batch is read (see takeRouted); under mu
	afterLead         map[int64][]func()   // members' work waiting for a @lead's turn; under mu

	// First agree, then work (ready.go, stop.go). HoldMessages passes the
	// user's messages in Channels on in batches, not while he types; off,
	// at once. QuietWait: see DefaultQuietWait. The rest is under mu.
	HoldMessages bool
	QuietWait    time.Duration
	typing       map[int64]time.Time  // when he last typed, by task
	parked       map[int64][]string   // messages a "čekaj" kept back, by task
	stopMark     map[int64]int64      // the latest message a "čekaj" covers, by task
	busy         map[int64][]busyWith // what a session was given to work on
	hushed       map[int64]bool       // stopped sessions, whose turn's end is not reported
	steerable    map[int64]string     // turns that take messages while they run, by session: its tmux name

	// PushCheck is run after a push to a thread's PR when the thread has
	// members (pushcheck.go); empty: off.
	PushCheck  string
	pushChecks map[int64]string // the head checked last, by task; under mu
}

const (
	RoleOff    = "off"
	RoleHub    = "hub"
	RoleClient = "client"
)

// SyncStatus is this node's part in sync and, on a client, how its sync goes.
type SyncStatus struct {
	Role string `json:"role"`
	*ClientStatus
}

// ClientStatus is a sync client's syncclient.Status (that package's tests
// use this one's, so it is not imported).
type ClientStatus struct {
	Server   string     `json:"server"`
	Online   bool       `json:"online"`
	Pending  int        `json:"pending"`
	SyncedAt *time.Time `json:"synced_at,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// errNotInSync: a client's database was neither seeded nor joined.
const errNotInSync = "this database is not in sync yet: run assistant sync seed (the first node) or assistant sync join (an empty database), then restart"

func (a *App) SyncStatus(ctx context.Context) (SyncStatus, error) {
	st := SyncStatus{Role: a.SyncRole}
	if st.Role == "" {
		st.Role = RoleOff
	}
	if st.Role != RoleClient {
		return st, nil
	}
	if a.SyncClient == nil {
		st.ClientStatus = &ClientStatus{Server: a.SyncServer, Error: errNotInSync}
		return st, nil
	}
	cs, err := a.SyncClient(ctx)
	st.ClientStatus = &cs
	return st, err
}

func New(s *store.Store, r agent.Runner, workdir, mode string) *App {
	a := &App{Store: s, Runner: r, DefaultWorkdir: workdir, DefaultMode: mode, Now: time.Now,
		running: map[int64]context.CancelCauseFunc{}, turns: map[int64]int64{}, limits: map[int64]agent.RateLimits{}, summarizing: map[int64]context.CancelFunc{},
		memorizing: map[int64]context.CancelFunc{}, memorizeAgain: map[int64]bool{}, memoryLocks: map[int64]*sync.Mutex{},
		filling: map[int64]context.CancelFunc{}, slackKick: make(chan struct{}, 1), slackStatus: map[int64]SlackStatus{}, slackOldRead: map[int64]time.Time{},
		botMinute: time.Minute, botTimedOut: map[int64]bool{}, attn: map[int64]*attention{}}
	// Every message added on this node reaches the members' attention.
	s.SetMessageHook(a.memberMessage)
	return a
}

// Wait blocks until all agent turns started so far have finished.
func (a *App) Wait() { a.wg.Wait() }

// Shutdown cancels running turns, summaries and memory updates and waits for them. The turns
// are marked interrupted so they can be resumed after the next start.
func (a *App) Shutdown() {
	a.mu.Lock()
	a.stopping = true
	// A turn in a tmux session runs on there; the next start picks it up.
	for _, cancel := range a.running {
		cancel(agent.ErrDetach)
	}
	for _, cancel := range a.summarizing {
		cancel()
	}
	for _, cancel := range a.memorizing {
		cancel()
	}
	for _, cancel := range a.filling {
		cancel()
	}
	for _, c := range a.commands {
		c.cancel()
	}
	a.mu.Unlock()
	a.wg.Wait()
}

type StartOpts struct {
	TaskID int64 // 0 starts a standalone session
	// ProjectID gives a standalone session its project's working directory;
	// a task's session uses the task's project.
	ProjectID int64
	Prompt    string
	Title     string
	Mode      string
	Agent     string // one of agent.Agents; empty is claude
	Model     string
	Workdir   string
	Trigger   string // manual | workflow | review | bot:<id>
	ParentID  *int64 // the session this one continues (see Handoff)
	// ReportTo is told how each of this session's turns ends (see report).
	ReportTo *int64
	// ContextFrom: the tasks StartSessionInNewTask's task builds on; the first
	// prompt starts with their results and the memories the task inherits.
	ContextFrom []int64
	Watched     bool // StartSessionInNewTask's task starts out watched
	// SkillID makes the first turn apply this skill to the task (see
	// skillPrompt); Prompt, optional then, goes with it as more context.
	SkillID *int64
	// Ready makes StartSessionInNewTask's task ready: the session is its
	// workflow's conversation.
	Ready bool
	// prompt, if set, makes the first turn's prompt from Prompt once the
	// session exists; done, if set, follows the first turn (see launch).
	prompt func(sess store.Session, prompt string) string
	done   func(ctx context.Context, sess store.Session, status string)
}

// StartSession creates a session, for the task if one is given, and runs its
// first turn in the background.
func (a *App) StartSession(ctx context.Context, o StartOpts) (store.Session, error) {
	var task store.Task
	if o.TaskID != 0 {
		var err error
		if task, err = a.Store.Task(ctx, o.TaskID); err != nil {
			return store.Session{}, err
		}
	}
	var skill *store.Skill
	if o.SkillID != nil {
		if o.TaskID == 0 {
			return store.Session{}, errors.New("a skill runs on a task")
		}
		sk, err := a.Store.Skill(ctx, *o.SkillID)
		if err != nil {
			return store.Session{}, fmt.Errorf("skill: %w", err)
		}
		if o.Prompt, err = a.skillPrompt(ctx, task, sk, true, o.Prompt); err != nil {
			return store.Session{}, err
		}
		if o.Title == "" {
			o.Title = sk.Name
		}
		skill = &sk
	}
	if strings.TrimSpace(o.Prompt) == "" {
		return store.Session{}, errors.New("prompt is required")
	}
	if o.ReportTo != nil {
		if _, err := a.Store.Session(ctx, *o.ReportTo); errors.Is(err, store.ErrNotFound) {
			return store.Session{}, ErrBadReportTo
		} else if err != nil {
			return store.Session{}, err
		}
	}
	if o.Mode == "" {
		o.Mode = a.DefaultMode
	}
	if o.Agent == "" {
		o.Agent = a.DefaultAgent
	}
	if o.Agent == "" {
		o.Agent = agent.Claude
	}
	if !slices.Contains(agent.Agents, o.Agent) {
		return store.Session{}, fmt.Errorf("unknown agent %q", o.Agent)
	}
	// Skills name claude's models.
	if skill != nil && o.Model == "" && o.Agent == agent.Claude {
		o.Model = skill.Model
	}
	if o.TaskID != 0 {
		o.ProjectID = task.ProjectID
	}
	if o.Workdir == "" {
		task.ProjectID = o.ProjectID // without a task, the session's
		f, err := a.Folder(ctx, task)
		if err != nil {
			return store.Session{}, err
		}
		o.Workdir = f.Dir
	}
	if o.Trigger == "" {
		o.Trigger = "manual"
	}
	if o.Title == "" {
		o.Title = firstLine(o.Prompt, 80)
	}
	sess, err := a.Store.CreateSession(ctx, store.Session{
		TaskID: o.TaskID, ProjectID: o.ProjectID, Title: o.Title, Mode: o.Mode, Agent: o.Agent, Model: o.Model, Workdir: o.Workdir, Trigger: o.Trigger,
		ParentID: o.ParentID, ReportTo: o.ReportTo,
	})
	if err != nil {
		return sess, err
	}
	if o.Trigger == "manual" && o.TaskID != 0 {
		a.startsWork(ctx, task, fmt.Sprintf("session #%d was started", sess.ID))
	}
	if o.prompt != nil {
		o.Prompt = o.prompt(sess, o.Prompt)
	}
	if o.done != nil {
		return sess, a.launch(sess, o.Prompt, "", func(ctx context.Context, status string) { o.done(ctx, sess, status) })
	}
	if skill == nil {
		return sess, a.launch(sess, o.Prompt, "", nil)
	}
	// The turn ends as any first turn does, after the skill's artifact is kept.
	sk := *skill
	return sess, a.launch(sess, o.Prompt, "", func(ctx context.Context, status string) {
		if status == store.StatusIdle {
			a.keepArtifact(ctx, sess, sk)
		}
		if (status == store.StatusIdle || status == store.StatusError) && a.sendQueued(ctx, sess.ID) {
			return
		}
		if status == store.StatusIdle {
			a.afterTurn(ctx, sess.ID)
		}
	})
}

// StartSessionInNewTask creates a task for the prompt in o.ProjectID and
// starts the session on it, so no session is left without a task. The
// task's title is the prompt's first line; its description is the whole
// prompt unless that is the title already. With o.Ready the task is ready:
// its workflow starts, the session (with o's settings) is its first
// conversation, the prompt its first message; a workflow whose first phase
// has no conversation starts without a session: only the task's id is
// returned then. A
// task whose session or workflow cannot start is deleted.
func (a *App) StartSessionInNewTask(ctx context.Context, o StartOpts) (store.Session, error) {
	if strings.TrimSpace(o.Prompt) == "" {
		return store.Session{}, errors.New("prompt is required")
	}
	t := store.Task{Title: firstLine(o.Prompt, 80), ProjectID: o.ProjectID, ContextFrom: o.ContextFrom, Watched: o.Watched}
	if desc := strings.TrimSpace(o.Prompt); desc != t.Title {
		t.Description = desc
	}
	t.Fields = a.WithLinkFields(ctx, t.Description, t.Fields)
	t, err := a.Store.CreateTask(ctx, t)
	if err != nil {
		return store.Session{}, err
	}
	o.TaskID = t.ID
	if o.Ready {
		run, err := a.startWorkflow(ctx, t.ID, o)
		if err != nil {
			_ = a.Store.DeleteTask(ctx, t.ID)
			return store.Session{}, err
		}
		for _, st := range run.Steps {
			if st.SessionID != nil {
				return a.Store.Session(ctx, *st.SessionID)
			}
		}
		return store.Session{TaskID: t.ID}, nil
	}
	if shared := a.sharedBrief(ctx, t); shared != "" {
		o.Prompt = shared + "\n\n---\n\n" + o.Prompt
	}
	sess, err := a.StartSession(ctx, o)
	if err != nil && sess.ID == 0 {
		_ = a.Store.DeleteTask(ctx, t.ID)
	}
	return sess, err
}

// SendMessage continues an idle session with a follow-up prompt. While the
// session's agent works, the prompt is queued instead (queued is true): it
// starts the next turn once this one ends (see sendQueued). Either way it
// answers the questions the session asked on its task's thread.
func (a *App) SendMessage(ctx context.Context, sessionID int64, text string) (queued bool, err error) {
	return a.sendMessage(ctx, sessionID, text, true)
}

// sendMessage is SendMessage; answers says whether the message answers the
// session's questions on the task's thread. A report does not: it comes
// from another session, not the user.
func (a *App) sendMessage(ctx context.Context, sessionID int64, text string, answers bool) (queued bool, err error) {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return false, err
	}
	if err := own(sess); err != nil {
		return false, err
	}
	// Queue under the lock: a turn frees the session under it before it
	// looks at the queue, so the message is either seen there or sent now.
	a.mu.Lock()
	if _, busy := a.running[sessionID]; busy {
		q, err := a.Store.QueueMessage(ctx, sessionID, text)
		// A turn in Channels may take it in before it ends.
		if name := a.steerable[sessionID]; err == nil && name != "" {
			if err := a.Terminals.Offer(name, q.ID, text); err != nil {
				log.Printf("session %d: offer message %d: %v", sessionID, q.ID, err)
			}
		}
		a.mu.Unlock()
		if err == nil && answers {
			err = a.Store.AnswerSessionQuestions(ctx, sessionID)
		}
		return err == nil, err
	}
	a.mu.Unlock()
	if sess.ClaudeSessionID == "" {
		return false, ErrNoResume
	}
	if answers {
		if err := a.Store.AnswerSessionQuestions(ctx, sessionID); err != nil {
			return false, err
		}
		a.answered(ctx, sess)
	}
	return false, a.launch(sess, text, sess.ClaudeSessionID, nil)
}

func (a *App) hasQueued(ctx context.Context, sessionID int64) bool {
	sess, err := a.Store.Session(ctx, sessionID)
	return err == nil && len(sess.Queued) > 0
}

// sendQueued starts the session's next turn with the oldest message queued
// while it worked, and reports whether it did. A message stays queued if the
// session cannot take it now.
func (a *App) sendQueued(ctx context.Context, sessionID int64) bool {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil || len(sess.Queued) == 0 || sess.ClaudeSessionID == "" {
		return false
	}
	q := sess.Queued[0]
	if err := a.launch(sess, q.Content, sess.ClaudeSessionID, nil); err != nil {
		return false
	}
	a.answered(ctx, sess)
	if err := a.Store.DeleteQueuedMessage(ctx, q.ID); err != nil {
		log.Printf("session %d: queued message %d: %v", sessionID, q.ID, err)
	}
	return true
}

// ResumePrompt is sent to an agent whose turn was cut short.
const ResumePrompt = "Your previous run was interrupted before it finished. Continue from where you left off."

// Resume restarts a session whose last turn did not finish (interrupted,
// cancelled or failed). With an agent session it continues that conversation;
// without one (the agent died before starting) it reruns the first prompt.
func (a *App) Resume(ctx context.Context, sessionID int64) error {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := own(sess); err != nil {
		return err
	}
	a.answered(ctx, sess)
	if sess.ClaudeSessionID != "" {
		return a.launch(sess, ResumePrompt, sess.ClaudeSessionID, nil)
	}
	msgs, err := a.Store.Messages(ctx, sessionID, 0)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Role == "user" {
			return a.launch(sess, m.Content, "", nil)
		}
	}
	return ErrNoResume
}

// HandoffPrompt asks a session's agent to brief the agent that takes over from it.
const HandoffPrompt = `Your context is getting full, so this work continues in a new agent session that starts with an empty context. ` +
	`Write the handoff brief for that agent: it is the only thing it will know about this session. Make it self-contained and include:
- the goal and what "done" looks like;
- what has been done so far and the current state (branch, files changed, commands that matter);
- decisions made and why, and approaches that were tried and failed;
- open questions, known problems and anything the user asked for that is still pending;
- the exact next steps.
Reply with the brief only; do not change anything now.`

// HandoffIntro opens the first prompt of the session that takes over.
const HandoffIntro = "You are taking over from a previous agent session whose context filled up. Its handoff brief follows."

// Handoff continues an idle session in a fresh one: the session's agent writes
// a brief of its work, and a new session (same task, settings and done lane)
// starts from that brief. note, if given, is added as the user's instruction
// for the new session. The brief is written in the background; the new
// session appears once it is done, or a notification tells why not.
func (a *App) Handoff(ctx context.Context, sessionID int64, note string) error {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := own(sess); err != nil {
		return err
	}
	if sess.ClaudeSessionID == "" {
		return ErrNoResume
	}
	a.answered(ctx, sess)
	return a.launch(sess, HandoffPrompt, sess.ClaudeSessionID, func(bg context.Context, status string) {
		var taskID *int64
		if sess.TaskID != 0 {
			taskID = &sess.TaskID
		}
		var brief string
		err := fmt.Errorf("the brief turn ended %s", status)
		if status == store.StatusIdle {
			brief, err = a.lastReply(bg, sess.ID)
		}
		if err == nil {
			_, err = a.StartSession(bg, StartOpts{
				TaskID: sess.TaskID, ProjectID: sess.ProjectID, Prompt: a.handoffPrompt(bg, sess, brief, note), Title: sess.Title,
				Mode: sess.Mode, Agent: sess.Agent, Model: sess.Model, Workdir: sess.Workdir, Trigger: "handoff",
				ParentID: &sess.ID, ReportTo: sess.ReportTo,
			})
		}
		if err != nil {
			a.Store.Notify(bg, taskID, fmt.Sprintf("Could not hand off session %q: %v", sess.Title, err))
		}
	})
}

// handoffPrompt is the new session's first prompt: the task as it is now with
// its memories, the brief, then the user's note or a nudge to go on.
func (a *App) handoffPrompt(ctx context.Context, sess store.Session, brief, note string) string {
	parts := []string{HandoffIntro}
	if sess.TaskID != 0 {
		if t, err := a.Store.Task(ctx, sess.TaskID); err == nil {
			parts = append(parts, TaskContext(t))
			if mem := a.memoryBrief(ctx, t); mem != "" {
				parts = append(parts, mem)
			}
		}
	}
	parts = append(parts, strings.TrimSpace(brief))
	if note = strings.TrimSpace(note); note != "" {
		parts = append(parts, note)
	} else {
		parts = append(parts, "Continue with the next steps.")
	}
	return strings.Join(parts, "\n\n---\n\n")
}

// lastReply is the agent's final answer in the session's latest turn.
func (a *App) lastReply(ctx context.Context, sessionID int64) (string, error) {
	msgs, err := a.Store.Messages(ctx, sessionID, 0)
	if err != nil {
		return "", err
	}
	text := ""
	for i := len(msgs) - 1; i >= 0 && msgs[i].Role != "user"; i-- {
		m := msgs[i]
		if m.Kind == "result" && strings.TrimSpace(m.Content) != "" {
			return m.Content, nil
		}
		if text == "" && m.Role == "assistant" && m.Kind == "text" && strings.TrimSpace(m.Content) != "" {
			text = m.Content
		}
	}
	if text == "" {
		return "", errors.New("the agent wrote no brief")
	}
	return text, nil
}

// Cancel stops a running turn. It is a no-op for sessions that are not
// running here; another node's session is refused.
func (a *App) Cancel(ctx context.Context, sessionID int64) error {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := own(sess); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cancel, ok := a.running[sessionID]; ok {
		cancel(nil)
	}
	return nil
}

// DeleteQueuedMessage drops a message queued for a session's next turn.
func (a *App) DeleteQueuedMessage(ctx context.Context, id int64) error {
	sessionID, err := a.Store.QueuedMessageSession(ctx, id)
	if err != nil {
		return err
	}
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := own(sess); err != nil {
		return err
	}
	if name := a.tmuxName(sess); name != "" {
		if err := a.Terminals.Withdraw(name, id); err != nil {
			log.Printf("session %d: withdraw message %d: %v", sessionID, id, err)
		}
	}
	return a.Store.DeleteQueuedMessage(ctx, id)
}

// launch runs one turn in the background. done, if set, runs after the turn
// with its final status instead of the usual move to the done lane.
func (a *App) launch(sess store.Session, prompt, resumeID string, done func(ctx context.Context, status string)) error {
	return a.launchTurn(sess, prompt, resumeID, false, done)
}

// launchTurn is launch; with observe, the turn is under way in the session's
// tmux session already (see agent.Request.Observe), and an empty prompt is
// not recorded: the turn's prompt was.
func (a *App) launchTurn(sess store.Session, prompt, resumeID string, observe bool, done func(ctx context.Context, status string)) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	a.mu.Lock()
	if _, busy := a.running[sess.ID]; busy {
		a.mu.Unlock()
		cancel(nil)
		return ErrBusy
	}
	if a.stopping {
		a.mu.Unlock()
		cancel(nil)
		return ErrStopping
	}
	a.running[sess.ID] = cancel
	delete(a.hushed, sess.ID)
	a.turns[sess.ID]++
	turn := a.turns[sess.ID]
	a.wg.Add(1)
	a.mu.Unlock()

	// Any turn ends the session's wait for the user (see WaitForMore).
	if err := a.Store.ClearWait(ctx, sess.ID); err != nil {
		log.Printf("session %d: wait: %v", sess.ID, err)
	}
	// A turn with something to do after it (a handoff's brief, a skill) takes
	// no messages while it runs.
	tmux := a.tmuxName(sess)
	if tmux != "" && done == nil && a.inChannel(ctx, sess) {
		a.mu.Lock()
		if a.steerable == nil {
			a.steerable = map[int64]string{}
		}
		a.steerable[sess.ID] = tmux
		a.mu.Unlock()
	}
	// Woken without a go, a member can't edit files until it is given.
	guarded := IsMemberSession(sess) && strings.HasSuffix(prompt, NoGo)
	if guarded && tmux != "" {
		if err := a.Terminals.Guard(tmux, GuardReason); err != nil {
			log.Printf("session %d: guard: %v", sess.ID, err)
		}
		// The go may have come since the prompt was written.
		if a.hasGo(ctx, store.Task{ID: sess.TaskID}) {
			a.unguard(sess)
		}
	}
	if sess.TaskID != 0 && !IsMemberSession(sess) {
		a.turnStarts(ctx, sess.TaskID)
	}
	// The user's message in a conversation step's session: the step goes on.
	if resumeID != "" && sess.Trigger == WorkflowTrigger {
		a.conversationGoesOn(ctx, sess.ID)
	}
	// Record status and prompt before returning so the transcript is ordered.
	if err := a.Store.SetSessionStatus(ctx, sess.ID, store.StatusRunning, ""); err != nil {
		log.Printf("session %d: %v", sess.ID, err)
	}
	if !observe || prompt != "" {
		if _, err := a.Store.AddMessage(ctx, store.Message{SessionID: sess.ID, Role: "user", Kind: "text", Content: prompt}); err != nil {
			log.Printf("session %d: %v", sess.ID, err)
		}
	}

	system, err := a.sessionPrompt(ctx, sess)
	if err != nil {
		log.Printf("session %d: session prompt: %v", sess.ID, err)
	}

	started := time.Now()
	go func() {
		defer a.wg.Done()
		bg := context.Background()
		req := agent.Request{Agent: sess.Agent, Prompt: prompt, Workdir: sess.Workdir, Mode: sess.Mode, Model: sess.Model, ResumeID: resumeID,
			SystemPrompt: system, Tmux: tmux, Observe: observe}
		// A bot's session, the user's turns in it too, has only report_findings
		// of the app's tools, and no shell or file edits: it reads untrusted
		// text, and a shell could call the app's API on localhost.
		if IsBotSession(sess) {
			a.botTools(bg, sess, &req)
		}
		if IsMemberSession(sess) {
			a.memberTools(bg, sess, &req)
			if guarded && tmux == "" {
				req.DisallowedTools = append(req.DisallowedTools, agent.EditTools...)
			}
		}
		failed, up := false, observe // up: the CLI started
		var wait waitSigns
		var prs openedPRs
		var model string // as the CLI names it
		waiting := false // the CLI waits in its terminal for the user's permission
		err := a.Runner.Run(ctx, req, func(ev agent.Event) {
			up = true
			if ev.Kind == "waiting" {
				waiting = true
				a.needsInput(bg, sess, "waits for your permission in its terminal")
				return
			}
			if waiting {
				waiting = false
				a.Store.SetSessionNeedsInput(bg, sess.ID, "")
			}
			if ev.Kind == "delivered" { // a queued message, in the middle of the turn
				if err := a.Store.DeleteQueuedMessage(bg, ev.Offer); err != nil && !errors.Is(err, store.ErrNotFound) {
					log.Printf("session %d: queued message %d: %v", sess.ID, ev.Offer, err)
				}
				a.Store.AddMessage(bg, store.Message{SessionID: sess.ID, Role: "user", Kind: "text", Content: ev.Content})
				return
			}
			wait.see(ev)
			prs.see(ev)
			if ev.ClaudeSessionID != "" && ev.ClaudeSessionID != sess.ClaudeSessionID {
				sess.ClaudeSessionID = ev.ClaudeSessionID
				a.Store.SetClaudeSessionID(bg, sess.ID, ev.ClaudeSessionID)
			}
			if ev.CostUSD > 0 {
				a.Store.AddSessionCost(bg, sess.ID, ev.CostUSD)
			}
			if ev.Kind == "error" {
				failed = true
			}
			if ev.Kind == "rate_limit" {
				a.recordLimits(sess.ID, ev.Limits)
				return
			}
			if ev.Kind == "usage" {
				a.Store.SetSessionContext(bg, sess.ID, ev.ContextTokens, 0)
				return
			}
			if w := contextWindow(ev.ContextWindows, model); w > 0 {
				a.Store.SetSessionContext(bg, sess.ID, 0, w)
			}
			if ev.Kind == "init" {
				model = ev.Model
				return
			}
			a.Store.AddMessage(bg, store.Message{SessionID: sess.ID, Role: ev.Role, Kind: ev.Kind, Content: ev.Content})
		})
		status, msg := store.StatusIdle, ""
		switch {
		case ctx.Err() != nil:
			status = store.StatusCancelled
			a.mu.Lock()
			if a.stopping {
				status = store.StatusInterrupted
			}
			a.mu.Unlock()
		case err != nil:
			status, msg = store.StatusError, err.Error()
			a.Store.AddMessage(bg, store.Message{SessionID: sess.ID, Role: "system", Kind: "error", Content: msg})
		case failed:
			status = store.StatusError
		}
		a.Store.AddSessionDuration(bg, sess.ID, time.Since(started))
		a.Store.SetSessionStatus(bg, sess.ID, status, msg)
		if status == store.StatusError && !up && prompt != HandoffPrompt { // a handoff that fails notifies by itself
			a.sayNotStarted(bg, sess, err)
		}
		a.recordPR(bg, sess.TaskID, prs)
		if answersQuestion(sess, prompt) {
			a.answerQuestion(bg, sess, status, msg)
		}
		// A message the user queued meanwhile is their answer already.
		// A question on the task's thread flagged the session already.
		if reason := wait.reason(a.inChannel(bg, sess)); status == store.StatusIdle && reason != "" && !a.hasQueued(bg, sess.ID) && !a.waitsForAnswer(bg, sess.ID) {
			a.needsInput(bg, sess, reason)
		}
		if tmux != "" && IsMemberSession(sess) {
			if err := a.Terminals.Guard(tmux, ""); err != nil {
				log.Printf("session %d: guard: %v", sess.ID, err)
			}
		}
		// Free the session first: what follows may start its next turn.
		a.mu.Lock()
		delete(a.running, sess.ID)
		steered := a.steerable[sess.ID]
		delete(a.steerable, sess.ID)
		a.mu.Unlock()
		if steered != "" { // what the turn didn't take in is sent below
			if err := a.Terminals.Withdraw(steered, 0); err != nil {
				log.Printf("session %d: withdraw messages: %v", sess.ID, err)
			}
		}
		if !a.hasQueued(bg, sess.ID) {
			a.mu.Lock()
			delete(a.busy, sess.ID)
			a.mu.Unlock()
		}
		cancel(nil)
		// A message the user queued meanwhile goes next, before the skills and
		// moves that follow a turn: those wait for the turn it starts. A
		// stopped turn keeps the queue until a later one ends.
		ended := status == store.StatusIdle || status == store.StatusError
		if ended && done == nil && a.sendQueued(bg, sess.ID) {
			return
		}
		switch {
		case done != nil:
			done(bg, status)
		case status == store.StatusIdle:
			a.afterTurn(bg, sess.ID)
		}
		// done may have started another turn (the next skill); the queue then
		// waits for that one.
		if ended {
			a.sendQueued(bg, sess.ID)
		}
		if sess.Trigger == WorkflowTrigger {
			a.workflowTurnEnded(bg, sess.ID)
		}
		if sess.TaskID != 0 && status != store.StatusInterrupted && !IsMemberSession(sess) {
			a.turnEnded(bg, sess.TaskID)
		}
		a.report(bg, sess.ID, turn)
		if status == store.StatusIdle && done == nil && sess.Trigger == LeadTrigger {
			a.leadTurnEnded(bg, sess.ID)
		}
		if sess.Trigger == LeadTrigger {
			a.leadDone(sess.ID)
		}
		if sess.TaskID != 0 && status == store.StatusIdle {
			a.checkPush(bg, sess.TaskID)
		}
	}()
	return nil
}

// contextWindow picks the session's model's window from those a turn used,
// which include its subagents' models. A turn on one model can only be on that.
func contextWindow(windows map[string]int, model string) int {
	if w, ok := windows[model]; ok {
		return w
	}
	if len(windows) == 1 {
		for _, w := range windows {
			return w
		}
	}
	return 0
}

// recordLimits keeps the usage windows a session's turn reported. A window
// not reported keeps its previous value.
func (a *App) recordLimits(sessionID int64, l *agent.RateLimits) {
	a.mu.Lock()
	defer a.mu.Unlock()
	cur := a.limits[sessionID]
	if l.FiveHour != nil {
		cur.FiveHour = l.FiveHour
	}
	if l.SevenDay != nil {
		cur.SevenDay = l.SevenDay
	}
	a.limits[sessionID] = cur
}

// Limits returns the usage windows last reported by the session's turns since
// this process started. They are live data and never stored.
func (a *App) Limits(sessionID int64) agent.RateLimits {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.limits[sessionID]
}

// afterTurn follows a successful turn: if other tasks build on the task,
// the session's summary is written, and the task's memories are updated
// from the session. What runs next on the task is its workflow's business.
// A review's session only makes the review and answers its questions; a
// bot's session only reports findings.
func (a *App) afterTurn(ctx context.Context, sessionID int64) {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil || sess.Trigger == ReviewTrigger || IsBotSession(sess) {
		return
	}
	a.summarizeForUsers(ctx, sess)
	a.memorizeAfterTurn(ctx, sess)
}

// SkillIntro opens the prompt that applies a skill to a session's work,
// NewSkillIntro the one that starts a session with a skill; ArtifactNote
// follows either for skills whose reply is kept. SkillContextIntro opens the
// context given with a skill that starts a session.
const (
	SkillIntro        = "Apply the skill %q to the work done in this session so far. Its instructions follow."
	NewSkillIntro     = "Apply the skill %q to this task. The task comes first, then the skill's instructions."
	ArtifactNote      = "Your final reply is saved as an artifact on the task: reply with the artifact itself, nothing before or after it."
	SkillContextIntro = "More context for this run of the skill:"
)

// RunSkill applies a skill to an idle session by hand, as its next turn.
func (a *App) RunSkill(ctx context.Context, sessionID, skillID int64) error {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := own(sess); err != nil {
		return err
	}
	sk, err := a.Store.Skill(ctx, skillID)
	if err != nil {
		return err
	}
	a.answered(ctx, sess)
	return a.runSkill(ctx, sess, sk, nil)
}

// runSkill continues the session with the skill's prompt. Once the turn ends,
// a successful reply is kept as an artifact if the skill asks for it, then
// done, if set, gets the turn's status.
func (a *App) runSkill(ctx context.Context, sess store.Session, sk store.Skill, done func(context.Context, string)) error {
	if sess.ClaudeSessionID == "" {
		return ErrNoResume
	}
	var task store.Task
	if sess.TaskID != 0 {
		var err error
		if task, err = a.Store.Task(ctx, sess.TaskID); err != nil {
			return err
		}
	}
	prompt, err := a.skillPrompt(ctx, task, sk, false, "")
	if err != nil {
		return err
	}
	// Skills name claude's models.
	if sk.Model != "" && sess.Agent == agent.Claude {
		sess.Model = sk.Model // this turn only: the session keeps its model
	}
	return a.launch(sess, prompt, sess.ClaudeSessionID, func(ctx context.Context, status string) {
		if status == store.StatusIdle {
			a.keepArtifact(ctx, sess, sk)
		}
		if done != nil {
			done(ctx, status)
		}
	})
}

// skillPrompt is the prompt that applies sk on task (zero for none). A fresh
// session has no work of its own to apply it to: its prompt brings the task's
// brief, and extra after the skill's instructions.
func (a *App) skillPrompt(ctx context.Context, task store.Task, sk store.Skill, fresh bool, extra string) (string, error) {
	brief := ""
	if task.ID != 0 {
		brief = a.TaskBrief(ctx, task)
	}
	body, err := renderPrompt(sk.Body, task, brief)
	if err != nil {
		return "", fmt.Errorf("skill template: %w", err)
	}
	intro := SkillIntro
	if fresh {
		intro = NewSkillIntro
	}
	parts := []string{fmt.Sprintf(intro, sk.Name)}
	if sk.Artifact && task.ID != 0 {
		parts = append(parts, ArtifactNote)
	}
	if fresh && brief != "" {
		parts = append(parts, brief, "---")
	}
	parts = append(parts, body)
	if extra = strings.TrimSpace(extra); fresh && extra != "" {
		parts = append(parts, "---", SkillContextIntro+"\n\n"+extra)
	}
	return strings.Join(parts, "\n\n"), nil
}

// keepArtifact keeps the session's last reply on its task if sk asks for it.
func (a *App) keepArtifact(ctx context.Context, sess store.Session, sk store.Skill) {
	if !sk.Artifact || sess.TaskID == 0 {
		return
	}
	if reply, err := a.lastReply(ctx, sess.ID); err != nil {
		a.notifySession(ctx, sess, fmt.Sprintf("Skill %q wrote no artifact in session %q", sk.Name, sess.Title))
	} else if _, err := a.Store.AddArtifact(ctx, store.Artifact{TaskID: sess.TaskID, SessionID: &sess.ID, Skill: sk.Name,
		Content: strings.TrimSpace(reply)}); err != nil {
		log.Printf("session %d: artifact: %v", sess.ID, err)
	}
}

// waitSigns collects what a turn shows of its agent waiting for the user.
// Print mode cannot stop to ask, so the turn ends instead.
type waitSigns struct {
	denied []string // tools refused for want of the user's permission
	asked  bool     // the agent used its tool for asking the user
	plan   bool     // the agent proposed a plan to approve
	reply  string   // the final reply
}

func (w *waitSigns) see(ev agent.Event) {
	switch ev.Kind {
	case "tool_use":
		name, _, _ := strings.Cut(ev.Content, " ")
		w.asked = w.asked || name == "AskUserQuestion"
		w.plan = w.plan || name == "ExitPlanMode"
	case "result":
		w.denied, w.reply = ev.Denied, ev.Content
	}
}

// reason says why the agent waits for the user, empty if it does not seem to.
// In a channel (see inChannel) asking waits on no one, the agent tags @jean
// instead; a permission or a plan still blocks it until the user acts.
func (w *waitSigns) reason(inChannel bool) string {
	switch {
	case len(w.denied) > 0:
		seen := map[string]bool{}
		var tools []string
		for _, t := range w.denied {
			if !seen[t] {
				seen[t] = true
				tools = append(tools, t)
			}
		}
		return "needs permission for " + strings.Join(tools, ", ")
	case w.plan:
		return "waits for its plan to be approved"
	case !inChannel && (w.asked || endsWithQuestion(w.reply)):
		return "asked a question"
	}
	return ""
}

// endsWithQuestion reports whether the reply's last line is a question,
// markdown emphasis and closing brackets aside.
func endsWithQuestion(reply string) bool {
	lines := strings.Split(strings.TrimSpace(reply), "\n")
	last := strings.TrimRight(lines[len(lines)-1], " \t*_`)]\"'")
	return strings.HasSuffix(last, "?")
}

// needsInput flags the session as waiting for the user and notifies them.
func (a *App) needsInput(ctx context.Context, sess store.Session, reason string) {
	if err := a.Store.SetSessionNeedsInput(ctx, sess.ID, reason); err != nil {
		log.Printf("session %d: %v", sess.ID, err)
		return
	}
	a.notifySession(ctx, sess, fmt.Sprintf("Agent needs your input in %q: it %s", sess.Title, reason))
}

// answered clears the session's wait for the user, who is continuing it.
func (a *App) answered(ctx context.Context, sess store.Session) {
	if sess.NeedsInput != "" {
		a.Store.SetSessionNeedsInput(ctx, sess.ID, "")
	}
}

// DismissNeedsInput clears the session's wait for the user without continuing
// it, and marks how its last turn ended as seen.
func (a *App) DismissNeedsInput(ctx context.Context, sessionID int64) error {
	return a.Store.DismissSession(ctx, sessionID)
}

// notifySession notifies about a session, on its task if it has one.
func (a *App) notifySession(ctx context.Context, sess store.Session, msg string) {
	var taskID *int64
	if sess.TaskID != 0 {
		taskID = &sess.TaskID
	}
	a.Store.NotifySession(ctx, taskID, &sess.ID, msg)
}

// turnStarts: a turn on a task in no workflow that is for review or done
// (or waits for the user) makes it running again: rule (b). A task in the
// backlog stays there; it shows as running while the turn runs.
func (a *App) turnStarts(ctx context.Context, taskID int64) {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil || task.StoredStatus == store.TaskBacklog || task.StoredStatus == store.TaskRunning || task.Kind == store.KindChannel {
		return // a channel's @lead turns leave its status alone
	}
	if in, err := a.Store.InWorkflow(ctx, taskID); err != nil || in {
		return
	}
	if _, err := a.Store.SetTaskStatus(ctx, taskID, store.TaskRunning); err != nil {
		log.Printf("task %d: %v", taskID, err)
	}
}

// turnEnded: once no session runs on a task in no workflow, a task that was
// running is for review.
func (a *App) turnEnded(ctx context.Context, taskID int64) {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil || task.StoredStatus != store.TaskRunning || task.Kind == store.KindChannel {
		return
	}
	if in, err := a.Store.InWorkflow(ctx, taskID); err != nil || in {
		return
	}
	if running, err := a.Store.Sessions(ctx, taskID, store.StatusRunning); err != nil || len(running) > 0 {
		return
	}
	if _, err := a.Store.SetTaskStatus(ctx, taskID, store.TaskReview); err != nil {
		log.Printf("task %d: %v", taskID, err)
	}
}

// RunDueReminders notifies once for every task whose due time has been reached.
func (a *App) RunDueReminders(ctx context.Context) error {
	now := a.Now()
	due, err := a.Store.DueTasks(ctx, now)
	if err != nil {
		return err
	}
	for _, t := range due {
		if err := a.Store.MarkReminded(ctx, t.ID, now); err != nil {
			return err
		}
		taskID := t.ID
		if err := a.Store.Notify(ctx, &taskID, "Due: "+t.Title); err != nil {
			return err
		}
	}
	return nil
}

// RunAutoArchive archives the tasks that have been done longer than the
// configured time. It does nothing while auto-archive is off.
func (a *App) RunAutoArchive(ctx context.Context) error {
	set, err := a.Store.Settings(ctx)
	if err != nil || set.ArchiveAfterMinutes <= 0 {
		return err
	}
	cutoff := a.Now().Add(-time.Duration(set.ArchiveAfterMinutes) * time.Minute)
	_, err = a.Store.ArchiveStale(ctx, cutoff)
	return err
}

// RunScheduler checks bots, due reminders, auto-archive and the tmux sessions every interval until ctx is done.
// A hub runs none of them: each node runs its own (see DueBots, DueTasks).
func (a *App) RunScheduler(ctx context.Context, interval time.Duration) {
	if a.SyncRole == RoleHub {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := a.RunDueBots(ctx); err != nil {
			log.Printf("bots: %v", err)
		}
		if err := a.RunDueReminders(ctx); err != nil {
			log.Printf("reminders: %v", err)
		}
		if err := a.RunAutoArchive(ctx); err != nil {
			log.Printf("archive: %v", err)
		}
		if err := a.RunWaits(ctx); err != nil {
			log.Printf("waits: %v", err)
		}
		if err := a.RunTerminals(ctx); err != nil {
			log.Printf("tmux: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PromptData is what prompt templates can reference, e.g.
// "{{.Task.Title}}", "{{.Fields.pull_request}}" or "{{.Context}}".
// Context is the task brief, with the results of the tasks it builds on.
type PromptData struct {
	Task    store.Task
	Fields  map[string]string
	Context string
}

// RenderPrompt renders a prompt template for the task. Its {{.Context}} is the
// task alone; agents get TaskBrief instead (see renderPrompt).
func RenderPrompt(tmpl string, task store.Task) (string, error) {
	return renderPrompt(tmpl, task, TaskContext(task))
}

func renderPrompt(tmpl string, task store.Task, context string) (string, error) {
	t, err := template.New("prompt").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = t.Execute(&buf, PromptData{Task: task, Fields: task.Fields, Context: context})
	return strings.TrimSpace(buf.String()), err
}

// SessionPromptData is what a session prompt (store.SessionPrompt) can
// reference, e.g. "{{.Project.Name}}", "{{.Task.ID}}" or "{{.Session.Workdir}}".
// Task is zero for a standalone session.
type SessionPromptData struct {
	Project store.Project
	Task    store.Task
	Session store.Session
}

// RenderSessionPrompt renders the session prompt template for d.
func RenderSessionPrompt(tmpl string, d SessionPromptData) (string, error) {
	t, err := template.New("session").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = t.Execute(&buf, d)
	return strings.TrimSpace(buf.String()), err
}

// sessionPrompt is the session prompts for sess's project, rendered afresh each
// turn so it follows renames, then for a session on a task the ActivityNote,
// and for a Slack connection's session its note (see slackNote).
// A session without a project gets the first one, where tasks go when no
// project is named.
func (a *App) sessionPrompt(ctx context.Context, sess store.Session) (string, error) {
	prompt, err := a.settingsPrompt(ctx, sess)
	if sess.TaskID == 0 {
		return prompt, err
	}
	note := ActivityNote
	if a.inChannel(ctx, sess) {
		note = ChannelsActivityNote
	}
	prompt = strings.TrimSpace(prompt + "\n\n" + fmt.Sprintf(note, sess.TaskID, sess.ID))
	note, noteErr := a.slackNote(ctx, sess)
	if note == "" && noteErr == nil {
		if task, err := a.Store.Task(ctx, sess.TaskID); err == nil {
			note = a.routerNote(ctx, sess, task)
		}
	}
	if note != "" {
		prompt += "\n\n" + note
	}
	return prompt, errors.Join(err, noteErr)
}

// settingsPrompt renders the session prompts for the session's project, in
// order, separated by blank lines; empty renders are left out.
func (a *App) settingsPrompt(ctx context.Context, sess store.Session) (string, error) {
	prompts, err := a.Store.SessionPrompts(ctx)
	if err != nil || len(prompts) == 0 {
		return "", err
	}
	d := SessionPromptData{Session: sess}
	if sess.TaskID != 0 {
		if d.Task, err = a.Store.Task(ctx, sess.TaskID); err != nil {
			return "", err
		}
	}
	project := cmp.Or(d.Task.ProjectID, sess.ProjectID)
	if project != 0 {
		d.Project, err = a.Store.Project(ctx, project)
	} else {
		var ps []store.Project
		if ps, err = a.Store.Projects(ctx); len(ps) > 0 {
			d.Project = ps[0]
		}
	}
	if err != nil {
		return "", err
	}
	// A prompt that fails to render is left out; the others still go.
	var parts []string
	var errs []error
	for _, p := range prompts {
		if !p.AppliesTo(d.Project.ID) {
			continue
		}
		text, err := RenderSessionPrompt(p.Prompt, d)
		if err != nil {
			errs = append(errs, fmt.Errorf("%q: %w", p.Name, err))
		} else if text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n"), errors.Join(errs...)
}

// Limits on what TaskBrief takes from each task the brief's task builds on.
const (
	sharedSessions = 5    // the latest sessions with a result
	sharedRunes    = 8000 // per result; longer ones are cut
)

// SharedIntro opens the part of a task brief that carries earlier tasks' results.
const SharedIntro = "This task builds on earlier tasks. What their agents did, oldest session first: " +
	"a summary of each session, or its final reply where the session has no up-to-date summary."

// TaskBrief is TaskContext followed by the task's memories and what the agents
// of the tasks it builds on (ContextFrom) did: per task, each of its latest sessions' summary, or its
// final reply if the summary is missing or stale. Such sessions get a fresh
// summary in the background, for the next brief. Sessions that were handed
// off are left out; the session that took over carries on.
func (a *App) TaskBrief(ctx context.Context, t store.Task) string {
	brief := TaskContext(t)
	if links := LinksBrief(t); links != "" {
		brief += "\n\n---\n\n" + links
	}
	if shared := a.sharedBrief(ctx, t); shared != "" {
		brief += "\n\n---\n\n" + shared
	}
	return brief
}

// sharedBrief is the part of TaskBrief that comes from elsewhere: the task's
// memories and the results of the tasks it builds on; empty if it has neither.
func (a *App) sharedBrief(ctx context.Context, t store.Task) string {
	var parts []string
	if mem := a.memoryBrief(ctx, t); mem != "" {
		parts = append(parts, mem)
	}
	if len(t.ContextFrom) > 0 {
		var sources []string
		for _, id := range t.ContextFrom {
			src, err := a.Store.Task(ctx, id)
			if err != nil {
				continue
			}
			sources = append(sources, a.taskResults(ctx, src))
		}
		parts = append(parts, SharedIntro+"\n\n"+strings.Join(sources, "\n\n---\n\n"))
	}
	return strings.Join(parts, "\n\n---\n\n")
}

// taskResults renders one source task for TaskBrief.
func (a *App) taskResults(ctx context.Context, t store.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Task #%d: %s\n", t.ID, t.Title)
	if d := strings.TrimSpace(t.Description); d != "" {
		fmt.Fprintf(&b, "\n%s\n", truncate(d, sharedRunes))
	}
	sessions, err := a.Store.Sessions(ctx, t.ID, "") // newest first
	if err != nil {
		return b.String()
	}
	var results []string
	for _, x := range sessions {
		if len(results) == sharedSessions {
			break
		}
		if x.ChildID != nil || x.Status == store.StatusRunning {
			continue
		}
		if x.Summary != "" && !x.SummaryStale {
			results = append(results, fmt.Sprintf("### Summary of session %d: %s (%s)\n\n%s",
				x.ID, x.Title, x.UpdatedAt.Format("2006-01-02"), truncate(x.Summary, sharedRunes)))
			continue
		}
		reply, err := a.lastReply(ctx, x.ID)
		if err != nil {
			continue
		}
		a.startSummary(x.ID, false)
		results = append(results, fmt.Sprintf("### Final reply of session %d: %s (%s)\n\n%s",
			x.ID, x.Title, x.UpdatedAt.Format("2006-01-02"), truncate(strings.TrimSpace(reply), sharedRunes)))
	}
	if len(results) == 0 {
		b.WriteString("\n(No agent results yet.)\n")
	}
	for i := len(results) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "\n%s\n", results[i])
	}
	return strings.TrimSpace(b.String())
}

func truncate(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "\n… (cut; the full transcript is in the session)"
	}
	return s
}

// LinksIntro opens the part of a task brief that lists the task's links.
const LinksIntro = "The task links to the pages below. Before you start, read each one with your tools " +
	"(the Productive or Slack MCP tools for those apps, a web fetch for other pages) and take what they say " +
	"as part of the task. If a page can't be read, say so and go on without it."

var urlRe = regexp.MustCompile(`https?://[^\s<>"'()\[\]{}]+`)

// TaskURLs are the URLs in the task's description and links, in order, once each.
func TaskURLs(t store.Task) []string {
	text := t.Description
	keys := make([]string, 0, len(t.Fields))
	for k := range t.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		text += "\n" + t.Fields[k]
	}
	var urls []string
	seen := map[string]bool{}
	for _, u := range urlRe.FindAllString(text, -1) {
		u = strings.TrimRight(u, ".,;:!?*_`")
		if !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return urls
}

// LinksBrief asks the agent to read the task's linked pages; "" without links.
func LinksBrief(t store.Task) string {
	urls := TaskURLs(t)
	if len(urls) == 0 {
		return ""
	}
	return LinksIntro + "\n\n- " + strings.Join(urls, "\n- ")
}

// TaskContext renders the task as a plain-text brief for an agent.
func TaskContext(t store.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Task #%d: %s\n", t.ID, t.Title)
	if d := strings.TrimSpace(t.Description); d != "" {
		fmt.Fprintf(&b, "\n%s\n", d)
	}
	if len(t.Fields) > 0 {
		keys := make([]string, 0, len(t.Fields))
		for k := range t.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\nLinks:\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "- %s: %s\n", k, t.Fields[k])
		}
	}
	return strings.TrimSpace(b.String())
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}
