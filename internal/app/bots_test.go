package app

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

var sessionIDRe = regexp.MustCompile(`Session id: (\d+)`)

// botSession is the session id a bot run's prompt names.
func botSession(t *testing.T, req agent.Request) int64 {
	t.Helper()
	m := sessionIDRe.FindStringSubmatch(req.Prompt)
	if m == nil {
		t.Fatalf("no session id in %q", req.Prompt)
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	return id
}

// reporting makes every bot run's agent call report_findings with the
// report next gives, as the real one does during its turn; nil reports nothing.
func reporting(t *testing.T, a *App, r *fakeRunner, next func() *FindingsReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = func(req agent.Request) error {
		if !strings.Contains(req.Prompt, "## Bot run") {
			return nil
		}
		if rep := next(); rep != nil {
			if err := a.ReportFindings(context.Background(), botSession(t, req), *rep); err != nil {
				t.Errorf("report_findings: %v", err)
			}
		}
		return nil
	}
}

func saveBot(t *testing.T, a *App, b store.Bot) store.Bot {
	t.Helper()
	if b.Name == "" {
		b.Name = "Budgeting"
	}
	if b.Prompt == "" && b.SkillID == nil {
		b.Prompt = "Read the channel."
	}
	if b.Cron == "" {
		b.Cron = "0 8 * * 1-5"
	}
	if b.ProjectID == 0 {
		b.ProjectID = 1
	}
	b, err := a.SaveBot(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func runBot(t *testing.T, a *App, id int64) store.BotRun {
	t.Helper()
	ctx := context.Background()
	run, err := a.RunBot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run, err = a.Store.BotRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func notes(t *testing.T, a *App) []string {
	t.Helper()
	ns, _ := a.Store.Notifications(context.Background(), false)
	var out []string
	for _, n := range ns {
		out = append(out, n.Message)
	}
	slices.Reverse(out)
	return out
}

func botTasks(t *testing.T, a *App, projectID int64) map[string]store.Task {
	t.Helper()
	ctx := context.Background()
	tasks, _ := a.Store.Tasks(ctx, projectID)
	out := map[string]store.Task{}
	for _, task := range tasks {
		full, _ := a.Store.Task(ctx, task.ID)
		if full.Fields["bot"] != "" {
			out[full.Title] = full
		}
	}
	return out
}

func TestSaveBotValidates(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	sk, _ := a.Store.SaveSkill(ctx, store.Skill{Name: "Digest", Body: "Do it"})
	ok := store.Bot{Name: "B", Prompt: "p", Cron: "0 8 * * *", ProjectID: 1}
	for name, b := range map[string]store.Bot{
		"no prompt or skill": {Name: "B", Cron: "0 8 * * *", ProjectID: 1},
		"both":               {Name: "B", Prompt: "p", SkillID: &sk.ID, Cron: "0 8 * * *", ProjectID: 1},
		"bad cron":           {Name: "B", Prompt: "p", Cron: "every day", ProjectID: 1},
		"no kind":            {Name: "B", Prompt: "p", Cron: "0 8 * * *", ProjectID: 1, Kind: "nope"},
		"no project":         {Name: "B", Prompt: "p", Cron: "0 8 * * *", ProjectID: 99},
		"no skill":           {Name: "B", SkillID: ptr(int64(99)), Cron: "0 8 * * *", ProjectID: 1},
		"no name":            {Prompt: "p", Cron: "0 8 * * *", ProjectID: 1},
		"bad template":       {Name: "B", Prompt: "{{.Bot", Cron: "0 8 * * *", ProjectID: 1},
		"unknown field":      {Name: "B", Prompt: "{{.Foo}}", Cron: "0 8 * * *", ProjectID: 1},
	} {
		if _, err := a.SaveBot(ctx, b); !errors.Is(err, ErrBadBot) && !errors.Is(err, ErrBadCron) {
			t.Errorf("%s: %v", name, err)
		}
	}
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.Local)
	a.Now = func() time.Time { return now }
	b, err := a.SaveBot(ctx, ok)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 4, 8, 0, 0, 0, time.Local); b.Kind != "task" || b.TimeoutMinutes != 30 || !b.NextRunAt.Equal(want) {
		t.Fatalf("defaults: %+v", b)
	}
	withSkill := store.Bot{ID: b.ID, Name: "B", SkillID: &sk.ID, Cron: "0 8 * * *", ProjectID: 1}
	if b, err = a.SaveBot(ctx, withSkill); err != nil || b.Prompt != "" || *b.SkillID != sk.ID {
		t.Fatalf("skill bot = %+v, %v", b, err)
	}
}

func TestRenderBotPrompt(t *testing.T) {
	b := store.Bot{Name: "Budgeting"}
	got, err := RenderBotPrompt("{{.Bot.Name}} at {{.Now}}; {{if .LastRunAt}}since {{.LastRunAt}}{{else}}last 7 days{{end}}\n{{.OpenFindings}}{{.Nope}}",
		BotPromptData{Bot: b, Now: "2026-12-03T08:00:00Z", OpenFindings: "(none)"})
	if err == nil {
		t.Fatalf("unknown field rendered: %q", got)
	}
	got, err = RenderBotPrompt("{{.Bot.Name}} at {{.Now}}; {{if .LastRunAt}}since {{.LastRunAt}}{{else}}last 7 days{{end}}\n{{.OpenFindings}}",
		BotPromptData{Bot: b, Now: "2026-12-03T08:00:00Z", OpenFindings: "(none)"})
	if want := "Budgeting at 2026-12-03T08:00:00Z; last 7 days\n(none)"; err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}
	task := int64(7)
	lines := FormatOpenFindings([]store.BotFinding{{Key: "k1", Title: "T1", Link: "https://l/1", TaskID: &task}})
	if lines != "- k1 | T1 | https://l/1 | task #7" {
		t.Fatalf("lines = %q", lines)
	}
	if strings.Contains(BotRunBlock(12, "", "(none)", false), "done_tasks") {
		t.Error("block offers done_tasks to a bot that may not close tasks")
	}
	if !strings.Contains(BotRunBlock(12, "", "(none)", true), "done_tasks") {
		t.Error("block lacks done_tasks")
	}
	block := BotRunBlock(12, "", "(none)", false)
	for _, want := range []string{"## Bot run", "Session id: 12", "Last successful run started: none", "(none)", "report_findings tool with session_id 12"} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
}

// A run is a claude session without a task, with the app's other tools
// denied; each new key becomes a task, a key reported before never again.
func TestBotRunMakesTasks(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	a.BotDisallowedTools = []string{"mcp__assistant__create_task", "mcp__assistant__get_task"}
	a.Store.AddKind(ctx, "support")
	next, _ := a.Store.CreateProject(ctx, store.Project{Name: "Next", Workdir: "/next"})
	b := saveBot(t, a, store.Bot{Name: "Budgeting", Model: "sonnet", Kind: "support", ProjectID: next.ID,
		Prompt: "Read {{.Bot.Name}} {{if .LastRunAt}}since {{.LastRunAt}}{{else}}the last 7 days{{end}}.\nOpen:\n{{.OpenFindings}}"})
	reports := []*FindingsReport{
		{Findings: []Finding{
			{Key: "k1", Title: "Budget question", Summary: "Nobody answered.", Link: "https://x.slack.com/archives/C1/p1"},
			{Key: "k2", Title: "Second", Summary: "Also open."},
			{Key: "k1", Title: "Duplicate", Summary: "ignored"},
		}},
		{Findings: []Finding{{Key: "k1", Title: "Again"}, {Key: "k3", Title: "Third", Link: "https://l/3"}}},
		{Findings: []Finding{{Key: "k1", Title: "Done one"}, {Key: "k2", Title: "Deleted one"}}},
	}
	reporting(t, a, r, func() *FindingsReport { rep := reports[0]; reports = reports[1:]; return rep })

	run := runBot(t, a, b.ID)
	if run.Status != store.BotRunOK || run.NewCount != 2 || run.ResolvedCount != 0 || run.SessionID == nil || run.FinishedAt == nil || run.CostUSD != 0.5 {
		t.Fatalf("run = %+v", run)
	}
	req := r.requests()[0]
	denied := append(slices.Clone(BotDeniedBuiltins), a.BotDisallowedTools...)
	if req.Agent != agent.Claude || req.Model != "sonnet" || req.Workdir != "/next" || !slices.Equal(req.DisallowedTools, denied) {
		t.Fatalf("req = %+v", req)
	}
	// No shell: it could call the app's API past the denied tools.
	args := agent.ClaudeRunner{}.Args(req)
	i := slices.Index(args, "--disallowedTools")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("args = %v", args)
	}
	got := strings.Split(args[i+1], ",")
	for _, want := range []string{"Bash", "Write", "Edit", "NotebookEdit", "mcp__assistant__create_task", "mcp__assistant__get_task"} {
		if !slices.Contains(got, want) {
			t.Errorf("--disallowedTools lacks %s: %v", want, got)
		}
	}
	if slices.Contains(got, "mcp__assistant__report_findings") {
		t.Errorf("report_findings denied: %v", got)
	}
	if !strings.HasPrefix(req.Prompt, "Read Budgeting the last 7 days.\nOpen:\n(none)\n\n---\n\n## Bot run") ||
		!strings.Contains(req.Prompt, fmt.Sprintf("Session id: %d", *run.SessionID)) {
		t.Fatalf("prompt = %q", req.Prompt)
	}
	sess, _ := a.Store.Session(ctx, *run.SessionID)
	if sess.TaskID != 0 || sess.ProjectID != next.ID || sess.Trigger != fmt.Sprintf("bot:%d", b.ID) || sess.Title != "Bot: Budgeting" || sess.Agent != agent.Claude {
		t.Fatalf("session = %+v", sess)
	}
	tasks := botTasks(t, a, next.ID)
	k1, k2 := tasks["Budget question"], tasks["Second"]
	if len(tasks) != 2 || k1.Kind != "support" || k1.Fields["bot"] != "Budgeting" || k1.StoredStatus != store.TaskBacklog ||
		k1.Description != "Nobody answered.\n\nhttps://x.slack.com/archives/C1/p1" || k2.Description != "Also open." {
		t.Fatalf("tasks = %+v", tasks)
	}
	if got := strings.Join(notes(t, a), "|"); got != "Bot Budgeting: Budget question|Bot Budgeting: Second" {
		t.Fatalf("notes = %s", got)
	}

	// The next run gets the open findings and when the last good one started;
	// k1 again makes nothing.
	run2 := runBot(t, a, b.ID)
	prompt := r.requests()[1].Prompt
	if !strings.Contains(prompt, "since "+run.StartedAt.Format(time.RFC3339)) ||
		!strings.Contains(prompt, fmt.Sprintf("- k1 | Budget question | https://x.slack.com/archives/C1/p1 | task #%d\n- k2 | Second |  | task #%d", k1.ID, k2.ID)) {
		t.Fatalf("prompt = %q", prompt)
	}
	if run2.NewCount != 1 || len(botTasks(t, a, next.ID)) != 3 {
		t.Fatalf("run2 = %+v, tasks %v", run2, botTasks(t, a, next.ID))
	}

	// Closed stays closed: a done or deleted task's key makes nothing.
	a.Store.SetTaskStatus(ctx, k1.ID, store.TaskDone)
	a.Store.DeleteTask(ctx, k2.ID)
	if run3 := runBot(t, a, b.ID); run3.Status != store.BotRunOK || run3.NewCount != 0 || len(botTasks(t, a, next.ID)) != 2 {
		t.Fatalf("run3 = %+v, tasks %v", run3, botTasks(t, a, next.ID))
	}
	if runs, _ := a.Store.BotRuns(ctx, b.ID); len(runs) != 3 || runs[0].ID <= runs[2].ID {
		t.Fatalf("history = %+v", runs)
	}
}

