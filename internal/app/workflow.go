package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

// A workflow takes a task of its kind through phases of steps: the steps of
// a phase run side by side, and the next phase starts once all of them have
// passed. A failed step's fixer runs (one fixer at a time, in step order),
// then the whole phase runs again, up to the step's round limit; whatever the
// engine can't settle waits for the user ("needs you"), with a question on
// the task's thread. The state lives in the database, written before a step's
// session or command starts, so a restart loses no step. Only the node that
// started a run goes on with it: its agents and commands run there.

// WorkflowTrigger is the trigger of the sessions a workflow starts: its
// steps' and fixers'. They never run skill automations nor move the task.
const WorkflowTrigger = "workflow"

var (
	ErrNoWorkflow     = errors.New("the task's kind has no workflow")
	ErrWorkflowActive = errors.New("the task has a workflow under way")
	ErrNoActiveRun    = errors.New("the task has no workflow under way")
	// ErrWorkflowState: the control does not fit where the workflow is.
	ErrWorkflowState = errors.New("the workflow is not there")
	// ErrNotStepSession: report_step from a session that runs no step now.
	ErrNotStepSession = errors.New("this session runs no step of a workflow under way")
	ErrBadVerdict     = errors.New("verdict must be pass, fail or needs_you")
	ErrBadWorkflow    = errors.New("invalid workflow")
	// ErrNotInReview: only a task for review can be approved.
	ErrNotInReview = errors.New("only a task for review can be approved")
	// ErrBadStatus: a status set by hand is done or backlog.
	ErrBadStatus = errors.New("status must be done or backlog")
)

func stateErr(msg string) error { return fmt.Errorf("%w: %s", ErrWorkflowState, msg) }

func badWorkflow(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadWorkflow, fmt.Sprintf(format, args...))
}

// Defaults of a step.
const (
	DefaultMaxRounds      = 3
	DefaultCommandTimeout = 600 // seconds
	maxCommandOutput      = 64 << 10
)

// runningCommand is a command step's process: cancel kills it, gen tells its
// end from that of a later run of the same step.
type runningCommand struct {
	cancel context.CancelFunc
	gen    int64
}

// runLock serializes what happens to one run.
func (a *App) runLock(id int64) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.wfLocks == nil {
		a.wfLocks = map[int64]*sync.Mutex{}
	}
	l, ok := a.wfLocks[id]
	if !ok {
		l = &sync.Mutex{}
		a.wfLocks[id] = l
	}
	return l
}

func (a *App) isRunning(sessionID int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.running[sessionID]
	return ok
}

func (a *App) isStopping() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopping
}

// ---- definitions ----

// SaveWorkflow checks a kind's workflow and saves it: at least one phase,
// each with at least one step; a skill step names a skill, a command step a
// command, a fixer an existing skill; rounds at least 1. Steps without an id
// get one; a gate and a conversation (whose skill is optional) have neither
// fixer nor rounds.
func (a *App) SaveWorkflow(ctx context.Context, w store.Workflow) (store.Workflow, error) {
	if ok, err := a.Store.HasKind(ctx, w.Kind); err != nil {
		return w, err
	} else if !ok {
		return w, badWorkflow("unknown kind %q", w.Kind)
	}
	if w.Name = strings.TrimSpace(w.Name); w.Name == "" {
		w.Name = w.Kind
	}
	if len(w.Phases) == 0 {
		return w, badWorkflow("a workflow needs at least one phase")
	}
	for _, lane := range []*int64{w.StartLaneID, w.DoneLaneID} { // kept, unused
		if lane == nil {
			continue
		}
		if _, err := a.Store.Lane(ctx, *lane); errors.Is(err, store.ErrNotFound) {
			return w, badWorkflow("lane %d does not exist", *lane)
		} else if err != nil {
			return w, err
		}
	}
	skillExists := func(id *int64, what string) error {
		if id == nil {
			return nil
		}
		if _, err := a.Store.Skill(ctx, *id); errors.Is(err, store.ErrNotFound) {
			return badWorkflow("%s: skill %d does not exist", what, *id)
		} else if err != nil {
			return err
		}
		return nil
	}
	ids := map[string]bool{}
	for _, ph := range w.Phases {
		for _, st := range ph.Steps {
			if st.ID != "" {
				if ids[st.ID] {
					return w, badWorkflow("step id %q is used twice", st.ID)
				}
				ids[st.ID] = true
			}
		}
	}
	next := 1
	for p := range w.Phases {
		ph := &w.Phases[p]
		if ph.Name = strings.TrimSpace(ph.Name); ph.Name == "" {
			ph.Name = fmt.Sprintf("Phase %d", p+1)
		}
		if len(ph.Steps) == 0 {
			return w, badWorkflow("phase %q has no steps", ph.Name)
		}
		for i := range ph.Steps {
			st := &ph.Steps[i]
			if st.ID == "" {
				for ids[fmt.Sprintf("s%d", next)] {
					next++
				}
				st.ID = fmt.Sprintf("s%d", next)
				ids[st.ID] = true
			}
			st.Name = strings.TrimSpace(st.Name)
			what := fmt.Sprintf("phase %q, step %d", ph.Name, i+1)
			switch st.Type {
			case store.StepSkill:
				if st.SkillID == nil {
					return w, badWorkflow("%s: a skill step needs a skill", what)
				}
				if err := skillExists(st.SkillID, what); err != nil {
					return w, err
				}
				st.Command, st.TimeoutSeconds, st.FailCodes = "", 0, nil
				if st.Name == "" {
					sk, _ := a.Store.Skill(ctx, *st.SkillID)
					st.Name = sk.Name
				}
			case store.StepCommand:
				if st.Command = strings.TrimSpace(st.Command); st.Command == "" {
					return w, badWorkflow("%s: a command step needs a command", what)
				}
				if _, err := template.New("command").Parse(st.Command); err != nil {
					return w, badWorkflow("%s: command: %v", what, err)
				}
				if st.TimeoutSeconds < 0 {
					return w, badWorkflow("%s: timeout must be positive", what)
				}
				if st.TimeoutSeconds == 0 {
					st.TimeoutSeconds = DefaultCommandTimeout
				}
				for _, c := range st.FailCodes {
					if c < 1 || c > 255 {
						return w, badWorkflow("%s: fail codes must be exit codes from 1 to 255", what)
					}
				}
				st.SkillID = nil
				if st.Name == "" {
					st.Name = firstLine(st.Command, 40)
				}
			case store.StepGate:
				st.SkillID, st.Command, st.TimeoutSeconds, st.FailCodes, st.FixerSkillID, st.MaxRounds = nil, "", 0, nil, nil, 0
				if st.Name == "" {
					st.Name = "Approve"
				}
				continue
			case store.StepConversation:
				if err := skillExists(st.SkillID, what); err != nil {
					return w, err
				}
				st.Command, st.TimeoutSeconds, st.FailCodes, st.FixerSkillID, st.MaxRounds = "", 0, nil, nil, 0
				if st.Name == "" {
					st.Name = store.BuiltinWorkflowName
					if st.SkillID != nil {
						sk, _ := a.Store.Skill(ctx, *st.SkillID)
						st.Name = sk.Name
					}
				}
				continue
			default:
				return w, badWorkflow("%s: type must be skill, command, gate or conversation", what)
			}
			if err := skillExists(st.FixerSkillID, what+" fixer"); err != nil {
				return w, err
			}
			if st.MaxRounds < 0 {
				return w, badWorkflow("%s: max_rounds must be at least 1", what)
			}
			if st.MaxRounds == 0 {
				st.MaxRounds = DefaultMaxRounds
			}
		}
	}
	return a.Store.SaveWorkflow(ctx, w)
}

