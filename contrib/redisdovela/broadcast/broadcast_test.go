package broadcast

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela/live"
)

// client returns a client of the server of REDISDOVELA_URL, or of a miniredis,
// and the options of a stream of the test's own.
func client(t testing.TB) (*redis.Client, Options) {
	t.Helper()
	o := Options{Prefix: fmt.Sprintf("test:%s:%d:", t.Name(), time.Now().UnixNano())}
	ro := &redis.Options{}
	if url := os.Getenv("REDISDOVELA_URL"); url != "" {
		var err error
		if ro, err = redis.ParseURL(url); err != nil {
			t.Fatal(err)
		}
	} else {
		ro.Addr = miniredis.RunT(t).Addr()
	}
	c := redis.NewClient(ro)
	t.Cleanup(func() {
		c.Del(context.Background(), o.Prefix+"hub")
		c.Close()
	})
	return c, o
}

func hub(t testing.TB, b live.Broadcaster, opts ...live.Option) *live.Hub[int] {
	h := live.NewHub[int](append([]live.Option{live.WithBroadcaster(b), live.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))}, opts...)...)
	t.Cleanup(func() { h.Close() })
	return h
}

// watcher keeps what a subscription brings.
type watcher struct {
	mu     sync.Mutex
	events []live.Event[int]
}

func watch(t testing.TB, h *live.Hub[int], after string) *watcher {
	w := &watcher{}
	n := h.Subscribers()
	go func() {
		for e, err := range h.Subscribe(t.Context(), after, "a") {
			if err != nil {
				return
			}
			w.mu.Lock()
			if e.Kind != live.Position {
				w.events = append(w.events, e)
			}
			w.mu.Unlock()
		}
	}()
	for h.Subscribers() == n {
		time.Sleep(time.Millisecond)
	}
	return w
}

// wait waits for n events and returns the data of all, with -1 for a reset.
func (w *watcher) wait(t testing.TB, n int) []int {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		w.mu.Lock()
		if len(w.events) >= n {
			out := make([]int, len(w.events))
			for i, e := range w.events {
				if out[i] = e.Data; e.Kind == live.Reset {
					out[i] = -1
				}
			}
			w.mu.Unlock()
			return out
		}
		got := len(w.events)
		w.mu.Unlock()
		if time.Now().After(end) {
			t.Fatalf("%d events, want %d", got, n)
		}
	}
}

func publish(t testing.TB, h *live.Hub[int], values ...int) {
	t.Helper()
	for _, v := range values {
		if err := h.Publish(t.Context(), "a", "n", v); err != nil {
			t.Fatal(err)
		}
	}
}

func equal(t testing.TB, got []int, want ...int) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReplicas(t *testing.T) {
	c, o := client(t)
	one, two := hub(t, New(c, "hub", o)), hub(t, New(c, "hub", o))
	w1, w2 := watch(t, one, ""), watch(t, two, "")
	publish(t, one, 1, 2)
	publish(t, two, 3)
	equal(t, w1.wait(t, 3), 1, 2, 3)
	equal(t, w2.wait(t, 3), 1, 2, 3)
	if w1.at(1) != w2.at(1) || w1.at(1).Name != "n" {
		t.Errorf("%+v and %+v", w1.at(1), w2.at(1))
	}
	// A client of the first goes on in the second, and in one that starts now.
	equal(t, watch(t, two, w1.at(0).ID).wait(t, 2), 2, 3)
	three := hub(t, New(c, "hub", o), live.WithHistory(3))
	publish(t, one, 4)
	equal(t, watch(t, three, w1.at(1).ID).wait(t, 2), 3, 4)
	equal(t, watch(t, three, w1.at(0).ID).wait(t, 1), -1) // it only asked for three

	// Publishing does not depend on who asked for it being there.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := one.Publish(gone, "a", "", 5); err != nil {
		t.Error(err)
	}
	equal(t, w2.wait(t, 5), 1, 2, 3, 4, 5)
}

