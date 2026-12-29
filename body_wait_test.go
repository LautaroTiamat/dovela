package dovela

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// leaving is the context of a request whose client leaves when gone is set,
// with the children that were made before still not told: a context is
// cancelled a moment after its parent is, and this one holds that moment
// open. Its Done is nil until the client leaves, which tells a child made
// before that its parent never ends.
type leaving struct {
	context.Context
	gone atomic.Bool
}

var leftAlready = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

func (c *leaving) Done() <-chan struct{} {
	if c.gone.Load() {
		return leftAlready
	}
	return nil
}

func (c *leaving) Err() error {
	if c.gone.Load() {
		return context.Canceled
	}
	return nil
}

// leaveOnRead is a body whose client leaves when its first bytes are read,
// which a handler does: the context of the handler exists by then.
type leaveOnRead struct {
	io.Reader
	client *leaving
}

func (b leaveOnRead) Read(p []byte) (int, error) {
	b.client.gone.Store(true)
	return b.Reader.Read(p)
}

// A client that leaves while its body waits for room in the memory budget is
// a closed request (499), never a failure of the server (500), also in the
// moment in which the context of the request has ended and the context of
// the handler, its child, has not heard of it yet. The wait for memory
// listens to the first one, and the answer was decided by the second alone.
func TestClientGoneBeforeHandlerHears(t *testing.T) {
	left := func(t *testing.T, srv *Server, events chan RequestEvent, path, contentType, body string) {
		t.Helper()
		if err := srv.bodies.take(context.Background(), 1<<20, 0); err != nil {
			t.Fatal(err)
		}
		defer srv.bodies.give(1 << 20)
		refused := Memory().Refused
		client := &leaving{Context: context.Background()}
		r := httptest.NewRequest("POST", path, leaveOnRead{strings.NewReader(body), client}).WithContext(client)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if !client.gone.Load() {
			t.Fatal("the body was not read")
		}
		if e := <-events; e.Status != 499 || e.Code != "client_closed_request" || w.Body.Len() != 0 {
			t.Errorf("client gone: %+v %q", e, w.Body)
		}
		if Memory().Refused != refused {
			t.Errorf("a client that left counted as refused for memory")
		}
	}
	options := func(events chan RequestEvent) []Option {
		return []Option{withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 5*time.Second), observed(events)}
	}
	t.Run("JSON body", func(t *testing.T) {
		events := make(chan RequestEvent, 4)
		left(t, responsesApp(t, options(events)...), events, "/body", "application/json", `{"Text":"hello"}`)
	})
	t.Run("upload", func(t *testing.T) {
		events := make(chan RequestEvent, 4)
		srv, runs := uploadApp(t, []string{"text/csv"}, options(events)...)
		left(t, srv, events, "/upload", "text/csv", "id\n1\n")
		if runs.Load() != 0 {
			t.Errorf("the handler ran %d times for a client that left", runs.Load())
		}
	})
}