// ---- controls ----

// StartWorkflow starts the workflow of the task's kind on it (the built-in
// Conversation if the kind has none), from a copy of it: later changes to
// the workflow leave this run alone. The task is running, and the first
// phase's steps start; prompt, if set, is the first message of a
// conversation among them (else it starts from the task). This is what Ready
// does; a start that fails leaves the task as it was.
func (a *App) StartWorkflow(ctx context.Context, taskID int64, prompt string) (store.WorkflowRun, error) {
	return a.startWorkflow(ctx, taskID, StartOpts{Prompt: prompt})
}

// startWorkflow is StartWorkflow; the first conversation's session starts
// with first's prompt and settings (agent, model, mode, workdir, title,
// report_to).
func (a *App) startWorkflow(ctx context.Context, taskID int64, first StartOpts) (store.WorkflowRun, error) {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return store.WorkflowRun{}, err
	}
	w, err := a.Store.WorkflowFor(ctx, task.Kind)
	if err != nil {
		return store.WorkflowRun{}, err
	}
	if a.isStopping() {
		return store.WorkflowRun{}, ErrStopping
	}
	a.wfStartMu.Lock()
	if in, err := a.Store.InWorkflow(ctx, taskID); err != nil || in {
		a.wfStartMu.Unlock()
		if err == nil {
			err = ErrWorkflowActive
		}
		return store.WorkflowRun{}, err
	}
	run, err := a.Store.CreateWorkflowRun(ctx, taskID, w)
	a.wfStartMu.Unlock()
	if err != nil {
		return run, err
	}
	l := a.runLock(run.ID)
	l.Lock()
	defer l.Unlock()
	a.answerWorkflow(ctx, taskID)
	a.startsWork(ctx, task, "its workflow was started")
	first.Prompt = strings.TrimSpace(first.Prompt)
	{
		a.mu.Lock()
		if a.wfOpening == nil {
			a.wfOpening = map[int64]StartOpts{}
		}
		a.wfOpening[run.ID] = first
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			delete(a.wfOpening, run.ID)
			a.mu.Unlock()
		}()
	}
	a.startPhase(ctx, run.ID, 0)
	return a.Store.WorkflowRun(ctx, run.ID)
}

// activeOwnedRun is the task's run under way, refused if another node runs it.
func (a *App) activeOwnedRun(ctx context.Context, taskID int64) (store.WorkflowRun, error) {
	run, err := a.Store.ActiveWorkflowRun(ctx, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return run, ErrNoActiveRun
	} else if err != nil {
		return run, err
	}
	if !run.Owned {
		return run, ForeignSessionError{Node: run.Node()}
	}
	return run, nil
}

// StopWorkflow stops the task's workflow: its steps' and fixers' sessions are
// cancelled and its commands killed; the steps that ran are pending again.
// A stopped run does not go on; a new start begins afresh. The task is back
// in the backlog, and its thread says so.
func (a *App) StopWorkflow(ctx context.Context, taskID int64) error {
	return a.stopWorkflow(ctx, taskID, "you stopped it")
}

// stopWorkflow is StopWorkflow; why goes on the thread.
func (a *App) stopWorkflow(ctx context.Context, taskID int64, why string) error {
	run, err := a.activeOwnedRun(ctx, taskID)
	if err != nil {
		return err
	}
	l := a.runLock(run.ID)
	l.Lock()
	defer l.Unlock()
	if run, err = a.Store.WorkflowRun(ctx, run.ID); err != nil || !run.Active() {
		return err
	}
	a.halt(ctx, run)
	run.Status, run.Reason = store.RunStopped, "stopped by the user"
	a.answerWorkflow(ctx, taskID)
	if err := a.Store.UpdateWorkflowRun(ctx, run); err != nil {
		return err
	}
	a.postWorkflow(ctx, taskID, fmt.Sprintf("Workflow %q stopped: %s. The task is back in the backlog.", run.Workflow.Name, why))
	return nil
}

// StopWorkflowFor stops the task's workflow, if it runs one here; for a task
// archived or deleted.
func (a *App) StopWorkflowFor(ctx context.Context, taskID int64) {
	if err := a.stopWorkflow(ctx, taskID, "the task was archived or deleted"); err != nil && !errors.Is(err, ErrNoActiveRun) {
		log.Printf("task %d: stop workflow: %v", taskID, err)
	}
}

// halt cancels what the run's steps run now and makes those steps pending.
func (a *App) halt(ctx context.Context, run store.WorkflowRun) {
	for _, st := range run.Steps {
		if st.Status != store.StepRunning && st.Status != store.StepFixing && st.Status != store.StepWaiting {
			continue
		}
		a.cancelStep(ctx, st)
		st.Status = store.StepPending
		a.saveStep(ctx, st)
	}
}

// cancelStep cancels the session or command a step runs, or its fixer.
func (a *App) cancelStep(ctx context.Context, st store.WorkflowRunStep) {
	a.mu.Lock()
	if c, ok := a.commands[st.ID]; ok {
		delete(a.commands, st.ID)
		c.cancel()
	}
	a.mu.Unlock()
	for _, id := range []*int64{st.SessionID, st.FixerSessionID} {
		if id != nil && a.isRunning(*id) {
			if err := a.Cancel(ctx, *id); err != nil {
				log.Printf("workflow step %d: cancel session %d: %v", st.ID, *id, err)
			}
		}
	}
}

