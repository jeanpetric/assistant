package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/cron"
	"github.com/jeanpetric/assistant/internal/store"
)

// A bot runs its prompt on a cron in a session without a task. The agent only
// judges and reports what it found (report_findings); the app turns each
// finding with a new key into a task, closes the tasks of keys reported
// resolved and makes tasks ready. A run ends with its first turn: it
// succeeds once that turn ends well with findings reported.

var (
	ErrBadBot = errors.New("invalid bot")
	// ErrNotBotRun: report_findings from a session that runs no bot run now.
	ErrNotBotRun   = errors.New("this session runs no bot run under way")
	ErrBadFindings = errors.New("invalid findings")
)

func badBot(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadBot, fmt.Sprintf(format, args...))
}

// BotTriggerPrefix starts the trigger of a bot's sessions: bot:<id>.
const BotTriggerPrefix = "bot:"

func botTrigger(id int64) string { return fmt.Sprintf("%s%d", BotTriggerPrefix, id) }

// IsBotSession says whether a bot's run started the session.
func IsBotSession(sess store.Session) bool { return strings.HasPrefix(sess.Trigger, BotTriggerPrefix) }

// Finding is one thing a bot run found; Key names it across runs.
type Finding struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Link    string `json:"link"`
}

// DoneTask is a task a bot run marks done, and why.
type DoneTask struct {
	TaskID int64  `json:"task_id"`
	Reason string `json:"reason"`
}

// FindingsReport is what a bot run reports: new findings, the keys of open
// findings that are resolved now and, from a bot that may close tasks, the
// tasks to mark done.
type FindingsReport struct {
	Findings     []Finding  `json:"findings"`
	ResolvedKeys []string   `json:"resolved_keys"`
	DoneTasks    []DoneTask `json:"done_tasks"`
}

// SaveBot validates a bot and saves it with its next run from its cron.
// Exactly one of prompt and skill is set; the kind and project exist.
func (a *App) SaveBot(ctx context.Context, b store.Bot) (store.Bot, error) {
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" {
		return b, badBot("name is required")
	}
	hasPrompt := strings.TrimSpace(b.Prompt) != ""
	if hasPrompt == (b.SkillID != nil) {
		return b, badBot("set either a prompt or a skill")
	}
	if hasPrompt {
		// A sample render catches unknown fields too, which only fail at run time.
		if _, err := RenderBotPrompt(b.Prompt, BotPromptData{Bot: b, Now: a.Now().Format(time.RFC3339), OpenFindings: "(none)"}); err != nil {
			return b, badBot("prompt template: %v", err)
		}
	} else {
		b.Prompt = ""
		if _, err := a.Store.Skill(ctx, *b.SkillID); errors.Is(err, store.ErrNotFound) {
			return b, badBot("no skill %d", *b.SkillID)
		} else if err != nil {
			return b, err
		}
	}
	spec, err := cron.Parse(b.Cron)
	if err != nil {
		return b, fmt.Errorf("%w: %v", ErrBadCron, err)
	}
	if b.AllowedTools, err = cleanAllowedTools(b.AllowedTools); err != nil {
		return b, err
	}
	if b.Kind == "" {
		b.Kind = "task"
	}
	if ok, err := a.Store.HasKind(ctx, b.Kind); err != nil {
		return b, err
	} else if !ok {
		return b, badBot("no task kind %q", b.Kind)
	}
	if _, err := a.Store.Project(ctx, b.ProjectID); errors.Is(err, store.ErrNotFound) {
		return b, badBot("no project %d", b.ProjectID)
	} else if err != nil {
		return b, err
	}
	if b.TimeoutMinutes <= 0 {
		b.TimeoutMinutes = store.DefaultBotTimeout
	}
	b.NextRunAt = nil
	if next := spec.Next(a.Now()); !next.IsZero() {
		b.NextRunAt = &next
	}
	return a.Store.SaveBot(ctx, b)
}

// cleanAllowedTools trims a bot's allowed tools and drops empty and repeated
// ones; a tool is a name or a rule such as Bash(gh pr view:*), with no comma
// (claude reads the list comma-separated) or line break.
func cleanAllowedTools(tools []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, t := range tools {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		if strings.ContainsAny(t, ",\n\r") {
			return nil, badBot("allowed tool %q has a comma or a line break", t)
		}
		if open := strings.Index(t, "("); open == 0 || (open > 0 && !strings.HasSuffix(t, ")")) {
			return nil, badBot("allowed tool %q: a rule is Tool(pattern)", t)
		}
		seen[t] = true
		out = append(out, t)
	}
	return out, nil
}

