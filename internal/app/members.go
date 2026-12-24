package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jeanpetric/assistant/internal/agent"
	"github.com/jeanpetric/assistant/internal/store"
)

// Members follow the channel (channels phase 5): on new messages of a
// channel or one of its threads, one small model call (no tools) for all its
// members, their attention, picks whose they are: in a thread at most one
// member for the user's, each with real work for the others'. Only those, and
// the ones @-mentioned or answered, get the new messages in their own session
// (work) and act.

// Attention's defaults: the model, how long messages gather into one batch,
// and the full turns a day a member and a channel may take.
const (
	DefaultAttentionModel    = "haiku"
	DefaultAttentionDelay    = 3 * time.Second
	DefaultMemberDailyTurns  = 30
	DefaultChannelDailyTurns = 100
	attentionMessages        = 12  // messages of context an attention call reads
	attentionRunes           = 600 // of each earlier one
	attentionNewRunes        = 2000
	workContext              = 15 // earlier messages a member's new session is given
	workNew                  = 30 // new messages a turn is given at most
)

// SystemAuthor writes the app's lines in channels: who joined or left, and
// events (a PR opened, a workflow step done, verify).
const SystemAuthor = MemberAuthor

// AttentionSystem and AttentionPrompt ask which members new messages are for:
// %[1]s where, %[2]s the members (role, instructions, playbooks), %[3]s the
// messages, %[4]s the rule (AttentionOne or AttentionEach).
const (
	AttentionSystem = "You route messages in a chat between a user, Jean, and his team of agents. You reply with JSON only."
	AttentionPrompt = `You decide which agents new messages in a chat are for.

The agents of %[1]s:

%[2]s
Messages in %[1]s, oldest first; those after "--- new ---" are new:

%[3]s
%[4]s

Reply with JSON only: {"pick": [{"member": "@handle", "why": "one short sentence"}], "why": "one short sentence on why no one else"}`

	// AttentionOne is for the user's messages in a thread; %s: attentionLast or "".
	AttentionOne = `The new messages are Jean's. Pick the ONE agent they are most relevant to, by what he writes, the conversation so far and the agents' roles; never more than one. ` +
		`If it is unclear, pick the agent he is replying to.%s A short, unfinished or thankful message is for the agent he is replying to as well. ` +
		`Pick no one ("pick": []) only when it plainly concerns none of them: then @lead, who routes the channel, takes it.`
	attentionLast = " The last of them to write before him was %s."

	// AttentionEach is for everything else: agents' messages, events, and the
	// user's messages in the channel itself, which @lead takes.
	AttentionEach = `Pick each agent that has real work to do on the new messages now, by its role and instructions, or that they ask something of; mostly that is no one ("pick": []), sometimes one, rarely more (finished work that needs both a review and a test). ` +
		`Don't pick an agent when the messages are for someone else, when another agent already handles it, when nothing changed for it, for its own messages, or when Jean sounds as if he is still writing (more is coming). ` +
		`@lead, who is not in the list, answers Jean's messages in the channel first.`
)

// MemberStart opens a member's first session in a channel or thread.
const MemberStart = "You are %s, a member of %s. You were woken: %s."

// MemberWork gives a member's session what is new: where, why, the messages.
const MemberWork = "[%s] You were woken: %s. New since your last turn, oldest first:\n\n%s"

// MemberInThread follows MemberWork when a member's session on the channel
// goes on with a thread it wrote in: %[1]d the thread, %[2]d the session.
const MemberInThread = "\n\nAnswer in that thread: post_task_message with task_id %[1]d, session_id %[2]d."

// MemberNote follows the ActivityNote in a member session's system prompt.
const MemberNote = `You are %[1]s (%[2]s), an agent member of %[3]s in the user's Channels app, a private Slack-like place where the user, Jean, works with a team of agents. ` +
	`Your role: %[4]s

## Your instructions (the user edits them; propose changes with propose_agent, agent_id %[5]d)

%[6]s
%[7]s
## How members work

You are woken only when a message is yours: it was picked out as yours, someone wrote your handle, or Jean answered you. ` +
	`What you post with post_task_message on task %[8]d (session_id %[9]d) is a message there; the rule above to post at the end of every turn is not yours: post only what is yours to say, short, and nothing when nothing is. ` +
	`@lead, the channel's router, answers first; add only what is yours, and don't repeat others. ` +
	`Write @handle to address an agent (findings to whoever fixes them): it wakes them, so only when you need them; @lead too, for instance when it handed you work and the go is missing. ` +
	`To reach Jean, write @jean; nothing waits for his answer. ` +
	`%[10]s%[11]s`

