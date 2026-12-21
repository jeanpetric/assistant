package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

// wfScript plays the agents of a workflow's sessions: a step's session
// reports the next verdict queued for its step (pass when none is; "" for no
// report), a fixer's just ends. It logs "step <name>" and "fix <name>" in
// the order the turns ran.
type wfScript struct {
	a        *App
	mu       sync.Mutex
	verdicts map[string][]string
	log      []string
	overlap  []string // fixers that ran while another workflow session ran
}

var (
	stepRe  = regexp.MustCompile(`This session is the step "([^"]+)"`)
	fixRe   = regexp.MustCompile(`This session fixes what the steps? (.+?) of the workflow`)
	sessRe  = regexp.MustCompile(`session_id (\d+)`)
	skillRe = regexp.MustCompile(`Apply the skill "([^"]+)"`)
)

func newWFScript(a *App, r *fakeRunner) *wfScript {
	w := &wfScript{a: a, verdicts: map[string][]string{}}
	r.result = w.play
	return w
}

func (w *wfScript) queue(step string, verdicts ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.verdicts[step] = append(w.verdicts[step], verdicts...)
}

func (w *wfScript) entries() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.log...)
}

func (w *wfScript) count(entry string) int {
	n := 0
	for _, e := range w.entries() {
		if e == entry {
			n++
		}
	}
	return n
}

func (w *wfScript) play(req agent.Request) string {
	ctx := context.Background()
	m := sessRe.FindStringSubmatch(req.SystemPrompt)
	if m == nil {
		return "ok"
	}
	sid, _ := strconv.ParseInt(m[1], 10, 64)
	if f := fixRe.FindStringSubmatch(req.Prompt); f != nil {
		running, _ := w.a.Store.Sessions(ctx, 0, store.StatusRunning)
		w.mu.Lock()
		w.log = append(w.log, "fix "+strings.ReplaceAll(f[1], `"`, ""))
		if len(running) != 1 {
			w.overlap = append(w.overlap, f[1])
		}
		w.mu.Unlock()
		return "fixed"
	}
	s := stepRe.FindStringSubmatch(req.Prompt)
	if s == nil {
		if k := skillRe.FindStringSubmatch(req.Prompt); k != nil {
			w.mu.Lock()
			w.log = append(w.log, "skill "+k[1])
			w.mu.Unlock()
		}
		return "ok"
	}
	w.mu.Lock()
	w.log = append(w.log, "step "+s[1])
	verdict := store.StepPass
	if q := w.verdicts[s[1]]; len(q) > 0 {
		verdict, w.verdicts[s[1]] = q[0], q[1:]
	}
	w.mu.Unlock()
	if verdict != "" {
		if err := w.a.ReportStep(ctx, sid, verdict, s[1]+" says "+verdict, "findings of "+s[1]); err != nil {
			return "report failed: " + err.Error()
		}
	}
	return "done"
}

func mkSkill(t *testing.T, a *App, name string) *int64 {
	t.Helper()
	sk, err := a.Store.SaveSkill(context.Background(), store.Skill{Name: name, Body: "Do " + name + "."})
	if err != nil {
		t.Fatal(err)
	}
	return &sk.ID
}

func skillStep(name string, skill, fixer *int64) store.WorkflowStep {
	return store.WorkflowStep{Name: name, Type: store.StepSkill, SkillID: skill, FixerSkillID: fixer}
}