// BotAllowMode is the permission mode of a bot's turns once it allows tools:
// what nobody allowed is denied, nothing asks.
const BotAllowMode = "dontAsk"

// BotTools sets what a bot's turn may use. By default it is denied the
// app's tools but report_findings and BotDeniedBuiltins. A bot's allowed
// tools lift those denials (a rule like Bash(gh pr view:*) lifts Bash's)
// and its turns run in BotAllowMode with only them and report_findings
// allowed, so a rule allows no more than it says.
func BotTools(denied, allowed []string, reportTool string) (disallowed, allow []string, mode string) {
	if len(allowed) == 0 {
		return slices.Clone(denied), nil, ""
	}
	lifted := map[string]bool{}
	for _, t := range allowed {
		name, _, _ := strings.Cut(t, "(")
		lifted[name] = true
	}
	for _, t := range denied {
		if !lifted[t] {
			disallowed = append(disallowed, t)
		}
	}
	allow = append(slices.Clone(allowed), reportTool)
	return disallowed, allow, BotAllowMode
}

// botTools sets the tools of a bot session's turn from its bot (see BotTools);
// without its bot (deleted) the turn gets the default denials.
func (a *App) botTools(ctx context.Context, sess store.Session, req *agent.Request) {
	denied := append(slices.Clone(BotDeniedBuiltins), a.BotDisallowedTools...)
	var allowed []string
	if id, err := strconv.ParseInt(strings.TrimPrefix(sess.Trigger, BotTriggerPrefix), 10, 64); err == nil {
		if b, err := a.Store.Bot(ctx, id); err == nil {
			allowed = b.AllowedTools
		}
	}
	var mode string
	req.DisallowedTools, req.AllowedTools, mode = BotTools(denied, allowed, BotReportTool)
	if mode != "" {
		req.Mode = mode
	}
}

// BotReportTool is report_findings as claude names it.
const BotReportTool = "mcp__assistant__report_findings"

// DeleteBot deletes the bot with its runs and findings, cancelling a run
// under way; the tasks and sessions it made stay.
func (a *App) DeleteBot(ctx context.Context, id int64) error {
	b, err := a.Store.Bot(ctx, id)
	if err != nil {
		return err
	}
	if err := a.Store.DeleteBot(ctx, id); err != nil {
		return err
	}
	// After the delete: the run's end then finds no run to fail.
	if r := b.LastRun; r != nil && r.Status == store.BotRunRunning && r.SessionID != nil {
		if err := a.Cancel(ctx, *r.SessionID); err != nil {
			log.Printf("bot %d: cancel: %v", id, err)
		}
	}
	return nil
}

// RunBot runs the bot now, enabled or not; store.ErrBotRunning while a run
// is under way, ForeignBotError for another node's bot.
func (a *App) RunBot(ctx context.Context, id int64) (store.BotRun, error) {
	b, err := a.Store.Bot(ctx, id)
	if err != nil {
		return store.BotRun{}, err
	}
	node, err := a.Store.NodeID(ctx)
	if err != nil {
		return store.BotRun{}, err
	}
	if b.NodeID != node {
		return store.BotRun{}, ForeignBotError{NodeID: b.NodeID}
	}
	return a.startBotRun(ctx, b)
}

// RunDueBots runs this node's enabled bots that are due, each once however
// many of its times were missed. A bot whose run is under way skips its time.
func (a *App) RunDueBots(ctx context.Context) error {
	now := a.Now()
	due, err := a.Store.DueBots(ctx, now)
	if err != nil {
		return err
	}
	for _, b := range due {
		var next *time.Time
		if spec, err := cron.Parse(b.Cron); err == nil {
			if n := spec.Next(now); !n.IsZero() {
				next = &n
			}
		}
		if err := a.Store.SetBotNextRun(ctx, b.ID, next); err != nil {
			return err
		}
		if _, err := a.startBotRun(ctx, b); err != nil && !errors.Is(err, store.ErrBotRunning) {
			log.Printf("bot %d: %v", b.ID, err)
		}
	}
	return nil
}