// memberWorkRule is MemberNote's line on starting work.
const (
	memberMayStart = `You may start work yourself: create_task with parent_id the channel, and reply_to the task_message id of Jean's message in the channel when the work comes from one, so that it lives in that message's thread (without reply_to it gets a new thread with its own message in the channel; work asked for in a thread stays in that thread), then start_session on it (only Jean starts a workflow in Channels). `
	memberProposes = `You may not start work yourself (no new tasks, threads, workflows or sessions): when work should start, say so in the thread, and Jean or @lead starts it. `
)

// startWorkTools are the app's tools a member that may not start work can't use.
var startWorkTools = []string{"mcp__assistant__create_task", "mcp__assistant__start_workflow", "mcp__assistant__start_session",
	"mcp__assistant__create_channel", "mcp__assistant__move_to_channel"}

// attention is the batch of new messages of a task waiting for its members
// (msgs) and, the user's, to be passed on (route; see passOn).
type attention struct {
	msgs, route []store.TaskMessage
}

// memberMessage hears of a message added to a task's thread: on a channel
// or thread with members it joins the batch their attention reads, and one
// of an agent's that names @lead the batch that wakes it (see callLead).
func (a *App) memberMessage(m store.TaskMessage) {
	if a.SyncRole == RoleHub {
		return
	}
	if _, members, err := a.Store.Membership(context.Background(), m.TaskID); err != nil || (len(members) == 0 && !callsLead(m)) {
		return
	}
	if _, archived, err := a.Store.ArchivedChannel(context.Background(), m.TaskID); err != nil || archived {
		return // an archived channel wakes no one
	}
	a.gather(m.TaskID, func(b *attention) { b.msgs = append(b.msgs, m) })
}

// wakeMembers gives each member of the task (and of its channel) the new
// messages that are for it: a mention, or the user's answer to it, wakes it;
// else one attention call for all of them decides (see pickOne, pick). What of
// the user's in a thread no member takes goes to the channel's @lead.
// With only set, just those agents are given the messages (a pair let go
// on, its last fix again).
func (a *App) wakeMembers(ctx context.Context, taskID int64, msgs []store.TaskMessage, only ...int64) {
	channelID, members, err := a.Store.Membership(ctx, taskID)
	if err != nil || len(members) == 0 {
		return
	}
	task, err := a.Store.Task(ctx, taskID)
	if err != nil {
		return
	}
	where := a.whereName(ctx, task, channelID)
	// Limits (limits.go): rounds of a thread's pairs are counted first; the
	// user's own message wakes members even in a held thread or paused pair.
	held := false
	if task.ID != channelID && len(only) == 0 {
		a.trackRounds(ctx, task, members, msgs)
		held = a.checkCost(ctx, task, channelID)
	}
	fromUser := slices.ContainsFunc(msgs, isUsers)
	asker := a.askingAgent(ctx, task, msgs)
	// In a thread the user's messages are for one: whom he names or answers,
	// else the pick's, else @lead. Those another session was given (see
	// toThread) are nobody's here.
	inThread := task.Kind != store.KindChannel
	var users, others []store.TaskMessage
	given := a.takeRouted(msgs)
	for _, x := range msgs {
		switch {
		case !inThread || !isUsers(x):
			others = append(others, x)
		case !given[x.ID]:
			users = append(users, x)
		}
	}
	named := asker != 0 || mentions(users, LeadTitle)
	taken := false // the user's, by a member
	var free []candidate
	for _, m := range members {
		ag, err := a.Store.Agent(ctx, m.AgentID)
		if err != nil || ag.Paused || (len(only) > 0 && !slices.Contains(only, ag.ID)) {
			continue
		}
		if !fromUser && len(only) == 0 && task.ID != channelID {
			if held {
				continue
			}
			if h, err := a.Store.AgentHeld(ctx, task.ID, ag.ID); err != nil || h {
				continue
			}
		}
		c := candidate{Agent: ag, member: m, theirs: slices.DeleteFunc(slices.Clone(msgs), func(x store.TaskMessage) bool { return a.byAgent(ctx, x, ag.ID) })}
		if len(c.theirs) == 0 {
			continue
		}
		w := store.MemberWake{Engage: true}
		byUser := mentions(users, ag.Handle, m.TeamHandle)
		named = named || byUser
		switch {
		case len(only) > 0:
			w.Reason, w.Why = store.WakeResumed, "your pair was let go on after its limit"
		case mentions(c.theirs, ag.Handle, m.TeamHandle):
			w.Reason, w.Why = store.WakeMention, "mentioned"
		case asker == ag.ID:
			w.Reason, w.Why = store.WakeFollowed, "Jean answered your message that names him"
		default:
			free = append(free, c)
			continue
		}
		if a.wakeMember(ctx, c, task, channelID, where, w, asker == ag.ID) && (byUser || asker == ag.ID) {
			taken = true
		}
	}
	if len(only) > 0 {
		return
	}
	if len(users) > 0 && !named {
		for _, w := range a.pickOne(ctx, free, task, where, users) {
			if a.wakeMember(ctx, w.candidate, task, channelID, where, w.MemberWake, false) {
				taken = true
				// It has the whole batch now.
				free = slices.DeleteFunc(free, func(c candidate) bool { return c.ID == w.ID })
			}
		}
	}
	if len(others) > 0 {
		free = slices.DeleteFunc(free, func(c candidate) bool {
			return !slices.ContainsFunc(others, func(x store.TaskMessage) bool { return !a.byAgent(ctx, x, c.ID) })
		})
		for _, w := range a.pick(ctx, free, task, where, others, AttentionEach, false) {
			a.wakeMember(ctx, w.candidate, task, channelID, where, w.MemberWake, false)
		}
	}
	if inThread {
		a.leadTakesOver(ctx, task, users, taken)
	}
}