func saveWF(t *testing.T, a *App, w store.Workflow) store.Workflow {
	t.Helper()
	if w.Kind == "" {
		w.Kind = "coding"
	}
	w, err := a.SaveWorkflow(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func latestRun(t *testing.T, a *App, taskID int64) store.WorkflowRun {
	t.Helper()
	run, err := a.Store.LatestWorkflowRun(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func runStep(t *testing.T, run store.WorkflowRun, name string) store.WorkflowRunStep {
	t.Helper()
	for _, st := range run.Steps {
		if def, _ := run.Workflow.Step(st.Phase, st.StepID); def.Name == name {
			return st
		}
	}
	t.Fatalf("run has no step %q", name)
	return store.WorkflowRunStep{}
}

func workflowQuestions(t *testing.T, a *App, taskID int64) []store.TaskMessage {
	t.Helper()
	msgs, err := a.Store.TaskMessages(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.TaskMessage
	for _, m := range msgs {
		if m.Author == store.WorkflowAuthor && m.SessionID == nil && m.Question {
			out = append(out, m)
		}
	}
	return out
}

func codingTask(t *testing.T, a *App, lane int64, fields map[string]string) store.Task {
	t.Helper()
	task, err := a.Store.CreateTask(context.Background(), store.Task{Title: "Build it", Kind: "coding", LaneID: lane, Workdir: t.TempDir(), Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// The coding workflow of the spec: skill (with fixer) → gate → skill →
// skill ‖ command → skill goes through to done and the done lane. A skill
// automation for coding and a transition rule into the start lane exist and
// never run: the workflow alone decides.
func TestWorkflowCodingExample(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	w := newWFScript(a, r)
	lanes := lanesByName(t, a)
	auto, err := a.Store.SaveSkill(ctx, store.Skill{Name: "Auto", Body: "auto", Automations: []store.SkillAutomation{{Kind: "coding", Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	_ = auto
	if _, err := a.Store.SaveRule(ctx, store.Rule{Name: "Start", ToLaneID: lanes["In progress"], Prompt: "rule prompt", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	task := codingTask(t, a, lanes["Todo"], map[string]string{"pull_request": "https://github.com/o/r/pull/7"})
	script := filepath.Join(task.Workdir, "check.sh")
	os.WriteFile(script, []byte("echo checked \"$1\" > \"$(dirname \"$0\")/checked\"\n"), 0o755)
	wf := saveWF(t, a, store.Workflow{Name: "Coding", StartLaneID: ptr(lanes["In progress"]), DoneLaneID: ptr(lanes["Review"]), Phases: []store.WorkflowPhase{
		{Name: "Spec", Steps: []store.WorkflowStep{skillStep("Spec guard", mkSkill(t, a, "Spec guard"), mkSkill(t, a, "Spec refine"))}},
		{Name: "Gate", Steps: []store.WorkflowStep{{Name: "Approve spec", Type: store.StepGate}}},
		{Name: "Implement", Steps: []store.WorkflowStep{skillStep("Implement", mkSkill(t, a, "Implement"), nil)}},
		{Name: "Checks", Steps: []store.WorkflowStep{
			skillStep("Front testing", mkSkill(t, a, "Front testing"), mkSkill(t, a, "Front fix")),
			{Name: "Verify", Type: store.StepCommand, Command: "sh " + script + " {{.Fields.pull_request}}", FixerSkillID: mkSkill(t, a, "Verify fix")},
		}},
		{Name: "Cleanup", Steps: []store.WorkflowStep{skillStep("Simplify", mkSkill(t, a, "Simplify"), nil)}},
	}})
	if wf.Phases[3].Steps[1].TimeoutSeconds != DefaultCommandTimeout || wf.Phases[0].Steps[0].MaxRounds != DefaultMaxRounds || wf.Phases[0].Steps[0].ID == "" {
		t.Fatalf("defaults not applied: %+v", wf.Phases)
	}

	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.StartWorkflow(ctx, task.ID, ""); !errors.Is(err, ErrWorkflowActive) {
		t.Fatalf("second start: %v", err)
	}
	a.Wait()
	run := latestRun(t, a, task.ID)
	gate := runStep(t, run, "Approve spec")
	if run.Status != store.RunNeedsYou || run.Phase != 1 || gate.Status != store.StepPending || !strings.Contains(run.Reason, "waits for your approval") {
		t.Fatalf("at the gate: run %s phase %d, gate %s", run.Status, run.Phase, gate.Status)
	}
	// The gate waits for the user, quietly: the task's status says so.
	if got, _ := a.Store.Task(ctx, task.ID); got.Status != store.TaskNeedsYou || got.LaneID != task.LaneID {
		t.Fatalf("task %s in lane %d", got.Status, got.LaneID)
	}
	if qs := workflowQuestions(t, a, task.ID); len(qs) != 0 {
		t.Fatalf("questions = %+v", qs)
	}
	if err := a.ApproveGate(ctx, gate.ID); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run = latestRun(t, a, task.ID)
	if run.Status != store.RunDone || run.FinishedAt == nil {
		t.Fatalf("run = %s (%s)", run.Status, run.Reason)
	}
	for _, st := range run.Steps {
		if !st.Passed() {
			t.Fatalf("step %s is %s", st.StepID, st.Status)
		}
	}
	verify := runStep(t, run, "Verify")
	if verify.ExitCode == nil || *verify.ExitCode != 0 {
		t.Fatalf("verify step = %+v", verify)
	}
	if b, _ := os.ReadFile(filepath.Join(task.Workdir, "checked")); strings.TrimSpace(string(b)) != "checked https://github.com/o/r/pull/7" {
		t.Fatalf("command wrote %q", b)
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.Status != store.TaskReview {
		t.Fatalf("task %s once the workflow is done, want review", got.Status)
	}
	if err := a.Approve(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.Status != store.TaskDone {
		t.Fatalf("approved task %s", got.Status)
	}
	if err := a.Approve(ctx, task.ID); !errors.Is(err, ErrNotInReview) {
		t.Fatalf("approved twice: %v", err)
	}
	if log := strings.Join(w.entries(), "|"); log != "step Spec guard|step Implement|step Front testing|step Simplify" {
		t.Fatalf("turns = %s", log)
	}
	sessions, _ := a.Store.Sessions(ctx, task.ID, "")
	for _, s := range sessions {
		if s.Trigger != WorkflowTrigger || !strings.HasPrefix(s.Title, "Coding: ") {
			t.Fatalf("session %q (%s) is not the workflow's", s.Title, s.Trigger)
		}
	}
	if len(sessions) != 4 {
		t.Fatalf("%d sessions", len(sessions))
	}
}

// A turn without report_step needs the user, with a question on the thread;
// report_step from a session that runs no step is refused.
func TestWorkflowTurnWithoutReport(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	w := newWFScript(a, r)
	w.queue("Guard", "")
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{skillStep("Guard", mkSkill(t, a, "Guard"), nil)}}}})
	task := codingTask(t, a, 1, nil)
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run := latestRun(t, a, task.ID)
	if run.Status != store.RunNeedsYou || runStep(t, run, "Guard").Status != store.StepNeedsYou {
		t.Fatalf("run %s, step %s", run.Status, runStep(t, run, "Guard").Status)
	}
	// The run's reason and the task's status say so; no question of the
	// workflow's on the thread (task #566).
	if qs := workflowQuestions(t, a, task.ID); len(qs) != 0 || !strings.Contains(run.Reason, "without report_step") {
		t.Fatalf("reason %q, questions = %+v", run.Reason, qs)
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.Status != store.TaskNeedsYou {
		t.Fatalf("task %s", got.Status)
	}
	manual, err := a.StartSession(ctx, StartOpts{TaskID: task.ID, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if err := a.ReportStep(ctx, manual.ID, "pass", "", ""); !errors.Is(err, ErrNotStepSession) {
		t.Fatalf("report from another session: %v", err)
	}
	if err := a.ReportStep(ctx, *runStep(t, run, "Guard").SessionID, "maybe", "", ""); !errors.Is(err, ErrBadVerdict) {
		t.Fatalf("bad verdict: %v", err)
	}
	// The step's session reports after all (the user answered it): the run goes on.
	if err := a.ReportStep(ctx, *runStep(t, run, "Guard").SessionID, "pass", "fine", ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if run = latestRun(t, a, task.ID); run.Status != store.RunDone {
		t.Fatalf("run = %s", run.Status)
	}
}

// A step's session that asks on the thread makes the run need the user
// without a question of the workflow's beside it: the user's reply answers
// the agent's question and goes to its session (task #566).
func TestWorkflowNeedsYouLeavesTheAnswerToTheAgent(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	w := newWFScript(a, r)
	w.queue("Guard", "")
	var asked store.TaskMessage
	r.fail = func(req agent.Request) error {
		m := sessRe.FindStringSubmatch(req.SystemPrompt)
		if m == nil || stepRe.FindStringSubmatch(req.Prompt) == nil {
			return nil
		}
		sid, _ := strconv.ParseInt(m[1], 10, 64)
		sess, _ := a.Store.Session(ctx, sid)
		x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: sess.TaskID, SessionID: &sid, Body: "Which API?", Question: true}, PostOpts{})
		if err != nil {
			t.Error(err)
		}
		asked = x.TaskMessage
		return nil
	}
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{skillStep("Guard", mkSkill(t, a, "Guard"), nil)}}}})
	task := codingTask(t, a, 1, nil)
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run := latestRun(t, a, task.ID)
	if run.Status != store.RunNeedsYou || !strings.Contains(run.Reason, "asked a question") {
		t.Fatalf("run %s: %q", run.Status, run.Reason)
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.Status != store.TaskNeedsYou {
		t.Fatalf("task %s", got.Status)
	}
	msgs, _ := a.Store.TaskMessages(ctx, task.ID)
	for _, m := range msgs {
		if m.Author == store.WorkflowAuthor {
			t.Fatalf("the workflow posted %q", m.Body)
		}
	}
	ns, _ := a.Store.Notifications(ctx, false)
	var notified bool
	for _, n := range ns {
		notified = notified || strings.Contains(n.Message, "needs you")
	}
	if !notified {
		t.Fatalf("notifications = %+v", ns)
	}

	x, err := a.PostTaskMessage(ctx, store.TaskMessage{TaskID: task.ID, Body: "The new one"}, PostOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if x.AnsweredID == nil || *x.AnsweredID != asked.ID {
		t.Fatalf("answered %v, want the agent's question %d", x.AnsweredID, asked.ID)
	}
	a.Wait()
	reqs := r.requests()
	if last := reqs[len(reqs)-1]; last.Prompt != fmt.Sprintf(AnswerPrompt, "Which API?", "The new one") {
		t.Fatalf("last request = %q", last.Prompt)
	}
}

// Failed steps get their fixers, one after the other in step order, then the
// whole phase runs again; rounds are counted per phase.
func TestWorkflowFixRounds(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	w := newWFScript(a, r)
	w.queue("A", "fail", "fail")
	w.queue("B", "fail")
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{
		skillStep("A", mkSkill(t, a, "A"), mkSkill(t, a, "Fix A")),
		skillStep("B", mkSkill(t, a, "B"), mkSkill(t, a, "Fix B")),
	}}}})
	task := codingTask(t, a, 1, nil)
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run := latestRun(t, a, task.ID)
	if run.Status != store.RunDone || run.Round != 2 {
		t.Fatalf("run %s round %d (%s)", run.Status, run.Round, run.Reason)
	}
	log := w.entries()
	if w.count("step A") != 3 || w.count("step B") != 3 || w.count("fix A") != 2 || w.count("fix B") != 1 {
		t.Fatalf("turns = %v", log)
	}
	// Round 1: both fixers, A's first; then both steps again.
	i := slices_index(log, "fix A")
	if i < 2 || log[i+1] != "fix B" {
		t.Fatalf("turns = %v", log)
	}
	if len(w.overlap) > 0 {
		t.Fatalf("fixers ran beside other sessions: %v", w.overlap)
	}
	// The fixer got the step's findings.
	for _, req := range r.requests() {
		if strings.Contains(req.Prompt, `fixes what the step "A"`) && !strings.Contains(req.Prompt, "findings of A") {
			t.Fatalf("fixer prompt lacks the findings: %s", req.Prompt)
		}
	}
}

// Failed steps of a phase that share a fixer skill get one fixer session with
// all their findings (three reviews, one Review fix); a step with another
// fixer gets its own, after it. Once the shared fixer's turn ends, every step
// it fixed runs again with the phase.
func TestWorkflowSharedFixer(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	w := newWFScript(a, r)
	w.queue("R1", "fail")
	w.queue("R2", "pass")
	w.queue("R3", "fail")
	w.queue("F", "fail")
	review := mkSkill(t, a, "Review fix")
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{
		skillStep("R1", mkSkill(t, a, "R1"), review),
		skillStep("R2", mkSkill(t, a, "R2"), review),
		skillStep("R3", mkSkill(t, a, "R3"), review),
		skillStep("F", mkSkill(t, a, "F"), mkSkill(t, a, "Fix F")),
	}}}})
	task := codingTask(t, a, 1, nil)
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run := latestRun(t, a, task.ID)
	if run.Status != store.RunDone || run.Round != 1 {
		t.Fatalf("run %s round %d (%s)", run.Status, run.Round, run.Reason)
	}
	log := w.entries()
	if w.count("fix R1 and R3") != 1 || w.count("fix F") != 1 || len(log) != 10 {
		t.Fatalf("turns = %v", log)
	}
	if i := slices_index(log, "fix R1 and R3"); i != 4 || log[5] != "fix F" {
		t.Fatalf("turns = %v", log)
	}
	for _, name := range []string{"R1", "R2", "R3", "F"} {
		if w.count("step "+name) != 2 {
			t.Fatalf("step %s ran %d times: %v", name, w.count("step "+name), log)
		}
	}
	if len(w.overlap) > 0 {
		t.Fatalf("fixers ran beside other sessions: %v", w.overlap)
	}
	var prompt string
	for _, req := range r.requests() {
		if strings.Contains(req.Prompt, `fixes what the steps "R1" and "R3"`) {
			prompt = req.Prompt
		}
	}
	for _, want := range []string{`What the step "R1" found:`, "findings of R1", `What the step "R3" found:`, "findings of R3"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("shared fixer prompt lacks %q: %s", want, prompt)
		}
	}
	if strings.Contains(prompt, "findings of R2") || strings.Contains(prompt, "findings of F") {
		t.Fatalf("shared fixer prompt has another step's findings: %s", prompt)
	}
	sessions, _ := a.Store.Sessions(ctx, task.ID, "")
	shared := 0
	for _, s := range sessions {
		if strings.HasSuffix(s.Title, ": fix R1, R3 (round 1)") {
			shared++
		}
	}
	if shared != 1 {
		t.Fatalf("%d shared fixer sessions", shared)
	}
}

func slices_index(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	return -1
}

// After its round limit a failing step needs the user, asked on the thread;
// a step without a fixer does at once.
func TestWorkflowRoundLimitAndNoFixer(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	w := newWFScript(a, r)
	w.queue("C", "fail", "fail", "fail")
	st := skillStep("C", mkSkill(t, a, "C"), mkSkill(t, a, "Fix C"))
	st.MaxRounds = 1
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{st}}}})
	task := codingTask(t, a, 1, nil)
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run := latestRun(t, a, task.ID)
	if run.Status != store.RunNeedsYou || w.count("fix C") != 1 || w.count("step C") != 2 {
		t.Fatalf("run %s, turns %v", run.Status, w.entries())
	}
	if qs := workflowQuestions(t, a, task.ID); len(qs) != 0 || !strings.Contains(run.Reason, `"C" still fails after 1 fix rounds`) {
		t.Fatalf("reason %q, questions = %+v", run.Reason, qs)
	}

	// Resume starts the round count over: the fixer runs once more.
	if err := a.ResumeWorkflow(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if run = latestRun(t, a, task.ID); run.Status != store.RunDone || w.count("fix C") != 2 || run.Round != 1 {
		t.Fatalf("after resume: run %s round %d, turns %v", run.Status, run.Round, w.entries())
	}
	if err := a.ResumeWorkflow(ctx, task.ID); !errors.Is(err, ErrNoActiveRun) {
		t.Fatalf("resume a done run: %v", err)
	}

	// No fixer: needs the user right away.
	w.queue("D", "fail")
	saveWF(t, a, store.Workflow{Kind: "research", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{skillStep("D", mkSkill(t, a, "D"), nil)}}}})
	other, _ := a.Store.CreateTask(ctx, store.Task{Title: "R", Kind: "research"})
	if _, err := a.StartWorkflow(ctx, other.ID, ""); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run = latestRun(t, a, other.ID)
	if run.Status != store.RunNeedsYou || !strings.Contains(run.Reason, "has no fixer") {
		t.Fatalf("no fixer: %s %q", run.Status, run.Reason)
	}
}