// ResumeWorkflow goes on with a workflow that needs the user: the current
// phase's steps that have not passed run again, and its round count starts
// over: the user has stepped in.
func (a *App) ResumeWorkflow(ctx context.Context, taskID int64) error {
	run, err := a.activeOwnedRun(ctx, taskID)
	if err != nil {
		return err
	}
	l := a.runLock(run.ID)
	l.Lock()
	defer l.Unlock()
	if run, err = a.Store.WorkflowRun(ctx, run.ID); err != nil {
		return err
	}
	if run.Status != store.RunNeedsYou {
		return stateErr("only a workflow that needs you can go on")
	}
	run.Status, run.Round, run.Reason = store.RunRunning, 0, ""
	if err := a.Store.UpdateWorkflowRun(ctx, run); err != nil {
		return err
	}
	a.answerWorkflow(ctx, taskID)
	var again []store.WorkflowRunStep
	for _, st := range run.PhaseSteps(run.Phase) {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		if st.Passed() || def.Type == store.StepGate {
			continue
		}
		// A conversation goes on in its session: it is the user's turn.
		if def.Type == store.StepConversation && st.SessionID != nil {
			if st.Status != store.StepRunning {
				st.Status = store.StepWaiting
				a.saveStep(ctx, st)
			}
			continue
		}
		a.cancelStep(ctx, st)
		again = append(again, st)
	}
	a.runSteps(ctx, run, again)
	return nil
}

// FinishConversation ends a conversation step of the current phase: it
// passes, and the workflow goes on. A turn its session runs goes on too.
func (a *App) FinishConversation(ctx context.Context, stepID int64) error {
	st, run, unlock, err := a.stepRun(ctx, stepID)
	if err != nil {
		return err
	}
	defer unlock()
	if def, _ := run.Workflow.Step(st.Phase, st.StepID); def.Type != store.StepConversation {
		return stateErr("the step is not a conversation")
	}
	if st.Passed() {
		return stateErr("the step has passed already")
	}
	st.Status, st.Verdict = store.StepPass, ""
	st.FinishedAt = a.nowPtr()
	a.saveStep(ctx, st)
	a.evaluate(ctx, run.ID)
	return nil
}

// conversationGoesOn: the user's message starts a turn of a conversation
// step's session; the step runs again and the run with it.
func (a *App) conversationGoesOn(ctx context.Context, sessionID int64) {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil || sess.TaskID == 0 {
		return
	}
	run, err := a.Store.ActiveWorkflowRun(ctx, sess.TaskID)
	if err != nil || !run.Owned {
		return
	}
	l := a.runLock(run.ID)
	l.Lock()
	defer l.Unlock()
	if run, err = a.Store.WorkflowRun(ctx, run.ID); err != nil || !run.Active() {
		return
	}
	st, ok := stepOfSession(run, sessionID)
	if def, _ := run.Workflow.Step(st.Phase, st.StepID); !ok || def.Type != store.StepConversation || st.Status == store.StepRunning {
		return
	}
	st.Status, st.Summary = store.StepRunning, ""
	st.FinishedAt = nil
	a.saveStep(ctx, st)
	a.wake(ctx, &run)
}

// Ready starts the task's workflow (see StartWorkflow); the user has seen
// how its agents' turns ended.
func (a *App) Ready(ctx context.Context, taskID int64, prompt string) (store.WorkflowRun, error) {
	if err := a.Store.SeeTaskSessions(ctx, taskID); err != nil {
		return store.WorkflowRun{}, err
	}
	return a.StartWorkflow(ctx, taskID, prompt)
}

// Approve closes a task that is for review: it is done.
func (a *App) Approve(ctx context.Context, taskID int64) error {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if task.StoredStatus != store.TaskReview {
		return ErrNotInReview
	}
	if err := a.Store.SeeTaskSessions(ctx, taskID); err != nil {
		return err
	}
	_, err = a.Store.SetTaskStatus(ctx, taskID, store.TaskDone)
	return err
}

// SetStatus sets the task's status by hand: done, or back to the backlog.
// A workflow under way stops first, as Stop does.
func (a *App) SetStatus(ctx context.Context, taskID int64, status string) error {
	if status != store.TaskDone && status != store.TaskBacklog {
		return ErrBadStatus
	}
	if _, err := a.Store.Task(ctx, taskID); err != nil {
		return err
	}
	why := "you marked the task done"
	if status == store.TaskBacklog {
		why = "you put the task back in the backlog"
	}
	if err := a.stopWorkflow(ctx, taskID, why); err != nil && !errors.Is(err, ErrNoActiveRun) {
		return err
	}
	if err := a.Store.SeeTaskSessions(ctx, taskID); err != nil {
		return err
	}
	_, err := a.Store.SetTaskStatus(ctx, taskID, status)
	return err
}

// stepRun is a step of a run under way here, with its run, locked: unlock
// must be called.
func (a *App) stepRun(ctx context.Context, stepID int64) (st store.WorkflowRunStep, run store.WorkflowRun, unlock func(), err error) {
	if st, err = a.Store.WorkflowRunStep(ctx, stepID); err != nil {
		return
	}
	if run, err = a.Store.WorkflowRun(ctx, st.RunID); err != nil {
		return
	}
	if !run.Owned {
		err = ForeignSessionError{Node: run.Node()}
		return
	}
	l := a.runLock(run.ID)
	l.Lock()
	unlock = l.Unlock
	if run, err = a.Store.WorkflowRun(ctx, st.RunID); err == nil {
		st, err = a.Store.WorkflowRunStep(ctx, stepID)
	}
	if err == nil && !run.Active() {
		err = stateErr("the workflow is not under way")
	}
	if err == nil && st.Phase != run.Phase {
		err = stateErr("the step is not in the current phase")
	}
	if err != nil {
		unlock()
	}
	return
}

// SkipStep makes a step of the current phase that has not passed count as
// passed, cancelling what it runs; the phase goes on if that was the last.
func (a *App) SkipStep(ctx context.Context, stepID int64) error {
	st, run, unlock, err := a.stepRun(ctx, stepID)
	if err != nil {
		return err
	}
	defer unlock()
	if st.Passed() {
		return stateErr("the step has passed already")
	}
	a.cancelStep(ctx, st)
	st.Status, st.Verdict = store.StepSkipped, ""
	st.FinishedAt = a.nowPtr()
	a.saveStep(ctx, st)
	a.evaluate(ctx, run.ID)
	return nil
}

// ApproveGate lets a gate of the current phase pass.
func (a *App) ApproveGate(ctx context.Context, stepID int64) error {
	st, run, unlock, err := a.stepRun(ctx, stepID)
	if err != nil {
		return err
	}
	defer unlock()
	if def, _ := run.Workflow.Step(st.Phase, st.StepID); def.Type != store.StepGate || st.Status != store.StepPending {
		return stateErr("the step is not a gate waiting for approval")
	}
	st.Status = store.StepApproved
	st.FinishedAt = a.nowPtr()
	a.saveStep(ctx, st)
	a.evaluate(ctx, run.ID)
	return nil
}

