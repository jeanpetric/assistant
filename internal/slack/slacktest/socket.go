// Package slacktest is a fake Slack Socket Mode server for tests: it answers
// apps.connections.open and serves the websocket it links to.
package slacktest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/jeanpetric/assistant/internal/websocket"
)

// AppToken is the app-level token the fake accepts.
const AppToken = "xapp-test"

// Socket is the fake: BaseURL goes in slack.Socket.BaseURL.
type Socket struct {
	BaseURL string

	srv     *httptest.Server
	mu      sync.Mutex
	conn    *websocket.Conn
	opens   int
	acks    map[string]bool
	next    int
	changed chan struct{} // closed and replaced on every change
	// NoHello: new connections get no hello (a connection that never starts).
	NoHello bool
	// Silent: the connection answers no pings.
	Silent bool
	// OpenError: apps.connections.open answers ok:false with it.
	OpenError string
}

// NewSocket starts a fake; Close it when done.
func NewSocket() *Socket {
	s := &Socket{acks: map[string]bool{}, changed: make(chan struct{})}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.BaseURL = s.srv.URL
	return s
}

// Close stops the fake and drops its connection.
func (s *Socket) Close() {
	s.Drop()
	s.srv.Close()
}

func (s *Socket) changedLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Socket) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/apps.connections.open":
		s.mu.Lock()
		fail := s.OpenError
		s.mu.Unlock()
		switch {
		case r.Header.Get("Authorization") != "Bearer "+AppToken:
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
		case fail != "":
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": fail})
		default:
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "ws" + strings.TrimPrefix(s.srv.URL, "http") + "/link/?ticket=t"})
		}
	case "/link/":
		c, err := websocket.Accept(w, r)
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.conn != nil {
			s.conn.CloseNow()
		}
		s.conn = c
		s.opens++
		hello, silent := !s.NoHello, s.Silent
		s.changedLocked()
		s.mu.Unlock()
		if hello {
			c.WriteMessage(websocket.OpText, []byte(`{"type":"hello","num_connections":1,"connection_info":{"app_id":"A1"}}`))
		}
		if silent {
			// Read nothing: pings go unanswered.
			<-r.Context().Done()
			return
		}
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				break
			}
			var ack struct {
				EnvelopeID string `json:"envelope_id"`
			}
			if json.Unmarshal(data, &ack) == nil && ack.EnvelopeID != "" {
				s.mu.Lock()
				s.acks[ack.EnvelopeID] = true
				s.changedLocked()
				s.mu.Unlock()
			}
		}
		s.mu.Lock()
		if s.conn == c {
			s.conn = nil
			s.changedLocked()
		}
		s.mu.Unlock()
	default:
		http.NotFound(w, r)
	}
}

// Opens is how many connections were made.
func (s *Socket) Opens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens
}

// Acked reports whether the envelope was acknowledged.
func (s *Socket) Acked(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acks[id]
}

// Wait waits until cond holds (checked on every change), for at most d.
func (s *Socket) Wait(d time.Duration, cond func() bool) bool {
	deadline := time.After(d)
	for {
		s.mu.Lock()
		ch := s.changed
		s.mu.Unlock()
		if cond() {
			return true
		}
		select {
		case <-ch:
		case <-deadline:
			return cond()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// WaitConnected waits for the n-th connection.
func (s *Socket) WaitConnected(n int) error {
	if !s.Wait(5*time.Second, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.opens >= n && s.conn != nil
	}) {
		return fmt.Errorf("slacktest: no connection %d (%d made)", n, s.Opens())
	}
	return nil
}

// send writes a message to the current connection.
func (s *Socket) send(v any) error {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c == nil {
		return fmt.Errorf("slacktest: no connection")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteMessage(websocket.OpText, raw)
}

// Event sends an events_api envelope with the event and returns its id.
func (s *Socket) Event(event map[string]any) (string, error) {
	s.mu.Lock()
	s.next++
	id := fmt.Sprintf("env-%d", s.next)
	s.mu.Unlock()
	return id, s.send(map[string]any{
		"envelope_id": id, "type": "events_api", "accepts_response_payload": false, "retry_attempt": 0,
		"payload": map[string]any{"type": "event_callback", "team_id": "T1", "event": event},
	})
}

// EventAcked sends the event and waits for its ack.
func (s *Socket) EventAcked(event map[string]any) error {
	id, err := s.Event(event)
	if err != nil {
		return err
	}
	if !s.Wait(5*time.Second, func() bool { return s.Acked(id) }) {
		return fmt.Errorf("slacktest: %s not acknowledged", id)
	}
	return nil
}

// Envelope sends any envelope (a slash command, interactivity …).
func (s *Socket) Envelope(env map[string]any) error { return s.send(env) }

// Disconnect asks the client to reconnect, as Slack does before it drops a
// connection.
func (s *Socket) Disconnect(reason string) error {
	return s.send(map[string]any{"type": "disconnect", "reason": reason, "debug_info": map[string]any{"host": "fake"}})
}

// Drop cuts the connection without a word.
func (s *Socket) Drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		s.conn.CloseNow()
		s.conn = nil
		s.changedLocked()
	}
}
