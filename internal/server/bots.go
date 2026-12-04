package server

import (
	"net/http"

	"github.com/jeanpetric/assistant/internal/app"
	"github.com/jeanpetric/assistant/internal/store"
)

// ---- bots ----

func (s *Server) listBots(w http.ResponseWriter, r *http.Request) {
	bots, err := s.app.Store.Bots(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, bots)
}

func (s *Server) getBot(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	b, err := s.app.Store.Bot(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, b)
}

func (s *Server) createBot(w http.ResponseWriter, r *http.Request) {
	b := store.Bot{Enabled: true, TimeoutMinutes: store.DefaultBotTimeout}
	if err := decode(r, &b); err != nil {
		writeErr(w, err)
		return
	}
	b.ID = 0
	saved, err := s.app.SaveBot(r.Context(), b)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, saved)
}

// updateBot changes the given keys of a bot; skill_id null clears its skill.
func (s *Server) updateBot(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	b, err := s.app.Store.Bot(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := decode(r, &b); err != nil {
		writeErr(w, err)
		return
	}
	b.ID = id
	saved, err := s.app.SaveBot(r.Context(), b)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, saved)
}

func (s *Server) deleteBot(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.DeleteBot(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(204)
}

// runBot runs the bot now (Run now), enabled or not; 409 while it runs.
func (s *Server) runBot(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	run, err := s.app.RunBot(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, run)
}

// listBotRuns is the bot's run history, newest first.
func (s *Server) listBotRuns(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.app.Store.Bot(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	runs, err := s.app.Store.BotRuns(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, runs)
}

func (s *Server) reportFindings(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in app.FindingsReport
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.ReportFindings(r.Context(), id, in); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"findings": len(in.Findings), "resolved_keys": len(in.ResolvedKeys), "done_tasks": len(in.DoneTasks),
		"note": "it counts once this turn ends; a later report in the turn replaces it"})
}

// botMCPTool is the tool of this server a bot's session may always use;
// its allowed_tools may lift the denials of others (see app.BotTools).
const botMCPTool = "report_findings"

// botDisallowedTools are this server's tools as claude names them
// (mcp__assistant__<name>), report_findings aside: a bot's session may not
// use them, tools added later included.
func (s *Server) botDisallowedTools() []string {
	var out []string
	for _, t := range s.mcpTools() {
		if t.Name != botMCPTool {
			out = append(out, "mcp__assistant__"+t.Name)
		}
	}
	return out
}
