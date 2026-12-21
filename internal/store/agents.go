package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Agents as channel members (channels phase 5, docs/channels.md): agents
// described like employees (handle, role, instructions, model, skills),
// teams of them, and which channels and threads they are members of.

// LeadAgentID is @lead's agent, the router of every channel: made by the
// migration with the same id on every node; it can't be renamed or deleted.
const (
	LeadAgentID = 1
	LeadHandle  = "@lead"
	// JeanHandle is the user's handle: a member of every channel and thread
	// as the user, listed (see the members API) but never stored, woken or
	// removed.
	JeanHandle = "@jean"
)

// errJeanMember refuses to invite or remove the user as an agent.
var errJeanMember = AgentError{JeanHandle + " is the user, not an agent"}

// isJean reports whether the handle names the user.
func isJean(handle string) bool {
	h := strings.ToLower(strings.TrimSpace(handle))
	return strings.TrimPrefix(h, "@") == "jean"
}

// AgentTrigger marks a member's sessions: "agent:<id>".
const AgentTrigger = "agent:"

// MaxHandle bounds a handle's length, the @ included.
const MaxHandle = 40

// DefaultMaxRounds is a pair's soft limit of rounds in a thread unless the
// agent, its team or the channel sets one.
const DefaultMaxRounds = 3

// Handles nobody can take: @lead is the router's, the rest mean people or
// everyone.
var reservedHandles = []string{JeanHandle, "@channel", "@here", "@everyone"}

var handleRE = regexp.MustCompile(`^@[a-z0-9]+(-[a-z0-9]+)*$`)

// ErrHandleTaken: another agent or team has the handle.
var ErrHandleTaken = errors.New("an agent or a team already has this handle")

// AgentError is an agent, team, member or proposal request that breaks a
// rule (a 400).
type AgentError struct{ Msg string }

func (e AgentError) Error() string { return e.Msg }

// NormalizeHandle makes "Reviewer", "@Reviewer " and "@reviewer" the same
// handle, and checks it.
func NormalizeHandle(h string) (string, error) {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.Join(strings.FieldsFunc(h, func(r rune) bool { return r == ' ' || r == '_' }), "-")
	if !strings.HasPrefix(h, "@") {
		h = "@" + h
	}
	if len(h) > MaxHandle || !handleRE.MatchString(h) {
		return "", AgentError{fmt.Sprintf("a handle is @ and lowercase letters, digits and single dashes, at most %d characters: %q", MaxHandle, h)}
	}
	if slices.Contains(reservedHandles, h) {
		return "", AgentError{fmt.Sprintf("%s is reserved", h)}
	}
	return h, nil
}

// Agent is a member channels can have.
type Agent struct {
	ID           int64     `json:"id"`
	Handle       string    `json:"handle"`
	Name         string    `json:"name"`
	Role         string    `json:"role"`         // one line: their job
	Instructions string    `json:"instructions"` // Markdown: how they work, when they step in
	Model        string    `json:"model"`        // empty: the CLI's default
	Skills       []int64   `json:"skills"`       // skill ids they may run
	CanStartWork bool      `json:"can_start_work"`
	Paused       bool      `json:"paused"`      // nowhere woken
	MaxRounds    int       `json:"max_rounds"`  // soft limit of rounds a pair; 0: the default
	DailyTurns   int       `json:"daily_turns"` // full turns a day; 0: the default
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	// Revision is the id of the latest revision.
	Revision int64 `json:"revision"`
	// Stats, in lists: channels and threads it is in, its sessions, their
	// cost (attention calls included).
	Channels int     `json:"channels"`
	Sessions int     `json:"sessions"`
	CostUSD  float64 `json:"cost_usd"`
}

// AgentRevision is one version of an agent: its fields when it was saved.
type AgentRevision struct {
	ID        int64     `json:"id"`
	AgentID   int64     `json:"agent_id"`
	Agent     Agent     `json:"agent"`
	Source    string    `json:"source"` // user, agent (a confirmed proposal), restore
	SessionID *int64    `json:"session_id"`
	CreatedAt time.Time `json:"created_at"`
}

// Sources of an agent revision.
const (
	AgentByUser     = "user"
	AgentByProposal = "proposal"
	AgentByRestore  = "restore"
	AgentByFile     = "file" // read from its file in agents_dir
)

