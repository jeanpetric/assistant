package websocket

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// serve runs handler on the server side of each websocket the test dials.
func serve(t *testing.T, handler func(c *Conn)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r)
		if err != nil {
			return
		}
		defer c.CloseNow()
		handler(c)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func dial(t *testing.T, url string) *Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, url, http.Header{"Authorization": {"Bearer x"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	return c
}

func TestEcho(t *testing.T) {
	url := serve(t, func(c *Conn) {
		for {
			op, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			c.WriteMessage(op, data)
		}
	})
	c := dial(t, url)
	// Lengths around the 7-bit, 16-bit and 64-bit forms.
	for _, n := range []int{0, 5, 125, 126, 65535, 65536, 200000} {
		msg := bytes.Repeat([]byte{'a' + byte(n%26)}, n)
		if err := c.WriteMessage(OpText, msg); err != nil {
			t.Fatal(err)
		}
		op, got, err := c.ReadMessage()
		if err != nil || op != OpText || !bytes.Equal(got, msg) {
			t.Fatalf("%d bytes: op %d, %d bytes, %v", n, op, len(got), err)
		}
	}
	if err := c.WriteMessage(OpBinary, []byte{0, 1, 2}); err != nil {
		t.Fatal(err)
	}
	if op, got, err := c.ReadMessage(); err != nil || op != OpBinary || !bytes.Equal(got, []byte{0, 1, 2}) {
		t.Fatalf("binary: %d %v %v", op, got, err)
	}
}

func TestHeaderAndPath(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("Authorization") + " " + r.URL.RequestURI()
		c, err := Accept(w, r)
		if err == nil {
			c.CloseNow()
		}
	}))
	defer srv.Close()
	dial(t, "ws"+strings.TrimPrefix(srv.URL, "http")+"/link/?ticket=abc")
	if g := <-got; g != "Bearer x /link/?ticket=abc" {
		t.Errorf("got %q", g)
	}
}

func TestFragmentsAndControlFrames(t *testing.T) {
	pongs := make(chan string, 1)
	url := serve(t, func(c *Conn) {
		c.OnPong = func(p []byte) { pongs <- string(p) }
		c.WriteFrame(false, OpText, []byte("hel"))
		c.Ping([]byte("in between")) // a control frame inside a fragmented message
		c.WriteFrame(false, OpContinuation, []byte("lo "))
		c.WriteFrame(true, OpContinuation, []byte("world"))
		c.ReadMessage() // reads the client's pong, then waits for its close
	})
	c := dial(t, url)
	op, got, err := c.ReadMessage()
	if err != nil || op != OpText || string(got) != "hello world" {
		t.Fatalf("got %d %q %v", op, got, err)
	}
	select {
	case p := <-pongs:
		if p != "in between" {
			t.Errorf("pong %q", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no pong to the server's ping")
	}
}

func TestClientPing(t *testing.T) {
	url := serve(t, func(c *Conn) {
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	})
	c := dial(t, url)
	pong := make(chan string, 1)
	c.OnPong = func(p []byte) { pong <- string(p) }
	c.Ping([]byte("hi"))
	go c.ReadMessage()
	select {
	case p := <-pong:
		if p != "hi" {
			t.Errorf("pong %q", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no pong")
	}
}

func TestCloseFromServer(t *testing.T) {
	echoed := make(chan error, 1)
	url := serve(t, func(c *Conn) {
		c.Close(4000, "bye")
		_, _, err := c.ReadMessage() // the client's close
		echoed <- err
	})
	c := dial(t, url)
	_, _, err := c.ReadMessage()
	var ce *CloseError
	if !errors.As(err, &ce) || ce.Code != 4000 || ce.Reason != "bye" {
		t.Fatalf("got %v", err)
	}
	if err := <-echoed; !errors.As(err, &ce) || ce.Code != 4000 {
		t.Errorf("the server got %v, want the close echoed", err)
	}
	if err := c.WriteMessage(OpText, []byte("late")); err == nil {
		t.Error("wrote after the close")
	}
}

func TestCloseFromClient(t *testing.T) {
	got := make(chan error, 1)
	url := serve(t, func(c *Conn) {
		_, _, err := c.ReadMessage()
		got <- err
	})
	c := dial(t, url)
	c.Close(CloseNormal, "done")
	var ce *CloseError
	if _, _, err := c.ReadMessage(); !errors.As(err, &ce) || ce.Code != CloseNormal {
		t.Errorf("client: %v, want the server's close back", err)
	}
	if err := <-got; !errors.As(err, &ce) || ce.Code != CloseNormal || ce.Reason != "done" {
		t.Errorf("server: %v", err)
	}
}

func TestProtocolErrors(t *testing.T) {
	for name, send := range map[string]func(c *Conn){
		// A server must not mask: writing as a client masks.
		"masked":             func(c *Conn) { c.client = true; c.WriteMessage(OpText, []byte("x")) },
		"continuation first": func(c *Conn) { c.WriteFrame(true, OpContinuation, []byte("x")) },
		"new message inside": func(c *Conn) {
			c.WriteFrame(false, OpText, []byte("a"))
			c.WriteFrame(true, OpText, []byte("b"))
		},
		"unknown opcode":  func(c *Conn) { c.WriteFrame(true, 3, nil) },
		"long ping":       func(c *Conn) { c.Ping(make([]byte, 126)) },
		"fragmented ping": func(c *Conn) { c.WriteFrame(false, OpPing, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			c := dial(t, serve(t, func(c *Conn) { send(c); c.ReadMessage() }))
			if _, _, err := c.ReadMessage(); !errors.Is(err, ErrProtocol) {
				t.Errorf("got %v, want a protocol error", err)
			}
		})
	}
}

func TestTooBig(t *testing.T) {
	c := dial(t, serve(t, func(c *Conn) {
		c.WriteFrame(false, OpText, make([]byte, 60))
		c.WriteFrame(true, OpContinuation, make([]byte, 60))
		c.ReadMessage()
	}))
	c.MaxMessage = 100
	if _, _, err := c.ReadMessage(); !errors.Is(err, ErrProtocol) {
		t.Errorf("got %v", err)
	}
}

func TestHandshakeRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad-accept":
			hj, _ := w.(http.Hijacker)
			nc, brw, _ := hj.Hijack()
			defer nc.Close()
			fmt.Fprint(brw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: nope\r\n\r\n")
			brw.Flush()
		default:
			http.Error(w, "gone", http.StatusGone)
		}
	}))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx := context.Background()
	if _, err := Dial(ctx, url+"/x", nil); err == nil || !strings.Contains(err.Error(), "410") {
		t.Errorf("410: %v", err)
	}
	if _, err := Dial(ctx, url+"/bad-accept", nil); !errors.Is(err, ErrProtocol) {
		t.Errorf("bad accept: %v", err)
	}
	if _, err := Dial(ctx, "http://example.com", nil); err == nil {
		t.Error("http scheme dialed")
	}
}

func TestDialContext(t *testing.T) {
	// A server that never answers the handshake: the context ends the dial.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Error("the dial outlived its context")
	}
}

func TestTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r)
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.WriteMessage(OpText, []byte("secure"))
	}))
	defer srv.Close()
	// The test server's certificate is self-signed: the dial must refuse it.
	_, err := Dial(context.Background(), "wss"+strings.TrimPrefix(srv.URL, "https"), nil)
	if err == nil {
		t.Fatal("a self-signed certificate was accepted")
	}
}