// RecoverBots fails this node's runs a previous process left under way:
// their sessions died with it.
func (a *App) RecoverBots(ctx context.Context) error {
	runs, err := a.Store.InterruptedBotRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range runs {
		b, err := a.Store.Bot(ctx, r.BotID)
		if err != nil {
			return err
		}
		a.failBotRun(ctx, b, r, r.SessionID, "interrupted")
	}
	return nil
}

// startBotRun records a run and starts its session; the run fails if the
// session cannot start. Its timeout cancels the session.
func (a *App) startBotRun(ctx context.Context, b store.Bot) (store.BotRun, error) {
	run, err := a.Store.StartBotRun(ctx, b.ID)
	if err != nil {
		return run, err
	}
	body, block, model, err := a.botPrompt(ctx, b)
	if err != nil {
		a.failBotRun(ctx, b, run, nil, err.Error())
		return run, err
	}
	sess, err := a.StartSession(ctx, StartOpts{ProjectID: b.ProjectID, Prompt: body, Title: "Bot: " + b.Name, Agent: agent.Claude,
		Model: model, Workdir: b.Workdir, Trigger: botTrigger(b.ID),
		// The run knows its session before the turn starts: report_findings
		// finds the run by it.
		prompt: func(sess store.Session, prompt string) string {
			if err := a.Store.SetBotRunSession(ctx, run.ID, sess.ID); err != nil {
				log.Printf("bot run %d: %v", run.ID, err)
			}
			return prompt + "\n\n" + block(sess.ID)
		},
		done: func(ctx context.Context, sess store.Session, status string) {
			a.botTurnEnded(ctx, b.ID, run.ID, sess, status)
		},
	})
	if err != nil {
		var sid *int64
		if sess.ID != 0 {
			sid = &sess.ID
		}
		a.failBotRun(ctx, b, run, sid, err.Error())
		return run, err
	}
	time.AfterFunc(time.Duration(b.TimeoutMinutes)*a.botMinute, func() { a.botTimeout(run.ID, sess.ID) })
	return a.Store.BotRun(ctx, run.ID)
}

// botTimeout cancels the session of a run still under way.
func (a *App) botTimeout(runID, sessionID int64) {
	ctx := context.Background()
	if run, err := a.Store.BotRun(ctx, runID); err != nil || run.Status != store.BotRunRunning {
		return
	}
	a.mu.Lock()
	a.botTimedOut[sessionID] = true
	a.mu.Unlock()
	if err := a.Cancel(ctx, sessionID); err != nil {
		log.Printf("bot run %d: timeout: %v", runID, err)
	}
}

// botTurnEnded ends the run with its session's first turn: it succeeds when
// the turn ended well and reported findings, which are applied then.
func (a *App) botTurnEnded(ctx context.Context, botID, runID int64, sess store.Session, status string) {
	a.mu.Lock()
	timedOut := a.botTimedOut[sess.ID]
	delete(a.botTimedOut, sess.ID)
	a.mu.Unlock()
	run, err := a.Store.BotRun(ctx, runID)
	if err != nil || run.Status != store.BotRunRunning { // deleted with its bot
		return
	}
	b, err := a.Store.Bot(ctx, botID)
	if err != nil {
		return
	}
	switch {
	case status == store.StatusIdle && run.Report == "":
		a.failBotRun(ctx, b, run, &sess.ID, "no report_findings")
	case status == store.StatusIdle:
		a.applyFindings(ctx, b, run, sess)
	case status == store.StatusCancelled && timedOut:
		a.failBotRun(ctx, b, run, &sess.ID, fmt.Sprintf("timeout after %d min", b.TimeoutMinutes))
	case status == store.StatusCancelled, status == store.StatusInterrupted:
		a.failBotRun(ctx, b, run, &sess.ID, status)
	default:
		msg := "the session ended with an error"
		if s, err := a.Store.Session(ctx, sess.ID); err == nil && s.Error != "" {
			msg = s.Error
		}
		a.failBotRun(ctx, b, run, &sess.ID, msg)
	}
}