// A bot that makes tasks ready starts their workflow, without a notification.
func TestBotReadyTasks(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	b := saveBot(t, a, store.Bot{Ready: true})
	reporting(t, a, r, func() *FindingsReport { return &FindingsReport{Findings: []Finding{{Key: "k", Title: "Ready one"}}} })
	if run := runBot(t, a, b.ID); run.NewCount != 1 {
		t.Fatalf("run = %+v", run)
	}
	task := botTasks(t, a, 1)["Ready one"]
	if task.StoredStatus == store.TaskBacklog {
		t.Fatalf("task = %+v", task)
	}
	if w, err := a.Store.LatestWorkflowRun(ctx, task.ID); err != nil || w.Workflow.Name != "Conversation" {
		t.Fatalf("workflow = %+v, %v", w, err)
	}
	for _, n := range notes(t, a) {
		if strings.HasPrefix(n, "Bot ") {
			t.Fatalf("notified: %v", notes(t, a))
		}
	}
}

// A resolved key closes a task nothing ran on yet; a started one keeps its
// status and hears it on its thread. Unknown keys are ignored.
func TestBotResolvedKeys(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	b := saveBot(t, a, store.Bot{})
	reports := []*FindingsReport{
		{Findings: []Finding{{Key: "idle", Title: "Idle"}, {Key: "busy", Title: "Busy"}}},
		{ResolvedKeys: []string{"idle", "busy", "unknown"}},
	}
	reporting(t, a, r, func() *FindingsReport { rep := reports[0]; reports = reports[1:]; return rep })
	runBot(t, a, b.ID)
	tasks := botTasks(t, a, 1)
	idle, busy := tasks["Idle"], tasks["Busy"]
	if _, err := a.Store.CreateSession(ctx, store.Session{TaskID: busy.ID, Title: "work"}); err != nil {
		t.Fatal(err)
	}
	run := runBot(t, a, b.ID)
	if run.Status != store.BotRunOK || run.NewCount != 0 || run.ResolvedCount != 2 {
		t.Fatalf("run = %+v", run)
	}
	if got, _ := a.Store.Task(ctx, idle.ID); got.StoredStatus != store.TaskDone {
		t.Fatalf("idle = %s", got.StoredStatus)
	}
	if got, _ := a.Store.Task(ctx, busy.ID); got.StoredStatus != store.TaskBacklog {
		t.Fatalf("busy = %s", got.StoredStatus)
	}
	msgs, _ := a.Store.TaskMessages(ctx, busy.ID)
	if len(msgs) != 1 || msgs[0].Body != "Bot Budgeting sees this as resolved." || msgs[0].SessionID == nil || *msgs[0].SessionID != *run.SessionID {
		t.Fatalf("thread = %+v", msgs)
	}
	// Resolved again: closed or reported already, nothing more.
	reports = []*FindingsReport{{ResolvedKeys: []string{"idle"}}}
	if run := runBot(t, a, b.ID); run.ResolvedCount != 0 {
		t.Fatalf("run = %+v", run)
	}
}

