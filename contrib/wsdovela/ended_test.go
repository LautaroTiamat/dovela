package wsdovela

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
	"github.com/coder/websocket"
)

// A client that does not read is let go a second after its access ends, and
// not after all the time that it has to read.
func TestEndedDeafClient(t *testing.T) {
	st, off := dovela.DefaultSettings(), false
	st.Docs.Enabled, st.HTTP.StreamWriteTimeout = &off, time.Minute
	svc := &dovela.Service{Settings: st, Logger: slog.New(slog.DiscardHandler)}
	if err := Setup(svc, settings); err != nil {
		t.Fatal(err)
	}
	ends := make(chan dovela.StreamEvent, 1)
	srv, err := dovela.New(dovela.App{
		Manifest: []byte(strings.Replace(manifest, `"security": "none"`, `"security": "bearer"`, 1)),
		Routes: []dovela.Route{{ID: "items.desk", Method: "GET", Path: "/desk", Security: "bearer", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return dovela.ServeSocket(w, r, "Desk message", live.Socket[item, item]{
				Events: func(yield func(live.Event[item], error) bool) {
					text := strings.Repeat("x", 8<<10)
					for yield(live.Event[item]{Data: item{Text: text}}, nil) {
					}
				},
				Receive: func(context.Context, item) error { return nil },
			}, func(r *http.Request, message []byte, in *item) error { return rt.DecodeMessage(r, message, in) })
		}}},
	}, svc.Options(
		dovela.WithBearer(func(context.Context, string) (dovela.Principal, error) { return dovela.Principal{Subject: "ana"}, nil }),
		dovela.WithObserver(dovela.Observer{StreamEnd: func(_ context.Context, e dovela.StreamEvent) { ends <- e }}))...)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	defer func() { cancel(); <-done }()
	c, _, err := websocket.Dial(t.Context(), "ws://"+l.Addr().String()+"/desk", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer x"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	time.Sleep(500 * time.Millisecond) // the connection fills
	began := time.Now()
	if n := srv.EndStreams("ana"); n != 1 {
		t.Errorf("%d streams ended", n)
	}
	select {
	case e := <-ends:
		if took := time.Since(began); e.Reason != "ended" || took > 5*time.Second {
			t.Errorf("%+v after %s", e, took)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still open")
	}
}
