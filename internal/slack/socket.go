package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/jeanpetric/assistant/internal/websocket"
)

// Event is an event of the Events API that came over Socket Mode: a message
// (Type "message"), the bot joining a channel ("member_joined_channel"), it
// leaving or the channel archived or deleted, … Only the fields used here.
type Event struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	Channel     string `json:"-"` // the channel's id (Slack gives an object for some events)
	ChannelType string `json:"channel_type"`
	User        string `json:"user"`
	BotID       string `json:"bot_id"`
	Text        string `json:"text"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
	Inviter     string `json:"inviter"`
}

// UnmarshalJSON takes channel as an id or an object with one.
func (e *Event) UnmarshalJSON(b []byte) error {
	type plain Event
	var raw struct {
		plain
		Channel json.RawMessage `json:"channel"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*e = Event(raw.plain)
	if len(raw.Channel) > 0 && raw.Channel[0] == '"' {
		return json.Unmarshal(raw.Channel, &e.Channel)
	}
	if len(raw.Channel) > 0 && raw.Channel[0] == '{' {
		var ch struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw.Channel, &ch); err != nil {
			return err
		}
		e.Channel = ch.ID
	}
	return nil
}

// Message is the event as a message of its channel.
func (e Event) Message() Message {
	return Message{TS: e.TS, User: e.User, BotID: e.BotID, Subtype: e.Subtype, Text: e.Text, ThreadTS: e.ThreadTS}
}

// SocketHandler is what a Socket Mode connection tells: Connected on each
// new connection (after Slack's hello), Event for every event (after it is
// acknowledged), Error for each failure (a new connection follows). Each is
// called from Run's goroutine and may be nil.
type SocketHandler struct {
	Connected func()
	Event     func(Event)
	Error     func(error)
}

// Socket keeps a Socket Mode connection: Slack's events come over an
// outgoing websocket opened with the app-level token (xapp-…, scope
// connections:write), so no public endpoint is needed.
type Socket struct {
	AppToken string
	BaseURL  string // default https://slack.com/api
	HTTP     *http.Client
	// PingEvery is how often the client pings Slack; a connection that has
	// said nothing for two of them is dropped and opened again. Default 30 s.
	PingEvery time.Duration
	// Backoff is the wait after a failure, doubled after each failure in a
	// row up to MaxBackoff. Defaults 1 s and 1 min.
	Backoff, MaxBackoff time.Duration
}

// errDisconnect: Slack asked for a new connection.
var errDisconnect = errors.New("slack asked to reconnect")

// Open asks Slack for a Socket Mode connection's URL (apps.connections.open).
func (s *Socket) Open(ctx context.Context) (string, error) {
	c := Client{Token: s.AppToken, BaseURL: s.BaseURL, HTTP: s.HTTP}
	var out struct {
		URL string `json:"url"`
	}
	if err := c.call(ctx, "apps.connections.open", url.Values{}, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("slack: apps.connections.open: no url")
	}
	return out.URL, nil
}

// Run keeps a connection until ctx ends: it opens one, acknowledges every
// envelope and passes on its event, and opens a new one when Slack asks
// (disconnect) or the connection fails, waiting longer after each failure
// in a row (a connection that said hello starts the count again).
func (s *Socket) Run(ctx context.Context, h SocketHandler) {
	wait := time.Duration(0)
	for ctx.Err() == nil {
		hello, err := s.connect(ctx, h)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errDisconnect) {
			wait = 0
			continue
		}
		if h.Error != nil && err != nil {
			h.Error(err)
		}
		switch {
		case hello:
			wait = s.backoff()
		case wait == 0:
			wait = s.backoff()
		default:
			wait = min(2*wait, s.maxBackoff())
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (s *Socket) backoff() time.Duration {
	if s.Backoff > 0 {
		return s.Backoff
	}
	return time.Second
}

func (s *Socket) maxBackoff() time.Duration {
	if s.MaxBackoff > 0 {
		return s.MaxBackoff
	}
	return time.Minute
}

func (s *Socket) pingEvery() time.Duration {
	if s.PingEvery > 0 {
		return s.PingEvery
	}
	return 30 * time.Second
}

// envelope is a Socket Mode message from Slack.
type envelope struct {
	Type       string `json:"type"`
	EnvelopeID string `json:"envelope_id"`
	Reason     string `json:"reason"`
	Payload    struct {
		Event json.RawMessage `json:"event"`
	} `json:"payload"`
}

// connect runs one connection until it ends; hello says whether Slack
// greeted it.
func (s *Socket) connect(ctx context.Context, h SocketHandler) (hello bool, err error) {
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	link, err := s.Open(dctx)
	var c *websocket.Conn
	if err == nil {
		c, err = websocket.Dial(dctx, link, nil)
	}
	cancel()
	if err != nil {
		return false, err
	}
	defer c.CloseNow()
	stop := context.AfterFunc(ctx, func() { c.CloseNow() })
	defer stop()

	var seen atomic.Int64 // when the connection last said anything, unix nanos
	seen.Store(time.Now().UnixNano())
	c.OnPong = func([]byte) { seen.Store(time.Now().UnixNano()) }
	done := make(chan struct{})
	defer close(done)
	silent := atomic.Bool{}
	go func() {
		every := s.pingEvery()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			if time.Since(time.Unix(0, seen.Load())) > 2*every {
				silent.Store(true)
				c.CloseNow()
				return
			}
			c.Ping(nil)
		}
	}()

	for {
		op, data, err := c.ReadMessage()
		if err != nil {
			if silent.Load() {
				err = errors.New("slack socket: no answer to pings")
			}
			return hello, err
		}
		seen.Store(time.Now().UnixNano())
		if op != websocket.OpText {
			continue
		}
		var env envelope
		if err := json.Unmarshal(data, &env); err != nil {
			return hello, fmt.Errorf("slack socket: %w", err)
		}
		if env.EnvelopeID != "" {
			ack, _ := json.Marshal(map[string]string{"envelope_id": env.EnvelopeID})
			if err := c.WriteMessage(websocket.OpText, ack); err != nil {
				return hello, err
			}
		}
		switch env.Type {
		case "hello":
			hello = true
			if h.Connected != nil {
				h.Connected()
			}
		case "disconnect":
			c.Close(websocket.CloseNormal, "")
			return hello, fmt.Errorf("%w (%s)", errDisconnect, env.Reason)
		case "events_api":
			var ev Event
			if len(env.Payload.Event) == 0 || json.Unmarshal(env.Payload.Event, &ev) != nil {
				continue
			}
			if h.Event != nil {
				h.Event(ev)
			}
		}
	}
}
