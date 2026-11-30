package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

func taskStatus(t *testing.T, a *App, id int64) string {
	t.Helper()
	task, err := a.Store.Task(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return task.Status
}

func threadHas(t *testing.T, a *App, taskID int64, text string) bool {
	t.Helper()
	msgs, _ := a.Store.TaskMessages(context.Background(), taskID)
	for _, m := range msgs {
		if strings.Contains(m.Body, text) {
			return true
		}
	}
	return false
}

// A plain task goes Ready → the built-in Conversation runs (running) → the
// agent's turn ends: the user's turn (needs you, no thread question) → the
// user's message runs it again → Finish conversation → review → Approve →
// done.
func TestConversationLifecycle(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "Plan the trip", Description: "Somewhere warm", Watched: true})

	r.block = make(chan struct{})
	run, err := a.Ready(ctx, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if run.Workflow.Name != store.BuiltinWorkflowName || taskStatus(t, a, task.ID) != store.TaskRunning {
		t.Fatalf("run %+v, task %s", run.Workflow, taskStatus(t, a, task.ID))
	}
	if _, err := a.Ready(ctx, task.ID, ""); !errors.Is(err, ErrWorkflowActive) {
		t.Fatalf("ready twice: %v", err)
	}
	close(r.block)
	a.Wait()
	reqs := r.requests()
	if len(reqs) != 1 || !strings.Contains(reqs[0].Prompt, "Somewhere warm") || !strings.Contains(reqs[0].Prompt, "report_step") {
		t.Fatalf("requests = %+v", reqs)
	}
	run = latestRun(t, a, task.ID)
	step := run.Steps[0]
	if taskStatus(t, a, task.ID) != store.TaskNeedsYou || run.Reason != ConversationTurn || step.Status != store.StepWaiting {
		t.Fatalf("after the turn: task %s, run %s (%s), step %s", taskStatus(t, a, task.ID), run.Status, run.Reason, step.Status)
	}
	if qs := workflowQuestions(t, a, task.ID); len(qs) != 0 {
		t.Fatalf("a conversation asks nothing on the thread: %+v", qs)
	}

	// The user's message: the conversation runs again.
	r.block = make(chan struct{})
	if _, err := a.SendMessage(ctx, *step.SessionID, "and cheap"); err != nil {
		t.Fatal(err)
	}
	if run = latestRun(t, a, task.ID); taskStatus(t, a, task.ID) != store.TaskRunning || run.Steps[0].Status != store.StepRunning {
		t.Fatalf("during the user's turn: task %s, step %s", taskStatus(t, a, task.ID), run.Steps[0].Status)
	}
	close(r.block)
	a.Wait()
	if taskStatus(t, a, task.ID) != store.TaskNeedsYou {
		t.Fatalf("after the second turn: %s", taskStatus(t, a, task.ID))
	}

	// Approve is for review only.
	if err := a.Approve(ctx, task.ID); !errors.Is(err, ErrNotInReview) {
		t.Fatalf("approve while it needs you: %v", err)
	}
	if err := a.FinishConversation(ctx, step.ID); err != nil {
		t.Fatal(err)
	}
	run = latestRun(t, a, task.ID)
	if run.Status != store.RunDone || taskStatus(t, a, task.ID) != store.TaskReview || !threadHas(t, a, task.ID, "waits for your Approve") {
		t.Fatalf("finished: run %s, task %s", run.Status, taskStatus(t, a, task.ID))
	}
	if err := a.FinishConversation(ctx, step.ID); !errors.Is(err, ErrWorkflowState) {
		t.Fatalf("finished twice: %v", err)
	}
	if err := a.Approve(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.Status != store.TaskDone || got.Watched {
		t.Fatalf("approved: %+v", got)
	}
}

// The agent may end the conversation itself with report_step pass, once
// the user says the work is done.
func TestConversationReportPass(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "Quick one"})
	r.fail = func(req agent.Request) error {
		if req.Prompt == "that's all, thanks" {
			sess, _ := a.Store.Sessions(ctx, task.ID, "")
			if err := a.ReportStep(ctx, sess[0].ID, store.StepPass, "the user is done", ""); err != nil {
				t.Error(err)
			}
		}
		return nil
	}
	if _, err := a.Ready(ctx, task.ID, "what is 2+2?"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if p := r.requests()[0].Prompt; !strings.HasPrefix(p, "what is 2+2?") {
		t.Fatalf("the first message = %q", p)
	}
	sid := *latestRun(t, a, task.ID).Steps[0].SessionID
	if _, err := a.SendMessage(ctx, sid, "that's all, thanks"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if run := latestRun(t, a, task.ID); run.Status != store.RunDone || taskStatus(t, a, task.ID) != store.TaskReview {
		t.Fatalf("run %s, task %s", run.Status, taskStatus(t, a, task.ID))
	}
}

// A conversation step with a skill (the porting workflow) starts its session
// with that skill.
func TestConversationWithSkill(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	a.Store.AddKind(ctx, "porting")
	port := mkSkill(t, a, "Fantastic port")
	saveWF(t, a, store.Workflow{Kind: "porting", Name: "Porting", Phases: []store.WorkflowPhase{
		{Name: "Port", Steps: []store.WorkflowStep{{Type: store.StepConversation, SkillID: port}}},
	}})
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "Port budgets", Kind: "porting"})
	run, err := a.Ready(ctx, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if run.Workflow.Name != "Porting" || run.Workflow.Phases[0].Steps[0].Name != "Fantastic port" {
		t.Fatalf("workflow = %+v", run.Workflow)
	}
	p := r.requests()[0].Prompt
	if !strings.HasPrefix(p, `Apply the skill "Fantastic port"`) || !strings.Contains(p, "Do Fantastic port.") || !strings.Contains(p, "report_step") {
		t.Fatalf("prompt = %q", p)
	}
	if taskStatus(t, a, task.ID) != store.TaskNeedsYou {
		t.Fatalf("task %s", taskStatus(t, a, task.ID))
	}
}