// A stream that is deleted, or that moved on while a hub was away, makes the
// clients load their state again, and later events still arrive.
func TestGaps(t *testing.T) {
	c, o := client(t)
	o.MaxLen = 1000
	b := New(c, "hub", o)
	h := hub(t, b)
	w := watch(t, h, "")
	publish(t, h, 1)
	equal(t, w.wait(t, 1), 1)
	if err := c.Del(t.Context(), o.Prefix+"hub").Err(); err != nil {
		t.Fatal(err)
	}
	equal(t, w.wait(t, 2), 1, -1)
	publish(t, h, 2)
	equal(t, w.wait(t, 3), 1, -1, 2)

	last := w.at(2).ID
	for i := range 3000 {
		if err := b.Publish(t.Context(), live.Message{Topic: "a", Data: fmt.Append(nil, i)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := c.XLen(t.Context(), o.Prefix+"hub").Val(); n < 1000 || n > 1200 {
		t.Errorf("%d events kept", n)
	}
	err := b.Follow(t.Context(), last, 10, func(live.Message) { t.Error("delivered after a gap") }, func() {})
	if err != live.ErrGap {
		t.Error(err)
	}
}

// The permissions of docs/REALTIME.md are enough.
func TestACL(t *testing.T) {
	if os.Getenv("REDISDOVELA_URL") == "" {
		t.Skip("needs a real server (REDISDOVELA_URL)")
	}
	c, o := client(t)
	user := fmt.Sprintf("acl-%d", time.Now().UnixNano())
	if err := c.Do(t.Context(), "ACL", "SETUSER", user, "reset", "on", ">pw", "~"+o.Prefix+"*", "-@all", "+@connection",
		"+xadd", "+xread", "+xrange", "+xrevrange").Err(); err != nil {
		t.Fatal(err)
	}
	defer c.Do(context.Background(), "ACL", "DELUSER", user)
	uc := redis.NewClient(&redis.Options{Addr: c.Options().Addr, Username: user, Password: "pw"})
	defer uc.Close()
	one := hub(t, New(uc, "hub", o))
	w := watch(t, one, "")
	publish(t, one, 1, 2)
	equal(t, w.wait(t, 2), 1, 2)
	w.mu.Lock()
	first := w.events[0].ID
	w.mu.Unlock()
	equal(t, watch(t, hub(t, New(uc, "hub", o)), first).wait(t, 1), 2)
}

func TestNoClient(t *testing.T) {
	var c *redis.Client
	if New(nil, "x", Options{}) != nil || New(c, "x", Options{}) != nil {
		t.Fatal("a broadcaster without a server")
	}
	h := hub(t, New(c, "x", Options{}))
	w := watch(t, h, "")
	publish(t, h, 1)
	equal(t, w.wait(t, 1), 1)
}

// The server goes away and comes back with its data: nobody misses anything.
func TestOutage(t *testing.T) {
	m := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	defer c.Close()
	h := hub(t, New(c, "hub", Options{}))
	w := watch(t, h, "")
	publish(t, h, 1, 2)
	equal(t, w.wait(t, 2), 1, 2)
	m.Close()
	if err := h.Publish(t.Context(), "a", "", 3); err == nil {
		t.Error("published to nowhere")
	}
	time.Sleep(300 * time.Millisecond)
	if err := m.Restart(); err != nil {
		t.Fatal(err)
	}
	publish(t, h, 4)
	equal(t, w.wait(t, 3), 1, 2, 4)
}

// The network stops carrying anything, without closing a connection, and the
// connections of that time never work again: the hub notices by itself, and
// soon after the network is back it has everything.
func TestSilence(t *testing.T) {
	direct, o := client(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var silent atomic.Bool
	pipe := func(to, from net.Conn, mute *atomic.Bool) {
		buf := make([]byte, 32<<10)
		for {
			n, err := from.Read(buf)
			if silent.Load() {
				mute.Store(true)
			}
			if !mute.Load() {
				_, _ = to.Write(buf[:n])
			}
			if err != nil {
				to.Close()
				return
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", direct.Options().Addr)
			if err != nil {
				c.Close()
				continue
			}
			mute := new(atomic.Bool)
			go pipe(s, c, mute)
			go pipe(c, s, mute)
		}
	}()
	far := redis.NewClient(&redis.Options{Addr: l.Addr().String()})
	defer far.Close()
	one, two := hub(t, New(direct, "hub", o)), hub(t, New(far, "hub", o))
	w := watch(t, two, "")
	publish(t, one, 1)
	equal(t, w.wait(t, 1), 1)
	silent.Store(true)
	publish(t, one, 2)
	time.Sleep(4 * time.Second)
	publish(t, one, 3)
	silent.Store(false)
	back := time.Now()
	equal(t, w.wait(t, 3), 1, 2, 3)
	if d := time.Since(back); d > 7*time.Second {
		t.Errorf("it took %v", d)
	} else {
		t.Logf("everything %v after the network came back", d)
	}
}

// TestLoad is the integration run: three replicas publish at once on a real
// server and each subscriber of each of them gets everything, in one order.
func TestLoad(t *testing.T) {
	if os.Getenv("REDISDOVELA_URL") == "" {
		t.Skip("needs REDISDOVELA_URL")
	}
	const replicas, each = 3, 20000
	c, o := client(t)
	o.MaxLen = replicas * each
	var hubs []*live.Hub[int]
	var watchers []*watcher
	for range replicas {
		h := hub(t, New(c, "hub", o), live.WithHistory(replicas*each))
		hubs = append(hubs, h)
		for range 5 {
			watchers = append(watchers, watch(t, h, ""))
		}
	}
	start := time.Now()
	var wg sync.WaitGroup
	for r, h := range hubs {
		for p := range 10 {
			wg.Go(func() {
				for i := range each / 10 {
					if err := h.Publish(context.Background(), "a", "", (r*10+p)*each+i); err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
	}
	wg.Wait()
	first := watchers[0].wait(t, replicas*each)
	t.Logf("%.0f events/s published by %d replicas and received by %d subscribers", float64(replicas*each)/time.Since(start).Seconds(), replicas, len(watchers))
	for _, w := range watchers {
		if !slices.Equal(w.wait(t, replicas*each), first) {
			t.Error("another order, or events missing")
		}
	}
	if slices.Contains(first, -1) || len(first) != replicas*each {
		t.Error("resets, or repeated events", len(first))
	}
}

func (w *watcher) at(i int) live.Event[int] {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.events[i]
}

// slowConn brings each answer late.
type slowConn struct{ net.Conn }

func (c slowConn) Read(b []byte) (int, error) {
	time.Sleep(200 * time.Millisecond)
	return c.Conn.Read(b)
}

// TestSlowHistory: the timeout of the client, meant for the commands of a
// request, does not cut the history.
func TestSlowHistory(t *testing.T) {
	c, o := client(t)
	first := hub(t, New(c, "hub", o))
	publish(t, first, 1, 2, 3)
	ro := *c.Options()
	ro.ReadTimeout, ro.ContextTimeoutEnabled, ro.MaxRetries = 100*time.Millisecond, true, -1
	ro.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		return slowConn{conn}, err
	}
	// The connection is made with the timeout of the client: let it pass.
	ro.Protocol, ro.DisableIdentity = 2, true
	slow := redis.NewClient(&ro)
	t.Cleanup(func() { slow.Close() })
	seen := make(chan string, 10)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	go func() {
		_ = New(slow, "hub", o).Follow(ctx, "", 10, func(m live.Message) { seen <- string(m.Data) }, func() { seen <- "ready" })
	}()
	for _, want := range []string{"1", "2", "3", "ready"} {
		select {
		case got := <-seen:
			if got != want {
				t.Errorf("%s, want %s", got, want)
			}
		case <-ctx.Done():
			t.Fatal("the history did not arrive")
		}
	}
}