const agentCols = `a.id, a.handle, a.name, a.role, a.instructions, a.model, a.skills, a.can_start_work, a.paused, a.max_rounds,
	a.daily_turns, a.created_at, a.updated_at, COALESCE((SELECT MAX(r.id) FROM agent_revisions r WHERE r.agent_id = a.id), 0),
	(SELECT COUNT(*) FROM channel_members m WHERE m.agent_id = a.id),
	(SELECT COUNT(*) FROM sessions x WHERE x.trigger = 'agent:' || a.id),
	COALESCE((SELECT SUM(x.cost_usd) FROM sessions x WHERE x.trigger = 'agent:' || a.id), 0) +
		COALESCE((SELECT SUM(w.cost_usd) FROM member_wakes w WHERE w.agent_id = a.id), 0)`

func scanAgent(sc interface{ Scan(...any) error }) (Agent, error) {
	var x Agent
	var skills string
	var created, updated int64
	err := sc.Scan(&x.ID, &x.Handle, &x.Name, &x.Role, &x.Instructions, &x.Model, &skills, &x.CanStartWork, &x.Paused, &x.MaxRounds,
		&x.DailyTurns, &created, &updated, &x.Revision, &x.Channels, &x.Sessions, &x.CostUSD)
	if err != nil {
		return x, err
	}
	x.Skills = []int64{}
	if skills != "" {
		_ = json.Unmarshal([]byte(skills), &x.Skills)
	}
	x.CreatedAt, x.UpdatedAt = fromMillis(created), fromMillis(updated)
	return x, nil
}

func (s *Store) queryAgents(ctx context.Context, q *sql.Tx, where string, args ...any) ([]Agent, error) {
	query := `SELECT ` + agentCols + ` FROM agents a ` + where
	var rows *sql.Rows
	var err error
	if q != nil {
		rows, err = q.QueryContext(ctx, query, args...)
	} else {
		rows, err = s.db.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		x, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Agents lists the agents by handle, @lead first.
func (s *Store) Agents(ctx context.Context) ([]Agent, error) {
	return s.queryAgents(ctx, nil, `ORDER BY a.id != 1, a.handle`)
}

// Agent is one agent.
func (s *Store) Agent(ctx context.Context, id int64) (Agent, error) {
	return s.agentTx(ctx, nil, `WHERE a.id = ?`, id)
}

// AgentByHandle is the agent with the handle (normalized).
func (s *Store) AgentByHandle(ctx context.Context, handle string) (Agent, error) {
	h, err := NormalizeHandle(handle)
	if err != nil {
		return Agent{}, err
	}
	return s.agentTx(ctx, nil, `WHERE a.handle = ?`, h)
}

func (s *Store) agentTx(ctx context.Context, tx *sql.Tx, where string, args ...any) (Agent, error) {
	xs, err := s.queryAgents(ctx, tx, where, args...)
	if err != nil {
		return Agent{}, err
	}
	if len(xs) == 0 {
		return Agent{}, ErrNotFound
	}
	return xs[0], nil
}

// checkAgent normalizes and checks an agent's fields for saving.
func checkAgent(a *Agent) error {
	if a.ID != LeadAgentID || a.Handle != LeadHandle {
		h, err := NormalizeHandle(a.Handle)
		if err != nil {
			return err
		}
		a.Handle = h
	}
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		a.Name = strings.TrimPrefix(a.Handle, "@")
	}
	a.Role = strings.TrimSpace(a.Role)
	a.Instructions = strings.TrimSpace(a.Instructions)
	a.Model = strings.TrimSpace(a.Model)
	if a.Skills == nil {
		a.Skills = []int64{}
	}
	if a.MaxRounds < 0 || a.DailyTurns < 0 {
		return AgentError{"max_rounds and daily_turns are 0 (the default) or more"}
	}
	return nil
}

// handleFree fails with ErrHandleTaken if an agent (other than agentID) or
// a team (other than teamID) has the handle.
func handleFree(ctx context.Context, tx *sql.Tx, handle string, agentID, teamID int64) error {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM agents WHERE handle = ?1 AND id != ?2) +
		(SELECT COUNT(*) FROM teams WHERE handle = ?1 AND id != ?3)`, handle, agentID, teamID).Scan(&n)
	if err == nil && n > 0 {
		err = fmt.Errorf("%s: %w", handle, ErrHandleTaken)
	}
	return err
}

func checkSkills(ctx context.Context, tx *sql.Tx, ids []int64) error {
	for _, id := range ids {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM skills WHERE id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return AgentError{fmt.Sprintf("unknown skill %d", id)}
		}
	}
	return nil
}

// CreateAgent adds an agent and its first revision.
func (s *Store) CreateAgent(ctx context.Context, a Agent, source string, sessionID *int64) (Agent, error) {
	a.ID = 0
	if err := checkAgent(&a); err != nil {
		return Agent{}, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := handleFree(ctx, tx, a.Handle, 0, 0); err != nil {
			return err
		}
		if err := checkSkills(ctx, tx, a.Skills); err != nil {
			return err
		}
		skills, _ := json.Marshal(a.Skills)
		now := s.ts()
		var err error
		id, err = s.insertTx(ctx, tx, "agents", `INSERT INTO agents (id, handle, name, role, instructions, model, skills, can_start_work,
			paused, max_rounds, daily_turns, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Handle, a.Name, a.Role, a.Instructions, a.Model, string(skills), boolInt(a.CanStartWork), boolInt(a.Paused),
			a.MaxRounds, a.DailyTurns, now, now)
		if err != nil {
			return err
		}
		return s.addAgentRevision(ctx, tx, id, source, sessionID)
	})
	if err != nil {
		return Agent{}, err
	}
	s.agentsChanged()
	return s.Agent(ctx, id)
}