// RejectGate rejects a gate of the current phase: the workflow ends
// rejected, the task stays where it is and the thread says why.
func (a *App) RejectGate(ctx context.Context, stepID int64, comment string) error {
	st, run, unlock, err := a.stepRun(ctx, stepID)
	if err != nil {
		return err
	}
	defer unlock()
	def, _ := run.Workflow.Step(st.Phase, st.StepID)
	if def.Type != store.StepGate || st.Status != store.StepPending {
		return stateErr("the step is not a gate waiting for approval")
	}
	comment = strings.TrimSpace(comment)
	st.Status, st.Summary = store.StepRejected, comment
	st.FinishedAt = a.nowPtr()
	a.saveStep(ctx, st)
	a.halt(ctx, run)
	run.Status, run.Reason = store.RunRejected, fmt.Sprintf("%q was rejected", def.Name)
	if err := a.Store.UpdateWorkflowRun(ctx, run); err != nil {
		return err
	}
	a.answerWorkflow(ctx, run.TaskID)
	body := fmt.Sprintf("Workflow %q stopped: you rejected %q.", run.Workflow.Name, def.Name)
	if comment != "" {
		body += "\n\n" + comment
	}
	a.postWorkflow(ctx, run.TaskID, body)
	return nil
}

// ReportStep takes the verdict of the session that runs a step: pass, fail
// or needs_you, with a short summary and, on fail, findings for the fixer.
// It counts once the session's turn ends; the latest report of a turn wins.
func (a *App) ReportStep(ctx context.Context, sessionID int64, verdict, summary, findings string) error {
	switch verdict {
	case store.StepPass, store.StepFail, store.StepNeedsYou:
	default:
		return ErrBadVerdict
	}
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	if sess.TaskID == 0 || sess.Trigger != WorkflowTrigger {
		return ErrNotStepSession
	}
	run, err := a.Store.ActiveWorkflowRun(ctx, sess.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotStepSession
	} else if err != nil {
		return err
	}
	l := a.runLock(run.ID)
	l.Lock()
	defer l.Unlock()
	if run, err = a.Store.WorkflowRun(ctx, run.ID); err != nil {
		return err
	}
	st, ok := stepOfSession(run, sessionID)
	if !ok {
		return ErrNotStepSession
	}
	st.Verdict, st.Summary, st.Findings = verdict, strings.TrimSpace(summary), strings.TrimSpace(findings)
	if err := a.Store.UpdateWorkflowRunStep(ctx, st); err != nil {
		return err
	}
	// Reported from outside a turn: it counts now.
	if !a.isRunning(sessionID) && run.Owned {
		a.stepTurnEnded(ctx, run, st, sess, store.StatusIdle)
	}
	return nil
}

// stepOfSession is the current phase's step the session runs, or ran and
// waits for the user (a conversation waits for the user's message).
func stepOfSession(run store.WorkflowRun, sessionID int64) (store.WorkflowRunStep, bool) {
	for _, st := range run.PhaseSteps(run.Phase) {
		if st.SessionID != nil && *st.SessionID == sessionID &&
			(st.Status == store.StepRunning || st.Status == store.StepNeedsYou || st.Status == store.StepWaiting) {
			return st, true
		}
	}
	return store.WorkflowRunStep{}, false
}

// RecoverWorkflows picks up this node's runs after a restart (after
// RecoverTerminals): a step whose session or command died with the app needs the user (commands don't run
// again by themselves: one may count a round); a gate keeps waiting; a run
// between steps goes on.
func (a *App) RecoverWorkflows(ctx context.Context) error {
	runs, err := a.Store.ActiveWorkflowRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range runs {
		func() {
			l := a.runLock(r.ID)
			l.Lock()
			defer l.Unlock()
			run, err := a.Store.WorkflowRun(ctx, r.ID)
			if err != nil || !run.Active() {
				return
			}
			var died []string
			for _, st := range run.PhaseSteps(run.Phase) {
				def, _ := run.Workflow.Step(st.Phase, st.StepID)
				switch {
				case st.Status == store.StepRunning && st.SessionID != nil && a.isRunning(*st.SessionID):
					// Its turn ran on in tmux and is read again (RecoverTerminals).
				case st.Status == store.StepRunning && def.Type == store.StepConversation:
					st.Status, st.Summary = store.StepWaiting, "the app restarted during the agent's turn"
					a.saveStep(ctx, st)
				case st.Status == store.StepRunning:
					st.Status, st.Summary = store.StepNeedsYou, "the app restarted while the step ran"
					st.FinishedAt = a.nowPtr()
					a.saveStep(ctx, st)
					died = append(died, fmt.Sprintf("%q", def.Name))
				case st.Status == store.StepFixing:
					died = append(died, fmt.Sprintf("the fixer of %q", def.Name))
				}
			}
			switch {
			case len(died) > 0:
				a.needsYou(ctx, run, "The app restarted while "+strings.Join(died, ", ")+" ran. Continue the workflow to run the steps again.")
			case run.Status == store.RunRunning:
				a.evaluate(ctx, run.ID)
			}
		}()
	}
	if n, err := a.Store.SettleRunningTasks(ctx); err != nil {
		return err
	} else if n > 0 {
		log.Printf("%d running tasks with nothing running on them are up for review", n)
	}
	return nil
}

// ---- the engine ----

// startPhase enters a phase: its round count starts at 0 and all its steps run.
func (a *App) startPhase(ctx context.Context, runID int64, phase int) {
	run, err := a.Store.WorkflowRun(ctx, runID)
	if err != nil {
		log.Printf("workflow run %d: %v", runID, err)
		return
	}
	run.Phase, run.Round = phase, 0
	if !a.wake(ctx, &run) {
		return
	}
	a.runSteps(ctx, run, run.PhaseSteps(phase))
}