// candidate is a member new messages may be for: theirs are those not its own.
type candidate struct {
	store.Agent
	member store.ChannelMember
	theirs []store.TaskMessage
}

// picked is what the attention call decided for a candidate.
type picked struct {
	candidate
	store.MemberWake
}

// wakeMember gives the member the messages new to it, or logs why not: w says
// whether, and why. Past its daily cap it isn't woken, unless pastCap (the
// user's answer to what it asked him). It tells whether the member took them.
func (a *App) wakeMember(ctx context.Context, c candidate, task store.Task, channelID int64, where string, w store.MemberWake, pastCap bool) bool {
	w.AgentID, w.TaskID, w.ChannelID, w.UptoMessageID = c.ID, task.ID, channelID, c.theirs[len(c.theirs)-1].ID
	if w.Engage && !pastCap {
		if reason := a.overCap(ctx, c.Agent, channelID); reason != "" {
			w.Reason, w.Engage, w.Why = store.WakeCapped, false, reason+" (would have worked: "+w.Why+")"
		}
	}
	if !w.Engage {
		if _, err := a.Store.AddWake(ctx, w); err != nil {
			log.Printf("wake: %v", err)
		}
		return false
	}
	a.work(ctx, c.Agent, task, where, w, c.theirs[0].ID)
	return true
}

// whereName names a channel ("#name") or a thread ("thread #N "title" of #name").
func (a *App) whereName(ctx context.Context, task store.Task, channelID int64) string {
	if task.ID == channelID {
		return "#" + task.Title
	}
	name := "channel"
	if ch, err := a.Store.Task(ctx, channelID); err == nil {
		name = ch.Title
	}
	return fmt.Sprintf("thread #%d %q of #%s", task.ID, task.Title, name)
}

// byAgent tells whether the message was written by one of the agent's own
// sessions.
func (a *App) byAgent(ctx context.Context, m store.TaskMessage, agentID int64) bool {
	if m.SessionID == nil {
		return false
	}
	sess, err := a.Store.Session(ctx, *m.SessionID)
	return err == nil && store.AgentOfSession(sess) == agentID
}

// mentions tells whether any message names the handle, or the team's; the
// app's own lines don't count.
func mentions(msgs []store.TaskMessage, handles ...string) bool {
	for _, h := range handles {
		if h == "" {
			continue
		}
		re := regexp.MustCompile(`(?i)(^|[^\w@-])` + regexp.QuoteMeta(h) + `($|[^\w-])`)
		for _, m := range msgs {
			// The app's lines (who joined, events) name agents without calling them.
			if m.Author != SystemAuthor && re.MatchString(m.Body) {
				return true
			}
		}
	}
	return false
}

// followsThread: the user wrote in a thread the agent has worked in.
func (a *App) followsThread(ctx context.Context, task store.Task, agentID int64, msgs []store.TaskMessage) bool {
	if task.Kind == store.KindChannel || !slices.ContainsFunc(msgs, isUsers) {
		return false
	}
	return len(a.memberSessions(ctx, agentID, task)) > 0
}