// UpdateAgent saves all of an agent's fields as a new revision; nothing
// changes (and no revision is made) when they are the same. @lead keeps its
// handle.
func (s *Store) UpdateAgent(ctx context.Context, a Agent, source string, sessionID *int64) (Agent, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error { return s.updateAgentTx(ctx, tx, a, source, sessionID) })
	if err != nil {
		return Agent{}, err
	}
	s.agentsChanged()
	return s.Agent(ctx, a.ID)
}

func (s *Store) updateAgentTx(ctx context.Context, tx *sql.Tx, a Agent, source string, sessionID *int64) error {
	old, err := s.agentTx(ctx, tx, `WHERE a.id = ?`, a.ID)
	if err != nil {
		return err
	}
	if a.ID == LeadAgentID {
		if h, _ := NormalizeHandle(a.Handle); a.Handle != LeadHandle && h != LeadHandle {
			return AgentError{"@lead keeps its handle"}
		}
		a.Handle = LeadHandle
	}
	if err := checkAgent(&a); err != nil {
		return err
	}
	if sameAgent(old, a) {
		return nil
	}
	if err := handleFree(ctx, tx, a.Handle, a.ID, 0); err != nil {
		return err
	}
	if err := checkSkills(ctx, tx, a.Skills); err != nil {
		return err
	}
	skills, _ := json.Marshal(a.Skills)
	_, err = tx.ExecContext(ctx, `UPDATE agents SET handle = ?, name = ?, role = ?, instructions = ?, model = ?, skills = ?,
		can_start_work = ?, paused = ?, max_rounds = ?, daily_turns = ?, updated_at = ? WHERE id = ?`,
		a.Handle, a.Name, a.Role, a.Instructions, a.Model, string(skills), boolInt(a.CanStartWork), boolInt(a.Paused),
		a.MaxRounds, a.DailyTurns, s.ts(), a.ID)
	if err != nil {
		return err
	}
	return s.addAgentRevision(ctx, tx, a.ID, source, sessionID)
}

// sameAgent tells whether saving b over a changes nothing.
func sameAgent(a, b Agent) bool {
	return a.Handle == b.Handle && a.Name == b.Name && a.Role == b.Role && a.Instructions == b.Instructions && a.Model == b.Model &&
		slices.Equal(a.Skills, b.Skills) && a.CanStartWork == b.CanStartWork && a.Paused == b.Paused &&
		a.MaxRounds == b.MaxRounds && a.DailyTurns == b.DailyTurns
}

// agentSnapshot is what a revision keeps of an agent.
func agentSnapshot(a Agent) Agent {
	return Agent{ID: a.ID, Handle: a.Handle, Name: a.Name, Role: a.Role, Instructions: a.Instructions, Model: a.Model, Skills: a.Skills,
		CanStartWork: a.CanStartWork, Paused: a.Paused, MaxRounds: a.MaxRounds, DailyTurns: a.DailyTurns}
}

