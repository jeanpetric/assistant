package agentfiles

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/store"
)

type fixture struct {
	t   *testing.T
	ctx context.Context
	st  *store.Store
	dir string
	sy  *Syncer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := filepath.Join(t.TempDir(), "agents")
	sy := New(st, dir)
	sy.Git = false
	sy.Logf = func(string, ...any) {}
	return &fixture{t: t, ctx: context.Background(), st: st, dir: dir, sy: sy}
}

func (f *fixture) sync() Result {
	f.t.Helper()
	res, err := f.sy.Sync(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *fixture) read(rel string) string {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(raw)
}

func (f *fixture) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(f.dir, rel))
	return err == nil
}

func (f *fixture) write(rel, body string) {
	f.t.Helper()
	full := filepath.Join(f.dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) agent(handle string) (store.Agent, bool) {
	f.t.Helper()
	a, err := f.st.AgentByHandle(f.ctx, handle)
	if err == store.ErrNotFound {
		return a, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return a, true
}

func (f *fixture) skill(name string) store.Skill {
	f.t.Helper()
	x, err := f.st.SaveSkill(f.ctx, store.Skill{Name: name, Body: "do " + name})
	if err != nil {
		f.t.Fatal(err)
	}
	return x
}

func (f *fixture) create(a store.Agent) store.Agent {
	f.t.Helper()
	a, err := f.st.CreateAgent(f.ctx, a, store.AgentByUser, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

// The first pass writes out the agents and teams the database has; the next
// one has nothing to do.
func TestFirstPassWritesOutTheAgents(t *testing.T) {
	f := newFixture(t)
	rev := f.skill("Code review")
	qa := f.create(store.Agent{Handle: "@qa", Name: "QA", Role: "Tests", Instructions: "Test it all.", Model: "opus", Skills: []int64{rev.ID}, MaxRounds: 2})
	if _, err := f.st.SaveTeam(f.ctx, store.Team{Handle: "@crew", Name: "Crew", Playbook: "QA last.", Agents: []int64{qa.ID}}); err != nil {
		t.Fatal(err)
	}
	res := f.sync()
	if !slices.Equal(res.Changes, []string{"wrote skills/code-review.md", "wrote skills/research-summary.md", "wrote lead.md", "wrote qa.md", "wrote teams/crew.md"}) {
		t.Fatalf("changes %v", res.Changes)
	}
	want := "---\nname: QA\nrole: Tests\nmodel: opus\nskills: [\"Code review\"]\ncan_start_work: false\npaused: false\nmax_rounds: 2\ndaily_turns: 0\n---\n\nTest it all.\n"
	if got := f.read("qa.md"); got != want {
		t.Fatalf("qa.md:\n%s", got)
	}
	if got := f.read("teams/crew.md"); !strings.Contains(got, `agents: ["@qa"]`) || !strings.Contains(got, "QA last.") {
		t.Fatalf("crew.md:\n%s", got)
	}
	if !strings.Contains(f.read("lead.md"), "## Soft limits") {
		t.Fatal("lead.md lacks @lead's instructions")
	}
	if res := f.sync(); len(res.Changes) != 0 || len(res.Skipped) != 0 {
		t.Fatalf("second pass: %+v", res)
	}
}

// A file edited, added or deleted changes its agent; @lead stays.
func TestFilesChangeTheAgents(t *testing.T) {
	f := newFixture(t)
	f.skill("fix")
	qa := f.create(store.Agent{Handle: "@qa", Role: "Tests"})
	f.sync()

	f.write("qa.md", "---\nname: Quality\nrole: Tests more\nskills: [fix]\ndaily_turns: 5\n---\nNew instructions.\n")
	if res := f.sync(); !slices.Equal(res.Changes, []string{"read qa.md"}) {
		t.Fatalf("changes %v", res.Changes)
	}
	a, _ := f.agent("@qa")
	if a.ID != qa.ID || a.Name != "Quality" || a.Role != "Tests more" || a.DailyTurns != 5 || len(a.Skills) != 1 || a.Instructions != "New instructions." {
		t.Fatalf("agent %+v", a)
	}
	revs, err := f.st.AgentRevisions(f.ctx, a.ID)
	if err != nil || revs[0].Source != store.AgentByFile {
		t.Fatalf("revisions %+v, %v", revs, err)
	}
	// The file as written by hand stays: it is what was read.
	if got := f.read("qa.md"); !strings.HasPrefix(got, "---\nname: Quality\nrole: Tests more\nskills: [fix]") {
		t.Fatalf("qa.md rewritten:\n%s", got)
	}

	f.write("dev.md", "---\nname: Dev\ncan_start_work: true\n---\nBuild.\n")
	f.sync()
	if d, ok := f.agent("@dev"); !ok || !d.CanStartWork || d.Instructions != "Build." {
		t.Fatalf("dev %+v %v", d, ok)
	}

	os.Remove(filepath.Join(f.dir, "dev.md"))
	os.Remove(filepath.Join(f.dir, "lead.md"))
	res := f.sync()
	if _, ok := f.agent("@dev"); ok {
		t.Fatal("@dev is left after its file was deleted")
	}
	if _, ok := f.agent("@lead"); !ok || !f.exists("lead.md") {
		t.Fatalf("@lead or lead.md gone: %v", res.Changes)
	}
	if st, _ := f.st.AgentFileStates(f.ctx); len(st) != 4 { // lead, qa and two skills
		t.Fatalf("states %v", st)
	}
}

// Changes in the app are written out: an edit, a new agent, a rename, a
// delete; a team follows its agents' handles.
func TestAppChangesAreWrittenOut(t *testing.T) {
	f := newFixture(t)
	qa := f.create(store.Agent{Handle: "@qa"})
	tm, err := f.st.SaveTeam(f.ctx, store.Team{Handle: "@crew", Agents: []int64{qa.ID}})
	if err != nil {
		t.Fatal(err)
	}
	f.sync()

	qa.Role = "Tests"
	if _, err := f.st.UpdateAgent(f.ctx, qa, store.AgentByUser, nil); err != nil {
		t.Fatal(err)
	}
	f.sync()
	if !strings.Contains(f.read("qa.md"), "role: Tests\n") {
		t.Fatalf("qa.md:\n%s", f.read("qa.md"))
	}

	qa.Handle = "@tester"
	if _, err := f.st.UpdateAgent(f.ctx, qa, store.AgentByUser, nil); err != nil {
		t.Fatal(err)
	}
	res := f.sync()
	if f.exists("qa.md") || !f.exists("tester.md") || !strings.Contains(f.read("teams/crew.md"), `"@tester"`) {
		t.Fatalf("after the rename: %v", res.Changes)
	}

	if err := f.st.DeleteTeam(f.ctx, tm.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DeleteAgent(f.ctx, qa.ID); err != nil {
		t.Fatal(err)
	}
	f.sync()
	if f.exists("tester.md") || f.exists("teams/crew.md") {
		t.Fatal("files of deleted agents or teams are left")
	}
}

// A second computer: the repository's files win over its own agents of the
// same handles; its agents with no file are written out.
func TestFilesWinOnANewComputer(t *testing.T) {
	f := newFixture(t)
	f.create(store.Agent{Handle: "@qa", Role: "old here"})
	f.create(store.Agent{Handle: "@mine", Role: "only here"})
	f.write("qa.md", "---\nrole: shared\n---\n")
	f.write("teams/crew.md", "---\nagents: [\"@qa\"]\n---\nPlaybook.\n")
	f.sync()
	if a, _ := f.agent("@qa"); a.Role != "shared" {
		t.Fatalf("qa %+v", a)
	}
	if tm, err := f.st.TeamByHandle(f.ctx, "@crew"); err != nil || len(tm.Agents) != 1 || tm.Playbook != "Playbook." {
		t.Fatalf("team %+v %v", tm, err)
	}
	if !strings.Contains(f.read("mine.md"), "only here") || f.read("qa.md") != "---\nrole: shared\n---\n" {
		t.Fatal("files not as expected")
	}
}

// Changed on both sides since the last pass: the file wins.
func TestBothChangedFileWins(t *testing.T) {
	f := newFixture(t)
	qa := f.create(store.Agent{Handle: "@qa"})
	f.sync()
	qa.Role = "from the app"
	f.st.UpdateAgent(f.ctx, qa, store.AgentByUser, nil)
	f.write("qa.md", "---\nrole: from the file\n---\n")
	f.sync()
	if a, _ := f.agent("@qa"); a.Role != "from the file" {
		t.Fatalf("role %q", a.Role)
	}
	if res := f.sync(); len(res.Changes) != 0 {
		t.Fatalf("not settled: %v", res.Changes)
	}
}

// A file that can't be read in is left alone and so is its agent, until
// it is fixed; files named like no handle are skipped, READMEs quietly.
func TestBadFilesAreSkipped(t *testing.T) {
	f := newFixture(t)
	f.create(store.Agent{Handle: "@qa", Role: "kept"})
	f.sync()
	broken := "---\nrole: typo\nmodle: opus\n---\n"
	f.write("qa.md", broken)
	f.write("Bad_Name.md", "---\n---\n")
	f.write("README.md", "# Agents\n")
	f.write("teams/crew.md", "---\nagents: [\"@nobody\"]\n---\n")
	res := f.sync()
	if len(res.Skipped) != 3 {
		t.Fatalf("skipped %v", res.Skipped)
	}
	if a, _ := f.agent("@qa"); a.Role != "kept" || f.read("qa.md") != broken {
		t.Fatalf("agent %+v changed or file overwritten", a)
	}
	if _, err := f.st.TeamByHandle(f.ctx, "@crew"); err != store.ErrNotFound {
		t.Fatalf("team made: %v", err)
	}
	f.write("qa.md", "---\nrole: fixed\n---\n")
	f.sync()
	if a, _ := f.agent("@qa"); a.Role != "fixed" {
		t.Fatalf("role %q", a.Role)
	}
}

// Skills this computer doesn't have stay in the file when the app writes it.
func TestUnknownSkillsStayInTheFile(t *testing.T) {
	f := newFixture(t)
	f.skill("review")
	f.write("qa.md", "---\nskills: [review, elsewhere]\n---\n")
	f.sync()
	a, _ := f.agent("@qa")
	if len(a.Skills) != 1 {
		t.Fatalf("skills %v", a.Skills)
	}
	a.Role = "edited"
	f.st.UpdateAgent(f.ctx, a, store.AgentByUser, nil)
	f.sync()
	if got := f.read("qa.md"); !strings.Contains(got, `skills: ["review","elsewhere"]`) || !strings.Contains(got, "role: edited") {
		t.Fatalf("qa.md:\n%s", got)
	}
	if res := f.sync(); len(res.Changes) != 0 {
		t.Fatalf("not settled: %v", res.Changes)
	}
}

// A directory emptied (a branch without the files checked out) deletes
// nothing.
func TestEmptiedDirDeletesNothing(t *testing.T) {
	f := newFixture(t)
	f.create(store.Agent{Handle: "@qa"})
	f.sync()
	os.RemoveAll(f.dir)
	if _, err := f.sy.Sync(f.ctx); err == nil {
		t.Fatal("no error for an emptied directory")
	}
	if _, ok := f.agent("@qa"); !ok {
		t.Fatal("@qa deleted")
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// In a git repository a pass that changed something commits the agents'
// files, and only them, and pushes.
func TestGitCommitsAndPushes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	f := newFixture(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	repo := filepath.Join(t.TempDir(), "repo")
	git(t, ".", "init", "-q", "--bare", "-b", "main", remote)
	git(t, ".", "clone", "-q", remote, repo)
	git(t, repo, "config", "user.email", "test@example.com")
	git(t, repo, "config", "user.name", "Test")
	git(t, repo, "checkout", "-q", "-b", "main")
	os.WriteFile(filepath.Join(repo, "code.go"), []byte("package x\n"), 0o644)
	git(t, repo, "add", "code.go")
	git(t, repo, "commit", "-q", "-m", "code")
	git(t, repo, "push", "-q", "-u", "origin", "main")
	// Someone's work in progress, staged: not the syncer's to commit.
	os.WriteFile(filepath.Join(repo, "wip.go"), []byte("package x\n"), 0o644)
	git(t, repo, "add", "wip.go")

	f.dir = filepath.Join(repo, "agents")
	f.sy.Dir, f.sy.Git = f.dir, true
	f.create(store.Agent{Handle: "@qa"})
	f.sync()
	if msg := git(t, remote, "log", "-1", "--format=%s", "main"); msg != "agents: wrote skills/research-summary.md, wrote lead.md, wrote qa.md" {
		t.Fatalf("pushed commit %q", msg)
	}
	if files := git(t, repo, "show", "--name-only", "--format=", "HEAD"); files != "agents/lead.md\nagents/qa.md\nagents/skills/research-summary.md" {
		t.Fatalf("committed %q", files)
	}
	if st := git(t, repo, "status", "--porcelain"); st != "A  wip.go" {
		t.Fatalf("status %q", st)
	}
	a, _ := f.agent("@qa")
	a.Role = "Tests"
	f.st.UpdateAgent(f.ctx, a, store.AgentByUser, nil)
	f.sync()
	if msg := git(t, remote, "log", "-1", "--format=%s", "main"); msg != "agents: wrote qa.md" {
		t.Fatalf("pushed commit %q", msg)
	}
}

// Kick runs a pass soon.
func TestRunPassesOnKick(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	f.st.SetAgentsHook(f.sy.Kick)
	go f.sy.Run(ctx, time.Hour)
	f.create(store.Agent{Handle: "@qa"})
	for i := 0; i < 100 && !f.exists("qa.md"); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if !f.exists("qa.md") {
		t.Fatal("no pass after the kick")
	}
}

// Skills are files too, skills/<slug>.md: written out, read in (an agent
// naming a new skill gets it), renamed and deleted both ways.
func TestSkillFiles(t *testing.T) {
	f := newFixture(t)
	rev := f.skill("Review: correctness")
	f.sync()
	want := "---\nname: \"Review: correctness\"\ndescription:\nmodel:\nartifact: false\n---\n\ndo Review: correctness\n"
	if got := f.read("skills/review-correctness.md"); got != want {
		t.Fatalf("skill file:\n%s", got)
	}

	// A new skill and an agent using it arrive together (a git pull).
	f.write("skills/front-testing.md", "---\nname: Front testing\nmodel: sonnet\nartifact: true\n---\nTest {{.Task.Title}}.\n")
	f.write("tester.md", "---\nskills: [\"Front testing\"]\n---\n")
	f.sync()
	a, ok := f.agent("@tester")
	if !ok || len(a.Skills) != 1 {
		t.Fatalf("tester %+v", a)
	}
	sk, err := f.st.Skill(f.ctx, a.Skills[0])
	if err != nil || sk.Name != "Front testing" || sk.Model != "sonnet" || !sk.Artifact || sk.Body != "Test {{.Task.Title}}." {
		t.Fatalf("skill %+v %v", sk, err)
	}

	// Edited by hand, in place (same file, same id).
	f.write("skills/review-correctness.md", "---\nname: \"Review: Correctness\"\n---\nNew body.\n")
	f.sync()
	if x, _ := f.st.Skill(f.ctx, rev.ID); x.Name != "Review: Correctness" || x.Body != "New body." {
		t.Fatalf("edited %+v", x)
	}

	// Renamed in the app: the file moves, agents follow.
	sk.Name = "UI testing"
	if _, err := f.st.SaveSkill(f.ctx, sk); err != nil {
		t.Fatal(err)
	}
	f.sync()
	if f.exists("skills/front-testing.md") || !f.exists("skills/ui-testing.md") || !strings.Contains(f.read("tester.md"), `"UI testing"`) {
		t.Fatal("rename not written out")
	}

	// A name that doesn't fit its file is skipped.
	f.write("skills/odd.md", "---\nname: Something else\n---\n")
	if res := f.sync(); len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Error(), "skills/something-else.md") {
		t.Fatalf("skipped %v", res.Skipped)
	}
	os.Remove(filepath.Join(f.dir, "skills/odd.md"))

	// Deleted both ways.
	os.Remove(filepath.Join(f.dir, "skills/ui-testing.md"))
	f.sync()
	if _, err := f.st.Skill(f.ctx, sk.ID); err != store.ErrNotFound {
		t.Fatalf("skill left: %v", err)
	}
	if err := f.st.DeleteSkill(f.ctx, rev.ID); err != nil {
		t.Fatal(err)
	}
	f.sync()
	if f.exists("skills/review-correctness.md") {
		t.Fatal("file of a deleted skill left")
	}
	if res := f.sync(); len(res.Changes) != 0 {
		t.Fatalf("not settled: %v", res.Changes)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Review: correctness": "review-correctness", "PR ready to merge": "pr-ready-to-merge",
		"  Spec--guard!! ": "spec-guard", "Čok": "ok", "!!!": ""} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}