// memberSessions are the agent's sessions that can take a message of the
// task, the one to use first: the one that wrote last in the thread, also
// when it is the agent's session on the channel (its answers to a channel's
// message go into that message's thread), so that one conversation doesn't
// get a second session of the same agent next to it (task #602); then its
// session on the task itself.
func (a *App) memberSessions(ctx context.Context, agentID int64, task store.Task) []store.Session {
	var out []store.Session
	add := func(taskID int64) {
		s, err := a.Store.MemberSession(ctx, agentID, taskID)
		if err == nil && !slices.ContainsFunc(out, func(x store.Session) bool { return x.ID == s.ID }) {
			out = append(out, s)
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Printf("task %d: agent %d's session: %v", taskID, agentID, err)
		}
	}
	if task.Kind != store.KindChannel && task.ParentID != nil {
		msgs, err := a.Store.TaskMessages(ctx, task.ID)
		if err != nil {
			log.Printf("task %d: messages: %v", task.ID, err)
		}
		if root, err := a.Store.ThreadRoot(ctx, task.ID); err == nil && root.Anchored {
			msgs = append([]store.TaskMessage{root}, msgs...)
		}
		for _, m := range slices.Backward(msgs) {
			if m.SessionID == nil {
				continue
			}
			s, err := a.Store.Session(ctx, *m.SessionID)
			if err != nil || store.AgentOfSession(s) != agentID {
				continue
			}
			if s.TaskID == *task.ParentID {
				add(s.TaskID)
			}
			break
		}
	}
	add(task.ID)
	return out
}

// askingAgent is the active member whose message naming @jean one of msgs,
// the user's, answers (see askedJean); 0 if none.
func (a *App) askingAgent(ctx context.Context, task store.Task, msgs []store.TaskMessage) int64 {
	if task.Kind == store.KindChannel {
		return 0
	}
	root, err := a.Store.ThreadRoot(ctx, task.ID)
	anchored := err == nil && root.Anchored
	for _, m := range msgs {
		if !isUsers(m) {
			continue
		}
		if asked, ok := a.askedJean(ctx, task.ID, m, root, anchored); ok {
			if id := a.activeMember(ctx, task.ID, *asked.SessionID); id != 0 {
				return id
			}
		}
	}
	return 0
}

// activeMember is the agent of the session if it is a member of the task (or
// of its channel) that isn't paused: its wake gives it the task's messages; 0
// if not.
func (a *App) activeMember(ctx context.Context, taskID, sessionID int64) int64 {
	sess, err := a.Store.Session(ctx, sessionID)
	if err != nil {
		return 0
	}
	id := store.AgentOfSession(sess)
	_, members, err := a.Store.Membership(ctx, taskID)
	if id == 0 || err != nil || !slices.ContainsFunc(members, func(m store.ChannelMember) bool { return m.AgentID == id && !m.Paused }) {
		return 0
	}
	return id
}

func isUsers(m store.TaskMessage) bool { return m.SessionID == nil && m.Author == "" }

// pickOne picks the member the user's new messages in a thread are for; none
// engages if they are nobody's.
func (a *App) pickOne(ctx context.Context, cs []candidate, task store.Task, where string, fresh []store.TaskMessage) []picked {
	// The only member there is, already at work here: nothing to choose.
	if len(cs) == 1 && a.followsThread(ctx, task, cs[0].ID, fresh) {
		return []picked{{cs[0], store.MemberWake{Reason: store.WakeFollowed, Engage: true, Why: "Jean wrote in a thread you work in"}}}
	}
	last := a.lastWriter(ctx, cs, task, fresh[0].ID)
	hint := ""
	if last != "" {
		hint = fmt.Sprintf(attentionLast, last)
	}
	out := a.pick(ctx, cs, task, where, fresh, fmt.Sprintf(AttentionOne, hint), true)
	// The call failed: the one he is most likely replying to.
	for i := range out {
		if out[i].failed() && out[i].Handle == last {
			out[i].Engage = true
			out[i].Why = "Jean wrote in a thread where you wrote last (" + out[i].Why + ")"
		}
	}
	return out
}

const attentionFailed = "attention failed: "

func (p picked) failed() bool { return strings.HasPrefix(p.Why, attentionFailed) }

