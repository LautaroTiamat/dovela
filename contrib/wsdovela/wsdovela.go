// Package wsdovela speaks the WebSocket protocol for Dovela: an application
// whose handlers return a live.Socket calls Setup in its start function.
//
//	type Settings struct {
//		dovela.Settings
//		WebSocket wsdovela.Settings
//	}
//
//	func start(svc *dovela.Service, s *Settings) (*dovela.Server, error) {
//		if err := wsdovela.Setup(svc, s.WebSocket); err != nil {
//			return nil, err
//		}
//		…
//	}
//
// The framework does the rest: who may connect and from which pages, the
// validation and the rate of the messages, limits, pings, credentials that
// stop being valid and shutdowns. docs/REALTIME.md explains it, with a client
// for browsers.
package wsdovela

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/coder/websocket"
)

// Settings configure the WebSockets. They are read from the environment with
// the rest of the configuration (see dovela.Run). HTTP_MAX_STREAMS and the
// other limits of the event streams apply to them too.
type Settings struct {
	// MaxMessageBytes is the longest message that a client may send; one that
	// sends more is disconnected. Each connection may hold two in memory,
	// and the ones that live.Socket.Concurrency adds, which take room in
	// HTTP_BODY_MEMORY.
	MaxMessageBytes int64 `env:"WS_MAX_MESSAGE_BYTES" default:"65536" min:"1" max:"67108864"`
	// MessageRPS is how many messages per second of each connection are
	// handled, after an initial MessageBurst. The rest wait for their turn:
	// the server stops reading, and none is lost. 0 is no limit.
	MessageRPS   float64 `env:"WS_MESSAGE_RPS" default:"20" min:"0"`
	MessageBurst int     `env:"WS_MESSAGE_BURST" default:"40" min:"1"`
	// Compression compresses the messages longer than 512 bytes for the
	// clients that can read it. It takes CPU, and about 1 MB for each message
	// being compressed at the same time. Leave it off if a message may carry
	// a secret next to something that the client chose: the size of what is
	// sent would help to guess it.
	Compression bool `env:"WS_COMPRESSION"`
}

// Check reports settings that cannot work. dovela.Run calls it.
func (s Settings) Check(st dovela.Settings) error {
	if s.MessageRPS > 0 && s.MessageBurst < 1 {
		if st.Language == "es" {
			return errors.New("WS_MESSAGE_BURST debe ser 1 o más cuando WS_MESSAGE_RPS está definido")
		}
		return errors.New("WS_MESSAGE_BURST must be 1 or more when WS_MESSAGE_RPS is set")
	}
	return nil
}

// Setup adds support for WebSockets to the server of svc. Call it before
// building the server with svc.Options.
func Setup(svc *dovela.Service, s Settings) error {
	if err := s.Check(svc.Settings); err != nil {
		return err
	}
	svc.Use(s.Option())
	return nil
}

// Option is what Setup adds, for servers that are built without a
// dovela.Service, such as those of tests. MaxMessageBytes has its default if
// it is 0.
func (s Settings) Option() dovela.Option {
	if s.MaxMessageBytes <= 0 {
		s.MaxMessageBytes = 64 << 10
	}
	return dovela.WithWebSockets(upgrader{s}, dovela.WebSocketOptions{MessageRate: s.MessageRPS, MessageBurst: s.MessageBurst})
}

type upgrader struct{ s Settings }

func (u upgrader) Upgrade(w http.ResponseWriter, r *http.Request, protocol string) (dovela.WebSocketConn, error) {
	o := &websocket.AcceptOptions{InsecureSkipVerify: true} // the server checked the origin
	if protocol != "" {
		o.Subprotocols = []string{protocol}
	}
	if u.s.Compression {
		o.CompressionMode = websocket.CompressionNoContextTakeover
	}
	a := &answer{ResponseWriter: w}
	for next := w; a.hijacker == nil; {
		if h, ok := next.(http.Hijacker); ok {
			a.hijacker = h
		} else if u, ok := next.(interface{ Unwrap() http.ResponseWriter }); ok {
			next = u.Unwrap()
		} else {
			return nil, errors.New("wsdovela: the connection cannot be taken: a middleware around the handler hides http.Hijacker (give its ResponseWriter an Unwrap method), or the request came over HTTP/2")
		}
	}
	c, err := websocket.Accept(a, r, o)
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(u.s.MaxMessageBytes)
	return conn{c, a.conn}, nil
}

// answer drops what Accept writes when it fails, as the server answers with a
// problem document, and keeps the connection that it takes.
type answer struct {
	http.ResponseWriter
	hijacker http.Hijacker
	conn     net.Conn
	failed   bool
}

// Hijack implements http.Hijacker.
func (a *answer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := a.hijacker.Hijack()
	a.conn = c
	return c, rw, err
}

func (a *answer) WriteHeader(code int) {
	if a.failed = code != http.StatusSwitchingProtocols; !a.failed {
		a.ResponseWriter.WriteHeader(code)
	}
}

func (a *answer) Write(b []byte) (int, error) {
	if a.failed {
		return len(b), nil
	}
	return a.ResponseWriter.Write(b)
}

// goodbye is how long a client may take to agree to the end.
const goodbye = 3 * time.Second

type conn struct {
	c   *websocket.Conn
	net net.Conn
}

func (c conn) Read(ctx context.Context) ([]byte, error) {
	b, binary, err := c.ReadMessage(ctx)
	if err == nil && binary {
		return nil, fmt.Errorf("%w: it is binary", dovela.ErrMessageRefused)
	}
	return b, err
}

// ReadMessage is Read, also for binary messages (dovela.WebSocketBinaryConn).
// It is matched by its shape, so this module also works with a dovela that
// does not have that interface.
func (c conn) ReadMessage(ctx context.Context) (message []byte, binary bool, err error) {
	kind, b, err := c.c.Read(ctx)
	switch {
	case errors.Is(err, websocket.ErrMessageTooBig):
		return nil, false, fmt.Errorf("%w: it is longer than WS_MAX_MESSAGE_BYTES", dovela.ErrMessageRefused)
	case err != nil:
		return nil, false, err
	}
	return b, kind != websocket.MessageText, nil
}

func (c conn) Write(ctx context.Context, message []byte) error {
	return c.c.Write(ctx, websocket.MessageText, message)
}

func (c conn) Ping(ctx context.Context) error { return c.c.Ping(ctx) }

func (c conn) Close(code int, reason string) error {
	if code == 0 {
		return c.c.CloseNow()
	}
	// Close has limits of its own, but not on what is left of a message that
	// was too long, which the client may never send.
	_ = c.net.SetDeadline(time.Now().Add(goodbye))
	return c.c.Close(websocket.StatusCode(code), reason)
}
