package server

import (
	"net/http"
	"time"
)

// Reminders about messages, as in Slack's "Remind me about this" (task
// #593): the Channels app sets them from a message's toolbar and lists them
// under Reminders; the scheduler fires them (app.RunDueReminders).

func reminderTime(at *time.Time) error {
	if at == nil || at.IsZero() {
		return badRequest{"remind_at is required (RFC 3339)"}
	}
	return nil
}

// addReminder reminds the user of a message: {remind_at} → the reminder.
func (s *Server) addReminder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		RemindAt *time.Time `json:"remind_at"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := reminderTime(in.RemindAt); err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.app.Store.AddMessageReminder(r.Context(), id, *in.RemindAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, x)
}

// listReminders: the reminders not done, those that fired first.
func (s *Server) listReminders(w http.ResponseWriter, r *http.Request) {
	xs, err := s.app.Store.MessageReminders(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, xs)
}

// rescheduleReminder moves a reminder to {remind_at}: a snooze of one that
// fired, or a new time for a pending one.
func (s *Server) rescheduleReminder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		RemindAt *time.Time `json:"remind_at"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := reminderTime(in.RemindAt); err != nil {
		writeErr(w, err)
		return
	}
	x, err := s.app.Store.RescheduleMessageReminder(r.Context(), id, *in.RemindAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, x)
}

// completeReminder marks a reminder done: it leaves the list.
func (s *Server) completeReminder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.Store.CompleteMessageReminder(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteReminder cancels a reminder.
func (s *Server) deleteReminder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.app.Store.DeleteMessageReminder(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
