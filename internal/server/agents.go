package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

// Agents as channel members (see app/agents.go and docs/channels.md).

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	xs, err := s.app.Store.Agents(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, xs)
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.app.Store.Agent(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

// agentIn is an agent's fields in a request, with the session saving it.
type agentIn struct {
	store.Agent
	SessionID *int64 `json:"session_id"`
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var in agentIn
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.app.Store.CreateAgent(r.Context(), in.Agent, store.AgentByUser, in.SessionID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, x)
}

// updateAgent changes the fields the body has; the rest stay.
func (s *Server) updateAgent(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	cur, err := s.app.Store.Agent(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, err)
		return
	}
	in := agentIn{Agent: cur}
	if err := json.Unmarshal(raw, &in); err != nil {
		writeErr(w, badRequest{"invalid JSON: " + err.Error()})
		return
	}
	in.Agent.ID = id
	x, err := s.app.Store.UpdateAgent(r.Context(), in.Agent, store.AgentByUser, in.SessionID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.Store.DeleteAgent(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) agentRevisions(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	xs, err := s.app.Store.AgentRevisions(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, xs)
}

func (s *Server) restoreAgentRevision(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rev, err := strconv.ParseInt(r.PathValue("rev"), 10, 64)
	if err != nil {
		writeErr(w, badRequest{"bad revision id"})
		return
	}
	x, err := s.app.Store.RestoreAgentRevision(r.Context(), id, rev)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

// agentTemplates are the built-in agents and teams to start from.
func (s *Server) agentTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"agents": app.AgentTemplates, "teams": app.TeamTemplates})
}

func (s *Server) listTeams(w http.ResponseWriter, r *http.Request) {
	xs, err := s.app.Store.Teams(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, xs)
}

// saveTeam creates a team (POST) or replaces one's fields (PUT); a POST
// with only a template's handle and template: true makes it from the
// template.
func (s *Server) saveTeam(w http.ResponseWriter, r *http.Request) {
	var in struct {
		store.Team
		Template bool `json:"template"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if r.Method == http.MethodPost && in.Template {
		made, err := s.app.MakeTeam(r.Context(), in.Handle)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 201, made)
		return
	}
	in.Team.ID = 0
	status := 201
	if r.Method == http.MethodPut {
		id, err := pathID(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		in.Team.ID, status = id, 200
	}
	x, err := s.app.Store.SaveTeam(r.Context(), in.Team)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, x)
}

func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.Store.DeleteTeam(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(204)
}

// listMembers lists a channel's or thread's members: the user (@jean)
// first, then the agents; @lead, in every channel, is not among them. The
// user is no stored member: nothing wakes, pairs or removes him.
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.app.Store.Task(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	xs, err := s.app.Store.ChannelMembers(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, append([]any{jeanMember{Handle: store.JeanHandle, Name: "Jean", User: true}}, toAny(xs)...))
}

// invite (POST) or kick (DELETE, handle in the path) an agent or a team.
func (s *Server) changeMembers(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Handle    string `json:"handle"`
		SessionID *int64 `json:"session_id"`
	}
	if err := decodeOptional(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	var out app.MemberChange
	if r.Method == http.MethodDelete {
		out, err = s.app.Kick(r.Context(), id, r.PathValue("handle"), in.SessionID)
	} else {
		out, err = s.app.Invite(r.Context(), id, in.Handle, in.SessionID)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, out)
}

// proposeAgent posts a session's proposal on a task's thread.
func (s *Server) proposeAgent(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		SessionID int64           `json:"session_id"`
		AgentID   *int64          `json:"agent_id"`
		Agent     json.RawMessage `json:"agent"`
		Reason    string          `json:"reason"`
		Body      string          `json:"body"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		writeErr(w, badRequest{"invalid JSON: " + err.Error()})
		return
	}
	if in.SessionID == 0 {
		writeErr(w, badRequest{"session_id is required"})
		return
	}
	// An edit names only what changes: the rest is the agent's.
	var ag store.Agent
	if in.AgentID != nil {
		if ag, err = s.app.Store.Agent(r.Context(), *in.AgentID); err != nil {
			writeErr(w, err)
			return
		}
	}
	if len(in.Agent) > 0 {
		if err := json.Unmarshal(in.Agent, &ag); err != nil {
			writeErr(w, badRequest{"invalid agent: " + err.Error()})
			return
		}
	}
	p, err := s.app.ProposeAgent(r.Context(), id, in.SessionID, in.AgentID, ag, in.Reason, in.Body)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, p)
}

// decideProposal confirms (apply: true, with agent: the user's edits) or
// dismisses a proposal.
func (s *Server) decideProposal(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Apply bool         `json:"apply"`
		Agent *store.Agent `json:"agent"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	p, err := s.app.DecideProposal(r.Context(), id, in.Apply, in.Agent)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

func (s *Server) getProposal(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	p, err := s.app.Store.Proposal(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

// withProposals sets each message's proposal card.
func (s *Server) withProposals(r *http.Request, msgs ...*store.TaskMessage) error {
	ids := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		if m != nil {
			ids = append(ids, m.ID)
		}
	}
	ps, err := s.app.Store.ProposalsOf(r.Context(), ids)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if p, ok := ps[m.ID]; ok {
			m.Proposal = &p
		}
	}
	return nil
}

// listWakes lists the latest wakes of a channel's or thread's members
// (?agent_id= one agent's): why each was woken or passed over, and what its
// attention call cost.
func (s *Server) listWakes(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	agentID, err := queryID(r, "agent_id")
	if err != nil {
		writeErr(w, err)
		return
	}
	xs, err := s.app.Store.Wakes(r.Context(), id, agentID, 100)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, xs)
}

// jeanMember is the user as a channel's member, in the members list.
type jeanMember struct {
	AgentID int64  `json:"agent_id"`
	Handle  string `json:"handle"`
	Name    string `json:"name"`
	User    bool   `json:"user"`
}

func toAny[T any](xs []T) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}