func (s *Store) addAgentRevision(ctx context.Context, tx *sql.Tx, id int64, source string, sessionID *int64) error {
	a, err := s.agentTx(ctx, tx, `WHERE a.id = ?`, id)
	if err != nil {
		return err
	}
	snap, _ := json.Marshal(agentSnapshot(a))
	if source == "" {
		source = AgentByUser
	}
	_, err = s.insertTx(ctx, tx, "agent_revisions", `INSERT INTO agent_revisions (id, agent_id, snapshot, source, session_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, id, string(snap), source, sessionID, s.ts())
	return err
}

// AgentRevisions lists an agent's revisions, newest first.
func (s *Store) AgentRevisions(ctx context.Context, agentID int64) ([]AgentRevision, error) {
	if _, err := s.Agent(ctx, agentID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, agent_id, snapshot, source, session_id, created_at FROM agent_revisions
		WHERE agent_id = ? ORDER BY id DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentRevision{}
	for rows.Next() {
		var r AgentRevision
		var snap string
		var sess sql.NullInt64
		var created int64
		if err := rows.Scan(&r.ID, &r.AgentID, &snap, &r.Source, &sess, &created); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(snap), &r.Agent)
		if r.Agent.Skills == nil {
			r.Agent.Skills = []int64{}
		}
		r.SessionID, r.CreatedAt = fromNullID(sess), fromMillis(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// RestoreAgentRevision makes the agent what the revision kept, as a new
// revision.
func (s *Store) RestoreAgentRevision(ctx context.Context, agentID, revisionID int64) (Agent, error) {
	var snap string
	err := s.db.QueryRowContext(ctx, `SELECT snapshot FROM agent_revisions WHERE id = ? AND agent_id = ?`, revisionID, agentID).Scan(&snap)
	if errors.Is(err, sql.ErrNoRows) {
		return Agent{}, ErrNotFound
	}
	if err != nil {
		return Agent{}, err
	}
	var a Agent
	if err := json.Unmarshal([]byte(snap), &a); err != nil {
		return Agent{}, err
	}
	a.ID = agentID
	// Skills deleted since are left out.
	a.Skills = slices.DeleteFunc(a.Skills, func(id int64) bool {
		_, err := s.Skill(ctx, id)
		return err != nil
	})
	return s.UpdateAgent(ctx, a, AgentByRestore, nil)
}

// DeleteAgent removes an agent from everywhere; @lead stays.
func (s *Store) DeleteAgent(ctx context.Context, id int64) error {
	if id == LeadAgentID {
		return AgentError{"@lead can't be deleted"}
	}
	err := affected(s.db.ExecContext(ctx, `DELETE FROM agents WHERE id = ?`, id))
	if err == nil {
		s.agentsChanged()
	}
	return err
}

// ---- teams ----

// Team is a named group of agents with a playbook, invited at once.
type Team struct {
	ID        int64     `json:"id"`
	Handle    string    `json:"handle"`
	Name      string    `json:"name"`
	Playbook  string    `json:"playbook"`   // Markdown: who does what, in roughly which order
	MaxRounds int       `json:"max_rounds"` // soft limit of its pairs; 0: the agents' or the default
	Agents    []int64   `json:"agents"`     // in the playbook's order
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) queryTeams(ctx context.Context, where string, args ...any) ([]Team, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, handle, name, playbook, max_rounds, created_at, updated_at FROM teams `+where, args...)
	if err != nil {
		return nil, err
	}
	out := []Team{}
	for rows.Next() {
		var t Team
		var created, updated int64
		if err := rows.Scan(&t.ID, &t.Handle, &t.Name, &t.Playbook, &t.MaxRounds, &created, &updated); err != nil {
			rows.Close()
			return nil, err
		}
		t.CreatedAt, t.UpdatedAt = fromMillis(created), fromMillis(updated)
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Agents, err = s.int64s(ctx, `SELECT agent_id FROM team_members WHERE team_id = ? ORDER BY position, agent_id`, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) int64s(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Teams lists the teams by handle.
func (s *Store) Teams(ctx context.Context) ([]Team, error) {
	return s.queryTeams(ctx, `ORDER BY handle`)
}

// Team is one team.
func (s *Store) Team(ctx context.Context, id int64) (Team, error) {
	ts, err := s.queryTeams(ctx, `WHERE id = ?`, id)
	if err == nil && len(ts) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Team{}, err
	}
	return ts[0], nil
}

// TeamByHandle is the team with the handle (normalized).
func (s *Store) TeamByHandle(ctx context.Context, handle string) (Team, error) {
	h, err := NormalizeHandle(handle)
	if err != nil {
		return Team{}, err
	}
	ts, err := s.queryTeams(ctx, `WHERE handle = ?`, h)
	if err == nil && len(ts) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Team{}, err
	}
	return ts[0], nil
}

// SaveTeam creates a team (ID 0) or replaces one's fields and agents.
func (s *Store) SaveTeam(ctx context.Context, t Team) (Team, error) {
	h, err := NormalizeHandle(t.Handle)
	if err != nil {
		return Team{}, err
	}
	t.Handle = h
	if h == LeadHandle {
		return Team{}, AgentError{"@lead is an agent"}
	}
	t.Name, t.Playbook = strings.TrimSpace(t.Name), strings.TrimSpace(t.Playbook)
	if t.Name == "" {
		t.Name = strings.TrimPrefix(h, "@")
	}
	if t.MaxRounds < 0 {
		return Team{}, AgentError{"max_rounds is 0 (the default) or more"}
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := handleFree(ctx, tx, t.Handle, 0, t.ID); err != nil {
			return err
		}
		now := s.ts()
		if t.ID == 0 {
			var err error
			t.ID, err = s.insertTx(ctx, tx, "teams", `INSERT INTO teams (id, handle, name, playbook, max_rounds, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, t.Handle, t.Name, t.Playbook, t.MaxRounds, now, now)
			if err != nil {
				return err
			}
		} else if err := affected(tx.ExecContext(ctx, `UPDATE teams SET handle = ?, name = ?, playbook = ?, max_rounds = ?, updated_at = ? WHERE id = ?`,
			t.Handle, t.Name, t.Playbook, t.MaxRounds, now, t.ID)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM team_members WHERE team_id = ?`, t.ID); err != nil {
			return err
		}
		seen := map[int64]bool{}
		for i, id := range t.Agents {
			if seen[id] {
				continue
			}
			seen[id] = true
			if id == LeadAgentID {
				return AgentError{"@lead is in every channel; it is in no team"}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO team_members (team_id, agent_id, position) VALUES (?, ?, ?)`, t.ID, id, i); err != nil {
				if strings.Contains(err.Error(), "FOREIGN KEY") {
					return AgentError{fmt.Sprintf("unknown agent %d", id)}
				}
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Team{}, err
	}
	s.agentsChanged()
	return s.Team(ctx, t.ID)
}

// DeleteTeam removes a team; its agents stay, and so do their memberships
// (no longer noted as the team's).
func (s *Store) DeleteTeam(ctx context.Context, id int64) error {
	err := affected(s.db.ExecContext(ctx, `DELETE FROM teams WHERE id = ?`, id))
	if err == nil {
		s.agentsChanged()
	}
	return err
}

// ---- members ----

// ChannelMember is an agent in a channel or a thread.
type ChannelMember struct {
	ChannelID  int64     `json:"channel_id"`
	AgentID    int64     `json:"agent_id"`
	Handle     string    `json:"handle"`
	Name       string    `json:"name"`
	Role       string    `json:"role"`
	Paused     bool      `json:"paused"` // the agent is paused everywhere
	TeamID     *int64    `json:"team_id"`
	TeamHandle string    `json:"team_handle,omitempty"`
	SessionID  *int64    `json:"session_id"`
	JoinedAt   time.Time `json:"joined_at"`
}

// memberTarget checks that a task can have members: a channel or a thread.
func (s *Store) memberTarget(ctx context.Context, taskID int64) (Task, error) {
	t, err := s.Task(ctx, taskID)
	if err != nil {
		return t, err
	}
	if t.Kind != KindChannel && t.ParentID == nil {
		return t, AgentError{"only a channel or a thread has members"}
	}
	return t, nil
}

// ChannelMembers are the agents in a channel or thread, by when they joined;
// @lead, in every channel, is not listed.
func (s *Store) ChannelMembers(ctx context.Context, channelID int64) ([]ChannelMember, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.channel_id, m.agent_id, a.handle, a.name, a.role, a.paused, m.team_id, COALESCE(t.handle, ''),
		m.session_id, m.joined_at FROM channel_members m JOIN agents a ON a.id = m.agent_id LEFT JOIN teams t ON t.id = m.team_id
		WHERE m.channel_id = ? ORDER BY m.joined_at, a.handle`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ChannelMember{}
	for rows.Next() {
		var m ChannelMember
		var team, sess sql.NullInt64
		var joined int64
		if err := rows.Scan(&m.ChannelID, &m.AgentID, &m.Handle, &m.Name, &m.Role, &m.Paused, &team, &m.TeamHandle, &sess, &joined); err != nil {
			return nil, err
		}
		m.TeamID, m.SessionID, m.JoinedAt = fromNullID(team), fromNullID(sess), fromMillis(joined)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ChannelMember is one agent's membership.
func (s *Store) ChannelMember(ctx context.Context, channelID, agentID int64) (ChannelMember, error) {
	ms, err := s.ChannelMembers(ctx, channelID)
	if err != nil {
		return ChannelMember{}, err
	}
	for _, m := range ms {
		if m.AgentID == agentID {
			return m, nil
		}
	}
	return ChannelMember{}, ErrNotFound
}

// Invited says who an invite added: the agents that were not members yet.
type Invited struct {
	Agents []Agent `json:"agents"`
	Team   *Team   `json:"team,omitempty"`
}

// Invite adds the agent or team with the handle to a channel or thread. A
// team adds each of its agents on its own, noting the team; inviting it
// again brings back only those missing. Agents already there stay as they
// are.
func (s *Store) Invite(ctx context.Context, channelID int64, handle string) (Invited, error) {
	if _, err := s.memberTarget(ctx, channelID); err != nil {
		return Invited{}, err
	}
	if isJean(handle) {
		return Invited{}, errJeanMember
	}
	if h, _ := NormalizeHandle(handle); h == LeadHandle {
		return Invited{}, AgentError{"@lead is in every channel already"}
	}
	var out Invited
	var ids []int64
	var teamID *int64
	if a, err := s.AgentByHandle(ctx, handle); err == nil {
		ids = []int64{a.ID}
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	} else {
		t, err := s.TeamByHandle(ctx, handle)
		if errors.Is(err, ErrNotFound) {
			return out, AgentError{fmt.Sprintf("no agent or team is called %s", handle)}
		}
		if err != nil {
			return out, err
		}
		out.Team, ids, teamID = &t, t.Agents, &t.ID
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO channel_members (channel_id, agent_id, team_id, joined_at) VALUES (?, ?, ?, ?)`,
				channelID, id, teamID, s.ts())
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				a, err := s.agentTx(ctx, tx, `WHERE a.id = ?`, id)
				if err != nil {
					return err
				}
				out.Agents = append(out.Agents, a)
			}
		}
		return nil
	})
	if out.Agents == nil {
		out.Agents = []Agent{}
	}
	return out, err
}

// Kick removes the agent with the handle from a channel or thread, or every
// agent a team brought there. It returns who left.
func (s *Store) Kick(ctx context.Context, channelID int64, handle string) ([]ChannelMember, error) {
	if _, err := s.memberTarget(ctx, channelID); err != nil {
		return nil, err
	}
	if isJean(handle) {
		return nil, errJeanMember
	}
	h, err := NormalizeHandle(handle)
	if err != nil {
		return nil, err
	}
	if h == LeadHandle {
		return nil, AgentError{"@lead can't leave a channel"}
	}
	members, err := s.ChannelMembers(ctx, channelID)
	if err != nil {
		return nil, err
	}
	var gone []ChannelMember
	for _, m := range members {
		if m.Handle == h || m.TeamHandle == h {
			gone = append(gone, m)
		}
	}
	if len(gone) == 0 {
		return nil, AgentError{fmt.Sprintf("%s is not a member here", h)}
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		for _, m := range gone {
			if _, err := tx.ExecContext(ctx, `DELETE FROM channel_members WHERE channel_id = ? AND agent_id = ?`, channelID, m.AgentID); err != nil {
				return err
			}
		}
		return nil
	})
	return gone, err
}

// SetMemberSession records a member's long-lived session in a channel or
// thread.
func (s *Store) SetMemberSession(ctx context.Context, channelID, agentID int64, sessionID *int64) error {
	return affected(s.db.ExecContext(ctx, `UPDATE channel_members SET session_id = ? WHERE channel_id = ? AND agent_id = ?`,
		sessionID, channelID, agentID))
}

// ---- proposals ----

// Statuses of a proposal.
const (
	ProposalPending   = "pending"
	ProposalApplied   = "applied"
	ProposalDismissed = "dismissed"
)

// AgentProposal is an agent to create (AgentID nil) or an edit of one,
// shown as a card on a task message until the user confirms or dismisses
// it.
type AgentProposal struct {
	ID            int64      `json:"id"`
	TaskMessageID *int64     `json:"task_message_id"`
	AgentID       *int64     `json:"agent_id"` // nil: a new agent
	Agent         Agent      `json:"agent"`    // the fields proposed
	Reason        string     `json:"reason"`
	Status        string     `json:"status"`
	SessionID     *int64     `json:"session_id"`
	CreatedAt     time.Time  `json:"created_at"`
	DecidedAt     *time.Time `json:"decided_at"`
	// Current is the agent as it is now, for an edit.
	Current *Agent `json:"current,omitempty"`
}

func (s *Store) queryProposals(ctx context.Context, where string, args ...any) ([]AgentProposal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, task_message_id, agent_id, payload, reason, status, session_id, created_at, decided_at
		FROM agent_proposals `+where, args...)
	if err != nil {
		return nil, err
	}
	out := []AgentProposal{}
	for rows.Next() {
		var p AgentProposal
		var msg, agent, sess, decided sql.NullInt64
		var payload string
		var created int64
		if err := rows.Scan(&p.ID, &msg, &agent, &payload, &p.Reason, &p.Status, &sess, &created, &decided); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(payload), &p.Agent)
		if p.Agent.Skills == nil {
			p.Agent.Skills = []int64{}
		}
		p.TaskMessageID, p.AgentID, p.SessionID = fromNullID(msg), fromNullID(agent), fromNullID(sess)
		p.CreatedAt, p.DecidedAt = fromMillis(created), fromNullMillis(decided)
		out = append(out, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].AgentID != nil {
			if a, err := s.Agent(ctx, *out[i].AgentID); err == nil {
				out[i].Current = &a
			}
		}
	}
	return out, nil
}

// Proposal is one proposal.
func (s *Store) Proposal(ctx context.Context, id int64) (AgentProposal, error) {
	ps, err := s.queryProposals(ctx, `WHERE id = ?`, id)
	if err == nil && len(ps) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return AgentProposal{}, err
	}
	return ps[0], nil
}

// ProposalsOf are the proposals shown on the given task messages, by message.
func (s *Store) ProposalsOf(ctx context.Context, messageIDs []int64) (map[int64]AgentProposal, error) {
	out := map[int64]AgentProposal{}
	if len(messageIDs) == 0 {
		return out, nil
	}
	ids, _ := json.Marshal(messageIDs)
	ps, err := s.queryProposals(ctx, `WHERE task_message_id IN (SELECT value FROM json_each(?))`, string(ids))
	for _, p := range ps {
		out[*p.TaskMessageID] = p
	}
	return out, err
}

// ProposeAgent posts message m (a session's, on a task) with a proposal card:
// a new agent (agentID nil) or the agent's fields as they would become. The
// fields are checked now, so a proposal that can't be applied is refused.
func (s *Store) ProposeAgent(ctx context.Context, m TaskMessage, agentID *int64, a Agent, reason string) (AgentProposal, TaskMessage, error) {
	if agentID != nil {
		cur, err := s.Agent(ctx, *agentID)
		if err != nil {
			return AgentProposal{}, TaskMessage{}, err
		}
		a.ID = cur.ID
		if cur.ID == LeadAgentID {
			a.Handle = LeadHandle
		}
	} else {
		a.ID = 0
	}
	if err := checkAgent(&a); err != nil {
		return AgentProposal{}, TaskMessage{}, err
	}
	var msg TaskMessage
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var self int64
		if agentID != nil {
			self = *agentID
		}
		if err := handleFree(ctx, tx, a.Handle, self, 0); err != nil {
			return err
		}
		return checkSkills(ctx, tx, a.Skills)
	})
	if err != nil {
		return AgentProposal{}, TaskMessage{}, err
	}
	if msg, err = s.AddTaskMessage(ctx, m); err != nil {
		return AgentProposal{}, TaskMessage{}, err
	}
	payload, _ := json.Marshal(agentSnapshot(a))
	pid, err := s.insert(ctx, "agent_proposals", `INSERT INTO agent_proposals (id, task_message_id, agent_id, payload, reason, status, session_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, msg.ID, agentID, string(payload), strings.TrimSpace(reason), ProposalPending, m.SessionID, s.ts())
	if err != nil {
		return AgentProposal{}, msg, err
	}
	p, err := s.Proposal(ctx, pid)
	return p, msg, err
}

// DecideProposal applies a pending proposal (with the user's edits to its
// fields, if edited is set) or dismisses it.
func (s *Store) DecideProposal(ctx context.Context, id int64, apply bool, edited *Agent) (AgentProposal, error) {
	p, err := s.Proposal(ctx, id)
	if err != nil {
		return p, err
	}
	if p.Status != ProposalPending {
		return p, AgentError{fmt.Sprintf("the proposal is %s already", p.Status)}
	}
	status := ProposalDismissed
	if apply {
		a := p.Agent
		if edited != nil {
			a = *edited
		}
		var agentID int64
		if p.AgentID == nil {
			created, err := s.CreateAgent(ctx, a, AgentByProposal, p.SessionID)
			if err != nil {
				return p, err
			}
			agentID = created.ID
		} else {
			a.ID = *p.AgentID
			if _, err := s.UpdateAgent(ctx, a, AgentByProposal, p.SessionID); err != nil {
				return p, err
			}
			agentID = a.ID
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE agent_proposals SET agent_id = ? WHERE id = ?`, agentID, id); err != nil {
			return p, err
		}
		status = ProposalApplied
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE agent_proposals SET status = ?, decided_at = ? WHERE id = ?`, status, s.ts(), id); err != nil {
		return p, err
	}
	return s.Proposal(ctx, id)
}

// ---- wakes ----

// Why a member was woken (or passed over) on new messages.
const (
	WakeAttention = "attention" // its attention call decided
	WakeMention   = "mention"   // its handle or team's was in a message
	WakeFollowed  = "followed"  // the user wrote in a thread it works in
	WakeCapped    = "capped"    // it would have worked, past a daily cap
	WakeResumed   = "resumed"   // its pair was let go on after its limit
)

// MemberWake is a member woken, or passed over, on new messages of a
// channel or thread (TaskID; ChannelID its channel) up to a message.
type MemberWake struct {
	ID            int64     `json:"id"`
	AgentID       int64     `json:"agent_id"`
	TaskID        int64     `json:"task_id"`
	ChannelID     int64     `json:"channel_id"`
	UptoMessageID int64     `json:"upto_message_id"`
	Reason        string    `json:"reason"`
	Engage        bool      `json:"engage"`
	Why           string    `json:"why"`
	CostUSD       float64   `json:"cost_usd"`
	SessionID     *int64    `json:"session_id"`
	CreatedAt     time.Time `json:"created_at"`
}

// AddWake logs a wake.
func (s *Store) AddWake(ctx context.Context, w MemberWake) (MemberWake, error) {
	id, err := s.insert(ctx, "member_wakes", `INSERT INTO member_wakes (id, agent_id, task_id, channel_id, upto_message_id, reason, engage, why,
		cost_usd, session_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.AgentID, w.TaskID, w.ChannelID, w.UptoMessageID, w.Reason, boolInt(w.Engage), w.Why, w.CostUSD, w.SessionID, s.ts())
	w.ID = id
	return w, err
}

// Wakes lists a member's latest wakes in a channel or thread (agentID 0:
// every member's), newest first.
func (s *Store) Wakes(ctx context.Context, taskID, agentID int64, limit int) ([]MemberWake, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, agent_id, task_id, channel_id, upto_message_id, reason, engage, why, cost_usd, session_id, created_at
		FROM member_wakes WHERE (task_id = ?1 OR channel_id = ?1) AND (?2 = 0 OR agent_id = ?2) ORDER BY id DESC LIMIT ?3`, taskID, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemberWake{}
	for rows.Next() {
		var w MemberWake
		var sess sql.NullInt64
		var created int64
		if err := rows.Scan(&w.ID, &w.AgentID, &w.TaskID, &w.ChannelID, &w.UptoMessageID, &w.Reason, &w.Engage, &w.Why, &w.CostUSD, &sess, &created); err != nil {
			return nil, err
		}
		w.SessionID, w.CreatedAt = fromNullID(sess), fromMillis(created)
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkSince counts the full turns members were given since a time: one
// agent's (channelID 0) or a channel's (agentID 0).
func (s *Store) WorkSince(ctx context.Context, agentID, channelID int64, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM member_wakes WHERE engage = 1 AND created_at >= ?
		AND (?2 = 0 OR agent_id = ?2) AND (?3 = 0 OR channel_id = ?3)`, since.UnixMilli(), agentID, channelID).Scan(&n)
	return n, err
}

// SeenUpto is the latest message a member was given to work on in a
// channel or thread; 0 if none.
func (s *Store) SeenUpto(ctx context.Context, agentID, taskID int64) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(upto_message_id), 0) FROM member_wakes WHERE agent_id = ? AND task_id = ? AND engage = 1`,
		agentID, taskID).Scan(&n)
	return n, err
}

// MemberSession is a member's current session on a task: the latest of its
// sessions there not handed off; ErrNotFound if none.
func (s *Store) MemberSession(ctx context.Context, agentID, taskID int64) (Session, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT x.id FROM sessions x WHERE x.task_id = ? AND x.trigger = ?
		AND NOT EXISTS (SELECT 1 FROM sessions c WHERE c.parent_id = x.id) ORDER BY x.id DESC LIMIT 1`,
		taskID, fmt.Sprintf("%s%d", AgentTrigger, agentID)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	return s.Session(ctx, id)
}

