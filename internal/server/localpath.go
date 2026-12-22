package server

import "net/http"

// localPaths says which of the paths in a message exist on this computer; the
// Channels app makes those clickable.
func (s *Server) localPaths(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Paths []string `json:"paths"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"existing": s.app.LocalPaths(in.Paths)})
}

// openLocalPath shows a path in Finder (app.OpenLocalPath).
func (s *Server) openLocalPath(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.OpenLocalPath(in.Path); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
