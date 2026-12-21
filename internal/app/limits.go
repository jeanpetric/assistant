package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/jeanpetric/assistant/internal/store"
)

// Soft limits (channels phase 5). In a thread, a member that addresses
// another by handle (a reviewer's finding to @dev) opens a pair; the other's
// next message closes it as a round. At the pair's soft limit the channel's
// @lead is woken and decides: progress (more rounds), loop (pause the pair
// and ask the user) or out of scope (a follow-up thread). Past twice the
// soft limit, or past the thread's cost limit, the backstop holds the
// thread: agents' messages wake nobody there until the user lets it go.

// LimitAsk wakes @lead at a pair's soft limit.
const LimitAsk = `[#%[1]s] Soft limit in thread #%[2]d %[3]q: %[4]s and %[5]s went %[6]d rounds (limit %[7]d, backstop %[8]d; the thread cost $%.2[9]f of $%.2[10]f). ` +
	`Both wait for you. The last finding (task_message %[11]d) and fix (task_message %[12]d):

%[13]s

Read the thread (get_thread %[2]d) and decide by your instructions with decide_limit (thread_id %[2]d, reviewer %[4]q, fixer %[5]q, your session_id): ` +
	`progress (it converges: more_rounds), loop (the same thing back and forth: the pair is paused and Jean asked), or out_of_scope (the rest is other work: follow_up names a new thread). ` +
	`Give the reason in a sentence. Don't post anything else about it.`

// LimitOverridden tells @lead the user overrode its decision.
const LimitOverridden = `[#%s] Jean overrode your decision #%d in thread #%d (%s → %s)%s. ` +
	`If your instructions led you there, propose the change to them that would have decided as Jean did, with propose_agent (agent_id %d, only the instructions, with the reason); if it was a one-off, do nothing. Don't post about it otherwise.`

// ErrBadDecision is a decide_limit or override the pair or thread can't take.
var ErrBadDecision = errors.New("bad decision")

func badDecision(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadDecision, fmt.Sprintf(format, args...))
}

// msgAgent is the agent whose session wrote the message; 0 if none.
func (a *App) msgAgent(ctx context.Context, m store.TaskMessage) int64 {
	if m.SessionID == nil {
		return 0
	}
	sess, err := a.Store.Session(ctx, *m.SessionID)
	if err != nil {
		return 0
	}
	return store.AgentOfSession(sess)
}

// trackRounds counts the rounds of the thread's pairs in new messages.
func (a *App) trackRounds(ctx context.Context, thread store.Task, members []store.ChannelMember, msgs []store.TaskMessage) {
	for _, m := range msgs {
		by := a.msgAgent(ctx, m)
		if by == 0 {
			continue
		}
		// Its answer closes the findings waiting for it.
		pairs, err := a.Store.Pairs(ctx, thread.ID)
		if err != nil {
			return
		}
		fixes := map[int64]bool{}
		for _, p := range pairs {
			if p.FixerID != by {
				continue
			}
			fixes[p.ReviewerID] = true
			if p, ok, err := a.Store.CloseRound(ctx, thread.ID, p.ReviewerID, by, m.ID); err == nil && ok {
				a.checkRounds(ctx, thread, p, m.ID)
			}
		}
		// Addressing another member opens a finding for it, unless it
		// answers that member's findings.
		for _, o := range members {
			if o.AgentID == by || o.AgentID == store.LeadAgentID || fixes[o.AgentID] {
				continue
			}
			if mentions([]store.TaskMessage{m}, o.Handle) {
				if err := a.Store.OpenFinding(ctx, thread.ID, by, o.AgentID, m.ID); err != nil {
					log.Printf("thread %d: %v", thread.ID, err)
				}
			}
		}
	}
}

// maxRounds is a pair's soft limit: the thread's, else its channel's, else
// the reviewer's, else its team's, else the default.
func (a *App) maxRounds(ctx context.Context, thread store.Task, reviewerID int64) int {
	for _, id := range []int64{thread.ID, parentOf(thread)} {
		if l, err := a.Store.Limits(ctx, id); err == nil && l.MaxRounds > 0 {
			return l.MaxRounds
		}
	}
	if ag, err := a.Store.Agent(ctx, reviewerID); err == nil && ag.MaxRounds > 0 {
		return ag.MaxRounds
	}
	for _, id := range []int64{thread.ID, parentOf(thread)} {
		if m, err := a.Store.ChannelMember(ctx, id, reviewerID); err == nil && m.TeamID != nil {
			if t, err := a.Store.Team(ctx, *m.TeamID); err == nil && t.MaxRounds > 0 {
				return t.MaxRounds
			}
		}
	}
	return store.DefaultMaxRounds
}

