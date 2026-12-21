package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/jeanpetric/assistant/internal/store"
)

// Agents as channel members (channels phase 5): templates to start agents
// and teams from, inviting and removing members with a line in the channel,
// and proposals of agents that wait for the user.

// AgentTemplate is a built-in agent to start from: SkillNames are the
// user's skills it runs, found by name when it is made.
type AgentTemplate struct {
	store.Agent
	SkillNames []string `json:"skill_names"`
}

// TeamTemplate is a built-in team: its agents (templates, made when
// missing) and playbook.
type TeamTemplate struct {
	Handle   string          `json:"handle"`
	Name     string          `json:"name"`
	Playbook string          `json:"playbook"`
	Agents   []AgentTemplate `json:"agents"`
}

func tpl(handle, name, role, instructions string, skills ...string) AgentTemplate {
	return AgentTemplate{Agent: store.Agent{Handle: handle, Name: name, Role: role, Instructions: instructions, Skills: []int64{}}, SkillNames: skills}
}

// reviewerSteps is how the three reviewers of @coding and @review work.
const reviewerSteps = "Step in when the thread's PR is opened or pushed again and verify passed, or someone asks about your angle. " +
	"Stay quiet while the work is planned and built. Run your skill on the thread's task, then say in the thread: pass, or your findings, each addressed to @dev. " +
	"Only your angle: the other reviewers cover theirs."

// AgentTemplates are the agents the Agents page starts new ones from.
var AgentTemplates = []AgentTemplate{
	tpl("@reviewer", "Reviewer", "Reviews pull requests for correctness and clarity.",
		"Step in when a PR is opened or ready for review in a thread, or someone asks about code quality. Stay quiet while the work is planned. "+
			"Review the change (ask_review starts a review of a PR), then say pass or list your findings, most important first, addressed to whoever fixes them."),
	tpl("@qa", "QA", "Tests every PR in a running environment before review.",
		"Step in when a PR is opened in a thread. Run the change (its review environment, or locally on another port) and try the happy path, edge cases and failure modes. "+
			"Report what you tried and what broke, with steps to reproduce. Stay quiet otherwise."),
	tpl("@pm", "PM", "Keeps the work on what was asked: scope, priorities and the spec.",
		"Step in when a new piece of work is started without a clear goal, when the conversation drifts from what was asked, or when someone asks what is in scope. "+
			"Ask Jean what only Jean can decide; don't make product decisions yourself."),
	tpl("@researcher", "Researcher", "Finds things out: docs, code, the web, earlier work.",
		"Step in when a question needs looking up before anyone can act, or someone asks you. Answer with sources, short; say what you could not find."),
}

// CodingPlaybook and ReviewPlaybook guide the built-in teams.
const (
	CodingPlaybook = `The conversational Coding workflow. Roughly in this order, bending when things don't go as usual:

1. **@spec** steps in on a new piece of work: asks Jean what only Jean can decide, and says when the spec is good enough.
2. **@dev** builds once the spec is agreed and opens the PR. It is the fixer for everyone below: fixes from several reviewers that came in together go in one round.
3. After every push the app runs verify (a "verify:" message in the thread). When verify passes, **@review-correctness**, **@review-regression** and **@review-platform** look at the PR side by side, each from its own angle, each saying pass or listing findings for @dev.
4. **@front-tester** tests a frontend PR once the reviews pass.
5. **@merge-check** comes last, when everyone else passed.

Someone asked a question in the middle answers it; who left the thread is not waited for.`
	ReviewPlaybook = `Reviewing someone else's PR. **@review-correctness**, **@review-regression** and **@review-platform** review the PR side by side, each from its own angle; **@review-summary** steps in once all three have spoken and writes the review to post.`
)