// runSteps runs the steps (of the run's current phase) afresh: their state is
// written first, then their sessions and commands start; a gate waits for the
// user. Then the phase is looked at, should nothing run.
func (a *App) runSteps(ctx context.Context, run store.WorkflowRun, steps []store.WorkflowRunStep) {
	var launch []store.WorkflowRunStep
	for _, st := range steps {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		st.Status, st.SessionID, st.Verdict, st.Summary, st.Findings, st.Output, st.ExitCode = store.StepRunning, nil, "", "", "", "", nil
		st.StartedAt, st.FinishedAt = a.nowPtr(), nil
		if def.Type == store.StepGate {
			st.Status = store.StepPending
			taskID := run.TaskID
			a.Store.Notify(ctx, &taskID, fmt.Sprintf("Workflow %q waits for your approval: %s", run.Workflow.Name, def.Name))
		}
		if a.saveStep(ctx, st) && def.Type != store.StepGate {
			launch = append(launch, st)
		}
	}
	task, err := a.Store.Task(ctx, run.TaskID)
	for _, st := range launch {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		if err == nil {
			err = a.launchStep(ctx, run, task, def, &st)
		}
		if err != nil {
			st.Status, st.Summary = store.StepNeedsYou, err.Error()
			st.FinishedAt = a.nowPtr()
			a.saveStep(ctx, st)
		}
		err = nil
	}
	a.evaluate(ctx, run.ID)
}

// launchStep starts a step's session or command.
func (a *App) launchStep(ctx context.Context, run store.WorkflowRun, task store.Task, def store.WorkflowStep, st *store.WorkflowRunStep) error {
	switch def.Type {
	case store.StepSkill:
		if def.SkillID == nil {
			return errors.New("the step has no skill")
		}
		if _, err := a.Store.Skill(ctx, *def.SkillID); errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("the skill of %q no longer exists", def.Name)
		}
		sess, err := a.StartSession(ctx, StartOpts{TaskID: task.ID, SkillID: def.SkillID, Prompt: a.stepContext(run, def),
			Title: run.Workflow.Name + ": " + def.Name, Trigger: WorkflowTrigger})
		if sess.ID != 0 {
			st.SessionID = &sess.ID
			a.saveStep(ctx, *st)
		}
		return err
	case store.StepCommand:
		return a.runCommand(ctx, run, task, def, *st)
	case store.StepConversation:
		return a.startConversation(ctx, run, task, def, st)
	}
	return fmt.Errorf("unknown step type %q", def.Type)
}

// ConversationNote tells a conversation's agent what it is and how it ends.
const ConversationNote = "This session is the conversation %q of the workflow %q on this task: you work on it with the user, turn by turn. " +
	"Once the user says the work is done, report it with the report_step tool: session_id this session's id (the one you give post_task_message), " +
	"verdict pass and a short summary. Don't start sessions, don't move the task and don't report pass before the user says so."

// startConversation starts a conversation step's session: with the step's
// skill if it has one, else from the first message Ready was given or, by
// default, the task with its context.
func (a *App) startConversation(ctx context.Context, run store.WorkflowRun, task store.Task, def store.WorkflowStep, st *store.WorkflowRunStep) error {
	a.mu.Lock()
	first := a.wfOpening[run.ID]
	delete(a.wfOpening, run.ID) // the first conversation alone takes it
	a.mu.Unlock()
	opening := first.Prompt
	note := fmt.Sprintf(ConversationNote, def.Name, run.Workflow.Name)
	o := StartOpts{TaskID: task.ID, Title: orElse(first.Title, task.Title), Trigger: WorkflowTrigger,
		Agent: first.Agent, Model: first.Model, Mode: first.Mode, Workdir: first.Workdir, ReportTo: first.ReportTo}
	switch {
	case def.SkillID != nil:
		if _, err := a.Store.Skill(ctx, *def.SkillID); errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("the skill of %q no longer exists", def.Name)
		}
		o.SkillID, o.Title, o.Prompt = def.SkillID, "", strings.TrimSpace(opening+"\n\n"+note)
	case opening != "":
		o.Prompt = opening + "\n\n---\n\n" + note
		if shared := a.sharedBrief(ctx, task); shared != "" {
			o.Prompt = shared + "\n\n---\n\n" + o.Prompt
		}
	default:
		o.Prompt = a.TaskBrief(ctx, task) + "\n\n---\n\n" + note
	}
	sess, err := a.StartSession(ctx, o)
	if sess.ID != 0 {
		st.SessionID = &sess.ID
		a.saveStep(ctx, *st)
	}
	return err
}

// StepNote tells a step's session it is one, how to report and what not to do.
const StepNote = "This session is the step %q of the workflow %q on this task (phase %d of %d: %q). " +
	"When you are done, report the outcome with the report_step tool: session_id this session's id (the one you give post_task_message), " +
	"verdict pass, fail or needs_you, a short summary and, on fail, findings: what is wrong, for the session that fixes it. " +
	"A turn that ends without report_step counts as needs_you: the user is asked. " +
	"The workflow runs the next steps, the fixes and the rounds itself: don't start sessions, don't move the task and don't count rounds, " +
	"even where the skill's instructions say to."

// FixerNote tells a fixer's session what to fix and what not to do; its
// first verb names the step or steps (stepNames) whose findings it fixes.
const FixerNote = "This session fixes what %s of the workflow %q found (fix round %d of %d). " +
	"Fix it in the task's working directory; the step runs again once your turn ends. Don't call report_step, don't start sessions " +
	"and don't move the task, even where the skill's instructions say to. If you can't fix it without the user, ask on the task's thread " +
	"(question: true) and end your turn."

func (a *App) stepContext(run store.WorkflowRun, def store.WorkflowStep) string {
	return fmt.Sprintf(StepNote, def.Name, run.Workflow.Name, run.Phase+1, len(run.Workflow.Phases), run.Workflow.Phases[run.Phase].Name)
}

// stepNames names one step (`the step "A"`) or several (`the steps "A",
// "B" and "C"`).
func stepNames(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = strconv.Quote(n)
	}
	if len(q) == 1 {
		return "the step " + q[0]
	}
	return "the steps " + strings.Join(q[:len(q)-1], ", ") + " and " + q[len(q)-1]
}

// fixerContext is the prompt of the fixer of failed steps that share it:
// each step's findings, or a command's output verbatim with its exit code.
func (a *App) fixerContext(run store.WorkflowRun, task store.Task, steps []store.WorkflowRunStep) string {
	names := make([]string, len(steps))
	maxRounds := 0
	for i, st := range steps {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		names[i], maxRounds = def.Name, max(maxRounds, def.MaxRounds)
	}
	parts := []string{fmt.Sprintf(FixerNote, stepNames(names), run.Workflow.Name, run.Round, maxRounds)}
	for _, st := range steps {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		if def.Type == store.StepCommand {
			cmd, err := renderCommand(def.Command, task)
			if err != nil {
				cmd = def.Command
			}
			code := -1
			if st.ExitCode != nil {
				code = *st.ExitCode
			}
			parts = append(parts, fmt.Sprintf("The command `%s` exited %d. Its output:\n\n```\n%s\n```", cmd, code, strings.TrimRight(st.Output, "\n")))
			continue
		}
		head := "What the step found:"
		if len(steps) > 1 {
			head = fmt.Sprintf("What the step %q found:", def.Name)
		}
		parts = append(parts, head+"\n\n"+orElse(st.Findings, st.Summary))
	}
	return strings.Join(parts, "\n\n")
}