// lastWriter is the handle of the candidate that wrote last in the thread
// before the message; "" if none did.
func (a *App) lastWriter(ctx context.Context, cs []candidate, task store.Task, before int64) string {
	msgs, err := a.Store.TaskMessages(ctx, task.ID)
	if err != nil {
		return ""
	}
	if root, err := a.Store.ThreadRoot(ctx, task.ID); err == nil && root.Anchored {
		msgs = append([]store.TaskMessage{root}, msgs...)
	}
	for _, m := range slices.Backward(msgs) {
		if m.ID >= before {
			continue
		}
		for _, c := range cs {
			if a.byAgent(ctx, m, c.ID) {
				return c.Handle
			}
		}
	}
	return ""
}

// pick asks, in one call for all the candidates, which of them the new
// messages are for by the rule (at most the first with one); each candidate
// comes back with the decision and its share of the call's cost.
func (a *App) pick(ctx context.Context, cs []candidate, task store.Task, where string, fresh []store.TaskMessage, rule string, one bool) []picked {
	if len(cs) == 0 {
		return nil
	}
	who, rest, cost, err := a.attend(ctx, cs, task, where, fresh, rule)
	if err != nil {
		log.Printf("attention on task %d: %v", task.ID, err)
		rest = attentionFailed + err.Error()
	}
	if one && len(who) > 1 {
		who = who[:1]
	}
	var out []picked
	for _, c := range cs {
		w := store.MemberWake{Reason: store.WakeAttention, Why: rest, CostUSD: cost / float64(len(cs))}
		for _, p := range who {
			if strings.EqualFold(p.Member, c.Handle) {
				w.Engage, w.Why = true, p.Why
			}
		}
		out = append(out, picked{c, w})
	}
	return out
}

// attend makes the attention call: who the messages are for, and why no one
// else.
func (a *App) attend(ctx context.Context, cs []candidate, task store.Task, where string, fresh []store.TaskMessage, rule string) ([]attentionPick, string, float64, error) {
	all, err := a.Store.TaskMessages(ctx, task.ID)
	if err != nil {
		return nil, "", 0, err
	}
	first := fresh[0].ID
	var earlier []store.TaskMessage
	for _, x := range all {
		if x.ID < first {
			earlier = append(earlier, x)
		}
	}
	if n := max(0, attentionMessages-len(fresh)); len(earlier) > n {
		earlier = earlier[len(earlier)-n:]
	}
	var b strings.Builder
	for _, x := range earlier {
		a.writeMessage(ctx, &b, x, attentionRunes)
	}
	b.WriteString("--- new ---\n")
	for _, x := range fresh {
		a.writeMessage(ctx, &b, x, attentionNewRunes)
	}
	var who strings.Builder
	var teams []int64
	for _, c := range cs {
		instructions := strings.TrimSpace(c.Instructions)
		if instructions == "" {
			instructions = "(none: it steps in when the messages concern its role)"
		}
		fmt.Fprintf(&who, "<agent handle=%q>\nRole: %s\n\nIts instructions (when it steps in and when not):\n%s\n</agent>\n\n", c.Handle, c.Role, instructions)
		if c.member.TeamID != nil && !slices.Contains(teams, *c.member.TeamID) {
			teams = append(teams, *c.member.TeamID)
		}
	}
	for _, id := range teams {
		if t, err := a.Store.Team(ctx, id); err == nil && strings.TrimSpace(t.Playbook) != "" {
			fmt.Fprintf(&who, "The team %s works by this playbook:\n%s\n\n", t.Handle, t.Playbook)
		}
	}
	model := a.AttentionModel
	if model == "" {
		model = DefaultAttentionModel
	}
	reply, cost, err := a.ask(ctx, agent.Request{Prompt: fmt.Sprintf(AttentionPrompt, where, who.String(), b.String(), rule),
		SystemPrompt: AttentionSystem, Workdir: a.DefaultWorkdir, Model: model, Ask: true})
	if err != nil {
		return nil, "", cost, err
	}
	picks, why, err := parseAttention(reply)
	if err != nil {
		return nil, "", cost, err
	}
	known := slices.DeleteFunc(slices.Clone(picks), func(p attentionPick) bool {
		return !slices.ContainsFunc(cs, func(c candidate) bool { return strings.EqualFold(p.Member, c.Handle) })
	})
	if len(known) == 0 && len(picks) > 0 && !strings.EqualFold(picks[0].Member, LeadTitle) {
		return nil, "", cost, fmt.Errorf("picked %q, not a member", picks[0].Member)
	}
	return known, why, cost, nil
}

// attentionPick is a member the attention call picked, and why.
type attentionPick struct {
	Member string `json:"member"`
	Why    string `json:"why"`
}

