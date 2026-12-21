package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func isAgentErr(err error) bool { return errors.As(err, new(AgentError)) }

func mustAgent(t *testing.T, s *Store, handle string) Agent {
	t.Helper()
	a, err := s.CreateAgent(context.Background(), Agent{Handle: handle, Role: "does " + handle, Instructions: "be " + handle}, AgentByUser, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func handles(ms []ChannelMember) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.Handle)
	}
	return out
}

// Upgrading keeps channels, tasks and messages and adds @lead.
func TestAgentsMigrationKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	n := migrationWith(t, "CREATE TABLE agents")
	for _, m := range migrations[:n] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		fmt.Sprintf(`PRAGMA user_version = %d`, n),
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, created_at, updated_at) VALUES (5, 'feature', 'channel', 1, 0, 1, 0, 0)`,
		`INSERT INTO tasks (id, title, kind, lane_id, position, project_id, parent_id, created_at, updated_at) VALUES (6, 'Do it', 'coding', 1, 1, 1, 5, 0, 0)`,
		`INSERT INTO skills (id, name, body, created_at, updated_at) VALUES (4, 'Spec guard', 'guard', 0, 0)`,
		`INSERT INTO task_messages (id, task_id, session_id, author, body, question, created_at, thread_task_id) VALUES (10, 5, NULL, '', '#6 Do it', 0, 0, 6)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if x, err := s.Task(ctx, 6); err != nil || x.ParentID == nil || *x.ParentID != 5 {
		t.Fatalf("thread = %+v, %v", x, err)
	}
	if msgs, err := s.TaskMessages(ctx, 5); err != nil || len(msgs) != 1 || *msgs[0].ThreadTaskID != 6 {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	lead, err := s.Agent(ctx, LeadAgentID)
	if err != nil || lead.Handle != LeadHandle || !lead.CanStartWork || !strings.Contains(lead.Instructions, "out of scope") {
		t.Fatalf("lead = %+v, %v", lead, err)
	}
	if ms, err := s.ChannelMembers(ctx, 5); err != nil || len(ms) != 0 {
		t.Fatalf("members = %+v, %v", ms, err)
	}
	// New agents take ids past @lead's.
	a := mustAgent(t, s, "qa")
	if a.ID == LeadAgentID {
		t.Fatal("new agent took @lead's id")
	}
}

