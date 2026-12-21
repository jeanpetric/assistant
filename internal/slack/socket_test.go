package slack

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeanpetric/assistant/internal/slack/slacktest"
)

// socketRun runs a Socket against the fake, recording what it tells.
type socketRun struct {
	mu        sync.Mutex
	events    []Event
	connected int
	errs      []string
	cancel    context.CancelFunc
	done      chan struct{}
}

func runSocket(t *testing.T, f *slacktest.Socket, s *Socket) *socketRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &socketRun{cancel: cancel, done: make(chan struct{})}
	s.BaseURL = f.BaseURL
	if s.AppToken == "" {
		s.AppToken = slacktest.AppToken
	}
	if s.Backoff == 0 {
		s.Backoff = 10 * time.Millisecond
	}
	go func() {
		defer close(r.done)
		s.Run(ctx, SocketHandler{
			Connected: func() { r.mu.Lock(); r.connected++; r.mu.Unlock() },
			Event:     func(e Event) { r.mu.Lock(); r.events = append(r.events, e); r.mu.Unlock() },
			Error:     func(err error) { r.mu.Lock(); r.errs = append(r.errs, err.Error()); r.mu.Unlock() },
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not stop with its context")
		}
	})
	return r
}

func (r *socketRun) snapshot() ([]Event, int, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...), r.connected, append([]string(nil), r.errs...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSocketEventsAndAcks(t *testing.T) {
	f := slacktest.NewSocket()
	defer f.Close()
	r := runSocket(t, f, &Socket{})
	if err := f.WaitConnected(1); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "hello", func() bool { _, n, _ := r.snapshot(); return n == 1 })
	if err := f.EventAcked(map[string]any{"type": "message", "channel": "C1", "user": "U1", "text": "hi", "ts": "1.000100", "channel_type": "channel"}); err != nil {
		t.Fatal(err)
	}
	// A channel given as an object, a thread reply, and envelopes that are not events.
	f.EventAcked(map[string]any{"type": "channel_rename", "channel": map[string]any{"id": "C2", "name": "x"}})
	f.EventAcked(map[string]any{"type": "message", "channel": "C1", "user": "U1", "text": "re", "ts": "2.000100", "thread_ts": "1.000100"})
	f.Envelope(map[string]any{"envelope_id": "cmd-1", "type": "slash_commands", "payload": map[string]any{"command": "/x"}})
	if !f.Wait(5*time.Second, func() bool { return f.Acked("cmd-1") }) {
		t.Error("a slash command's envelope was not acknowledged")
	}
	waitFor(t, "events", func() bool { ev, _, _ := r.snapshot(); return len(ev) == 3 })
	ev, _, _ := r.snapshot()
	if e := ev[0]; e.Type != "message" || e.Channel != "C1" || e.Text != "hi" || e.TS != "1.000100" || e.ChannelType != "channel" {
		t.Errorf("event 0: %+v", e)
	}
	if ev[1].Channel != "C2" || ev[1].Type != "channel_rename" {
		t.Errorf("event 1: %+v", ev[1])
	}
	if m := ev[2].Message(); m.ThreadTS != "1.000100" || m.Text != "re" {
		t.Errorf("event 2 as a message: %+v", m)
	}
}

func TestSocketReconnects(t *testing.T) {
	f := slacktest.NewSocket()
	defer f.Close()
	r := runSocket(t, f, &Socket{})
	if err := f.WaitConnected(1); err != nil {
		t.Fatal(err)
	}
	// Slack asks for a new connection: no error, a new one at once.
	if err := f.Disconnect("refresh_requested"); err != nil {
		t.Fatal(err)
	}
	if err := f.WaitConnected(2); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "second hello", func() bool { _, n, _ := r.snapshot(); return n == 2 })
	if _, _, errs := r.snapshot(); len(errs) != 0 {
		t.Errorf("a disconnect is no error: %v", errs)
	}
	// The connection drops: an error, then a new one.
	f.Drop()
	if err := f.WaitConnected(3); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "third hello", func() bool { _, n, _ := r.snapshot(); return n == 3 })
	if _, _, errs := r.snapshot(); len(errs) != 1 {
		t.Errorf("errors %v, want the drop", errs)
	}
	if err := f.EventAcked(map[string]any{"type": "message", "channel": "C1", "ts": "3.000100"}); err != nil {
		t.Fatal(err)
	}
}

func TestSocketOpenFails(t *testing.T) {
	f := slacktest.NewSocket()
	defer f.Close()
	r := runSocket(t, f, &Socket{AppToken: "xapp-wrong", MaxBackoff: 40 * time.Millisecond})
	waitFor(t, "errors", func() bool { _, _, errs := r.snapshot(); return len(errs) >= 4 })
	_, _, errs := r.snapshot()
	if !strings.Contains(errs[0], "slack token not accepted") {
		t.Errorf("errs %v", errs)
	}
	if f.Opens() != 0 {
		t.Error("connected with a wrong token")
	}
}

func TestSocketSilentConnection(t *testing.T) {
	f := slacktest.NewSocket()
	defer f.Close()
	f.Silent = true
	r := runSocket(t, f, &Socket{PingEvery: 50 * time.Millisecond})
	// The silent connection is dropped and opened again.
	if err := f.WaitConnected(2); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "an error", func() bool { _, _, errs := r.snapshot(); return len(errs) > 0 })
	if _, _, errs := r.snapshot(); !strings.Contains(errs[0], "no answer to pings") {
		t.Errorf("errs %v", errs)
	}
}

func TestSocketStopsWithContext(t *testing.T) {
	f := slacktest.NewSocket()
	defer f.Close()
	r := runSocket(t, f, &Socket{})
	if err := f.WaitConnected(1); err != nil {
		t.Fatal(err)
	}
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestEventJSON(t *testing.T) {
	var e Event
	if err := json.Unmarshal([]byte(`{"type":"member_joined_channel","user":"UB","channel":"C7","channel_type":"C","inviter":"U1"}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.Type != "member_joined_channel" || e.User != "UB" || e.Channel != "C7" || e.Inviter != "U1" {
		t.Errorf("%+v", e)
	}
	if err := json.Unmarshal([]byte(`{"type":"channel_left"}`), &e); err != nil || e.Channel != "" {
		t.Errorf("%+v %v", e, err)
	}
}
