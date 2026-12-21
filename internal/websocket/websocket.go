// Package websocket is a small RFC 6455 websocket: a client (Dial) for Slack's
// Socket Mode, and the server side (Accept) for fakes in tests. Text and
// binary messages, fragmentation, ping/pong and the close handshake; no
// extensions (no compression) and no subprotocols.
package websocket

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Opcodes of frames.
const (
	OpContinuation = 0x0
	OpText         = 0x1
	OpBinary       = 0x2
	OpClose        = 0x8
	OpPing         = 0x9
	OpPong         = 0xA
)

// Close codes used here.
const (
	CloseNormal     = 1000
	CloseProtocol   = 1002
	CloseTooBig     = 1009
	CloseNoStatus   = 1005 // a close frame without a code
	guid            = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxControlFrame = 125
)

// DefaultMaxMessage is the largest message ReadMessage takes unless
// Conn.MaxMessage says otherwise; a larger one closes the connection with
// CloseTooBig.
const DefaultMaxMessage int64 = 16 << 20

// CloseError is the peer closing the connection: its code and reason.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	return fmt.Sprintf("websocket closed: %d %s", e.Code, e.Reason)
}

// ErrProtocol: the peer broke the protocol.
var ErrProtocol = errors.New("websocket protocol error")

// Conn is a websocket connection. ReadMessage is for one goroutine; the
// writes (WriteMessage, Ping, Close) may come from any.
type Conn struct {
	nc     net.Conn
	br     *bufio.Reader
	client bool // a client masks what it writes; a server, what it reads

	wmu    sync.Mutex
	closed bool // a close frame was sent

	// OnPong, if set, is called for each pong (from the reading goroutine).
	OnPong func(data []byte)
	// MaxMessage caps a message's size; 0: DefaultMaxMessage.
	MaxMessage int64
}

func (c *Conn) maxMessage() int64 {
	if c.MaxMessage > 0 {
		return c.MaxMessage
	}
	return DefaultMaxMessage
}

// Dial opens a websocket to rawURL (ws:// or wss://), with header added to
// the handshake request. ctx bounds the connecting and the handshake only.
func Dial(ctx context.Context, rawURL string, header http.Header) (*Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	var secure bool
	switch u.Scheme {
	case "ws":
	case "wss":
		secure = true
	default:
		return nil, fmt.Errorf("websocket: unsupported scheme %q", u.Scheme)
	}
	host := u.Host
	if u.Port() == "" {
		if secure {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, err
	}
	if secure {
		tc := tls.Client(nc, &tls.Config{ServerName: u.Hostname()})
		if err := tc.HandshakeContext(ctx); err != nil {
			nc.Close()
			return nil, err
		}
		nc = tc
	}
	// The context's end cuts the handshake short.
	stop := context.AfterFunc(ctx, func() { nc.SetDeadline(time.Unix(1, 0)) })
	c, err := handshake(nc, u, header)
	if !stop() || err != nil {
		nc.Close()
		return nil, cmpErr(ctx.Err(), err)
	}
	nc.SetDeadline(time.Time{})
	return c, nil
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func handshake(nc net.Conn, u *url.URL, header http.Header) (*Conn, error) {
	raw := make([]byte, 16)
	rand.Read(raw)
	key := base64.StdEncoding.EncodeToString(raw)
	req := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: u.Path, RawQuery: u.RawQuery}, Host: u.Host,
		Header: http.Header{}, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
	if req.URL.Path == "" {
		req.URL.Path = "/"
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", key)
	req.Header.Set("Sec-WebSocket-Version", "13")
	if err := req.Write(nc); err != nil {
		return nil, err
	}
	br := bufio.NewReader(nc)
	res, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("websocket: handshake: %s", res.Status)
	}
	if !headerHas(res.Header, "Upgrade", "websocket") || !headerHas(res.Header, "Connection", "upgrade") {
		return nil, fmt.Errorf("%w: handshake: no upgrade to websocket", ErrProtocol)
	}
	if res.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		return nil, fmt.Errorf("%w: handshake: wrong Sec-WebSocket-Accept", ErrProtocol)
	}
	return &Conn{nc: nc, br: br, client: true}, nil
}

// Accept takes a websocket handshake on the server side (for fakes in tests).
func Accept(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if r.Method != http.MethodGet || !headerHas(r.Header, "Upgrade", "websocket") || key == "" || r.Header.Get("Sec-WebSocket-Version") != "13" {
		http.Error(w, "not a websocket handshake", http.StatusBadRequest)
		return nil, fmt.Errorf("%w: not a websocket handshake", ErrProtocol)
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "can't hijack", http.StatusInternalServerError)
		return nil, errors.New("websocket: the response can't be hijacked")
	}
	nc, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(brw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", acceptKey(key))
	if err := brw.Flush(); err != nil {
		nc.Close()
		return nil, err
	}
	return &Conn{nc: nc, br: brw.Reader}, nil
}

func acceptKey(key string) string {
	h := sha1.Sum([]byte(key + guid))
	return base64.StdEncoding.EncodeToString(h[:])
}

