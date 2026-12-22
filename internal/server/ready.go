package server

import "net/http"

// First agree, then work (see app/ready.go, app/stop.go and docs/channels.md).

// typing: the user types on a channel or thread ({typing: true}, again every
// few seconds), or has stopped (false).
func (s *Server) typing(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Typing bool `json:"typing"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.Typing(r.Context(), id, in.Typing); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(204)
}

// stopWork stops who works on a channel or thread → {stopped: [names]}.
func (s *Server) stopWork(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	stopped, err := s.app.StopWork(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"stopped": stopped})
}

func (s *Server) giveGo(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		SessionID int64  `json:"session_id"`
		Message   string `json:"message"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.app.GiveGo(r.Context(), id, in.SessionID, in.Message)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, x)
}

func (s *Server) waitForMore(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		SessionID int64 `json:"session_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.WaitForMore(r.Context(), id, in.SessionID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"waiting": true})
}