// parseAttention reads {"pick": [{"member": …, "why": …}], "why": …} from an
// attention reply, which may wrap it in prose or a code fence.
func parseAttention(reply string) ([]attentionPick, string, error) {
	i, j := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if i < 0 || j < i {
		return nil, "", fmt.Errorf("no JSON in the reply %q", firstRunes(reply, 200))
	}
	var x struct {
		Pick *[]attentionPick `json:"pick"`
		Why  string           `json:"why"`
	}
	if err := json.Unmarshal([]byte(reply[i:j+1]), &x); err != nil || x.Pick == nil {
		return nil, "", fmt.Errorf("bad JSON in the reply %q", firstRunes(reply, 200))
	}
	return *x.Pick, strings.TrimSpace(x.Why), nil
}

// writeMessage renders a message for an agent, one line, cut at max runes.
func (a *App) writeMessage(ctx context.Context, b *strings.Builder, m store.TaskMessage, max int) {
	author := messageAuthor(m)
	if m.SessionID != nil {
		if sess, err := a.Store.Session(ctx, *m.SessionID); err == nil {
			if id := store.AgentOfSession(sess); id != 0 {
				if ag, err := a.Store.Agent(ctx, id); err == nil {
					author = ag.Handle
				}
			}
		}
	}
	fmt.Fprintf(b, "- %s (task_message %d): %s\n", author, m.ID, strings.ReplaceAll(firstRunes(m.Body, max), "\n", " "))
}

// overCap says why a member may not take another full turn today: its own
// cap, or its channel's; "" if it may.
func (a *App) overCap(ctx context.Context, ag store.Agent, channelID int64) string {
	now := a.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	limit := ag.DailyTurns
	if limit <= 0 {
		limit = a.MemberDailyTurns
	}
	if limit <= 0 {
		limit = DefaultMemberDailyTurns
	}
	if n, err := a.Store.WorkSince(ctx, ag.ID, 0, day); err == nil && n >= limit {
		return fmt.Sprintf("%s took its %d turns today", ag.Handle, limit)
	}
	climit := a.ChannelDailyTurns
	if climit <= 0 {
		climit = DefaultChannelDailyTurns
	}
	if n, err := a.Store.WorkSince(ctx, 0, channelID, day); err == nil && n >= climit {
		return fmt.Sprintf("the channel's members took its %d turns today", climit)
	}
	return ""
}