func orElse(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// evaluate looks at the current phase once a step settled: while a step or
// fixer runs it waits, a fix under way goes on, a gate or a conversation
// waits for the user (who is told, not asked on the thread);
// all passed goes to the next phase; a step needing the user, or a failed one
// without a fixer or rounds left, makes the run need the user (no fixer runs
// then); otherwise the failed steps' fixers run, one after the other, and
// then the phase again.
func (a *App) evaluate(ctx context.Context, runID int64) {
	run, err := a.Store.WorkflowRun(ctx, runID)
	if err != nil || !run.Active() {
		return
	}
	steps := run.PhaseSteps(run.Phase)
	var waits []string
	for _, st := range steps {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		switch {
		case st.Status == store.StepRunning, st.Status == store.StepFixing:
			return
		case st.Status == store.StepPending && def.Type == store.StepGate:
			waits = append(waits, fmt.Sprintf("%q waits for your approval", def.Name))
		case st.Status == store.StepWaiting:
			waits = append(waits, ConversationTurn)
		case st.Status == store.StepPending:
			a.continueFixes(ctx, run) // fixed, waiting to run again
			return
		}
	}
	if len(waits) > 0 {
		a.yourTurn(ctx, run, strings.Join(waits, "; "))
		return
	}
	var needs, blocked, fixable []string
	for _, st := range steps {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		switch st.Status {
		case store.StepNeedsYou:
			needs = append(needs, fmt.Sprintf("%q: %s", def.Name, orElse(st.Summary, "needs you")))
		case store.StepFail:
			why := orElse(st.Summary, "failed")
			switch {
			case def.FixerSkillID == nil:
				blocked = append(blocked, fmt.Sprintf("%q failed and has no fixer: %s", def.Name, why))
			case run.Round >= def.MaxRounds:
				blocked = append(blocked, fmt.Sprintf("%q still fails after %d fix rounds: %s", def.Name, run.Round, why))
			default:
				fixable = append(fixable, fmt.Sprintf("%q failed: %s", def.Name, why))
			}
		}
	}
	switch {
	case len(needs) > 0:
		a.needsYou(ctx, run, strings.Join(append(append(needs, blocked...), fixable...), "; "))
	case len(blocked) > 0:
		a.needsYou(ctx, run, strings.Join(append(blocked, fixable...), "; "))
	case len(fixable) > 0:
		run.Round++
		if !a.wake(ctx, &run) {
			return
		}
		a.continueFixes(ctx, run)
	default:
		a.nextPhase(ctx, run)
	}
}

// wake saves the run as running, its round included; a run that needed the
// user no longer does, and its questions count as answered.
func (a *App) wake(ctx context.Context, run *store.WorkflowRun) bool {
	was := run.Status
	run.Status, run.Reason = store.RunRunning, ""
	if err := a.Store.UpdateWorkflowRun(ctx, *run); err != nil {
		log.Printf("workflow run %d: %v", run.ID, err)
		return false
	}
	if was == store.RunNeedsYou {
		a.answerWorkflow(ctx, run.TaskID)
	}
	return true
}

// continueFixes starts the fixer of the phase's next failed step, one
// session for all the failed steps that share its fixer skill (the findings
// of three reviews go to one Review fix); with none left, the phase runs
// again: all of its steps, a fix may break another.
func (a *App) continueFixes(ctx context.Context, run store.WorkflowRun) {
	steps := run.PhaseSteps(run.Phase)
	task, err := a.Store.Task(ctx, run.TaskID)
	if err != nil {
		log.Printf("workflow run %d: %v", run.ID, err)
		return
	}
	var fixer *int64
	var group []store.WorkflowRunStep
	var names []string
	for _, st := range steps {
		if st.Status != store.StepFail {
			continue
		}
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		if fixer == nil {
			fixer = def.FixerSkillID
		} else if *def.FixerSkillID != *fixer {
			continue
		}
		group, names = append(group, st), append(names, def.Name)
	}
	if len(group) > 0 {
		prompt := a.fixerContext(run, task, group)
		for i := range group {
			group[i].Status, group[i].FixerSessionID = store.StepFixing, nil
			if !a.saveStep(ctx, group[i]) {
				return
			}
		}
		var sess store.Session
		if _, err = a.Store.Skill(ctx, *fixer); errors.Is(err, store.ErrNotFound) {
			err = errors.New("its skill no longer exists")
		} else if err == nil {
			sess, err = a.StartSession(ctx, StartOpts{TaskID: task.ID, SkillID: fixer, Prompt: prompt,
				Title: fmt.Sprintf("%s: fix %s (round %d)", run.Workflow.Name, strings.Join(names, ", "), run.Round), Trigger: WorkflowTrigger})
		}
		if sess.ID != 0 {
			for i := range group {
				group[i].FixerSessionID = &sess.ID
				a.saveStep(ctx, group[i])
			}
		}
		if err != nil {
			a.needsYou(ctx, run, fmt.Sprintf("The fixer of %s could not start: %v", stepNames(names), err))
		}
		return
	}
	var again []store.WorkflowRunStep
	for _, st := range steps {
		if def, _ := run.Workflow.Step(st.Phase, st.StepID); st.Status != store.StepSkipped && def.Type != store.StepGate {
			again = append(again, st)
		}
	}
	a.runSteps(ctx, run, again)
}

// nextPhase starts the next phase or, after the last, ends the run done: the
// task is for review.
func (a *App) nextPhase(ctx context.Context, run store.WorkflowRun) {
	if run.Phase+1 < len(run.Workflow.Phases) {
		a.startPhase(ctx, run.ID, run.Phase+1)
		return
	}
	run.Status, run.Reason = store.RunDone, ""
	if err := a.Store.UpdateWorkflowRun(ctx, run); err != nil {
		log.Printf("workflow run %d: %v", run.ID, err)
		return
	}
	a.answerWorkflow(ctx, run.TaskID)
	msg := fmt.Sprintf("Workflow %q is done: the task waits for your Approve.", run.Workflow.Name)
	a.postWorkflow(ctx, run.TaskID, msg)
	taskID := run.TaskID
	a.Store.Notify(ctx, &taskID, msg)
	a.threadEvent(ctx, run.TaskID, msg)
}

// ConversationTurn is why a run waits while its conversation does.
const ConversationTurn = "your turn in the conversation"

// yourTurn makes the run wait for the user without asking on the thread: a
// gate or a conversation waits, which the task's status shows. A new reason
// notifies the user.
func (a *App) yourTurn(ctx context.Context, run store.WorkflowRun, reason string) {
	notify := run.Status != store.RunNeedsYou || run.Reason != reason
	run.Status, run.Reason = store.RunNeedsYou, reason
	if err := a.Store.UpdateWorkflowRun(ctx, run); err != nil {
		log.Printf("workflow run %d: %v", run.ID, err)
		return
	}
	if notify {
		taskID := run.TaskID
		a.Store.Notify(ctx, &taskID, fmt.Sprintf("Workflow %q: %s", run.Workflow.Name, reason))
	}
}

// needsYou makes the run wait for the user and notifies them; the same
// reason again notifies nothing new. It posts nothing on the task's thread:
// the run's status and the task's needs-you badge show it, and a question of
// its own there would take the user's answer from the agent's question
// (task #566). @lead still hears of it, as that is its only signal.
func (a *App) needsYou(ctx context.Context, run store.WorkflowRun, reason string) {
	ask := run.Status != store.RunNeedsYou || run.Reason != reason
	run.Status, run.Reason = store.RunNeedsYou, reason
	if err := a.Store.UpdateWorkflowRun(ctx, run); err != nil {
		log.Printf("workflow run %d: %v", run.ID, err)
		return
	}
	if !ask {
		return
	}
	a.answerWorkflow(ctx, run.TaskID)
	taskID := run.TaskID
	a.Store.Notify(ctx, &taskID, fmt.Sprintf("Workflow %q needs you: %s", run.Workflow.Name, reason))
	a.threadEvent(ctx, run.TaskID, fmt.Sprintf("Workflow %q needs the user: %s", run.Workflow.Name, reason))
}

func (a *App) postWorkflow(ctx context.Context, taskID int64, body string) {
	if _, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: taskID, Author: store.WorkflowAuthor, Body: body}); err != nil {
		log.Printf("task %d: workflow message: %v", taskID, err)
	}
}