// TeamTemplates are the teams made from the user's skills.
var TeamTemplates = []TeamTemplate{
	{Handle: "@coding", Name: "Coding", Playbook: CodingPlaybook, Agents: []AgentTemplate{
		tpl("@spec", "Spec", "Guards and refines the spec before anything is built.",
			"Step in on a new piece of work in a thread. Check the spec with your skills; tag @jean on what only Jean can decide (nothing waits for his answer); say plainly when the spec is good enough to build.",
			"Spec guard", "Spec refine"),
		tpl("@dev", "Dev", "Builds the change and fixes what the reviewers find.",
			"Step in once the spec is agreed, and on every finding addressed to you. Build on a branch with tests, push, open the PR. "+
				"Findings that came in together are one round: fix them in one push and say what you changed.",
			"Implement"),
		tpl("@review-correctness", "Correctness reviewer", "Reviews a PR for correctness bugs.", reviewerSteps, "Review: correctness"),
		tpl("@review-regression", "Regression reviewer", "Reviews a PR for regression risk.", reviewerSteps, "Review: regression risk"),
		tpl("@review-platform", "Platform reviewer", "Reviews a PR for platform and security issues.", reviewerSteps, "Review: platform and security"),
		tpl("@front-tester", "Front tester", "Tests a frontend PR in the browser.",
			"Step in on a frontend PR once the reviews pass. Test it in the running app and report what broke, with steps; pass otherwise.", "Front testing"),
		tpl("@merge-check", "Merge check", "Checks the PR is ready to merge.",
			"Step in last, when everyone else passed. Check the PR is ready to merge and say so, or what is missing.", "PR ready to merge"),
	}},
	{Handle: "@review", Name: "Review", Playbook: ReviewPlaybook, Agents: []AgentTemplate{
		tpl("@review-correctness", "Correctness reviewer", "Reviews a PR for correctness bugs.", reviewerSteps, "Review: correctness"),
		tpl("@review-regression", "Regression reviewer", "Reviews a PR for regression risk.", reviewerSteps, "Review: regression risk"),
		tpl("@review-platform", "Platform reviewer", "Reviews a PR for platform and security issues.", reviewerSteps, "Review: platform and security"),
		tpl("@review-summary", "Review summary", "Writes the review once the reviewers have spoken.",
			"Step in once all three reviewers said pass or gave findings. Write the review to post, from their findings.", "Review summary"),
	}},
}

// MadeTeam is a team made from a template: the agents it made (the others
// existed), and the skills it found no skill for.
type MadeTeam struct {
	Team          store.Team    `json:"team"`
	Created       []store.Agent `json:"created"`
	MissingSkills []string      `json:"missing_skills"`
}

// skillIDs finds the user's skills by name.
func (a *App) skillIDs(ctx context.Context, names []string) ([]int64, []string, error) {
	skills, err := a.Store.Skills(ctx)
	if err != nil {
		return nil, nil, err
	}
	ids, missing := []int64{}, []string{}
	for _, n := range names {
		found := false
		for _, s := range skills {
			if strings.EqualFold(strings.TrimSpace(s.Name), n) {
				ids, found = append(ids, s.ID), true
				break
			}
		}
		if !found {
			missing = append(missing, n)
		}
	}
	return ids, missing, nil
}

// MakeTeam makes the template's team: its agents that don't exist yet (by
// handle), with the user's skills of those names, then the team.
func (a *App) MakeTeam(ctx context.Context, handle string) (MadeTeam, error) {
	h, err := store.NormalizeHandle(handle)
	if err != nil {
		return MadeTeam{}, err
	}
	var tt *TeamTemplate
	for i := range TeamTemplates {
		if TeamTemplates[i].Handle == h {
			tt = &TeamTemplates[i]
		}
	}
	if tt == nil {
		return MadeTeam{}, store.AgentError{Msg: fmt.Sprintf("no team template %s", h)}
	}
	if _, err := a.Store.TeamByHandle(ctx, h); err == nil {
		return MadeTeam{}, fmt.Errorf("%s: %w", h, store.ErrHandleTaken)
	}
	out := MadeTeam{Created: []store.Agent{}, MissingSkills: []string{}}
	team := store.Team{Handle: tt.Handle, Name: tt.Name, Playbook: tt.Playbook}
	for _, at := range tt.Agents {
		ag, err := a.Store.AgentByHandle(ctx, at.Handle)
		if errors.Is(err, store.ErrNotFound) {
			x := at.Agent
			var missing []string
			if x.Skills, missing, err = a.skillIDs(ctx, at.SkillNames); err != nil {
				return out, err
			}
			out.MissingSkills = append(out.MissingSkills, missing...)
			if ag, err = a.Store.CreateAgent(ctx, x, store.AgentByUser, nil); err != nil {
				return out, err
			}
			out.Created = append(out.Created, ag)
		} else if err != nil {
			return out, err
		}
		team.Agents = append(team.Agents, ag.ID)
	}
	out.Team, err = a.Store.SaveTeam(ctx, team)
	return out, err
}

// MemberChange says who joined or left, for a line in the channel.
type MemberChange struct {
	Agents []string    `json:"agents"`           // handles
	Team   *store.Team `json:"team,omitempty"`   // invited or kicked as a team
	Posted int64       `json:"posted,omitempty"` // the line's task_message id
}