// costLimit is a thread's: its own, else its channel's, else the default.
func (a *App) costLimit(ctx context.Context, thread store.Task) float64 {
	for _, id := range []int64{thread.ID, parentOf(thread)} {
		if l, err := a.Store.Limits(ctx, id); err == nil && l.CostLimit > 0 {
			return l.CostLimit
		}
	}
	return store.DefaultCostLimit
}

func parentOf(t store.Task) int64 {
	if t.ParentID != nil {
		return *t.ParentID
	}
	return t.ID
}

// checkRounds acts on a pair that just closed a round: the backstop holds
// the thread, the soft limit wakes @lead.
func (a *App) checkRounds(ctx context.Context, thread store.Task, p store.MemberPair, fixID int64) {
	base := a.maxRounds(ctx, thread, p.ReviewerID)
	rev, fix := a.handleOf(ctx, p.ReviewerID), a.handleOf(ctx, p.FixerID)
	if p.Rounds >= store.BackstopFactor*base {
		a.hold(ctx, thread, &p, fmt.Sprintf("%s and %s went %d rounds, the backstop of %d× their limit of %d", rev, fix, p.Rounds, store.BackstopFactor, base))
		return
	}
	allowed := p.Allowed
	if allowed <= 0 {
		allowed = base
	}
	if p.Rounds < allowed || p.Asked || p.Paused {
		return
	}
	p.Asked = true
	if err := a.Store.SetPair(ctx, p); err != nil {
		log.Printf("thread %d: %v", thread.ID, err)
		return
	}
	channel, err := a.Store.Task(ctx, parentOf(thread))
	if err != nil {
		return
	}
	var last strings.Builder
	finding := int64(0)
	if msgs, err := a.Store.TaskMessages(ctx, thread.ID); err == nil {
		for _, m := range msgs {
			if m.ID < fixID && a.msgAgent(ctx, m) == p.ReviewerID {
				finding = m.ID
			}
		}
		for _, m := range msgs {
			if m.ID == finding || m.ID == fixID {
				a.writeMessage(ctx, &last, m, 1500)
			}
		}
	}
	cost, _ := a.Store.ThreadCost(ctx, thread.ID)
	text := fmt.Sprintf(LimitAsk, channel.Title, thread.ID, thread.Title, rev, fix, p.Rounds, allowed, store.BackstopFactor*base, cost, a.costLimit(ctx, thread),
		finding, fixID, strings.TrimSpace(last.String()))
	if r := a.leadText(ctx, channel, text); r.Error != "" {
		log.Printf("thread %d: waking @lead at the limit: %s", thread.ID, r.Error)
	}
}

// checkCost holds a thread past its cost limit; it tells whether the thread
// is held.
func (a *App) checkCost(ctx context.Context, thread store.Task, channelID int64) bool {
	l, err := a.Store.Limits(ctx, thread.ID)
	if err != nil || l.Held {
		return err == nil
	}
	cost, err := a.Store.ThreadCost(ctx, thread.ID)
	if limit := a.costLimit(ctx, thread); err == nil && cost >= limit {
		a.hold(ctx, thread, nil, fmt.Sprintf("the thread cost $%.2f, past its limit of $%.2f", cost, limit))
		return true
	}
	return false
}

// hold is the backstop: the thread is held, the decision logged and the
// user tagged (@jean): in a channel nothing waits on him.
func (a *App) hold(ctx context.Context, thread store.Task, p *store.MemberPair, why string) {
	if err := a.Store.Hold(ctx, thread.ID, true, why); err != nil {
		log.Printf("thread %d: hold: %v", thread.ID, err)
		return
	}
	d := store.LeadDecision{ThreadID: thread.ID, Decision: store.DecisionHold, Reason: why}
	if p != nil {
		d.ReviewerID, d.FixerID, d.Rounds = &p.ReviewerID, &p.FixerID, p.Rounds
	}
	d.CostUSD, _ = a.Store.ThreadCost(ctx, thread.ID)
	d, err := a.Store.AddDecision(ctx, d)
	if err != nil {
		log.Printf("thread %d: %v", thread.ID, err)
	}
	a.systemLine(ctx, thread.ID, fmt.Sprintf("@jean Held (decision #%d): %s. Agents' messages wake nobody here until you let it go (Let go on the thread, or set_limits held false); your own messages still reach them.", d.ID, why))
}