// The steps of a phase run at the same time.
func TestWorkflowParallelSteps(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	newWFScript(a, r)
	r.block = make(chan struct{})
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{
		skillStep("P", mkSkill(t, a, "P"), nil), skillStep("Q", mkSkill(t, a, "Q"), nil),
	}}}})
	task := codingTask(t, a, 1, nil)
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(r.requests()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	running, _ := a.Store.Sessions(ctx, task.ID, store.StatusRunning)
	if len(running) != 2 {
		t.Fatalf("%d sessions run at once", len(running))
	}
	close(r.block)
	a.Wait()
	if run := latestRun(t, a, task.ID); run.Status != store.RunDone {
		t.Fatalf("run = %s", run.Status)
	}
}

// A command step passes on exit 0 and fails otherwise; a timeout, or a field
// it uses being empty, needs the user. Field values are shell-quoted. With
// fail codes, only those fail (the fixer runs) and any other code needs the
// user without a fix.
func TestWorkflowCommand(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	lanes := lanesByName(t, a)
	var failCodes []int
	var fixer *int64
	run := func(command string, timeout int, fields map[string]string) (store.WorkflowRun, store.Task) {
		t.Helper()
		saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{
			{Name: "Cmd", Type: store.StepCommand, Command: command, TimeoutSeconds: timeout, FailCodes: failCodes, FixerSkillID: fixer, MaxRounds: 1}}}}})
		task := codingTask(t, a, lanes["Todo"], fields)
		if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
			t.Fatal(err)
		}
		a.Wait()
		return latestRun(t, a, task.ID), task
	}
	if r, _ := run("echo hi", 0, nil); r.Status != store.RunDone || runStep(t, r, "Cmd").Output != "hi\n" {
		t.Fatalf("exit 0: %s %+v", r.Status, runStep(t, r, "Cmd"))
	}
	r, _ := run("echo broken; exit 3", 0, nil)
	if st := runStep(t, r, "Cmd"); r.Status != store.RunNeedsYou || st.Status != store.StepFail || *st.ExitCode != 3 || st.Output != "broken\n" {
		t.Fatalf("exit 3: %s %+v", r.Status, st)
	}
	start := time.Now()
	r, _ = run("sleep 30", 1, nil)
	if st := runStep(t, r, "Cmd"); st.Status != store.StepNeedsYou || !strings.Contains(st.Summary, "timed out") || time.Since(start) > 10*time.Second {
		t.Fatalf("timeout: %+v", st)
	}
	r, task := run("touch ran {{.Fields.pull_request}}", 0, nil)
	if st := runStep(t, r, "Cmd"); st.Status != store.StepNeedsYou || st.Summary != "the field pull_request is empty" {
		t.Fatalf("empty field: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(task.Workdir, "ran")); err == nil {
		t.Fatal("the command ran with an empty field")
	}
	evil := "x'; touch pwned; echo '"
	r, task = run(`printf %s {{.Fields.pull_request}} > got`, 0, map[string]string{"pull_request": evil})
	if r.Status != store.RunDone {
		t.Fatalf("quoted: %s %+v", r.Status, r.Steps)
	}
	if b, _ := os.ReadFile(filepath.Join(task.Workdir, "got")); string(b) != evil {
		t.Fatalf("command got %q", b)
	}
	if _, err := os.Stat(filepath.Join(task.Workdir, "pwned")); err == nil {
		t.Fatal("a field value ran as a command")
	}

	failCodes, fixer = []int{1}, mkSkill(t, a, "Fix")
	r, _ = run("echo crashed; exit 3", 0, nil)
	if st := runStep(t, r, "Cmd"); r.Status != store.RunNeedsYou || st.Status != store.StepNeedsYou || st.FixerSessionID != nil ||
		*st.ExitCode != 3 || !strings.Contains(st.Summary, "not one of the step's fail codes") {
		t.Fatalf("exit 3 outside fail codes: %s %+v", r.Status, st)
	}
	r, _ = run("echo findings; exit 1", 0, nil)
	if st := runStep(t, r, "Cmd"); st.FixerSessionID == nil {
		t.Fatalf("exit 1 in fail codes ran no fixer: %s %+v", r.Status, st)
	}
}