// failBotRun ends the run as failed: the bot shows the error until a run
// succeeds, and the user is notified.
func (a *App) failBotRun(ctx context.Context, b store.Bot, run store.BotRun, sessionID *int64, msg string) {
	run.Status, run.Error = store.BotRunFailed, msg
	if err := a.Store.FinishBotRun(ctx, run); err != nil {
		log.Printf("bot run %d: %v", run.ID, err)
	}
	if err := a.Store.SetBotError(ctx, b.ID, msg); err != nil {
		log.Printf("bot %d: %v", b.ID, err)
	}
	a.Store.NotifySession(ctx, nil, sessionID, fmt.Sprintf("Bot %s failed: %s", b.Name, msg))
}

// applyFindings turns the run's report into tasks: a task per finding with
// a key the bot never reported, ready at once or in the backlog with a
// notification; an open finding reported resolved is done if nothing ran on
// its task yet, else its thread says so. A run with nothing new is silent.
func (a *App) applyFindings(ctx context.Context, b store.Bot, run store.BotRun, sess store.Session) {
	var rep FindingsReport
	if err := json.Unmarshal([]byte(run.Report), &rep); err != nil {
		a.failBotRun(ctx, b, run, &sess.ID, "bad report: "+err.Error())
		return
	}
	all, err := a.Store.BotFindings(ctx, b.ID)
	if err != nil {
		a.failBotRun(ctx, b, run, &sess.ID, err.Error())
		return
	}
	open, err := a.Store.OpenBotFindings(ctx, b.ID)
	if err != nil {
		a.failBotRun(ctx, b, run, &sess.ID, err.Error())
		return
	}
	known := map[string]bool{}
	for _, f := range all {
		known[f.Key] = true
	}
	for _, f := range rep.Findings {
		if known[f.Key] {
			continue
		}
		known[f.Key] = true
		if a.botTask(ctx, b, run, f) {
			run.NewCount++
		}
	}
	openByKey := map[string]store.BotFinding{}
	for _, f := range open {
		openByKey[f.Key] = f
	}
	for _, key := range rep.ResolvedKeys {
		f, ok := openByKey[key]
		if !ok {
			continue
		}
		delete(openByKey, key)
		if a.resolveFinding(ctx, b, f, sess) {
			run.ResolvedCount++
		}
	}
	if b.CloseTasks {
		for _, d := range rep.DoneTasks {
			if a.closeBotTask(ctx, b, d, sess) {
				run.DoneCount++
			}
		}
	}
	run.Status = store.BotRunOK
	if err := a.Store.FinishBotRun(ctx, run); err != nil {
		log.Printf("bot run %d: %v", run.ID, err)
	}
	if err := a.Store.SetBotError(ctx, b.ID, ""); err != nil {
		log.Printf("bot %d: %v", b.ID, err)
	}
}

// botTask makes the task of a new finding and records its key.
func (a *App) botTask(ctx context.Context, b store.Bot, run store.BotRun, f Finding) bool {
	desc := strings.TrimSpace(strings.TrimSpace(f.Summary) + "\n\n" + strings.TrimSpace(f.Link))
	fields := a.WithLinkFields(ctx, desc, map[string]string{"bot": b.Name})
	task, err := a.Store.CreateTask(ctx, store.Task{Title: f.Title, Description: desc, Kind: b.Kind, ProjectID: b.ProjectID, Fields: fields})
	if err != nil {
		log.Printf("bot %d: task for %q: %v", b.ID, f.Key, err)
		return false
	}
	if _, err := a.Store.AddBotFinding(ctx, store.BotFinding{BotID: b.ID, Key: f.Key, Title: f.Title, Link: strings.TrimSpace(f.Link),
		TaskID: &task.ID, RunID: run.ID}); err != nil {
		// Without its key the next run would make the task again.
		log.Printf("bot %d: finding %q: %v", b.ID, f.Key, err)
		if err := a.Store.DeleteTask(ctx, task.ID); err != nil {
			log.Printf("bot %d: task %d: %v", b.ID, task.ID, err)
		}
		return false
	}
	taskID := task.ID
	if !b.Ready {
		a.Store.Notify(ctx, &taskID, fmt.Sprintf("Bot %s: %s", b.Name, f.Title))
		return true
	}
	// Its workflow tells the user when it needs them.
	if _, err := a.Ready(ctx, task.ID, ""); err != nil {
		a.Store.Notify(ctx, &taskID, fmt.Sprintf("Bot %s: %s (could not make it ready: %v)", b.Name, f.Title, err))
	}
	return true
}