// Stop and Reject put the task back in the backlog and say so on the thread;
// setting a status by hand stops a workflow under way too.
func TestStopRejectAndManualStatus(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Name: "OK?", Type: store.StepGate}}}}})

	stopped := codingTask(t, a, 1, nil)
	if _, err := a.Ready(ctx, stopped.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.StopWorkflow(ctx, stopped.ID); err != nil {
		t.Fatal(err)
	}
	if taskStatus(t, a, stopped.ID) != store.TaskBacklog || !threadHas(t, a, stopped.ID, "you stopped it") {
		t.Fatalf("stopped: %s", taskStatus(t, a, stopped.ID))
	}

	rejected := codingTask(t, a, 1, nil)
	run, _ := a.Ready(ctx, rejected.ID, "")
	if err := a.RejectGate(ctx, run.Steps[0].ID, "not like this"); err != nil {
		t.Fatal(err)
	}
	if taskStatus(t, a, rejected.ID) != store.TaskBacklog || !threadHas(t, a, rejected.ID, "not like this") {
		t.Fatalf("rejected: %s", taskStatus(t, a, rejected.ID))
	}

	manual := codingTask(t, a, 1, nil)
	a.Ready(ctx, manual.ID, "")
	if err := a.SetStatus(ctx, manual.ID, store.TaskDone); err != nil {
		t.Fatal(err)
	}
	if run := latestRun(t, a, manual.ID); run.Status != store.RunStopped || taskStatus(t, a, manual.ID) != store.TaskDone {
		t.Fatalf("marked done: run %s, task %s", run.Status, taskStatus(t, a, manual.ID))
	}
	if err := a.SetStatus(ctx, manual.ID, store.TaskBacklog); err != nil || taskStatus(t, a, manual.ID) != store.TaskBacklog {
		t.Fatalf("back to the backlog: %v", err)
	}
	if err := a.SetStatus(ctx, manual.ID, store.TaskReview); !errors.Is(err, ErrBadStatus) {
		t.Fatalf("review by hand: %v", err)
	}
}

// (a) A session without a workflow on a backlog task shows it as running
// while it runs; the task stays in the backlog. (b) A turn on a task for
// review or done makes it running, then for review again.
func TestTurnsOutsideAWorkflow(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	backlog, _ := a.Store.CreateTask(ctx, store.Task{Title: "Idea"})
	r.block = make(chan struct{})
	if _, err := a.StartSession(ctx, StartOpts{TaskID: backlog.ID, Prompt: "quick question"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Store.Task(ctx, backlog.ID); got.Status != store.TaskRunning || got.StoredStatus != store.TaskBacklog {
		t.Fatalf("during the turn: %s (stored %s)", got.Status, got.StoredStatus)
	}
	close(r.block)
	a.Wait()
	if taskStatus(t, a, backlog.ID) != store.TaskBacklog {
		t.Fatalf("after the turn: %s", taskStatus(t, a, backlog.ID))
	}

	done, _ := a.Store.CreateTask(ctx, store.Task{Title: "Shipped"})
	a.Store.SetTaskStatus(ctx, done.ID, store.TaskDone)
	r.block = make(chan struct{})
	if _, err := a.StartSession(ctx, StartOpts{TaskID: done.ID, Prompt: "one more thing"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Store.Task(ctx, done.ID); got.Status != store.TaskRunning || got.StoredStatus != store.TaskRunning {
		t.Fatalf("during the turn: %s (stored %s)", got.Status, got.StoredStatus)
	}
	close(r.block)
	a.Wait()
	if taskStatus(t, a, done.ID) != store.TaskReview {
		t.Fatalf("after the turn: %s", taskStatus(t, a, done.ID))
	}
}

// No transition rule or skill automation acts on a task going through its
// workflow to review.
func TestWorkflowRunsNoRules(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	lanes := lanesByName(t, a)
	a.Store.SaveRule(ctx, store.Rule{Name: "Start", ToLaneID: lanes["In progress"], Enabled: true, Prompt: "rule"})
	a.Store.SaveSkill(ctx, store.Skill{Name: "Auto", Body: "auto", Automations: []store.SkillAutomation{{Enabled: true}}})
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "Chat"})
	run, _ := a.Ready(ctx, task.ID, "")
	a.Wait()
	if err := a.FinishConversation(ctx, run.Steps[0].ID); err != nil {
		t.Fatal(err)
	}
	if reqs := r.requests(); len(reqs) != 1 {
		t.Fatalf("requests = %+v", reqs)
	}
	if taskStatus(t, a, task.ID) != store.TaskReview {
		t.Fatalf("task %s", taskStatus(t, a, task.ID))
	}
}