// A run with nothing new is silent: only its history shows it.
func TestBotSilentRun(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	b := saveBot(t, a, store.Bot{})
	reporting(t, a, r, func() *FindingsReport { return &FindingsReport{} })
	run := runBot(t, a, b.ID)
	if run.Status != store.BotRunOK || run.NewCount != 0 || run.ResolvedCount != 0 {
		t.Fatalf("run = %+v", run)
	}
	if n := notes(t, a); len(n) != 0 {
		t.Fatalf("notes = %v", n)
	}
	if tasks, _ := a.Store.Tasks(ctx, 1); len(tasks) != 0 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if runs, _ := a.Store.BotRuns(ctx, b.ID); len(runs) != 1 {
		t.Fatalf("history = %+v", runs)
	}
}

// A run fails on a session error, on its timeout and without report_findings:
// the user is notified, the bot shows the error until a run succeeds, and a
// failed run's report makes nothing.
func TestBotRunFailures(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	b := saveBot(t, a, store.Bot{TimeoutMinutes: 1})
	report := &FindingsReport{Findings: []Finding{{Key: "k", Title: "Should not exist"}}}
	reporting(t, a, r, func() *FindingsReport { return report })
	check := func(run store.BotRun, wantErr string) {
		t.Helper()
		if run.Status != store.BotRunFailed || !strings.Contains(run.Error, wantErr) || run.FinishedAt == nil {
			t.Fatalf("run = %+v", run)
		}
		if got, _ := a.Store.Bot(ctx, b.ID); !strings.Contains(got.LastError, wantErr) {
			t.Fatalf("bot error = %q", got.LastError)
		}
		n := notes(t, a)
		if last := n[len(n)-1]; !strings.HasPrefix(last, "Bot Budgeting failed: ") || !strings.Contains(last, wantErr) {
			t.Fatalf("notes = %v", n)
		}
		if tasks, _ := a.Store.Tasks(ctx, 1); len(tasks) != 0 {
			t.Fatalf("a failed run made tasks: %+v", tasks)
		}
	}

	r.mu.Lock()
	r.err = errors.New("claude crashed")
	r.mu.Unlock()
	check(runBot(t, a, b.ID), "claude crashed")

	r.mu.Lock()
	r.err = nil
	r.mu.Unlock()
	report = nil
	check(runBot(t, a, b.ID), "no report_findings")

	a.botMinute = 50 * time.Millisecond
	report = &FindingsReport{Findings: []Finding{{Key: "k", Title: "Should not exist"}}}
	r.mu.Lock()
	r.block = make(chan struct{})
	r.fail = nil
	r.mu.Unlock()
	run, err := a.RunBot(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ReportFindings(ctx, *run.SessionID, *report); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	run, _ = a.Store.BotRun(ctx, run.ID)
	check(run, "timeout after 1 min")

	// A good run clears the error.
	r.mu.Lock()
	r.block = nil
	r.mu.Unlock()
	reporting(t, a, r, func() *FindingsReport { return &FindingsReport{} })
	if run := runBot(t, a, b.ID); run.Status != store.BotRunOK {
		t.Fatalf("run = %+v", run)
	}
	if got, _ := a.Store.Bot(ctx, b.ID); got.LastError != "" {
		t.Fatalf("error kept: %q", got.LastError)
	}
}

// A bot whose skill was deleted has nothing to run: its run fails, it is not ok.
func TestBotRunWithoutSkillFails(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	reporting(t, a, r, func() *FindingsReport { return &FindingsReport{} })
	sk, _ := a.Store.SaveSkill(ctx, store.Skill{Name: "Digest", Body: "Do it"})
	b := saveBot(t, a, store.Bot{SkillID: &sk.ID})
	if err := a.Store.DeleteSkill(ctx, sk.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunBot(ctx, b.ID); err == nil {
		t.Fatal("run started without a prompt or skill")
	}
	a.Wait()
	runs, _ := a.Store.BotRuns(ctx, b.ID)
	const want = "neither a prompt nor a skill"
	if len(runs) != 1 || runs[0].Status != store.BotRunFailed || !strings.Contains(runs[0].Error, want) {
		t.Fatalf("runs = %+v", runs)
	}
	if got, _ := a.Store.Bot(ctx, b.ID); !strings.Contains(got.LastError, want) {
		t.Fatalf("bot error = %q", got.LastError)
	}
	if n := notes(t, a); len(n) == 0 || !strings.Contains(n[len(n)-1], "Bot Budgeting failed: ") {
		t.Fatalf("notes = %v", n)
	}
}

// While a run is under way the bot's cron time is skipped and Run now is refused.
func TestBotSkipsWhileRunning(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 7, 59, 0, 0, time.Local)
	a.Now = func() time.Time { return now }
	b := saveBot(t, a, store.Bot{Cron: "0 8 * * *", Enabled: true})
	block := make(chan struct{})
	r.mu.Lock()
	r.block = block
	r.mu.Unlock()
	run, err := a.RunBot(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunBot(ctx, b.ID); !errors.Is(err, store.ErrBotRunning) {
		t.Fatalf("second run: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if err := a.RunDueBots(ctx); err != nil {
		t.Fatal(err)
	}
	if runs, _ := a.Store.BotRuns(ctx, b.ID); len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("runs = %+v", runs)
	}
	if got, _ := a.Store.Bot(ctx, b.ID); !got.NextRunAt.Equal(time.Date(2026, 12, 4, 8, 0, 0, 0, time.Local)) {
		t.Fatalf("next = %v", got.NextRunAt)
	}
	close(block)
	a.Wait()
}

// Missed times run once; a disabled bot runs only by hand.
func TestRunDueBotsMergesMissed(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 7, 0, 0, 0, time.Local)
	a.Now = func() time.Time { return now }
	b := saveBot(t, a, store.Bot{Cron: "0 8 * * *", Enabled: true})
	off := saveBot(t, a, store.Bot{Name: "Off", Cron: "0 8 * * *"})
	now = time.Date(2026, 12, 3, 9, 0, 0, 0, time.Local) // three times missed
	if err := a.RunDueBots(ctx); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if err := a.RunDueBots(ctx); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if runs, _ := a.Store.BotRuns(ctx, b.ID); len(runs) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	if got, _ := a.Store.Bot(ctx, b.ID); !got.NextRunAt.Equal(time.Date(2026, 12, 4, 8, 0, 0, 0, time.Local)) {
		t.Fatalf("next = %v", got.NextRunAt)
	}
	if runs, _ := a.Store.BotRuns(ctx, off.ID); len(runs) != 0 {
		t.Fatalf("disabled bot ran: %+v", runs)
	}
	runBot(t, a, off.ID)
	if runs, _ := a.Store.BotRuns(ctx, off.ID); len(runs) != 1 || len(r.requests()) != 2 {
		t.Fatalf("run now on a disabled bot: %+v", runs)
	}
}

func TestReportFindingsChecks(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	b := saveBot(t, a, store.Bot{})
	manual, _ := a.StartSession(ctx, StartOpts{Prompt: "hi"})
	a.Wait()
	if err := a.ReportFindings(ctx, manual.ID, FindingsReport{}); !errors.Is(err, ErrNotBotRun) {
		t.Fatalf("manual session: %v", err)
	}
	var calls []error
	reporting(t, a, r, func() *FindingsReport { return nil })
	r.mu.Lock()
	r.fail = func(req agent.Request) error {
		id := botSession(t, req)
		for _, rep := range []FindingsReport{
			{Findings: []Finding{{Key: " ", Title: "x"}}},
			{Findings: []Finding{{Key: "k", Title: ""}}},
			{Findings: []Finding{{Key: "k", Title: "K"}}, ResolvedKeys: []string{"k"}},
			{Findings: []Finding{{Key: "first", Title: "First"}}},
			{Findings: []Finding{{Key: "last", Title: "Last"}, {Key: "last", Title: "Not this"}}},
		} {
			calls = append(calls, a.ReportFindings(ctx, id, rep))
		}
		return nil
	}
	r.mu.Unlock()
	run := runBot(t, a, b.ID)
	for i, err := range calls[:3] {
		if !errors.Is(err, ErrBadFindings) {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if calls[3] != nil || calls[4] != nil {
		t.Fatalf("calls = %v", calls)
	}
	tasks := botTasks(t, a, 1)
	if len(tasks) != 1 || tasks["Last"].ID == 0 || run.NewCount != 1 {
		t.Fatalf("the last report counts: %+v", tasks)
	}
	// The run is over: its session reports no more.
	if err := a.ReportFindings(ctx, *run.SessionID, FindingsReport{}); !errors.Is(err, ErrNotBotRun) {
		t.Fatalf("after the run: %v", err)
	}
}

// Deleting a bot cancels its run and drops its runs and findings; its
// tasks and sessions stay.
func TestDeleteBot(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	b := saveBot(t, a, store.Bot{})
	reporting(t, a, r, func() *FindingsReport { return &FindingsReport{Findings: []Finding{{Key: "k", Title: "Kept"}}} })
	first := runBot(t, a, b.ID)
	block := make(chan struct{})
	r.mu.Lock()
	r.block = block
	r.mu.Unlock()
	run, err := a.RunBot(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := len(notes(t, a))
	if err := a.DeleteBot(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	if s, _ := a.Store.Session(ctx, *run.SessionID); s.Status != store.StatusCancelled {
		t.Fatalf("run's session = %s", s.Status)
	}
	if _, err := a.Store.Session(ctx, *first.SessionID); err != nil {
		t.Fatalf("session gone: %v", err)
	}
	if task := botTasks(t, a, 1)["Kept"]; task.ID == 0 || task.Fields["bot"] != "Budgeting" {
		t.Fatalf("task gone: %+v", botTasks(t, a, 1))
	}
	if n := notes(t, a); len(n) != before {
		t.Fatalf("notified: %v", n)
	}
	if _, err := a.Store.Bot(ctx, b.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bot: %v", err)
	}
}

// A run its app's restart cut short fails as interrupted.
func TestRecoverBots(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	b := saveBot(t, a, store.Bot{})
	run, _ := a.Store.StartBotRun(ctx, b.ID)
	if err := a.RecoverBots(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.Store.BotRun(ctx, run.ID); got.Status != store.BotRunFailed || got.Error != "interrupted" {
		t.Fatalf("run = %+v", got)
	}
	if got, _ := a.Store.Bot(ctx, b.ID); got.LastError != "interrupted" {
		t.Fatalf("bot = %+v", got)
	}
	if n := notes(t, a); len(n) != 1 || n[0] != "Bot Budgeting failed: interrupted" {
		t.Fatalf("notes = %v", n)
	}
}

// A bot's session gets no summary or memory update after its turns, and the
// user's turns in it keep the tools denied without touching the finished run.
func TestBotSessionAfterTurn(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	a.BotDisallowedTools = []string{"mcp__assistant__create_task"}
	mem, _ := a.Store.CreateMemory(ctx, store.Memory{Name: "m", Description: "d"})
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", Memories: []int64{mem.ID}})
	sess, _ := a.Store.CreateSession(ctx, store.Session{TaskID: task.ID, Title: "bot", Trigger: "bot:1"})
	a.afterTurn(ctx, sess.ID)
	a.Wait()
	a.mu.Lock()
	busy := len(a.memorizing) + len(a.summarizing)
	a.mu.Unlock()
	if busy != 0 || len(r.requests()) != 0 {
		t.Fatalf("after turn ran: %d, %+v", busy, r.requests())
	}

	b := saveBot(t, a, store.Bot{})
	reporting(t, a, r, func() *FindingsReport { return &FindingsReport{} })
	run := runBot(t, a, b.ID)
	if _, err := a.SendMessage(ctx, *run.SessionID, "why?"); err != nil {
		t.Fatal(err)
	}
	a.Wait()
	reqs := r.requests()
	if last := reqs[len(reqs)-1]; last.Prompt != "why?" || !slices.Equal(last.DisallowedTools, append(slices.Clone(BotDeniedBuiltins), a.BotDisallowedTools...)) {
		t.Fatalf("follow-up = %+v", last)
	}
	if got, _ := a.Store.BotRun(ctx, run.ID); got.Status != store.BotRunOK || got.FinishedAt == nil || !got.FinishedAt.Equal(*run.FinishedAt) {
		t.Fatalf("run = %+v", got)
	}
}

func TestSaveBotAllowedTools(t *testing.T) {
	a, _ := newApp(t)
	ctx := context.Background()
	b, err := a.SaveBot(ctx, store.Bot{Name: "PRs", Prompt: "p", Cron: "0 8 * * *", ProjectID: 1,
		AllowedTools: []string{" Bash(gh pr view:*) ", "", "mcp__assistant__get_board", "Bash(gh pr view:*)"}})
	if err != nil || !slices.Equal(b.AllowedTools, []string{"Bash(gh pr view:*)", "mcp__assistant__get_board"}) {
		t.Fatalf("bot = %+v, %v", b, err)
	}
	for _, bad := range []string{"Bash,Write", "Bash(gh", "(gh pr view)", "a\nb"} {
		if _, err := a.SaveBot(ctx, store.Bot{Name: "PRs", Prompt: "p", Cron: "0 8 * * *", ProjectID: 1, AllowedTools: []string{bad}}); !errors.Is(err, ErrBadBot) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestBotTools(t *testing.T) {
	denied := []string{"Bash", "Write", "mcp__assistant__get_board", "mcp__assistant__create_task"}
	dis, allow, mode := BotTools(denied, nil, BotReportTool)
	if !slices.Equal(dis, denied) || allow != nil || mode != "" {
		t.Fatalf("default: %v %v %q", dis, allow, mode)
	}
	dis, allow, mode = BotTools(denied, []string{"Bash(gh pr view:*)", "mcp__assistant__get_board"}, BotReportTool)
	if !slices.Equal(dis, []string{"Write", "mcp__assistant__create_task"}) || mode != BotAllowMode ||
		!slices.Equal(allow, []string{"Bash(gh pr view:*)", "mcp__assistant__get_board", BotReportTool}) {
		t.Fatalf("allowed: %v %v %q", dis, allow, mode)
	}
}

// A bot's allowed tools reach its turns: their denials lifted, only they
// (and report_findings) allowed, in dontAsk.
func TestBotRunAllowedTools(t *testing.T) {
	a, r := newApp(t)
	a.BotDisallowedTools = []string{"mcp__assistant__get_board", "mcp__assistant__create_task"}
	b := saveBot(t, a, store.Bot{Name: "PRs", AllowedTools: []string{"Bash(gh pr view:*)", "mcp__assistant__get_board"}})
	reporting(t, a, r, func() *FindingsReport { return &FindingsReport{} })
	if run := runBot(t, a, b.ID); run.Status != store.BotRunOK {
		t.Fatalf("run = %+v", run)
	}
	req := r.requests()[0]
	if req.Mode != BotAllowMode || slices.Contains(req.DisallowedTools, "Bash") || slices.Contains(req.DisallowedTools, "mcp__assistant__get_board") ||
		!slices.Contains(req.DisallowedTools, "Write") || !slices.Contains(req.DisallowedTools, "mcp__assistant__create_task") ||
		!slices.Equal(req.AllowedTools, []string{"Bash(gh pr view:*)", "mcp__assistant__get_board", BotReportTool}) {
		t.Fatalf("req = %+v", req)
	}
}

// A bot that may close tasks marks the reported ones done with its reason on
// their threads; done, archived and unknown tasks are left alone.
func TestBotRunMarksTasksDone(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	open, _ := a.Store.CreateTask(ctx, store.Task{Title: "Merged one", ProjectID: 1, Fields: map[string]string{"pull_request": "https://github.com/o/r/pull/1"}})
	a.Store.SetTaskStatus(ctx, open.ID, store.TaskReview)
	done, _ := a.Store.CreateTask(ctx, store.Task{Title: "Done already", ProjectID: 1})
	a.Store.SetTaskStatus(ctx, done.ID, store.TaskDone)
	archived, _ := a.Store.CreateTask(ctx, store.Task{Title: "Archived", ProjectID: 1})
	a.Store.ArchiveTask(ctx, archived.ID)
	b := saveBot(t, a, store.Bot{Name: "PRs", CloseTasks: true})
	reporting(t, a, r, func() *FindingsReport {
		return &FindingsReport{DoneTasks: []DoneTask{{TaskID: open.ID, Reason: "PR merged"}, {TaskID: open.ID, Reason: "twice"},
			{TaskID: done.ID, Reason: "x"}, {TaskID: archived.ID, Reason: "x"}, {TaskID: 9999, Reason: "x"}}}
	})
	run := runBot(t, a, b.ID)
	if run.Status != store.BotRunOK || run.DoneCount != 1 {
		t.Fatalf("run = %+v", run)
	}
	if !strings.Contains(r.requests()[0].Prompt, "done_tasks") {
		t.Error("prompt does not offer done_tasks")
	}
	got, _ := a.Store.Task(ctx, open.ID)
	if got.Status != store.TaskDone {
		t.Fatalf("task = %+v", got)
	}
	msgs, _ := a.Store.TaskMessages(ctx, open.ID)
	if len(msgs) != 1 || msgs[0].Body != fmt.Sprintf(BotDoneNote, "PRs", "PR merged") || msgs[0].SessionID == nil || *msgs[0].SessionID != *run.SessionID {
		t.Fatalf("thread = %+v", msgs)
	}
	if got, _ := a.Store.Task(ctx, archived.ID); got.Status == store.TaskDone {
		t.Fatalf("archived task marked done: %+v", got)
	}
}

// A bot that may not close tasks can't report done_tasks; a done task needs
// an id and a reason.
func TestReportDoneTasksNeedsCloseTasks(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	task, _ := a.Store.CreateTask(ctx, store.Task{Title: "T", ProjectID: 1})
	var errs []error
	report := func(rep FindingsReport) {
		r.mu.Lock()
		r.fail = func(req agent.Request) error {
			if strings.Contains(req.Prompt, "## Bot run") {
				errs = append(errs, a.ReportFindings(context.Background(), botSession(t, req), rep))
			}
			return nil
		}
		r.mu.Unlock()
	}
	b := saveBot(t, a, store.Bot{Name: "Slack"})
	report(FindingsReport{DoneTasks: []DoneTask{{TaskID: task.ID, Reason: "r"}}})
	runBot(t, a, b.ID)
	c := saveBot(t, a, store.Bot{Name: "PRs", CloseTasks: true})
	report(FindingsReport{DoneTasks: []DoneTask{{TaskID: task.ID}}})
	runBot(t, a, c.ID)
	if len(errs) != 2 || !errors.Is(errs[0], ErrBadFindings) || !errors.Is(errs[1], ErrBadFindings) {
		t.Fatalf("errs = %v", errs)
	}
	if got, _ := a.Store.Task(ctx, task.ID); got.Status == store.TaskDone {
		t.Fatalf("task marked done: %+v", got)
	}
}