// BotDoneNote is posted on the thread of a task a bot marked done; %s are
// the bot's name and its reason.
const BotDoneNote = "Bot %s marked this done: %s"

// closeBotTask marks a task done for a bot, as the user would by hand, and
// says why on its thread. An archived, done or deleted task is left as it is.
func (a *App) closeBotTask(ctx context.Context, b store.Bot, d DoneTask, sess store.Session) bool {
	t, err := a.Store.Task(ctx, d.TaskID)
	if err != nil {
		log.Printf("bot %d: task %d: %v", b.ID, d.TaskID, err)
		return false
	}
	if t.ArchivedAt != nil || t.Status == store.TaskDone {
		return false
	}
	if err := a.SetStatus(ctx, t.ID, store.TaskDone); err != nil {
		log.Printf("bot %d: task %d: %v", b.ID, t.ID, err)
		return false
	}
	if _, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: t.ID, SessionID: &sess.ID,
		Body: fmt.Sprintf(BotDoneNote, b.Name, d.Reason)}); err != nil {
		log.Printf("bot %d: task %d: %v", b.ID, t.ID, err)
	}
	return true
}

// BotResolvedNote is posted on the thread of a task something already runs
// on when its bot sees it resolved; %s is the bot's name.
const BotResolvedNote = "Bot %s sees this as resolved."

// resolveFinding closes an open finding's task if nothing ran on it yet;
// otherwise the task stays as it is and its thread says the bot sees it
// resolved.
func (a *App) resolveFinding(ctx context.Context, b store.Bot, f store.BotFinding, sess store.Session) bool {
	started, err := a.Store.TaskStarted(ctx, *f.TaskID)
	if err != nil {
		log.Printf("bot %d: task %d: %v", b.ID, *f.TaskID, err)
		return false
	}
	if !started {
		if err := a.SetStatus(ctx, *f.TaskID, store.TaskDone); err != nil {
			log.Printf("bot %d: task %d: %v", b.ID, *f.TaskID, err)
			return false
		}
		return true
	}
	if _, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: *f.TaskID, SessionID: &sess.ID,
		Body: fmt.Sprintf(BotResolvedNote, b.Name)}); err != nil {
		log.Printf("bot %d: task %d: %v", b.ID, *f.TaskID, err)
		return false
	}
	return true
}