// headerHas reports whether the header's comma-separated values hold token,
// ignoring case.
func headerHas(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// SetReadDeadline bounds the next reads; a ping or pong counts as one.
func (c *Conn) SetReadDeadline(t time.Time) error { return c.nc.SetReadDeadline(t) }

// ReadMessage returns the next text or binary message, putting fragments
// together. It answers pings with pongs and a close with a close, and then
// returns a *CloseError.
func (c *Conn) ReadMessage() (op int, data []byte, err error) {
	var buf []byte
	op = -1
	for {
		fin, fop, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		switch fop {
		case OpPing:
			if err := c.write(OpPong, payload); err != nil {
				return 0, nil, err
			}
			continue
		case OpPong:
			if c.OnPong != nil {
				c.OnPong(payload)
			}
			continue
		case OpClose:
			ce := &CloseError{Code: CloseNoStatus}
			if len(payload) >= 2 {
				ce.Code, ce.Reason = int(binary.BigEndian.Uint16(payload)), string(payload[2:])
			}
			echo := ce.Code
			if echo == CloseNoStatus {
				echo = CloseNormal
			}
			c.Close(echo, "")
			return 0, nil, ce
		case OpText, OpBinary:
			if op != -1 {
				return 0, nil, c.fail(CloseProtocol, "a new message inside a fragmented one")
			}
			op = int(fop)
		case OpContinuation:
			if op == -1 {
				return 0, nil, c.fail(CloseProtocol, "a continuation without a message")
			}
		default:
			return 0, nil, c.fail(CloseProtocol, fmt.Sprintf("unknown opcode %d", fop))
		}
		if int64(len(buf)+len(payload)) > c.maxMessage() {
			return 0, nil, c.fail(CloseTooBig, "message too big")
		}
		buf = append(buf, payload...)
		if fin {
			if buf == nil {
				buf = []byte{}
			}
			return op, buf, nil
		}
	}
}

// fail closes the connection for a protocol error and returns it.
func (c *Conn) fail(code int, why string) error {
	c.Close(code, why)
	c.nc.Close()
	return fmt.Errorf("%w: %s", ErrProtocol, why)
}

func (c *Conn) readFrame() (fin bool, op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin, op = h[0]&0x80 != 0, h[0]&0x0F
	if h[0]&0x70 != 0 {
		return false, 0, nil, c.fail(CloseProtocol, "reserved bits set")
	}
	masked := h[1]&0x80 != 0
	if masked == c.client {
		return false, 0, nil, c.fail(CloseProtocol, "wrong masking")
	}
	n := int64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = int64(binary.BigEndian.Uint64(b[:]))
	}
	if op >= OpClose && (n > maxControlFrame || !fin) {
		return false, 0, nil, c.fail(CloseProtocol, "bad control frame")
	}
	if n < 0 || n > c.maxMessage() {
		return false, 0, nil, c.fail(CloseTooBig, "frame too big")
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return fin, op, payload, nil
}

// WriteMessage sends a text (OpText) or binary (OpBinary) message in one frame.
func (c *Conn) WriteMessage(op int, data []byte) error {
	if op != OpText && op != OpBinary {
		return fmt.Errorf("websocket: not a message opcode: %d", op)
	}
	return c.write(byte(op), data)
}

// WriteFrame sends one frame as it is, fin or not (for fakes that fragment).
func (c *Conn) WriteFrame(fin bool, op int, data []byte) error {
	return c.writeFrame(fin, byte(op), data)
}

// Ping sends a ping; its pong comes to OnPong.
func (c *Conn) Ping(data []byte) error { return c.write(OpPing, data) }

// Close sends a close frame with the code and reason (once) and, from the
// client, leaves the connection open for the peer's close to be read; call
// CloseNow to drop it.
func (c *Conn) Close(code int, reason string) error {
	c.wmu.Lock()
	if c.closed {
		c.wmu.Unlock()
		return nil
	}
	c.wmu.Unlock()
	p := make([]byte, 2, 2+len(reason))
	binary.BigEndian.PutUint16(p, uint16(code))
	p = append(p, reason...)
	if len(p) > maxControlFrame {
		p = p[:maxControlFrame]
	}
	err := c.write(OpClose, p)
	c.wmu.Lock()
	c.closed = true
	c.wmu.Unlock()
	return err
}

// CloseNow drops the connection.
func (c *Conn) CloseNow() error { return c.nc.Close() }

func (c *Conn) write(op byte, data []byte) error { return c.writeFrame(true, op, data) }

func (c *Conn) writeFrame(fin bool, op byte, data []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	h := make([]byte, 0, 14+len(data))
	b0 := op
	if fin {
		b0 |= 0x80
	}
	h = append(h, b0)
	var m byte
	if c.client {
		m = 0x80
	}
	switch n := len(data); {
	case n < 126:
		h = append(h, m|byte(n))
	case n <= 0xFFFF:
		h = append(h, m|126)
		h = binary.BigEndian.AppendUint16(h, uint16(n))
	default:
		h = append(h, m|127)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	if c.client {
		var mask [4]byte
		rand.Read(mask[:])
		h = append(h, mask[:]...)
		start := len(h)
		h = append(h, data...)
		for i := range data {
			h[start+i] ^= mask[i%4]
		}
	} else {
		h = append(h, data...)
	}
	c.nc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := c.nc.Write(h)
	return err
}