// Rejecting a gate stops the workflow with a message on the thread; the task
// stays in its lane.
func TestWorkflowGateReject(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	lanes := lanesByName(t, a)
	saveWF(t, a, store.Workflow{DoneLaneID: ptr(lanes["Done"]), Phases: []store.WorkflowPhase{
		{Steps: []store.WorkflowStep{{Name: "OK?", Type: store.StepGate}}}}})
	task := codingTask(t, a, lanes["Todo"], nil)
	run, err := a.StartWorkflow(ctx, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	gate := runStep(t, run, "OK?")
	if err := a.SkipStep(ctx, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("skip unknown: %v", err)
	}
	if err := a.RejectGate(ctx, gate.ID, "spec misses the API"); err != nil {
		t.Fatal(err)
	}
	run = latestRun(t, a, task.ID)
	if run.Status != store.RunRejected || runStep(t, run, "OK?").Status != store.StepRejected {
		t.Fatalf("run %s", run.Status)
	}
	msgs, _ := a.Store.TaskMessages(ctx, task.ID)
	if len(msgs) != 1 || msgs[0].Question || msgs[0].Author != "Workflow" || !strings.Contains(msgs[0].Body, "spec misses the API") {
		t.Fatalf("thread = %+v", msgs)
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.LaneID != lanes["Todo"] {
		t.Fatalf("task moved to %d", got.LaneID)
	}
	if err := a.ApproveGate(ctx, gate.ID); !errors.Is(err, ErrWorkflowState) {
		t.Fatalf("approve after reject: %v", err)
	}
	// A new start begins afresh.
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
}

// Stop cancels the running steps; Skip passes a step, a running one too.
func TestWorkflowStopAndSkip(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	newWFScript(a, r)
	r.block = make(chan struct{})
	saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{
		{Steps: []store.WorkflowStep{skillStep("Slow", mkSkill(t, a, "Slow"), nil), {Name: "Wait", Type: store.StepCommand, Command: "sleep 30"}}},
		{Steps: []store.WorkflowStep{{Name: "Gate", Type: store.StepGate}}},
	}})
	task := codingTask(t, a, 1, nil)
	if _, err := a.StartWorkflow(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.StopWorkflow(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run := latestRun(t, a, task.ID)
	slow := runStep(t, run, "Slow")
	if run.Status != store.RunStopped || slow.Status != store.StepPending || runStep(t, run, "Wait").Status != store.StepPending {
		t.Fatalf("stopped: %s %+v", run.Status, run.Steps)
	}
	if s, _ := a.Store.Session(ctx, *slow.SessionID); s.Status != store.StatusCancelled {
		t.Fatalf("step session %s", s.Status)
	}
	if err := a.StopWorkflow(ctx, task.ID); !errors.Is(err, ErrNoActiveRun) {
		t.Fatalf("stop again: %v", err)
	}

	// Skip the running session and the running command: the next phase starts.
	run, err := a.StartWorkflow(ctx, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Slow", "Wait"} {
		if err := a.SkipStep(ctx, runStep(t, run, name).ID); err != nil {
			t.Fatal(err)
		}
	}
	a.Wait()
	run = latestRun(t, a, task.ID)
	if run.Phase != 1 || runStep(t, run, "Slow").Status != store.StepSkipped || runStep(t, run, "Wait").Status != store.StepSkipped {
		t.Fatalf("after skips: phase %d %+v", run.Phase, run.Steps)
	}
	// Skipping the waiting gate ends the run.
	if err := a.SkipStep(ctx, runStep(t, run, "Gate").ID); err != nil {
		t.Fatal(err)
	}
	if run = latestRun(t, a, task.ID); run.Status != store.RunDone {
		t.Fatalf("after gate skip: %s", run.Status)
	}
}

// A run keeps the workflow as it was when it started.
func TestWorkflowSnapshot(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	wf := saveWF(t, a, store.Workflow{Name: "Old", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Name: "G1", Type: store.StepGate}}}}})
	task := codingTask(t, a, 1, nil)
	run, err := a.StartWorkflow(ctx, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	wf.Name = "New"
	wf.Phases = append(wf.Phases, store.WorkflowPhase{Steps: []store.WorkflowStep{{Name: "G2", Type: store.StepGate}}})
	saveWF(t, a, wf)
	if err := a.ApproveGate(ctx, runStep(t, run, "G1").ID); err != nil {
		t.Fatal(err)
	}
	run = latestRun(t, a, task.ID)
	if run.Status != store.RunDone || run.Workflow.Name != "Old" || len(run.Workflow.Phases) != 1 {
		t.Fatalf("run = %s %+v", run.Status, run.Workflow)
	}
}