// systemLine posts the app's own line in a thread; one that names the user
// (@jean) pings him as an agent's mention does (see pingJean).
func (a *App) systemLine(ctx context.Context, threadID int64, body string) {
	if _, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: threadID, Author: SystemAuthor, Body: body}); err != nil {
		log.Printf("thread %d: %v", threadID, err)
		return
	}
	if store.MentionsJean(body) {
		if err := a.Store.NotifyMention(ctx, &threadID, nil, SystemAuthor+MentionedYou+body); err != nil {
			log.Printf("thread %d: %v", threadID, err)
		}
	}
}

func (a *App) handleOf(ctx context.Context, agentID int64) string {
	if ag, err := a.Store.Agent(ctx, agentID); err == nil {
		return ag.Handle
	}
	return fmt.Sprintf("agent %d", agentID)
}

// LimitDecision is a decision at a pair's limit, by @lead or the user.
type LimitDecision struct {
	Reviewer   string `json:"reviewer"` // handles
	Fixer      string `json:"fixer"`
	Decision   string `json:"decision"`
	MoreRounds int    `json:"more_rounds"`
	Reason     string `json:"reason"`
	FollowUp   string `json:"follow_up"` // out_of_scope: the new thread's title
	SessionID  *int64 `json:"session_id"`
}

// DecideLimit applies @lead's decision on a pair of the thread and logs it.
func (a *App) DecideLimit(ctx context.Context, threadID int64, d LimitDecision) (store.LeadDecision, error) {
	thread, err := a.Store.Task(ctx, threadID)
	if err != nil {
		return store.LeadDecision{}, err
	}
	if thread.ParentID == nil {
		return store.LeadDecision{}, badDecision("task %d is no thread", threadID)
	}
	rev, err1 := a.Store.AgentByHandle(ctx, d.Reviewer)
	fix, err2 := a.Store.AgentByHandle(ctx, d.Fixer)
	if err1 != nil || err2 != nil {
		return store.LeadDecision{}, badDecision("no agents %s and %s", d.Reviewer, d.Fixer)
	}
	p, err := a.Store.Pair(ctx, threadID, rev.ID, fix.ID)
	if errors.Is(err, store.ErrNotFound) {
		return store.LeadDecision{}, badDecision("%s and %s are no pair in thread %d", rev.Handle, fix.Handle, threadID)
	}
	if err != nil {
		return store.LeadDecision{}, err
	}
	ld, err := a.applyDecision(ctx, thread, p, d, true)
	if err != nil {
		return ld, err
	}
	ld.SessionID = d.SessionID
	ld.CostUSD, _ = a.Store.ThreadCost(ctx, threadID)
	return a.Store.AddDecision(ctx, ld)
}

