package grpcdovela

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela"
)

// toJSON is the JSON of a message, decoded.
func (c *contract) toJSON(m protoreflect.Message) (map[string]any, error) {
	b, err := c.appendMessage(nil, m)
	if err != nil {
		return nil, err
	}
	v, err := decodeJSON(b)
	out, _ := v.(map[string]any)
	return out, err
}

// What goes in comes out byte for byte the same each time, with every escape
// and number JSON has, and with the nulls of a list of any values in place.
func TestJSONRoundTrip(t *testing.T) {
	srv := shopServer(t)
	c, err := describe(srv.App(), srv.Operations(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	item := c.desc.Messages().ByName("Item")
	for _, s := range []string{
		`{"name":"q\"b\\s/\n\r\t\u0001\u001f<&>\u2028 ñ 東京 😀"}`,
		`{"price":0.1}`, `{"price":1e+300}`, `{"price":-2.5e-9}`, `{"price":123456789012345680000}`,
		`{"extra":{"z":null,"a":[1,null,{"b":null,"a":[]},"x",true,-1.5e-7]}}`,
		`{"extra":{}}`,
	} {
		v, err := decodeJSON([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		m := dynamicpb.NewMessage(item)
		if err := c.fromJSON(m, v); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		first, err := c.appendMessage(nil, m)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		for range 5 {
			if again, _ := c.appendMessage(nil, m); string(again) != string(first) {
				t.Fatalf("not stable: %s, %s", first, again)
			}
		}
		var want, got any
		if err := json.Unmarshal(first, &got); err != nil {
			t.Fatalf("invalid JSON %s: %v", first, err)
		}
		_ = json.Unmarshal([]byte(s), &want)
		if jsonOf(t, got) != jsonOf(t, want) {
			t.Errorf("%s became %s", s, first)
		}
	}
}

// A call that panics ends with Internal, and the server goes on. gRPC would
// let the panic stop the process.
func TestPanicsEndTheCall(t *testing.T) {
	what := any(http.ErrAbortHandler)
	boom := func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) { panic(what) }
	h := start(t, shopServer(t), Settings{}, WithServerOptions(grpc.UnaryInterceptor(boom)))
	for _, v := range []any{http.ErrAbortHandler, "bug"} {
		what = v
		if _, err := h.call(t.Context(), "ItemsCount", `{}`); status.Code(err) != codes.Internal || strings.Contains(err.Error(), "bug") {
			t.Errorf("%v: %v", v, err)
		}
	}
}

// A handler that ignores its context does not hold back the shutdown.
func TestShutdownDoesNotWaitForever(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	stuck := func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
		close(entered)
		<-leave
		return nil, context.Canceled
	}
	h := start(t, shopServer(t), Settings{}, WithServerOptions(grpc.UnaryInterceptor(stuck)))
	go func() { _, _ = h.call(context.Background(), "ItemsCount", `{}`) }()
	<-entered
	defer close(leave)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.tr.Shutdown(ctx) }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown waits for a handler that ignores its context")
	}
}

// A certificate renewed with the times of the one before (coarse clocks,
// archives that keep them) is served too.
func TestTLSReloadSameTime(t *testing.T) {
	old := certReloadEvery
	certReloadEvery = 0
	t.Cleanup(func() { certReloadEvery = old })
	dir, at := t.TempDir(), time.Now().Add(-time.Hour)
	var first, second []byte
	f := &certFiles{}
	for _, der := range []*[]byte{&first, &second} {
		f.cert, f.key = writeCert(t, dir, "server")
		for _, name := range []string{f.cert, f.key} {
			if err := os.Chtimes(name, at, at); err != nil {
				t.Fatal(err)
			}
		}
		c, err := f.get(nil)
		if err != nil {
			t.Fatal(err)
		}
		*der = c.Certificate[0]
	}
	if string(first) == string(second) {
		t.Error("the renewed certificate was missed")
	}
}

// TestReadTimeout: a call that never sends its message ends, without holding
// back the shutdown, and one that did may take its time.
func TestReadTimeout(t *testing.T) {
	slow := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		time.Sleep(300 * time.Millisecond)
		return next(ctx, req)
	}
	h := start(t, shopServer(t), Settings{ReadTimeout: 100 * time.Millisecond}, WithServerOptions(grpc.UnaryInterceptor(slow)))
	for _, method := range []string{"/shop.v2.ShopService/ItemsCount", "/grpc.health.v1.Health/Check", "/grpc.health.v1.Health/Watch"} {
		stream, err := h.conn.NewStream(t.Context(), &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, method)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if err := stream.RecvMsg(&healthgrpc.HealthCheckResponse{}); status.Code(err) != codes.Canceled {
			t.Errorf("%s: %v", method, err)
		}
		if d := time.Since(began); d > 5*time.Second {
			t.Errorf("%s: it waited %s", method, d)
		}
	}
	if _, err := h.call(t.Context(), "ItemsCount", "{}"); err != nil {
		t.Errorf("a slow handler: %v", err)
	}
	w, err := healthgrpc.NewHealthClient(h.conn).Watch(t.Context(), &healthgrpc.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Recv(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := w.Context().Err(); err != nil {
		t.Errorf("a watcher was cut: %v", err)
	}
}

// TestShutdownEndsReflection: a reflection client that stays connected does
// not hold back the shutdown.
func TestShutdownEndsReflection(t *testing.T) {
	on := true
	h := start(t, shopServer(t), Settings{Reflection: &on, ReadTimeout: 50 * time.Millisecond})
	stream, err := reflectionv1.NewServerReflectionClient(h.conn).ServerReflectionInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := stream.Send(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_ListServices{}}); err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Recv(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond) // longer than the timeout of a message
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := h.tr.Shutdown(ctx); err != nil {
		t.Error(err)
	}
}

// TestNullOutput: an operation whose output is nullable answers null with the
// empty message.
func TestNullOutput(t *testing.T) {
	m := `{"schema":1,"generator":"t","app":{"name":"Shop","version":"1.0.0","module":"x/y"},"security":{"api_key_header":"X-API-Key"},
	"schemas":[{"name":"Item","type":"object","properties":[{"name":"id","schema":{"type":"integer","format":"int64"}}]}],
	"endpoints":[{"id":"items.claim","method":"POST","path":"/claim","summary":"s","security":"none","status":200,"output":{"go_type":"*shop.Item","schema":{"ref":"Item","nullable":true}}}]}`
	srv, err := dovela.New(dovela.App{Manifest: []byte(m), Routes: []dovela.Route{{ID: "items.claim", Method: "POST", Path: "/claim", Security: "none",
		Handle: func(w http.ResponseWriter, _ *http.Request) error { _, err := io.WriteString(w, "null\n"); return err }}}},
		append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := start(t, srv, Settings{}).call(t.Context(), "ItemsClaim", "{}"); err != nil || len(out) != 0 {
		t.Errorf("%v %v", out, err)
	}
}

// TestStalledCallsDoNotBlock: calls that stop before or after their message
// take no place from the others.
func TestStalledCallsDoNotBlock(t *testing.T) {
	h := start(t, shopServer(t), Settings{DecodeMemoryBytes: 1}) // one slot
	for i := range 6 {
		stream, err := h.conn.NewStream(t.Context(), &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, "/shop.v2.ShopService/ItemsCount")
		if err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 { // sent, but not closed
			if err := stream.SendMsg(&healthgrpc.HealthCheckRequest{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := h.call(ctx, "ItemsCount", "{}"); err != nil {
		t.Errorf("a call among stalled ones: %v", err)
	}
}