// ReportFindings keeps what a bot run's session reports; it is applied when
// the run's turn ends, and a later report in the run replaces it. A finding
// needs a key and a title; a key is either found or resolved; a key found
// twice counts once, the first time.
func (a *App) ReportFindings(ctx context.Context, sessionID int64, rep FindingsReport) error {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if !IsBotSession(sess) {
		return ErrNotBotRun
	}
	run, err := a.Store.RunningBotRun(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotBotRun
	} else if err != nil {
		return err
	}
	b, err := a.Store.Bot(ctx, run.BotID)
	if err != nil {
		return err
	}
	clean := FindingsReport{Findings: []Finding{}, ResolvedKeys: []string{}, DoneTasks: []DoneTask{}}
	if len(rep.DoneTasks) > 0 && !b.CloseTasks {
		return fmt.Errorf("%w: this bot may not mark tasks done (its close_tasks is off)", ErrBadFindings)
	}
	done := map[int64]bool{}
	for i, d := range rep.DoneTasks {
		d.Reason = strings.TrimSpace(d.Reason)
		if d.TaskID <= 0 || d.Reason == "" {
			return fmt.Errorf("%w: done task %d needs a task_id and a reason", ErrBadFindings, i+1)
		}
		if done[d.TaskID] {
			continue
		}
		done[d.TaskID] = true
		clean.DoneTasks = append(clean.DoneTasks, d)
	}
	found := map[string]bool{}
	for i, f := range rep.Findings {
		f.Key, f.Title, f.Summary, f.Link = strings.TrimSpace(f.Key), strings.TrimSpace(f.Title), strings.TrimSpace(f.Summary), strings.TrimSpace(f.Link)
		if f.Key == "" || f.Title == "" {
			return fmt.Errorf("%w: finding %d needs a key and a title", ErrBadFindings, i+1)
		}
		if found[f.Key] {
			continue
		}
		found[f.Key] = true
		clean.Findings = append(clean.Findings, f)
	}
	resolved := map[string]bool{}
	for _, key := range rep.ResolvedKeys {
		key = strings.TrimSpace(key)
		if found[key] {
			return fmt.Errorf("%w: key %q is both found and resolved", ErrBadFindings, key)
		}
		if key == "" || resolved[key] {
			continue
		}
		resolved[key] = true
		clean.ResolvedKeys = append(clean.ResolvedKeys, key)
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	return a.Store.SetBotRunReport(ctx, run.ID, string(raw))
}

// BotPromptData is what a bot's prompt template can reference:
// {{.Bot.Name}}, {{.Now}}, {{.LastRunAt}} (when the last successful run
// started, empty if none) and {{.OpenFindings}}.
type BotPromptData struct {
	Bot          store.Bot
	Now          string // RFC 3339
	LastRunAt    string // RFC 3339; empty: no run succeeded yet
	OpenFindings string // a line per open finding, or (none)
}

// RenderBotPrompt renders a bot's prompt template; missing keys are empty.
func RenderBotPrompt(tmpl string, d BotPromptData) (string, error) {
	t, err := template.New("bot").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, d); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// botPrompt is a run's prompt: the bot's, rendered (a skill's as it is),
// and the "Bot run" block that follows it once the session's id is known.
func (a *App) botPrompt(ctx context.Context, b store.Bot) (body string, block func(sessionID int64) string, model string, err error) {
	last := ""
	if at, err := a.Store.LastOKBotRunStart(ctx, b.ID); err != nil {
		return "", nil, "", err
	} else if at != nil {
		last = at.Format(time.RFC3339)
	}
	open, err := a.Store.OpenBotFindings(ctx, b.ID)
	if err != nil {
		return "", nil, "", err
	}
	findings := FormatOpenFindings(open)
	model = b.Model
	if b.SkillID == nil && strings.TrimSpace(b.Prompt) == "" {
		// Its skill was deleted (ON DELETE SET NULL): a run would have nothing to do.
		return "", nil, "", errors.New("the bot has neither a prompt nor a skill (its skill was deleted?)")
	}
	if b.SkillID != nil {
		sk, err := a.Store.Skill(ctx, *b.SkillID)
		if err != nil {
			return "", nil, "", fmt.Errorf("skill: %w", err)
		}
		body = sk.Body
		if model == "" {
			model = sk.Model
		}
	} else if body, err = RenderBotPrompt(b.Prompt, BotPromptData{Bot: b, Now: a.Now().Format(time.RFC3339), LastRunAt: last,
		OpenFindings: findings}); err != nil {
		return "", nil, "", fmt.Errorf("prompt template: %w", err)
	}
	return body, func(id int64) string { return BotRunBlock(id, last, findings, b.CloseTasks) }, model, nil
}

// FormatOpenFindings lists findings a line each: - key | title | link | task #id.
func FormatOpenFindings(open []store.BotFinding) string {
	if len(open) == 0 {
		return "(none)"
	}
	lines := make([]string, len(open))
	for i, f := range open {
		var task int64
		if f.TaskID != nil {
			task = *f.TaskID
		}
		lines[i] = fmt.Sprintf("- %s | %s | %s | task #%d", f.Key, f.Title, f.Link, task)
	}
	return strings.Join(lines, "\n")
}

// BotRunBlock ends every run's prompt: what the run needs to report;
// closeTasks adds done_tasks.
func BotRunBlock(sessionID int64, lastRunAt, openFindings string, closeTasks bool) string {
	if lastRunAt == "" {
		lastRunAt = "none"
	}
	done := ""
	if closeTasks {
		done = "\n- done_tasks: tasks to mark done, each with its task_id and a short reason (it goes on the task's thread)."
	}
	return fmt.Sprintf(`---

## Bot run

Session id: %d
Last successful run started: %s

Open findings, reported earlier and not resolved yet (key | title | link | task):
%s

End this run with exactly one call to the report_findings tool with session_id %d:
- findings: what you found that is new, each with a key (it names the finding in every later run), title, summary and link;
- resolved_keys: the keys of open findings above that are resolved now.%s
A key reported before is never reported again. Your text reply is ignored.`, sessionID, lastRunAt, openFindings, sessionID, done)
}
