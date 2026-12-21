package server

import (
	"net/http"

	"github.com/jeanpetric/assistant/internal/app"
)

// Soft limits (see app/limits.go and docs/channels.md).

func (s *Server) getLimits(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := s.app.SoftLimits(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, v)
}

// setLimits changes the fields the body has; the rest stay.
func (s *Server) setLimits(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.app.Store.Task(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	l, err := s.app.Store.Limits(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		MaxRounds *int     `json:"max_rounds"`
		CostLimit *float64 `json:"cost_limit"`
		Held      *bool    `json:"held"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.MaxRounds != nil {
		l.MaxRounds = *in.MaxRounds
	}
	if in.CostLimit != nil {
		l.CostLimit = *in.CostLimit
	}
	if in.Held != nil {
		l.Held = *in.Held
	}
	if _, err := s.app.SetLimits(r.Context(), l); err != nil {
		writeErr(w, err)
		return
	}
	s.getLimits(w, r)
}

func (s *Server) decideLimit(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in app.LimitDecision
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	d, err := s.app.DecideLimit(r.Context(), id, in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, d)
}

func (s *Server) overrideDecision(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in app.LimitDecision
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	d, err := s.app.Override(r.Context(), id, in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, d)
}
