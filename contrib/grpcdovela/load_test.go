//go:build load

// Load test: the same operations over HTTP/1.1 and gRPC, on real TCP
// connections, from many concurrent clients. It reports throughput, latency
// percentiles and errors, and checks that nothing leaks once the servers
// stop. It is not part of the normal test run:
//
//	go test -tags load -run TestLoad -v .
//	LOAD_DURATION=30s LOAD_CONCURRENCY=256 go test -tags load -run TestLoad -v .
package grpcdovela

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela/live"
)

func loadSettings(t *testing.T) (time.Duration, int) {
	d, c := 10*time.Second, 64
	if v := os.Getenv("LOAD_DURATION"); v != "" {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			t.Fatal(err)
		}
	}
	if v := os.Getenv("LOAD_CONCURRENCY"); v != "" {
		var err error
		if c, err = strconv.Atoi(v); err != nil {
			t.Fatal(err)
		}
	}
	return d, c
}

// run calls fn from conc goroutines for d and reports what happened.
func run(t *testing.T, name string, d time.Duration, conc int, fn func(ctx context.Context) error) {
	t.Helper()
	var (
		mu       sync.Mutex
		all      []time.Duration
		failures atomic.Int64
		firstErr atomic.Value
	)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var wg sync.WaitGroup
	start := time.Now()
	for range conc {
		wg.Go(func() {
			lat := make([]time.Duration, 0, 1<<16)
			for ctx.Err() == nil {
				t0 := time.Now()
				err := fn(context.Background())
				if err != nil {
					failures.Add(1)
					firstErr.CompareAndSwap(nil, err.Error())
					continue
				}
				lat = append(lat, time.Since(t0))
			}
			mu.Lock()
			all = append(all, lat...)
			mu.Unlock()
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	slices.Sort(all)
	pct := func(p float64) time.Duration {
		if len(all) == 0 {
			return 0
		}
		return all[min(len(all)-1, int(float64(len(all))*p))]
	}
	t.Logf("%-22s %8d ok %6d errors %9.0f req/s   p50 %-9v p90 %-9v p99 %-9v max %v",
		name, len(all), failures.Load(), float64(len(all))/elapsed.Seconds(),
		pct(0.50).Round(time.Microsecond), pct(0.90).Round(time.Microsecond), pct(0.99).Round(time.Microsecond), pct(1).Round(time.Microsecond))
	if failures.Load() > 0 {
		t.Errorf("%s: %d calls failed; the first: %v", name, failures.Load(), firstErr.Load())
	}
	if len(all) == 0 {
		t.Errorf("%s: no call succeeded", name)
	}
}

func TestLoad(t *testing.T) {
	d, conc := loadSettings(t)
	t.Logf("%d clients for %v each, GOMAXPROCS %d", conc, d, runtime.GOMAXPROCS(0))
	goroutines := runtime.NumGoroutine()

	// No rate limits: the test measures the server, and every client comes
	// from 127.0.0.1.
	srv := shopServerWith(t, rateLimited(testSettings(apiKey), 0, 0))

	// HTTP on a real listener.
	hs := httptest.NewServer(srv.Handler())
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: conc, MaxConnsPerHost: conc}}
	get := func(ctx context.Context) error {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, hs.URL+"/items/2", nil)
		req.Header.Set("X-API-Key", apiKey)
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			return fmt.Errorf("status %d", res.StatusCode)
		}
		return nil
	}
	body := []byte(`{"name":"lamp","price":12.5,"tags":["a","b"],"attrs":{"color":"red"}}`)
	create := func(ctx context.Context) error {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, hs.URL+"/items", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 201 {
			return fmt.Errorf("status %d", res.StatusCode)
		}
		return nil
	}
	run(t, "HTTP get", d, conc, get)
	run(t, "HTTP create", d, conc, create)

	// gRPC on a real listener, with the default settings (100 streams per
	// connection); clients share 4 connections, as a pool would.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := New(Settings{}, WithListener(lis), WithLogger(quiet()))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- tr.Serve(context.Background(), srv) }()
	c, err := describe(srv.App(), srv.Operations(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	conns := make([]*grpc.ClientConn, 4)
	for i := range conns {
		if conns[i], err = grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials())); err != nil {
			t.Fatal(err)
		}
	}
	var next atomic.Uint64
	unary := func(name, req string, md metadata.MD) func(ctx context.Context) error {
		var m *method
		for _, x := range c.methods {
			if x.name == name {
				m = x
			}
		}
		desc := c.methodDesc(m)
		in := dynamicpb.NewMessage(desc.Input())
		v, err := decodeJSON([]byte(req))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.fromJSON(in, v); err != nil {
			t.Fatal(err)
		}
		full := "/" + c.pkg + "." + c.service + "/" + name
		return func(ctx context.Context) error {
			if md != nil {
				ctx = metadata.NewOutgoingContext(ctx, md)
			}
			conn := conns[next.Add(1)%uint64(len(conns))]
			return conn.Invoke(ctx, full, in, dynamicpb.NewMessage(desc.Output()))
		}
	}
	run(t, "gRPC get", d, conc, unary("ItemsGet", `{"id":2}`, metadata.Pairs("x-api-key", apiKey)))
	run(t, "gRPC create", d, conc, unary("ItemsCreate", `{"body":`+string(body)+`}`, nil))
	run(t, "gRPC get (large)", d, conc, unary("ItemsGet", `{"id":1}`, metadata.Pairs("x-api-key", apiKey)))

	// Stop everything; the goroutines must return to where they started.
	for _, conn := range conns {
		_ = conn.Close()
	}
	if err := tr.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	client.CloseIdleConnections()
	hs.Close()
	var ms runtime.MemStats
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > goroutines+2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	runtime.GC()
	runtime.ReadMemStats(&ms)
	t.Logf("after shutdown: %d goroutines (%d before), heap in use %.1f MiB", runtime.NumGoroutine(), goroutines, float64(ms.HeapInuse)/(1<<20))
	if runtime.NumGoroutine() > goroutines+2 {
		buf := make([]byte, 1<<16)
		t.Errorf("goroutines leaked:\n%s", buf[:runtime.Stack(buf, true)])
	}
}

