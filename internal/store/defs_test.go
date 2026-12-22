package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type defsFixture struct {
	*testing.T
	s   *Store
	dir string
}

func newDefs(t *testing.T) defsFixture {
	s := open(t)
	dir := filepath.Join(t.TempDir(), "agents")
	s.SetAgentsDir(dir)
	return defsFixture{t, s, dir}
}

func (f defsFixture) write(rel, body string) {
	f.Helper()
	full := filepath.Join(f.dir, rel)
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		f.Fatal(err)
	}
}

func (f defsFixture) read(rel string) string {
	raw, _ := os.ReadFile(filepath.Join(f.dir, rel))
	return string(raw)
}

func (f defsFixture) remove(rel string) { os.Remove(filepath.Join(f.dir, rel)) }

func (f defsFixture) agent(handle string) Agent {
	f.Helper()
	a, err := f.s.AgentByHandle(context.Background(), handle)
	if err != nil {
		f.Fatalf("%s: %v", handle, err)
	}
	return a
}

// What the database defined is written out once, where no file is; the ids,
// memberships and rows stay.
func TestDefinitionsWrittenOutOnUpgrade(t *testing.T) {
	f := newDefs(t)
	ctx := context.Background()
	exec(t, f.s,
		`INSERT INTO skills (id, name, body, model, created_at, updated_at) VALUES (4, 'Review: correctness', 'check', 'fable', 0, 0)`,
		`INSERT INTO agents (id, handle, name, role, instructions, skills, max_rounds, created_at, updated_at) VALUES
			(7, '@qa', 'QA', 'tests', 'test it', '[4]', 2, 0, 0), (8, '@dev', 'Dev', '', 'from the database', '[]', 0, 0, 0), (9, '@gone', 'Gone', '', 'x', '[]', 0, 0, 0)`,
		`INSERT INTO agent_revisions (agent_id, snapshot, created_at) VALUES (7, '{}', 0)`,
		`INSERT INTO teams (id, handle, name, playbook, created_at, updated_at) VALUES (3, '@crew', 'Crew', 'play', 0, 0)`,
		`INSERT INTO team_members (team_id, agent_id, position) VALUES (3, 8, 0), (3, 7, 1)`,
		`INSERT INTO agent_files (path, file_hash, db_hash) VALUES ('gone.md', 'a', 'b')`) // its file was deleted
	ch := mustChannel(t, f.s, "feature")
	exec(t, f.s, `INSERT INTO channel_members (channel_id, agent_id, team_id, joined_at) SELECT id, 7, 3, 0 FROM tasks WHERE kind = 'channel'`)
	f.write("dev.md", "---\nname: Dev\n---\nfrom the file\n")

	qa, err := f.s.Agent(ctx, 7)
	if err != nil || qa.Handle != "@qa" || qa.Instructions != "test it" || qa.Role != "tests" || qa.MaxRounds != 2 || !slices.Equal(qa.Skills, []int64{4}) || qa.Channels != 1 {
		t.Fatalf("qa = %+v, %v", qa, err)
	}
	if want := "---\nname: QA\nrole: tests\nmodel:\nskills: [\"Review: correctness\"]\ncan_start_work: false\npaused: false\nmax_rounds: 2\ndaily_turns: 0\n---\n\ntest it\n"; f.read("qa.md") != want {
		t.Fatalf("qa.md:\n%s", f.read("qa.md"))
	}
	if a := f.agent("@dev"); a.ID != 8 || a.Instructions != "from the file" {
		t.Fatalf("dev = %+v", a)
	}
	if sk, err := f.s.Skill(ctx, 4); err != nil || sk.Body != "check" || sk.Model != "fable" || f.read("skills/review-correctness.md") == "" {
		t.Fatalf("skill = %+v, %v", sk, err)
	}
	if tm, err := f.s.Team(ctx, 3); err != nil || tm.Playbook != "play" || !slices.Equal(tm.Agents, []int64{8, 7}) {
		t.Fatalf("team = %+v, %v", tm, err)
	}
	if ms, err := f.s.ChannelMembers(ctx, ch.ID); err != nil || len(ms) != 1 || ms[0].Role != "tests" || ms[0].TeamHandle != "@crew" {
		t.Fatalf("members = %+v, %v", ms, err)
	}
	if f.read("lead.md") == "" || f.read("gone.md") != "" {
		t.Fatal("lead.md missing, or a deleted file written again")
	}
	var n int
	f.s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM agent_revisions) + (SELECT COUNT(*) FROM agents)`).Scan(&n)
	if n != 5 {
		t.Fatalf("%d rows left, want 5", n)
	}
	// Deleted by hand after: not written again, after a restart either.
	f.remove("qa.md")
	f.s.SetAgentsDir(f.dir)
	if _, err := f.s.Agent(ctx, 7); !errors.Is(err, ErrNotFound) || f.read("qa.md") != "" {
		t.Fatalf("qa back: %v", err)
	}
}

// Files edited by hand or pulled are seen at the next read; the database
// gets no content.
func TestDefinitionsFollowTheFiles(t *testing.T) {
	f := newDefs(t)
	ctx := context.Background()
	f.write("skills/front-testing.md", "---\nname: Front testing\nmodel: sonnet\nartifact: true\n---\nTest it.\n")
	f.write("tester.md", "---\nskills: [\"Front testing\", \"Elsewhere\"]\n---\nsecret words\n")
	f.write("teams/crew.md", "---\nagents: [\"@tester\", \"@far\"]\n---\nplay\n")
	a := f.agent("@tester")
	if a.Name != "tester" || len(a.Skills) != 1 {
		t.Fatalf("tester = %+v", a)
	}
	sk, err := f.s.Skill(ctx, a.Skills[0])
	if err != nil || sk.Body != "Test it." || !sk.Artifact || sk.Model != "sonnet" {
		t.Fatalf("skill = %+v, %v", sk, err)
	}
	var n int
	f.s.db.QueryRow(`SELECT COUNT(*) FROM agents WHERE instructions LIKE '%secret%'`).Scan(&n)
	if n != 0 {
		t.Fatal("the database has the instructions")
	}
	ch := mustChannel(t, f.s, "feature")
	if _, err := f.s.Invite(ctx, ch.ID, "@crew"); err != nil {
		t.Fatal(err)
	}

	f.write("tester.md", "---\nrole: tests\nskills: [\"Front testing\", \"Elsewhere\"]\n---\nnew words\n")
	b := f.agent("@tester")
	if b.ID != a.ID || b.Role != "tests" || b.Instructions != "new words" || b.Revision == a.Revision {
		t.Fatalf("edited = %+v", b)
	}
	// Saving keeps the names only another computer knows.
	b.Role = "tests UI"
	if _, err := f.s.UpdateAgent(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got := f.read("tester.md"); !strings.Contains(got, `skills: ["Front testing","Elsewhere"]`) || !strings.Contains(got, "role: tests UI") {
		t.Fatalf("tester.md:\n%s", got)
	}
	tm, _ := f.s.TeamByHandle(ctx, "@crew")
	tm.Playbook = "new"
	if _, err := f.s.SaveTeam(ctx, tm); err != nil || !strings.Contains(f.read("teams/crew.md"), `["@tester","@far"]`) {
		t.Fatalf("crew.md:\n%s%v", f.read("teams/crew.md"), err)
	}

	// Broken: as it was. Gone: unseen, and back with its memberships.
	good := f.read("tester.md")
	f.write("tester.md", "---\nrolle: x\n---\n")
	if x := f.agent("@tester"); x.Role != "tests UI" {
		t.Fatalf("broken file: %+v", x)
	}
	f.remove("tester.md")
	if ms, _ := f.s.ChannelMembers(ctx, ch.ID); len(ms) != 0 {
		t.Fatalf("members = %+v", ms)
	}
	f.write("tester.md", good)
	if ms, _ := f.s.ChannelMembers(ctx, ch.ID); len(ms) != 1 || ms[0].AgentID != a.ID {
		t.Fatalf("members back = %+v", ms)
	}

	// Files that fit no name are skipped; @lead is always there.
	f.write("Bad_Name.md", "---\n---\n")
	f.write("skills/odd.md", "---\nname: Something else\n---\n")
	f.remove("lead.md")
	all, err := f.s.Agents(ctx)
	if err != nil || len(all) != 2 || all[0].ID != LeadAgentID || all[0].Instructions == "" {
		t.Fatalf("agents = %+v, %v", all, err)
	}
	if xs, _ := f.s.Skills(ctx); len(xs) != 2 { // and Research summary
		t.Fatalf("skills = %+v", xs)
	}
}

// Renames and deletions in the app move and remove the files, and the files
// that name them follow.
func TestDefinitionsRenamedAndDeleted(t *testing.T) {
	f := newDefs(t)
	ctx := context.Background()
	sk, err := f.s.SaveSkill(ctx, Skill{Name: "Front testing", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.s.CreateAgent(ctx, Agent{Handle: "@qa", Skills: []int64{sk.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SaveTeam(ctx, Team{Handle: "@crew", Agents: []int64{a.ID}}); err != nil {
		t.Fatal(err)
	}
	ch := mustChannel(t, f.s, "feature")
	f.s.Invite(ctx, ch.ID, "@qa")

	sk.Name = "UI testing"
	if x, err := f.s.SaveSkill(ctx, sk); err != nil || x.ID != sk.ID || x.Name != "UI testing" {
		t.Fatalf("renamed skill %+v, %v", x, err)
	}
	if f.read("skills/front-testing.md") != "" || f.read("skills/ui-testing.md") == "" || !strings.Contains(f.read("qa.md"), `["UI testing"]`) {
		t.Fatal("the skill's rename is not in the files")
	}
	sk.Name = "UI: testing" // the same file
	if x, err := f.s.SaveSkill(ctx, sk); err != nil || x.ID != sk.ID || !strings.Contains(f.read("skills/ui-testing.md"), "UI: testing") {
		t.Fatalf("renamed in place %+v, %v", x, err)
	}
	if _, err := f.s.SaveSkill(ctx, Skill{Name: "!!!", Body: "x"}); !isAgentErr(err) {
		t.Fatalf("a name with no slug: %v", err)
	}

	a = f.agent("@qa")
	a.Handle = "@tester"
	if x, err := f.s.UpdateAgent(ctx, a); err != nil || x.ID != a.ID || x.Channels != 1 || len(x.Skills) != 1 {
		t.Fatalf("renamed agent %+v, %v", x, err)
	}
	if f.read("qa.md") != "" || f.read("tester.md") == "" || !strings.Contains(f.read("teams/crew.md"), `["@tester"]`) {
		t.Fatal("the agent's rename is not in the files")
	}
	tm, _ := f.s.TeamByHandle(ctx, "@crew")
	tm.Handle = "@squad"
	if x, err := f.s.SaveTeam(ctx, tm); err != nil || x.ID != tm.ID || f.read("teams/crew.md") != "" || f.read("teams/squad.md") == "" {
		t.Fatalf("renamed team %+v, %v", x, err)
	}

	if err := f.s.DeleteSkill(ctx, sk.ID); err != nil || f.read("skills/ui-testing.md") != "" || !strings.Contains(f.read("tester.md"), "skills: []") {
		t.Fatalf("deleted skill: %v", err)
	}
	if err := f.s.DeleteAgent(ctx, a.ID); err != nil || f.read("tester.md") != "" || !strings.Contains(f.read("teams/squad.md"), "agents: []") {
		t.Fatalf("deleted agent: %v", err)
	}
	if err := f.s.DeleteTeam(ctx, tm.ID); err != nil || f.read("teams/squad.md") != "" {
		t.Fatalf("deleted team: %v", err)
	}
}

func TestFileHandle(t *testing.T) {
	for base, want := range map[string]string{"qa": "@qa", "lead": "@lead", "review-platform": "@review-platform"} {
		if h, ok := fileHandle(base); !ok || h != want {
			t.Errorf("%s: %q %v", base, h, ok)
		}
	}
	for _, base := range []string{"QA", "a_b", "jean", "a--b"} {
		if h, ok := fileHandle(base); ok {
			t.Errorf("%s: %q, want no handle", base, h)
		}
	}
}