// AgentOfSession is the agent whose member session this is; 0 if none.
func AgentOfSession(sess Session) int64 {
	id, err := strconv.ParseInt(strings.TrimPrefix(sess.Trigger, AgentTrigger), 10, 64)
	if !strings.HasPrefix(sess.Trigger, AgentTrigger) || err != nil {
		return 0
	}
	return id
}

// Membership is who is woken by messages of a task: the members of the
// task, and of its channel if it is a thread. Each agent once (the
// thread's membership first), with the channel the task is in.
func (s *Store) Membership(ctx context.Context, taskID int64) (channelID int64, members []ChannelMember, err error) {
	t, err := s.Task(ctx, taskID)
	if err != nil {
		return 0, nil, err
	}
	switch {
	case t.Kind == KindChannel:
		channelID = t.ID
	case t.ParentID != nil:
		channelID = *t.ParentID
	default:
		return 0, nil, nil
	}
	members, err = s.ChannelMembers(ctx, taskID)
	if err != nil || channelID == taskID {
		return channelID, members, err
	}
	more, err := s.ChannelMembers(ctx, channelID)
	for _, m := range more {
		if !slices.ContainsFunc(members, func(x ChannelMember) bool { return x.AgentID == m.AgentID }) {
			members = append(members, m)
		}
	}
	return channelID, members, err
}
