package sim

import (
	"bytes"
	"context"
	"io"
	"sync"
)

// Socket is the client of a WebSocket that the docs console opens: it sends
// the message of the reader, and keeps what the server answers, a message in
// each line.
type Socket struct {
	mu   sync.Mutex
	in   [][]byte
	out  bytes.Buffer
	once sync.Once
	end  chan struct{}
}

type socketKey struct{}

func withSocket(ctx context.Context, messages ...[]byte) (context.Context, *Socket) {
	s := &Socket{in: messages, end: make(chan struct{})}
	return context.WithValue(ctx, socketKey{}, s), s
}

// SocketOf returns the client of ctx; nil when it is a real one.
func SocketOf(ctx context.Context) *Socket {
	s, _ := ctx.Value(socketKey{}).(*Socket)
	return s
}

// Read returns the next message of the reader, and waits for the end after
// the last one.
func (s *Socket) Read(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	if len(s.in) > 0 {
		m := s.in[0]
		s.in = s.in[1:]
		s.mu.Unlock()
		return m, nil
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.end:
		return nil, io.EOF
	}
}

// Write keeps a message, up to a little more than MaxBody in all.
func (s *Socket) Write(_ context.Context, m []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.out.Len() <= MaxBody {
		s.out.Write(m)
		s.out.WriteByte('\n')
	}
	return nil
}

// Ping does nothing: there is nobody to lose.
func (s *Socket) Ping(context.Context) error { return nil }

// Close ends a Read in progress.
func (s *Socket) Close(int, string) error {
	s.once.Do(func() { close(s.end) })
	return nil
}

func (s *Socket) text() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.out.Bytes())
}