func (a *App) answerWorkflow(ctx context.Context, taskID int64) {
	if err := a.Store.AnswerWorkflowQuestions(ctx, taskID); err != nil {
		log.Printf("task %d: %v", taskID, err)
	}
}

func (a *App) saveStep(ctx context.Context, st store.WorkflowRunStep) bool {
	if err := a.Store.UpdateWorkflowRunStep(ctx, st); err != nil {
		log.Printf("workflow step %d: %v", st.ID, err)
		return false
	}
	return true
}

func (a *App) nowPtr() *time.Time {
	t := a.Now()
	return &t
}

// workflowOwns tells whether a workflow decides what follows the session's
// turn: it is a workflow's session, or its task is in a workflow. Then no
// skill automation runs and the task does not move.
func (a *App) workflowOwns(ctx context.Context, sess store.Session) bool {
	if sess.Trigger == WorkflowTrigger {
		return true
	}
	if sess.TaskID == 0 {
		return false
	}
	in, err := a.Store.InWorkflow(ctx, sess.TaskID)
	if err != nil {
		log.Printf("session %d: %v", sess.ID, err)
	}
	return in
}

// workflowTurnEnded hands the end of a workflow session's turn to its run:
// a step's verdict, or a fixer done.
func (a *App) workflowTurnEnded(ctx context.Context, sessionID int64) {
	if a.isStopping() || a.isRunning(sessionID) {
		return // restarted later, or the session's next turn already runs
	}
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil || sess.TaskID == 0 || sess.Trigger != WorkflowTrigger {
		return
	}
	run, err := a.Store.ActiveWorkflowRun(ctx, sess.TaskID)
	if err != nil || !run.Owned {
		return
	}
	l := a.runLock(run.ID)
	l.Lock()
	defer l.Unlock()
	if run, err = a.Store.WorkflowRun(ctx, run.ID); err != nil || !run.Active() {
		return
	}
	status := sess.Status
	if st, ok := stepOfSession(run, sessionID); ok {
		a.stepTurnEnded(ctx, run, st, sess, status)
		return
	}
	var fixed []store.WorkflowRunStep
	for _, st := range run.PhaseSteps(run.Phase) {
		if st.FixerSessionID != nil && *st.FixerSessionID == sessionID && st.Status == store.StepFixing {
			fixed = append(fixed, st)
		}
	}
	if len(fixed) > 0 {
		a.fixerTurnEnded(ctx, run, fixed, sess, status)
	}
}

// stepTurnEnded applies the verdict the step's session reported in the turn;
// a turn without one, or one that did not end well, needs the user. A step
// that needs the user already keeps waiting for a turn with a verdict. A
// conversation without a verdict waits for the user's next message.
func (a *App) stepTurnEnded(ctx context.Context, run store.WorkflowRun, st store.WorkflowRunStep, sess store.Session, status string) {
	def, _ := run.Workflow.Step(st.Phase, st.StepID)
	switch {
	case status == store.StatusIdle && st.Verdict != "":
		st.Status = st.Verdict
	case def.Type == store.StepConversation:
		// The end of a turn is the user's turn, however it ended.
		st.Status, st.Summary = store.StepWaiting, ""
		if status != store.StatusIdle {
			st.Summary = "the agent's turn ended " + status
			if sess.Error != "" {
				st.Summary += ": " + sess.Error
			}
		}
	case st.Status == store.StepNeedsYou:
		return
	case status != store.StatusIdle:
		st.Status, st.Summary = store.StepNeedsYou, "the session's turn ended "+status
		if sess.Error != "" {
			st.Summary += ": " + sess.Error
		}
	default:
		st.Status, st.Summary = store.StepNeedsYou, "the turn ended without report_step"
		if q, _ := a.Store.HasOpenQuestion(ctx, sess.ID); q {
			st.Summary = "its session asked a question on the thread"
		}
	}
	st.Verdict = ""
	st.FinishedAt = a.nowPtr()
	a.saveStep(ctx, st)
	if st.Status == store.StepPass || st.Status == store.StepFail {
		ev := fmt.Sprintf("Workflow step %q: %s", def.Name, st.Status)
		if st.Summary != "" {
			ev += ". " + st.Summary
		}
		a.memberEvent(ctx, run.TaskID, ev)
	}
	a.evaluate(ctx, run.ID)
}