// After a restart a step whose session died needs the user, a waiting gate
// keeps waiting and a run between phases goes on.
func TestWorkflowRecover(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	w := newWFScript(a, r)
	wf := saveWF(t, a, store.Workflow{Phases: []store.WorkflowPhase{
		{Steps: []store.WorkflowStep{skillStep("S1", mkSkill(t, a, "S1"), nil)}},
		{Steps: []store.WorkflowStep{skillStep("S2", mkSkill(t, a, "S2"), nil)}},
		{Steps: []store.WorkflowStep{{Name: "G", Type: store.StepGate}}},
	}})
	mk := func(status string, phase int) store.WorkflowRun {
		task := codingTask(t, a, 1, nil)
		run, err := a.Store.CreateWorkflowRun(ctx, task.ID, wf)
		if err != nil {
			t.Fatal(err)
		}
		run.Phase = phase
		a.Store.UpdateWorkflowRun(ctx, run)
		for _, st := range run.Steps {
			if st.Phase < phase || (st.Phase == phase && status == store.StepPass) {
				st.Status = store.StepPass
			} else if st.Phase == phase {
				st.Status = status
			}
			if st.Status == store.StepRunning {
				sess, _ := a.Store.CreateSession(ctx, store.Session{TaskID: task.ID, Trigger: WorkflowTrigger})
				st.SessionID = &sess.ID
			}
			a.Store.UpdateWorkflowRunStep(ctx, st)
		}
		return run
	}
	died := mk(store.StepRunning, 0)
	between := mk(store.StepPass, 0)
	gate := mk(store.StepPending, 2)
	if err := a.Store.MarkInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.RecoverWorkflows(ctx); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run, _ := a.Store.WorkflowRun(ctx, died.ID)
	if run.Status != store.RunNeedsYou || runStep(t, run, "S1").Status != store.StepNeedsYou || len(workflowQuestions(t, a, run.TaskID)) != 0 {
		t.Fatalf("died: %s %+v", run.Status, run.Steps)
	}
	run, _ = a.Store.WorkflowRun(ctx, between.ID)
	if run.Phase != 2 || run.Status != store.RunNeedsYou || w.count("step S2") != 1 {
		t.Fatalf("between: phase %d %s, turns %v", run.Phase, run.Status, w.entries())
	}
	run, _ = a.Store.WorkflowRun(ctx, gate.ID)
	if run.Status != store.RunNeedsYou || runStep(t, run, "G").Status != store.StepPending {
		t.Fatalf("gate: %s %+v", run.Status, run.Steps)
	}
}

