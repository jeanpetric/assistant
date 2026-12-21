package app

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jeanpetric/assistant/internal/store"
)

// @lead's proposal waits for the user; confirming it makes the agent and
// tells @lead. Invites and kicks are lines in the channel, and @lead's note
// lists the members and carries the @lead agent's instructions.
func TestProposalsAndMembers(t *testing.T) {
	a, r := newApp(t)
	ctx := context.Background()
	ch := newChannel(t, a, "feature")
	x := say(t, a, ch.ID, "trebam QA agenta")
	lead, _ := a.Store.Session(ctx, x.Routed.SessionID)

	p, err := a.ProposeAgent(ctx, ch.ID, lead.ID, nil, store.Agent{Handle: "@qa", Role: "tests PRs"}, "Jean asked", "")
	if err != nil || p.Status != store.ProposalPending {
		t.Fatalf("proposal = %+v, %v", p, err)
	}
	if _, err := a.ProposeAgent(ctx, ch.ID, 9999, nil, store.Agent{Handle: "@pm"}, "", ""); err == nil {
		t.Fatal("a proposal from no session")
	}
	msgs, _ := a.Store.TaskMessages(ctx, ch.ID)
	if last := msgs[len(msgs)-1]; last.SessionID == nil || *last.SessionID != lead.ID || !strings.Contains(last.Body, "@qa") {
		t.Fatalf("card message = %+v", last)
	}
	if p, err = a.DecideProposal(ctx, p.ID, true, nil); err != nil || p.Status != store.ProposalApplied {
		t.Fatalf("decided = %+v, %v", p, err)
	}
	a.Wait()
	got := prompts(r, a, lead.ID)
	if want := fmt.Sprintf(ProposalOutcome, "confirmed", p.ID, "@qa"); got[len(got)-1].Prompt != want {
		t.Fatalf("lead was told %q, want %q", got[len(got)-1].Prompt, want)
	}

	// Members: a line for who joined and who left; @lead's note lists them.
	change, err := a.Invite(ctx, ch.ID, "@qa", nil)
	if err != nil || len(change.Agents) != 1 || change.Posted == 0 {
		t.Fatalf("invite = %+v, %v", change, err)
	}
	line, _ := a.Store.TaskMessage(ctx, change.Posted)
	if line.Author != MemberAuthor || line.Body != "@qa joined, invited by Jean" {
		t.Fatalf("line = %+v", line)
	}
	task, _ := a.Store.Task(ctx, ch.ID)
	note := a.routerNote(ctx, lead, task)
	if !strings.Contains(note, "@qa (tests PRs)") || !strings.Contains(note, "propose_agent") {
		t.Fatalf("note = %s", note)
	}
	// The @lead agent's instructions are its note's.
	la, _ := a.Store.Agent(ctx, store.LeadAgentID)
	la.Instructions = "be strict in #feature"
	a.Store.UpdateAgent(ctx, la, store.AgentByUser, nil)
	if note := a.routerNote(ctx, lead, task); !strings.Contains(note, "be strict in #feature") {
		t.Fatalf("note without the instructions: %s", note)
	}
	change, err = a.Kick(ctx, ch.ID, "@qa", &lead.ID)
	if err != nil || len(change.Agents) != 1 {
		t.Fatalf("kick = %+v, %v", change, err)
	}
	line, _ = a.Store.TaskMessage(ctx, change.Posted)
	if !strings.Contains(line.Body, "@qa left, removed by @lead") {
		t.Fatalf("line = %+v", line)
	}
	// The member lines are not the user's: they don't wake @lead.
	n := len(r.requests())
	a.Wait()
	if len(r.requests()) != n {
		t.Fatal("a member line woke a session")
	}
}