// TestLoadEvents keeps a few hundred streams of events open over four
// connections, fed by one hub that publishes faster than some of them read:
// every client gets every event, in order.
func TestLoadEvents(t *testing.T) {
	const streams, events = 300, 400
	before := runtime.NumGoroutine()
	hub := live.NewHub[any](live.WithHistory(2 * events))
	f := &feed{watch: func(r *http.Request) (ticks, error) { return hub.Subscribe(r.Context(), "", "a"), nil }}
	s := feedSettings()
	s.HTTP.MaxStreamsPerClient = 0
	h, addr := startTCP(t, f.server(t, s), Settings{Events: true})
	conns := make([]*grpc.ClientConn, 4)
	for i := range conns {
		conns[i] = dialTCP(t, addr)
	}
	var wg sync.WaitGroup
	began := time.Now()
	for i := range streams {
		stream := h.listen(withKey(t.Context()), conns[i%len(conns)], "FeedWatch", `{"topic": "a"}`)
		wg.Go(func() {
			for n := 0; n < events; {
				m, err := h.next(stream, "FeedWatch")
				if err != nil {
					t.Errorf("stream %d after %d events: %v", i, n, err)
					return
				}
				if !strings.Contains(m, `"data"`) {
					continue
				}
				if !strings.Contains(m, fmt.Sprintf(`"n":%d}`, n)) {
					t.Errorf("stream %d: event %d is %s", i, n, m)
					return
				}
				if n++; i%10 == 0 && n%20 == 0 {
					time.Sleep(5 * time.Millisecond)
				}
			}
		})
	}
	for hub.Subscribers() < streams {
		time.Sleep(time.Millisecond)
	}
	for i := range events {
		if err := hub.Publish(t.Context(), "a", "", tick{N: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	t.Logf("%d events to %d streams in %v", events, streams, time.Since(began).Round(time.Millisecond))
	_ = hub.Close()
	for _, conn := range append(conns, h.conn) {
		_ = conn.Close()
	}
	f.reasons(t, streams)
	sameGoroutines(t, before+2) // the server that listens
}