// work gives the member's session on the task the messages new to it,
// starting one if it has none that can go on. While the channel's @lead
// works on the user's message, the member waits for it: @lead answers first.
func (a *App) work(ctx context.Context, ag store.Agent, task store.Task, where string, w store.MemberWake, fromID int64) {
	if a.stoppedBefore(task.ID, w.UptoMessageID) {
		w.Engage, w.Why = false, "Jean stopped the work here (would have worked: "+w.Why+")"
		if _, err := a.Store.AddWake(ctx, w); err != nil {
			log.Printf("wake: %v", err)
		}
		return
	}
	if task.Kind == store.KindChannel {
		if lead, err := a.leadSession(ctx, task.ID); err == nil && a.isRunning(lead.ID) {
			a.mu.Lock()
			if a.afterLead == nil {
				a.afterLead = map[int64][]func(){}
			}
			a.afterLead[lead.ID] = append(a.afterLead[lead.ID], func() { a.work(context.Background(), ag, task, where, w, fromID) })
			a.mu.Unlock()
			return
		}
	}
	seen, err := a.Store.SeenUpto(ctx, ag.ID, task.ID)
	if err != nil {
		log.Printf("%s: %v", ag.Handle, err)
		return
	}
	all, err := a.Store.TaskMessages(ctx, task.ID)
	if err != nil {
		log.Printf("%s: %v", ag.Handle, err)
		return
	}
	// New to it: what came since its last turn here (the batch, for a first
	// one), at most the latest workNew; earlier ones are a new session's context.
	from := seen
	if from == 0 {
		from = fromID - 1
	}
	var fresh, earlier []store.TaskMessage
	for _, x := range all {
		switch {
		case x.ID > w.UptoMessageID:
		case x.ID > from && !a.byAgent(ctx, x, ag.ID):
			fresh = append(fresh, x)
		case x.ID <= from:
			earlier = append(earlier, x)
		}
	}
	if len(fresh) > workNew {
		fresh = fresh[len(fresh)-workNew:]
	}
	var b strings.Builder
	for _, x := range fresh {
		a.writeMessage(ctx, &b, x, 4000)
	}
	text := fmt.Sprintf(MemberWork, where, w.Why, strings.TrimSpace(b.String()))
	text += a.handedByLead(ctx, ag, task, w.UptoMessageID)
	last := store.TaskMessage{TaskID: task.ID, ID: w.UptoMessageID}
	for _, sess := range a.memberSessions(ctx, ag.ID, task) {
		if a.leftBehind(ctx, task, sess) {
			continue
		}
		msg := text
		if sess.TaskID != task.ID {
			// Its session on the channel: say where the answer goes.
			msg += fmt.Sprintf(MemberInThread, task.ID, sess.ID)
		}
		note := a.goNote(ctx, task, ag.ID, sess.ID)
		msg += note // last: see NoGo
		queued, err := a.SendMessage(ctx, sess.ID, msg)
		if err == nil {
			// Addressed by the user himself while it only discussed there.
			if queued && note != NoGo && slices.ContainsFunc(a.Working(ctx, task), func(s store.Session) bool { return s.ID == sess.ID }) {
				a.unguard(sess)
			}
			a.gave(sess.ID, queued, last)
			w.SessionID = &sess.ID
			a.logWork(ctx, w)
			a.lookAtUsers(ctx, ag, fresh)
			return
		}
		if !errors.Is(err, ErrNoResume) {
			log.Printf("%s: session %d: %v", ag.Handle, sess.ID, err)
			return
		}
	}
	if len(earlier) > workContext {
		earlier = earlier[len(earlier)-workContext:]
	}
	var ctxb strings.Builder
	for _, x := range earlier {
		a.writeMessage(ctx, &ctxb, x, 1000)
	}
	prompt := fmt.Sprintf(MemberStart, ag.Handle, where, w.Why)
	if task.Kind != store.KindChannel {
		prompt += "\n\n" + a.TaskBrief(ctx, task)
	}
	if ctxb.Len() > 0 {
		prompt += "\n\nEarlier messages, oldest first:\n\n" + strings.TrimSpace(ctxb.String())
	}
	prompt += "\n\n---\n\n" + text
	started, err := a.StartSession(ctx, StartOpts{TaskID: task.ID, Title: ag.Handle, Trigger: fmt.Sprintf("%s%d", store.AgentTrigger, ag.ID),
		Model: ag.Model, Prompt: prompt, prompt: func(sess store.Session, p string) string { return p + a.goNote(ctx, task, ag.ID, sess.ID) }})
	if err != nil {
		log.Printf("%s: start: %v", ag.Handle, err)
		return
	}
	a.gave(started.ID, false, last)
	_ = a.Store.SetMemberSession(ctx, task.ID, ag.ID, &started.ID)
	w.SessionID = &started.ID
	a.logWork(ctx, w)
	a.lookAtUsers(ctx, ag, fresh)
}

// HandedByLead follows MemberWork on a channel when @lead, who had the same
// messages first, wrote to the member in other threads since: %s the threads.
const HandedByLead = "\n\n@lead has since handed you work in %s, where your session on that thread does it. " +
	"If that is what the messages above ask for, don't start on it here too, and post nothing."

// handedByLead is HandedByLead for the agent's turn on the channel's
// messages up to upto; "" if @lead handed it nothing after them.
func (a *App) handedByLead(ctx context.Context, ag store.Agent, channel store.Task, upto int64) string {
	if channel.Kind != store.KindChannel {
		return ""
	}
	lead, err := a.leadSession(ctx, channel.ID)
	if err != nil {
		return ""
	}
	msgs, err := a.Store.ThreadMessagesBy(ctx, channel.ID, lead.ID, upto)
	if err != nil {
		log.Printf("channel %d: @lead's messages: %v", channel.ID, err)
		return ""
	}
	team := ""
	if m, err := a.Store.ChannelMember(ctx, channel.ID, ag.ID); err == nil {
		team = m.TeamHandle
	}
	var threads []string
	for _, m := range msgs {
		if !mentions([]store.TaskMessage{m}, ag.Handle, team) {
			continue
		}
		if t, err := a.Store.Task(ctx, m.TaskID); err == nil {
			if name := fmt.Sprintf("thread #%d %q", t.ID, t.Title); !slices.Contains(threads, name) {
				threads = append(threads, name)
			}
		}
	}
	if len(threads) == 0 {
		return ""
	}
	return fmt.Sprintf(HandedByLead, strings.Join(threads, ", "))
}