// fixerTurnEnded: a fixer's turn that ended well, asking nothing, is a fix
// done: the steps it fixed wait to run again with the phase, and the next
// fix goes. Anything else needs the user; the steps keep fixing until then,
// so the fixer's next turn ending well still counts.
func (a *App) fixerTurnEnded(ctx context.Context, run store.WorkflowRun, steps []store.WorkflowRunStep, sess store.Session, status string) {
	names := make([]string, len(steps))
	for i, st := range steps {
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		names[i] = def.Name
	}
	question, _ := a.Store.HasOpenQuestion(ctx, sess.ID)
	if status == store.StatusIdle && sess.NeedsInput == "" && !question {
		for _, st := range steps {
			st.Status = store.StepPending
			a.saveStep(ctx, st)
		}
		if a.wake(ctx, &run) {
			a.evaluate(ctx, run.ID)
		}
		return
	}
	why := "ended " + status
	switch {
	case question:
		why = "asked a question on the thread"
	case sess.NeedsInput != "":
		why = sess.NeedsInput
	}
	a.needsYou(ctx, run, fmt.Sprintf("The fixer of %s %s.", stepNames(names), why))
}

// ---- commands ----

var fieldRef = regexp.MustCompile(`\.Fields\.([A-Za-z0-9_]+)`)

// emptyFieldError: a command uses a task field that is empty.
type emptyFieldError struct{ key string }

func (e emptyFieldError) Error() string { return "the field " + e.key + " is empty" }

// commandTask is what a command template sees of the task; its strings are
// shell-quoted, as agents fill some of them.
type commandTask struct {
	ID, ProjectID, LaneID             int64
	Title, Kind, Description, Workdir string
}

// renderCommand renders a command step's template for the task, with every
// value shell-quoted; a field it uses that is empty is an emptyFieldError.
func renderCommand(tmpl string, task store.Task) (string, error) {
	for _, m := range fieldRef.FindAllStringSubmatch(tmpl, -1) {
		if strings.TrimSpace(task.Fields[m[1]]) == "" {
			return "", emptyFieldError{m[1]}
		}
	}
	t, err := template.New("command").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return "", err
	}
	fields := map[string]string{}
	for k, v := range task.Fields {
		fields[k] = shellQuote(v)
	}
	data := struct {
		Task   commandTask
		Fields map[string]string
	}{commandTask{ID: task.ID, ProjectID: task.ProjectID, LaneID: task.LaneID, Title: shellQuote(task.Title), Kind: shellQuote(task.Kind),
		Description: shellQuote(task.Description), Workdir: shellQuote(task.Workdir)}, fields}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return strings.TrimSpace(buf.String()), nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// taskWorkdir is where the task's agents work: its own directory, else its
// project's, else the app's.
func (a *App) taskWorkdir(ctx context.Context, task store.Task) string {
	if task.Workdir != "" {
		return task.Workdir
	}
	if p, err := a.Store.Project(ctx, task.ProjectID); err == nil && p.Workdir != "" {
		return p.Workdir
	}
	return a.DefaultWorkdir
}

// runCommand starts a command step with sh -c in the task's directory; it
// ends in commandEnded.
func (a *App) runCommand(ctx context.Context, run store.WorkflowRun, task store.Task, def store.WorkflowStep, st store.WorkflowRunStep) error {
	line, err := renderCommand(def.Command, task)
	if err != nil {
		return err
	}
	timeout := time.Duration(def.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = DefaultCommandTimeout * time.Second
	}
	dir := a.taskWorkdir(ctx, task)
	cctx, cancel := context.WithTimeout(context.Background(), timeout)
	a.mu.Lock()
	if a.stopping {
		a.mu.Unlock()
		cancel()
		return ErrStopping
	}
	if a.commands == nil {
		a.commands = map[int64]runningCommand{}
	}
	a.cmdGen++
	gen := a.cmdGen
	a.commands[st.ID] = runningCommand{cancel: cancel, gen: gen}
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		defer cancel()
		out, code, err := runShell(cctx, dir, line)
		timedOut := errors.Is(cctx.Err(), context.DeadlineExceeded)
		a.commandEnded(context.Background(), run.ID, st.ID, gen, line, out, code, err, timedOut, timeout)
	}()
	return nil
}

// runShell runs line with sh -c in dir and returns its output (the last
// 64 KB of stdout and stderr) and exit code; err is set if it could not run
// or was killed.
func runShell(ctx context.Context, dir, line string) (string, int, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", line)
	cmd.Dir = dir
	out := &tailBuffer{max: maxCommandOutput}
	cmd.Stdout, cmd.Stderr = out, out
	// Its own process group, so a kill takes its children too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return out.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return out.String(), -1, err
	}
	return out.String(), 0, nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
	cut bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
		t.cut = true
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cut {
		return "… (cut: the last 64 KB follow)\n" + string(t.buf)
	}
	return string(t.buf)
}

// commandEnded records how a command step ended: exit 0 passes, any other
// code fails, or with the step's fail codes set one of them fails and any
// other needs the user (a tool's own error is no finding to fix); a timeout or a command that could not run needs the user. The
// end of a command that was stopped, skipped or replaced counts for nothing.
func (a *App) commandEnded(ctx context.Context, runID, stepID, gen int64, line, out string, code int, runErr error, timedOut bool, timeout time.Duration) {
	a.mu.Lock()
	c, ok := a.commands[stepID]
	if ok && c.gen == gen {
		delete(a.commands, stepID)
	}
	stopping := a.stopping
	a.mu.Unlock()
	if !ok || c.gen != gen || stopping {
		return
	}
	l := a.runLock(runID)
	l.Lock()
	defer l.Unlock()
	run, err := a.Store.WorkflowRun(ctx, runID)
	if err != nil || !run.Active() {
		return
	}
	st, err := a.Store.WorkflowRunStep(ctx, stepID)
	if err != nil || st.Status != store.StepRunning {
		return
	}
	st.Output, st.FinishedAt = out, a.nowPtr()
	switch {
	case timedOut:
		st.Status, st.Summary = store.StepNeedsYou, fmt.Sprintf("the command timed out after %s", timeout)
	case runErr != nil:
		st.Status, st.Summary = store.StepNeedsYou, "the command could not run: "+runErr.Error()
	default:
		st.ExitCode = &code
		st.Status, st.Summary = store.StepPass, fmt.Sprintf("exit %d", code)
		def, _ := run.Workflow.Step(st.Phase, st.StepID)
		switch {
		case code == 0:
		case len(def.FailCodes) == 0 || slices.Contains(def.FailCodes, code):
			st.Status = store.StepFail
		default:
			st.Status, st.Summary = store.StepNeedsYou, fmt.Sprintf("exit %d, not one of the step's fail codes %v: the command itself went wrong", code, def.FailCodes)
		}
	}
	a.saveStep(ctx, st)
	a.evaluate(ctx, runID)
}