// applyDecision changes the pair as decided and says so in the thread.
func (a *App) applyDecision(ctx context.Context, thread store.Task, p store.MemberPair, d LimitDecision, byLead bool) (store.LeadDecision, error) {
	if !store.ValidDecision(d.Decision) {
		return store.LeadDecision{}, badDecision("decision is progress, loop or out_of_scope, not %q", d.Decision)
	}
	if strings.TrimSpace(d.Reason) == "" && byLead {
		return store.LeadDecision{}, badDecision("give the reason")
	}
	base := a.maxRounds(ctx, thread, p.ReviewerID)
	rev, fix := a.handleOf(ctx, p.ReviewerID), a.handleOf(ctx, p.FixerID)
	who := "@lead"
	if !byLead {
		who = "Jean"
	}
	ld := store.LeadDecision{ThreadID: thread.ID, ReviewerID: &p.ReviewerID, FixerID: &p.FixerID, Rounds: p.Rounds, Decision: d.Decision, Reason: d.Reason}
	var line string
	var followUp *store.Task
	switch d.Decision {
	case store.DecisionProgress:
		more := d.MoreRounds
		if more <= 0 {
			more = base
		}
		ld.MoreRounds = more
		p.Allowed, p.Paused, p.Asked = p.Rounds+more, false, false
		line = fmt.Sprintf("%s let %s and %s go on after %d rounds: %d more. %s", who, rev, fix, p.Rounds, more, d.Reason)
	case store.DecisionLoop:
		p.Paused, p.Asked = true, false
		line = fmt.Sprintf("%s paused %s and %s after %d rounds, going in circles: %s How should they go on?", who, rev, fix, p.Rounds, d.Reason)
		if byLead {
			line = "@jean " + line // in a channel nothing waits on him: he is tagged
		}
	case store.DecisionOutOfScope:
		title := strings.TrimSpace(d.FollowUp)
		if title == "" {
			return ld, badDecision("out_of_scope needs follow_up, the new thread's title")
		}
		ch := parentOf(thread)
		t, err := a.Store.CreateTask(ctx, store.Task{Title: title, ParentID: &ch, ProjectID: thread.ProjectID, Workdir: thread.Workdir, RootBy: d.SessionID,
			Description: fmt.Sprintf("Follow-up of #%d %s: what %s raised there was out of its scope (%s decided after %d rounds with %s): %s", thread.ID, thread.Title, rev, who, p.Rounds, fix, d.Reason)})
		if err != nil {
			return ld, err
		}
		if err := a.Store.SetContextFrom(ctx, t.ID, []int64{thread.ID}); err != nil {
			log.Printf("follow-up %d: %v", t.ID, err)
		}
		followUp = &t
		p.Paused, p.Asked = true, false
		line = fmt.Sprintf("%s: the rest of %s's findings for %s is out of this thread's scope (%s); it goes on in #%d %s.", who, rev, fix, d.Reason, t.ID, t.Title)
	}
	if err := a.Store.SetPair(ctx, p); err != nil {
		return ld, err
	}
	if followUp != nil {
		ld.Reason = strings.TrimSpace(fmt.Sprintf("%s (follow-up #%d)", d.Reason, followUp.ID))
	}
	a.systemLine(ctx, thread.ID, strings.TrimSpace(line))
	if d.Decision == store.DecisionProgress {
		a.resumePair(ctx, thread, p)
	}
	return ld, nil
}

// resumePair gives a pair let go on its last message again: the one waiting
// on the other is woken.
func (a *App) resumePair(ctx context.Context, thread store.Task, p store.MemberPair) {
	msgs, err := a.Store.TaskMessages(ctx, thread.ID)
	if err != nil {
		return
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if by := a.msgAgent(ctx, msgs[i]); by == p.ReviewerID || by == p.FixerID {
			other := p.ReviewerID
			if by == p.ReviewerID {
				other = p.FixerID
			}
			a.wg.Add(1)
			go func() {
				defer a.wg.Done()
				a.wakeMembers(context.Background(), thread.ID, msgs[i:i+1], other)
			}()
			return
		}
	}
}

// Override is the user's override of a decision: progress (more rounds),
// loop (pause the pair) or, on a hold, progress to let the thread go. @lead
// is asked to propose an edit of its instructions when it was its decision.
func (a *App) Override(ctx context.Context, id int64, d LimitDecision) (store.LeadDecision, error) {
	old, err := a.Store.Decision(ctx, id)
	if err != nil {
		return old, err
	}
	thread, err := a.Store.Task(ctx, old.ThreadID)
	if err != nil {
		return old, err
	}
	note := strings.TrimSpace(d.Reason)
	switch {
	case old.Decision == store.DecisionHold:
		if d.Decision != store.DecisionProgress {
			return old, badDecision("a hold is overridden with progress (let the thread go)")
		}
		if err := a.Store.Hold(ctx, thread.ID, false, ""); err != nil {
			return old, err
		}
		if old.ReviewerID != nil && old.FixerID != nil {
			if p, err := a.Store.Pair(ctx, thread.ID, *old.ReviewerID, *old.FixerID); err == nil {
				more := d.MoreRounds
				if more <= 0 {
					more = a.maxRounds(ctx, thread, p.ReviewerID)
				}
				p.Allowed, p.Paused, p.Asked = p.Rounds+more, false, false
				_ = a.Store.SetPair(ctx, p)
			}
		}
		a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: thread.ID, Author: SystemAuthor, Body: strings.TrimSpace("Jean let the thread go. " + note)})
	default:
		if old.ReviewerID == nil || old.FixerID == nil {
			return old, badDecision("decision %d has no pair", id)
		}
		if d.Decision == store.DecisionOutOfScope && strings.TrimSpace(d.FollowUp) == "" {
			return old, badDecision("out_of_scope needs follow_up")
		}
		p, err := a.Store.Pair(ctx, thread.ID, *old.ReviewerID, *old.FixerID)
		if err != nil {
			return old, err
		}
		if _, err := a.applyDecision(ctx, thread, p, d, false); err != nil {
			return old, err
		}
	}
	what := d.Decision
	if d.MoreRounds > 0 {
		what = fmt.Sprintf("%s +%d", what, d.MoreRounds)
	}
	if note != "" {
		what += ": " + note
	}
	nd, err := a.Store.OverrideDecision(ctx, id, what)
	if err != nil || old.Decision == store.DecisionHold {
		return nd, err
	}
	channel, err := a.Store.Task(ctx, parentOf(thread))
	if err != nil {
		return nd, nil
	}
	why := ""
	if note != "" {
		why = ": " + note
	}
	if r := a.leadText(ctx, channel, fmt.Sprintf(LimitOverridden, channel.Title, id, thread.ID, old.Decision, d.Decision, why, store.LeadAgentID)); r.Error != "" {
		log.Printf("decision %d: telling @lead: %s", id, r.Error)
	}
	return nd, nil
}