func TestHandles(t *testing.T) {
	for in, want := range map[string]string{"Reviewer": "@reviewer", " @QA ": "@qa", "review platform": "@review-platform", "@a_b": "@a-b"} {
		if got, err := NormalizeHandle(in); err != nil || got != want {
			t.Errorf("NormalizeHandle(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "@", "@a--b", "@čok", "@jean", "@channel", "@" + strings.Repeat("a", MaxHandle)} {
		if got, err := NormalizeHandle(in); !isAgentErr(err) {
			t.Errorf("NormalizeHandle(%q) = %q, %v; want an AgentError", in, got, err)
		}
	}
}

func TestAgentsAndRevisions(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	sk, err := s.SaveSkill(ctx, Skill{Name: "Review", Body: "review it"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateAgent(ctx, Agent{Handle: "Reviewer", Role: "reviews PRs", Instructions: "step in on a PR", Skills: []int64{sk.ID}}, AgentByUser, nil)
	if err != nil || a.Handle != "@reviewer" || a.Name != "reviewer" || a.CanStartWork || !slices.Equal(a.Skills, []int64{sk.ID}) || a.Revision == 0 {
		t.Fatalf("created %+v, %v", a, err)
	}
	if _, err := s.CreateAgent(ctx, Agent{Handle: "@reviewer"}, AgentByUser, nil); !errors.Is(err, ErrHandleTaken) {
		t.Fatalf("duplicate handle: %v", err)
	}
	if _, err := s.CreateAgent(ctx, Agent{Handle: "@lead"}, AgentByUser, nil); !errors.Is(err, ErrHandleTaken) {
		t.Fatalf("@lead's handle: %v", err)
	}
	if _, err := s.CreateAgent(ctx, Agent{Handle: "@x", Skills: []int64{999}}, AgentByUser, nil); !isAgentErr(err) {
		t.Fatalf("unknown skill: %v", err)
	}
	first := a.Revision
	a.Instructions = "don't comment on style"
	a2, err := s.UpdateAgent(ctx, a, AgentByUser, nil)
	if err != nil || a2.Instructions != "don't comment on style" || a2.Revision == first {
		t.Fatalf("updated %+v, %v", a2, err)
	}
	// Saving the same is no revision.
	if a3, err := s.UpdateAgent(ctx, a2, AgentByUser, nil); err != nil || a3.Revision != a2.Revision {
		t.Fatalf("same again %+v, %v", a3, err)
	}
	revs, err := s.AgentRevisions(ctx, a.ID)
	if err != nil || len(revs) != 2 || revs[1].Agent.Instructions != "step in on a PR" {
		t.Fatalf("revisions %+v, %v", revs, err)
	}
	back, err := s.RestoreAgentRevision(ctx, a.ID, revs[1].ID)
	if err != nil || back.Instructions != "step in on a PR" {
		t.Fatalf("restored %+v, %v", back, err)
	}
	if revs, _ := s.AgentRevisions(ctx, a.ID); len(revs) != 3 || revs[0].Source != AgentByRestore {
		t.Fatalf("after restore %+v", revs)
	}
	// @lead keeps its handle and stays.
	lead, _ := s.Agent(ctx, LeadAgentID)
	lead.Handle = "@boss"
	if _, err := s.UpdateAgent(ctx, lead, AgentByUser, nil); !isAgentErr(err) {
		t.Fatalf("renaming @lead: %v", err)
	}
	lead.Handle, lead.Instructions = LeadHandle, "be strict"
	if got, err := s.UpdateAgent(ctx, lead, AgentByUser, nil); err != nil || got.Instructions != "be strict" {
		t.Fatalf("@lead's instructions: %+v, %v", got, err)
	}
	if err := s.DeleteAgent(ctx, LeadAgentID); !isAgentErr(err) {
		t.Fatalf("deleting @lead: %v", err)
	}
	if err := s.DeleteAgent(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Agent(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted agent: %v", err)
	}
	all, _ := s.Agents(ctx)
	if len(all) != 1 || all[0].ID != LeadAgentID {
		t.Fatalf("agents = %+v", all)
	}
}

func TestTeamsAndMembers(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	dev, rc, rp := mustAgent(t, s, "dev"), mustAgent(t, s, "review-correctness"), mustAgent(t, s, "review-platform")
	team, err := s.SaveTeam(ctx, Team{Handle: "coding", Playbook: "dev builds, reviewers review", Agents: []int64{dev.ID, rc.ID, rp.ID}})
	if err != nil || team.Handle != "@coding" || !slices.Equal(team.Agents, []int64{dev.ID, rc.ID, rp.ID}) {
		t.Fatalf("team %+v, %v", team, err)
	}
	if _, err := s.SaveTeam(ctx, Team{Handle: "@dev"}); !errors.Is(err, ErrHandleTaken) {
		t.Fatalf("team with an agent's handle: %v", err)
	}
	if _, err := s.CreateAgent(ctx, Agent{Handle: "@coding"}, AgentByUser, nil); !errors.Is(err, ErrHandleTaken) {
		t.Fatalf("agent with a team's handle: %v", err)
	}
	if _, err := s.SaveTeam(ctx, Team{Handle: "x", Agents: []int64{LeadAgentID}}); !isAgentErr(err) {
		t.Fatalf("@lead in a team: %v", err)
	}

	ch := mustChannel(t, s, "feature")
	th := mustTask(t, s, Task{Title: "Do it", ParentID: &ch.ID})
	plain := mustTask(t, s, Task{Title: "Inbox task"})
	if _, err := s.Invite(ctx, plain.ID, "@dev"); !isAgentErr(err) {
		t.Fatalf("invite to a task in #inbox: %v", err)
	}
	if _, err := s.Invite(ctx, ch.ID, "@lead"); !isAgentErr(err) {
		t.Fatalf("invite @lead: %v", err)
	}
	if _, err := s.Invite(ctx, ch.ID, "@nobody"); !isAgentErr(err) {
		t.Fatalf("invite nobody: %v", err)
	}
	// The team adds each agent on its own.
	inv, err := s.Invite(ctx, ch.ID, "@coding")
	if err != nil || inv.Team == nil || len(inv.Agents) != 3 {
		t.Fatalf("invite team: %+v, %v", inv, err)
	}
	ms, _ := s.ChannelMembers(ctx, ch.ID)
	if got := handles(ms); !slices.Equal(got, []string{"@dev", "@review-correctness", "@review-platform"}) || ms[0].TeamHandle != "@coding" {
		t.Fatalf("members = %v %+v", got, ms)
	}
	// One leaves alone; the rest stay.
	gone, err := s.Kick(ctx, ch.ID, "review-platform")
	if err != nil || len(gone) != 1 || gone[0].AgentID != rp.ID {
		t.Fatalf("kick one: %+v, %v", gone, err)
	}
	ms, _ = s.ChannelMembers(ctx, ch.ID)
	if got := handles(ms); !slices.Equal(got, []string{"@dev", "@review-correctness"}) {
		t.Fatalf("after kick = %v", got)
	}
	// Inviting the team again brings back only the missing one.
	inv, err = s.Invite(ctx, ch.ID, "@coding")
	if err != nil || len(inv.Agents) != 1 || inv.Agents[0].ID != rp.ID {
		t.Fatalf("invite again: %+v, %v", inv, err)
	}
	// An agent invited on its own first keeps that.
	qa := mustAgent(t, s, "qa")
	if inv, err := s.Invite(ctx, ch.ID, "qa"); err != nil || len(inv.Agents) != 1 || inv.Agents[0].ID != qa.ID {
		t.Fatalf("invite qa: %+v, %v", inv, err)
	}
	if inv, err := s.Invite(ctx, ch.ID, "qa"); err != nil || len(inv.Agents) != 0 {
		t.Fatalf("invite qa again: %+v, %v", inv, err)
	}
	// Kicking the team removes all its agents, not qa.
	gone, err = s.Kick(ctx, ch.ID, "@coding")
	if err != nil || len(gone) != 3 {
		t.Fatalf("kick team: %+v, %v", gone, err)
	}
	ms, _ = s.ChannelMembers(ctx, ch.ID)
	if got := handles(ms); !slices.Equal(got, []string{"@qa"}) {
		t.Fatalf("after kicking the team = %v", got)
	}
	if _, err := s.Kick(ctx, ch.ID, "@dev"); !isAgentErr(err) {
		t.Fatalf("kick a non-member: %v", err)
	}
	if _, err := s.Kick(ctx, ch.ID, "@lead"); !isAgentErr(err) {
		t.Fatalf("kick @lead: %v", err)
	}
	// A thread has members of its own.
	if _, err := s.Invite(ctx, th.ID, "@dev"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMemberSession(ctx, th.ID, dev.ID, nil); err != nil {
		t.Fatal(err)
	}
	if ms, _ := s.ChannelMembers(ctx, th.ID); !slices.Equal(handles(ms), []string{"@dev"}) {
		t.Fatalf("thread members = %v", handles(ms))
	}
	// Deleting a team keeps its agents' memberships.
	s.Invite(ctx, ch.ID, "@coding")
	if err := s.DeleteTeam(ctx, team.ID); err != nil {
		t.Fatal(err)
	}
	ms, _ = s.ChannelMembers(ctx, ch.ID)
	if len(ms) != 4 || ms[1].TeamID != nil {
		t.Fatalf("after deleting the team = %+v", ms)
	}
	if x, _ := s.Agent(ctx, dev.ID); x.Channels != 2 {
		t.Fatalf("dev's channels = %d", x.Channels)
	}
}

func TestAgentProposals(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	ch := mustChannel(t, s, "feature")
	sess, err := s.CreateSession(ctx, Session{TaskID: ch.ID, Title: "@lead", Mode: "plan", Trigger: LeadTrigger})
	if err != nil {
		t.Fatal(err)
	}
	m := TaskMessage{TaskID: ch.ID, SessionID: &sess.ID, Body: "A QA agent?"}
	if _, _, err := s.ProposeAgent(ctx, m, nil, Agent{Handle: "@lead"}, ""); !errors.Is(err, ErrHandleTaken) {
		t.Fatalf("proposing a taken handle: %v", err)
	}
	p, msg, err := s.ProposeAgent(ctx, m, nil, Agent{Handle: "QA", Role: "tests PRs", Instructions: "test every PR"}, "Jean asked")
	if err != nil || p.Status != ProposalPending || p.Agent.Handle != "@qa" || *p.TaskMessageID != msg.ID {
		t.Fatalf("proposal %+v, %v", p, err)
	}
	if _, err := s.AgentByHandle(ctx, "@qa"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the agent exists before it is confirmed: %v", err)
	}
	got, err := s.ProposalsOf(ctx, []int64{msg.ID, 12345})
	if err != nil || len(got) != 1 || got[msg.ID].ID != p.ID {
		t.Fatalf("proposals of = %+v, %v", got, err)
	}
	edited := p.Agent
	edited.Instructions = "test every PR on review env"
	p, err = s.DecideProposal(ctx, p.ID, true, &edited)
	if err != nil || p.Status != ProposalApplied || p.AgentID == nil || p.DecidedAt == nil {
		t.Fatalf("applied %+v, %v", p, err)
	}
	qa, err := s.AgentByHandle(ctx, "@qa")
	if err != nil || qa.Instructions != "test every PR on review env" {
		t.Fatalf("qa = %+v, %v", qa, err)
	}
	if revs, _ := s.AgentRevisions(ctx, qa.ID); len(revs) != 1 || revs[0].Source != AgentByProposal || *revs[0].SessionID != sess.ID {
		t.Fatalf("revisions %+v", revs)
	}
	if _, err := s.DecideProposal(ctx, p.ID, true, nil); !isAgentErr(err) {
		t.Fatalf("deciding twice: %v", err)
	}
	// An edit, dismissed: nothing changes.
	change := qa
	change.Instructions = "comment on style"
	p2, _, err := s.ProposeAgent(ctx, m, &qa.ID, change, "")
	if err != nil || p2.Current == nil || p2.Current.Instructions != qa.Instructions {
		t.Fatalf("edit proposal %+v, %v", p2, err)
	}
	if p2, err = s.DecideProposal(ctx, p2.ID, false, nil); err != nil || p2.Status != ProposalDismissed {
		t.Fatalf("dismissed %+v, %v", p2, err)
	}
	if x, _ := s.Agent(ctx, qa.ID); x.Instructions != qa.Instructions {
		t.Fatalf("dismissed edit applied: %+v", x)
	}
}

func TestSyncAgents(t *testing.T) {
	ctx := context.Background()
	ns := nodes(t, 2)
	a, b := ns[0], ns[1]
	ch := mustChannel(t, a, "feature")
	dev := mustAgent(t, a, "dev")
	team, err := a.SaveTeam(ctx, Team{Handle: "@coding", Agents: []int64{dev.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invite(ctx, ch.ID, "@coding"); err != nil {
		t.Fatal(err)
	}
	lead, _ := a.Agent(ctx, LeadAgentID)
	lead.Instructions = "stricter"
	if _, err := a.UpdateAgent(ctx, lead, AgentByUser, nil); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	same(t, a, b)
	if ms, err := b.ChannelMembers(ctx, ch.ID); err != nil || len(ms) != 1 || ms[0].AgentID != dev.ID || *ms[0].TeamID != team.ID {
		t.Fatalf("members on b = %+v, %v", ms, err)
	}
	if x, _ := b.Agent(ctx, LeadAgentID); x.Instructions != "stricter" {
		t.Fatalf("@lead on b = %+v", x)
	}
	// Both nodes make @qa while apart: one becomes @qa-2.
	tick()
	qa := mustAgent(t, a, "qa")
	tick()
	qb := mustAgent(t, b, "qa")
	exchange(t, a, b)
	same(t, a, b)
	x1, _ := a.Agent(ctx, qa.ID)
	x2, _ := a.Agent(ctx, qb.ID)
	got := []string{x1.Handle, x2.Handle}
	slices.Sort(got)
	if !slices.Equal(got, []string{"@qa", "@qa-2"}) {
		t.Fatalf("handles = %v", got)
	}
}