// by names who made a membership change: the user, or a session.
func (a *App) by(ctx context.Context, sessionID *int64) string {
	if sessionID != nil {
		if s, err := a.Store.Session(ctx, *sessionID); err == nil {
			return fmt.Sprintf("%s (session #%d)", s.Title, s.ID)
		}
	}
	return "Jean"
}

// Invite adds an agent or a team (each of its agents) to a channel or
// thread, and says so there.
func (a *App) Invite(ctx context.Context, taskID int64, handle string, sessionID *int64) (MemberChange, error) {
	inv, err := a.Store.Invite(ctx, taskID, handle)
	if err != nil {
		return MemberChange{}, err
	}
	out := MemberChange{Agents: []string{}, Team: inv.Team}
	for _, ag := range inv.Agents {
		out.Agents = append(out.Agents, ag.Handle)
	}
	if len(out.Agents) == 0 {
		return out, nil
	}
	body := fmt.Sprintf("%s joined, invited by %s", strings.Join(out.Agents, ", "), a.by(ctx, sessionID))
	if inv.Team != nil {
		body += fmt.Sprintf(" with %s", inv.Team.Handle)
	}
	out.Posted = a.memberLine(ctx, taskID, body)
	return out, nil
}

// Kick removes an agent, or every agent a team brought, from a channel or
// thread, and says so there (the others' attention reads it).
func (a *App) Kick(ctx context.Context, taskID int64, handle string, sessionID *int64) (MemberChange, error) {
	gone, err := a.Store.Kick(ctx, taskID, handle)
	if err != nil {
		return MemberChange{}, err
	}
	out := MemberChange{Agents: []string{}}
	for _, m := range gone {
		out.Agents = append(out.Agents, m.Handle)
	}
	out.Posted = a.memberLine(ctx, taskID, fmt.Sprintf("%s left, removed by %s; the others go on without them", strings.Join(out.Agents, ", "), a.by(ctx, sessionID)))
	return out, nil
}

// MemberAuthor is the author of the lines saying who joined or left.
const MemberAuthor = "Channels"

func (a *App) memberLine(ctx context.Context, taskID int64, body string) int64 {
	m, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: taskID, Author: MemberAuthor, Body: body})
	if err != nil {
		return 0
	}
	return m.ID
}

// ErrBadProposal: a proposal from somewhere it can't come from.
var ErrBadProposal = errors.New("bad agent proposal")

// ProposeAgent posts a session's proposal of a new agent (agentID nil) or of
// an edit to one, as a card on its task's thread; nothing changes until the
// user confirms it.
func (a *App) ProposeAgent(ctx context.Context, taskID, sessionID int64, agentID *int64, ag store.Agent, reason, body string) (store.AgentProposal, error) {
	if _, err := a.Store.Session(ctx, sessionID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.AgentProposal{}, fmt.Errorf("%w: unknown session_id", ErrBadProposal)
		}
		return store.AgentProposal{}, err
	}
	if _, err := a.Store.Task(ctx, taskID); err != nil {
		return store.AgentProposal{}, err
	}
	if strings.TrimSpace(body) == "" {
		if agentID == nil {
			body = fmt.Sprintf("Proposed a new agent, %s. Create it?", ag.Handle)
		} else {
			body = "Proposed a change to an agent's description. Apply it?"
		}
	}
	p, _, err := a.Store.ProposeAgent(ctx, store.TaskMessage{TaskID: taskID, SessionID: &sessionID, Body: body}, agentID, ag, reason)
	return p, err
}

// ProposalOutcome tells the proposing session what the user decided.
const ProposalOutcome = "The user %s your proposal #%d (%s)."

// DecideProposal applies (with the user's edits, if any) or dismisses a
// proposal, and tells the session that made it.
func (a *App) DecideProposal(ctx context.Context, id int64, apply bool, edited *store.Agent) (store.AgentProposal, error) {
	p, err := a.Store.DecideProposal(ctx, id, apply, edited)
	if err != nil || p.SessionID == nil {
		return p, err
	}
	what := "dismissed"
	if apply {
		what = "confirmed"
		if edited != nil {
			what = "confirmed, with edits,"
		}
	}
	if sess, err := a.Store.Session(ctx, *p.SessionID); err == nil && sess.Owned && sess.ClaudeSessionID != "" && a.SyncRole != RoleHub {
		if _, err := a.sendMessage(ctx, sess.ID, fmt.Sprintf(ProposalOutcome, what, p.ID, p.Agent.Handle), false); err != nil {
			log.Printf("proposal %d: telling session %d: %v", p.ID, sess.ID, err)
		}
	}
	return p, nil
}
