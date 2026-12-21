package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

func TestAgentsAPI(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	var agents []store.Agent
	c.do("GET", "/api/agents", nil, 200, &agents)
	if len(agents) != 1 || agents[0].Handle != "@lead" {
		t.Fatalf("agents = %+v", agents)
	}
	var qa store.Agent
	c.do("POST", "/api/agents", map[string]any{"handle": "QA", "role": "tests", "instructions": "test PRs"}, 201, &qa)
	if qa.Handle != "@qa" || qa.Revision == 0 {
		t.Fatalf("created = %+v", qa)
	}
	c.do("POST", "/api/agents", map[string]any{"handle": "@qa"}, 409, nil)
	c.do("POST", "/api/agents", map[string]any{"handle": "@jean"}, 400, nil)
	// PATCH changes only what it names.
	var got store.Agent
	c.do("PATCH", "/api/agents/"+itoa(qa.ID), map[string]any{"can_start_work": true}, 200, &got)
	if !got.CanStartWork || got.Instructions != "test PRs" || got.Role != "tests" {
		t.Fatalf("patched = %+v", got)
	}
	var revs []store.AgentRevision
	c.do("GET", fmt.Sprintf("/api/agents/%d/revisions", qa.ID), nil, 200, &revs)
	if len(revs) != 2 {
		t.Fatalf("revisions = %+v", revs)
	}
	c.do("POST", fmt.Sprintf("/api/agents/%d/revisions/%d/restore", qa.ID, revs[1].ID), nil, 200, &got)
	if got.CanStartWork {
		t.Fatalf("restored = %+v", got)
	}
	c.do("DELETE", "/api/agents/1", nil, 400, nil)

	var tpls struct {
		Agents []app.AgentTemplate `json:"agents"`
		Teams  []app.TeamTemplate  `json:"teams"`
	}
	c.do("GET", "/api/agent-templates", nil, 200, &tpls)
	if len(tpls.Agents) != 4 || len(tpls.Teams) != 2 || tpls.Teams[0].Handle != "@coding" {
		t.Fatalf("templates = %+v", tpls)
	}

	// @review from its template, with the user's skills of those names.
	sk, err := c.app.Store.SaveSkill(ctx, store.Skill{Name: "Review: correctness", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	var made app.MadeTeam
	c.do("POST", "/api/teams", map[string]any{"handle": "@review", "template": true}, 201, &made)
	if made.Team.Handle != "@review" || len(made.Team.Agents) != 4 || len(made.Created) != 4 || len(made.MissingSkills) != 3 {
		t.Fatalf("made = %+v", made)
	}
	if made.Created[0].Handle != "@review-correctness" || len(made.Created[0].Skills) != 1 || made.Created[0].Skills[0] != sk.ID {
		t.Fatalf("first agent = %+v", made.Created[0])
	}
	c.do("POST", "/api/teams", map[string]any{"handle": "@review", "template": true}, 409, nil)
	// @coding reuses the reviewers that exist.
	c.do("POST", "/api/teams", map[string]any{"handle": "@coding", "template": true}, 201, &made)
	if len(made.Team.Agents) != 7 || len(made.Created) != 4 {
		t.Fatalf("coding = %+v", made)
	}
	var teams []store.Team
	c.do("GET", "/api/teams", nil, 200, &teams)
	if len(teams) != 2 {
		t.Fatalf("teams = %+v", teams)
	}
	var team store.Team
	c.do("PUT", "/api/teams/"+itoa(teams[1].ID), map[string]any{"handle": "@review", "playbook": "short", "agents": teams[1].Agents[:2]}, 200, &team)
	if team.Playbook != "short" || len(team.Agents) != 2 {
		t.Fatalf("team = %+v", team)
	}

	// Members: invite a team, kick one of it, list.
	var ch store.Task
	c.do("POST", "/api/channels", map[string]any{"name": "feature"}, 201, &ch)
	var change app.MemberChange
	c.do("POST", fmt.Sprintf("/api/tasks/%d/members", ch.ID), map[string]any{"handle": "@coding"}, 200, &change)
	if len(change.Agents) != 7 || change.Team == nil || change.Posted == 0 {
		t.Fatalf("invite = %+v", change)
	}
	c.do("DELETE", fmt.Sprintf("/api/tasks/%d/members/%s", ch.ID, "@review-platform"), nil, 200, &change)
	if len(change.Agents) != 1 || change.Agents[0] != "@review-platform" {
		t.Fatalf("kick = %+v", change)
	}
	// The user first, as a user (task #586), then the agents.
	var members []struct {
		store.ChannelMember
		User bool `json:"user"`
	}
	c.do("GET", fmt.Sprintf("/api/tasks/%d/members", ch.ID), nil, 200, &members)
	if len(members) != 7 || members[0].Handle != "@jean" || !members[0].User || members[0].Name != "Jean" || members[0].AgentID != 0 ||
		members[1].User || members[1].TeamHandle != "@coding" {
		t.Fatalf("members = %+v", members)
	}
	c.do("POST", fmt.Sprintf("/api/tasks/%d/members", ch.ID), map[string]any{"handle": "@jean"}, 400, nil)
	c.do("DELETE", fmt.Sprintf("/api/tasks/%d/members/%s", ch.ID, "@jean"), nil, 400, nil)
	c.do("POST", fmt.Sprintf("/api/tasks/%d/members", ch.ID), map[string]any{"handle": "@nobody"}, 400, nil)
	c.do("DELETE", fmt.Sprintf("/api/tasks/%d/members/%s", ch.ID, "lead"), nil, 400, nil)
	// The lines say who joined and left.
	var page channelPage
	c.do("GET", fmt.Sprintf("/api/channels/%d/messages", ch.ID), nil, 200, &page)
	if len(page.Messages) != 2 || page.Messages[0].Author != app.MemberAuthor || !strings.Contains(page.Messages[0].Body, "@dev") ||
		!strings.Contains(page.Messages[1].Body, "@review-platform left") {
		t.Fatalf("messages = %+v", page.Messages)
	}

	// A proposal from @lead's session: a card until confirmed.
	sess, err := c.app.Store.CreateSession(ctx, store.Session{TaskID: ch.ID, Status: store.StatusIdle, Mode: "plan", Trigger: store.LeadTrigger})
	if err != nil {
		t.Fatal(err)
	}
	var p store.AgentProposal
	c.do("POST", fmt.Sprintf("/api/tasks/%d/proposals", ch.ID), map[string]any{"session_id": sess.ID, "agent": map[string]any{"handle": "@pm", "role": "scope"}}, 201, &p)
	if p.Status != store.ProposalPending || p.Agent.Handle != "@pm" {
		t.Fatalf("proposal = %+v", p)
	}
	c.do("POST", fmt.Sprintf("/api/tasks/%d/proposals", ch.ID), map[string]any{"agent": map[string]any{"handle": "@pm2"}}, 400, nil)
	c.do("GET", fmt.Sprintf("/api/channels/%d/messages", ch.ID), nil, 200, &page)
	last := page.Messages[len(page.Messages)-1]
	if last.Proposal == nil || last.Proposal.ID != p.ID || !strings.Contains(last.Body, "@pm") {
		t.Fatalf("card = %+v", last)
	}
	c.do("POST", fmt.Sprintf("/api/proposals/%d", p.ID), map[string]any{"apply": true, "agent": map[string]any{"handle": "@pm", "role": "keeps scope"}}, 200, &p)
	if p.Status != store.ProposalApplied || p.AgentID == nil {
		t.Fatalf("applied = %+v", p)
	}
	c.do("GET", "/api/agents/"+itoa(*p.AgentID), nil, 200, &got)
	if got.Role != "keeps scope" {
		t.Fatalf("pm = %+v", got)
	}
	// An edit names only what changes.
	c.do("POST", fmt.Sprintf("/api/tasks/%d/proposals", ch.ID), map[string]any{"session_id": sess.ID, "agent_id": got.ID,
		"agent": map[string]any{"instructions": "never comment on style"}}, 201, &p)
	if p.Agent.Role != "keeps scope" || p.Agent.Instructions != "never comment on style" || p.Current == nil {
		t.Fatalf("edit proposal = %+v", p)
	}
	c.do("POST", fmt.Sprintf("/api/proposals/%d", p.ID), map[string]any{"apply": false}, 200, &p)
	c.do("POST", fmt.Sprintf("/api/proposals/%d", p.ID), map[string]any{"apply": true}, 400, nil)
}

func TestAgentsMCP(t *testing.T) {
	c := newClient(t)
	call := func(name string, args map[string]any) string {
		t.Helper()
		text, isErr := c.tool(name, args)
		if isErr {
			t.Fatalf("%s: %s", name, text)
		}
		return text
	}
	var ch store.Task
	json.Unmarshal([]byte(call("create_channel", map[string]any{"name": "ideas"})), &ch)
	var a store.Agent
	json.Unmarshal([]byte(call("create_agent", map[string]any{"handle": "@researcher", "role": "finds things"})), &a)
	if a.Handle != "@researcher" {
		t.Fatalf("create_agent = %+v", a)
	}
	json.Unmarshal([]byte(call("update_agent", map[string]any{"agent_id": a.ID, "instructions": "cite sources"})), &a)
	if a.Instructions != "cite sources" || a.Role != "finds things" {
		t.Fatalf("update_agent = %+v", a)
	}
	if text := call("list_agents", nil); !strings.Contains(text, "@researcher") || !strings.Contains(text, "@lead") {
		t.Fatalf("list_agents: %s", text)
	}
	var team store.Team
	json.Unmarshal([]byte(call("create_team", map[string]any{"handle": "@research", "agents": []int64{a.ID}, "playbook": "look it up"})), &team)
	json.Unmarshal([]byte(call("update_team", map[string]any{"team_id": team.ID, "handle": "@research", "playbook": "look harder", "agents": []int64{a.ID}})), &team)
	if team.Playbook != "look harder" {
		t.Fatalf("update_team = %+v", team)
	}
	if text := call("list_teams", nil); !strings.Contains(text, "@research") {
		t.Fatalf("list_teams: %s", text)
	}
	call("invite_member", map[string]any{"task_id": ch.ID, "handle": "@research"})
	if text := call("list_members", map[string]any{"task_id": ch.ID}); !strings.Contains(text, `"team_handle":"@research"`) {
		t.Fatalf("list_members: %s", text)
	}
	if _, err := c.app.Store.AddWake(t.Context(), store.MemberWake{AgentID: a.ID, TaskID: ch.ID, ChannelID: ch.ID, UptoMessageID: 1, Reason: store.WakeAttention, Why: "not mine", CostUSD: 0.01}); err != nil {
		t.Fatal(err)
	}
	if text := call("list_wakes", map[string]any{"task_id": ch.ID, "agent_id": a.ID}); !strings.Contains(text, `"why":"not mine"`) {
		t.Fatalf("list_wakes: %s", text)
	}
	call("kick_member", map[string]any{"task_id": ch.ID, "handle": "@researcher"})
	if text := call("list_members", map[string]any{"task_id": ch.ID}); text != `[{"agent_id":0,"handle":"@jean","name":"Jean","user":true}]` {
		t.Fatalf("after kick: %s", text)
	}
	sess, _ := c.app.Store.CreateSession(t.Context(), store.Session{TaskID: ch.ID, Status: store.StatusIdle, Mode: "plan"})
	var p store.AgentProposal
	json.Unmarshal([]byte(call("propose_agent", map[string]any{"task_id": ch.ID, "session_id": sess.ID, "agent": map[string]any{"handle": "@qa"}, "reason": "asked"})), &p)
	if p.Status != store.ProposalPending || p.Reason != "asked" {
		t.Fatalf("propose_agent = %+v", p)
	}
}