// SaveWorkflow refuses what can't run.
func TestSaveWorkflowValidation(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	sk := mkSkill(t, a, "S")
	missing := ptr(9999)
	for name, w := range map[string]store.Workflow{
		"no phases":     {Kind: "coding"},
		"empty phase":   {Kind: "coding", Phases: []store.WorkflowPhase{{Name: "x"}}},
		"unknown kind":  {Kind: "nope", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepGate}}}}},
		"bad type":      {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: "x"}}}}},
		"no skill":      {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepSkill}}}}},
		"missing skill": {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepSkill, SkillID: missing}}}}},
		"missing fixer": {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepSkill, SkillID: sk, FixerSkillID: missing}}}}},
		"no command":    {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepCommand, Command: " "}}}}},
		"fail code":     {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepCommand, Command: "x", FailCodes: []int{0}}}}}},
		"bad template":  {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepCommand, Command: "x {{"}}}}},
		"rounds":        {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepSkill, SkillID: sk, MaxRounds: -1}}}}},
		"dup id":        {Kind: "coding", Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{ID: "a", Type: store.StepGate}, {ID: "a", Type: store.StepGate}}}}},
		"bad lane":      {Kind: "coding", DoneLaneID: missing, Phases: []store.WorkflowPhase{{Steps: []store.WorkflowStep{{Type: store.StepGate}}}}},
	} {
		if _, err := a.SaveWorkflow(ctx, w); !errors.Is(err, ErrBadWorkflow) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A kind without its own workflow has the built-in Conversation.
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "Talk", Kind: "research"})
	run, err := a.StartWorkflow(ctx, task.ID, "")
	if err != nil || run.Workflow.Name != store.BuiltinWorkflowName || len(run.Steps) != 1 {
		t.Fatalf("start without a workflow: %+v, %v", run, err)
	}
	a.Wait()
}