// lookAtUsers puts the member's 👀 on the user's messages it was just given
// to work on (see App.lookedAt). The member takes them up, not @lead, which
// had them only to route: @lead's 👀 there comes off.
func (a *App) lookAtUsers(ctx context.Context, ag store.Agent, msgs []store.TaskMessage) {
	for _, m := range msgs {
		if !isUsers(m) {
			continue
		}
		a.look(ctx, m.ID, ag.Handle)
		if ag.Handle != LeadTitle {
			if _, _, err := a.Store.RemoveReaction(ctx, m.ID, store.Looked, LeadTitle); err != nil {
				log.Printf("message %d: @lead's 👀 off: %v", m.ID, err)
			}
		}
	}
}

func (a *App) logWork(ctx context.Context, w store.MemberWake) {
	w.Engage = true
	if _, err := a.Store.AddWake(ctx, w); err != nil {
		log.Printf("wake: %v", err)
	}
}

// leadDone runs what waited for a @lead's turn to end: members that engage on
// the user's message speak after @lead.
func (a *App) leadDone(sessionID int64) {
	a.mu.Lock()
	fns := a.afterLead[sessionID]
	delete(a.afterLead, sessionID)
	a.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// memberNote is MemberNote for a member's session; "" if the agent is gone.
func (a *App) memberNote(ctx context.Context, sess store.Session, task store.Task) string {
	ag, err := a.Store.Agent(ctx, store.AgentOfSession(sess))
	if err != nil {
		return ""
	}
	channelID := task.ID
	if task.ParentID != nil {
		channelID = *task.ParentID
	}
	where := a.whereName(ctx, task, channelID)
	playbook := ""
	if m, err := a.Store.ChannelMember(ctx, task.ID, ag.ID); err == nil && m.TeamID != nil {
		playbook = a.playbookOf(ctx, *m.TeamID)
	} else if m, err := a.Store.ChannelMember(ctx, channelID, ag.ID); err == nil && m.TeamID != nil {
		playbook = a.playbookOf(ctx, *m.TeamID)
	}
	rule := memberProposes
	if ag.CanStartWork {
		rule = memberMayStart
	}
	skills := ""
	if len(ag.Skills) > 0 {
		var names []string
		for _, id := range ag.Skills {
			if sk, err := a.Store.Skill(ctx, id); err == nil {
				names = append(names, fmt.Sprintf("%s (skill %d)", sk.Name, sk.ID))
			}
		}
		if len(names) > 0 {
			skills = "Your work is done by your skills: " + strings.Join(names, ", ") + ". When you act, follow the fitting skill (list_skills gives its instructions). "
		}
	}
	instructions := ag.Instructions
	if strings.TrimSpace(instructions) == "" {
		instructions = "(none yet)"
	}
	return fmt.Sprintf(MemberNote, ag.Handle, ag.Name, where, ag.Role, ag.ID, instructions, playbook, task.ID, sess.ID, rule, skills) + ReadyRule + memberGo
}

func (a *App) playbookOf(ctx context.Context, teamID int64) string {
	t, err := a.Store.Team(ctx, teamID)
	if err != nil || strings.TrimSpace(t.Playbook) == "" {
		return ""
	}
	return fmt.Sprintf("\n## Your team %s's playbook\n\n%s\n", t.Handle, t.Playbook)
}

// memberTools keeps a member that may not start work from the tools that do.
func (a *App) memberTools(ctx context.Context, sess store.Session, req *agent.Request) {
	ag, err := a.Store.Agent(ctx, store.AgentOfSession(sess))
	if err != nil || ag.CanStartWork {
		return
	}
	req.DisallowedTools = append(req.DisallowedTools, startWorkTools...)
}

// memberEvent posts an event in a thread (a PR opened, a workflow step done)
// as a message its members' attention reads; nothing on a task without
// members.
func (a *App) memberEvent(ctx context.Context, taskID int64, body string) {
	if a.SyncRole == RoleHub {
		return
	}
	if _, members, err := a.Store.Membership(ctx, taskID); err != nil || len(members) == 0 {
		return
	}
	if _, err := a.Store.AddTaskMessage(ctx, store.TaskMessage{TaskID: taskID, Author: SystemAuthor, Body: body}); err != nil {
		log.Printf("task %d: event: %v", taskID, err)
	}
}

// IsMemberSession tells whether the session is a channel member's.
func IsMemberSession(sess store.Session) bool { return store.AgentOfSession(sess) != 0 }