// SetLimits saves a task's own numbers; the user holds a thread or lets it go.
func (a *App) SetLimits(ctx context.Context, l store.TaskLimits) (store.TaskLimits, error) {
	old, err := a.Store.Limits(ctx, l.TaskID)
	if err != nil {
		return old, err
	}
	if l.Held && !old.Held && l.HeldReason == "" {
		l.HeldReason = "held by Jean"
	} else if l.Held {
		l.HeldReason = old.HeldReason
	}
	nl, err := a.Store.SetLimits(ctx, l)
	if err == nil && old.Held && !l.Held {
		a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: l.TaskID, Author: SystemAuthor, Body: "Jean let the thread go."})
	}
	return nl, err
}

// PairView is a pair with its handles and limits.
type PairView struct {
	store.MemberPair
	Reviewer string `json:"reviewer"`
	Fixer    string `json:"fixer"`
	Limit    int    `json:"limit"`    // rounds allowed now
	Backstop int    `json:"backstop"` // rounds that hold the thread
}

// DecisionView is a decision with its pair's handles.
type DecisionView struct {
	store.LeadDecision
	Reviewer string `json:"reviewer"`
	Fixer    string `json:"fixer"`
}

// LimitsView is a channel's or thread's limits: its own numbers, the ones
// in force (a pair's reviewer or team may still set its own), what it cost,
// its pairs (a thread's) and the decisions taken (a channel's include its
// threads').
type LimitsView struct {
	Own       store.TaskLimits `json:"own"`
	MaxRounds int              `json:"max_rounds"`
	CostLimit float64          `json:"cost_limit"`
	Cost      float64          `json:"cost"`
	Held      bool             `json:"held"`
	Pairs     []PairView       `json:"pairs"`
	Decisions []DecisionView   `json:"decisions"`
}

// SoftLimits describes a channel's or thread's limits.
func (a *App) SoftLimits(ctx context.Context, taskID int64) (LimitsView, error) {
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return LimitsView{}, err
	}
	v := LimitsView{Pairs: []PairView{}, Decisions: []DecisionView{}}
	if v.Own, err = a.Store.Limits(ctx, taskID); err != nil {
		return v, err
	}
	v.Held = v.Own.Held
	v.MaxRounds, v.CostLimit = a.maxRounds(ctx, task, 0), a.costLimit(ctx, task)
	if v.Cost, err = a.Store.ThreadCost(ctx, taskID); err != nil {
		return v, err
	}
	pairs, err := a.Store.Pairs(ctx, taskID)
	if err != nil {
		return v, err
	}
	for _, p := range pairs {
		base := a.maxRounds(ctx, task, p.ReviewerID)
		limit := p.Allowed
		if limit <= 0 {
			limit = base
		}
		v.Pairs = append(v.Pairs, PairView{MemberPair: p, Reviewer: a.handleOf(ctx, p.ReviewerID), Fixer: a.handleOf(ctx, p.FixerID), Limit: limit, Backstop: store.BackstopFactor * base})
	}
	ds, err := a.Store.Decisions(ctx, taskID)
	if err != nil {
		return v, err
	}
	for _, d := range ds {
		x := DecisionView{LeadDecision: d}
		if d.ReviewerID != nil {
			x.Reviewer = a.handleOf(ctx, *d.ReviewerID)
		}
		if d.FixerID != nil {
			x.Fixer = a.handleOf(ctx, *d.FixerID)
		}
		v.Decisions = append(v.Decisions, x)
	}
	return v, nil
}
