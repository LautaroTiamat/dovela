package live

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

// client reads a subscription in the background.
type client struct {
	mu     sync.Mutex
	events []Event[int]
	err    error
	stop   context.CancelFunc
	done   chan struct{}
}

func subscribe(t *testing.T, h *Hub[int], after string, topics ...string) *client {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	c := &client{stop: stop, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		for e, err := range h.Subscribe(ctx, after, topics...) {
			c.mu.Lock()
			if c.err = err; err == nil {
				c.events = append(c.events, e)
			}
			c.mu.Unlock()
		}
	}()
	return c
}

// seen returns what the client got: numbers, "pos" and "reset".
func (c *client) seen() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := ""
	for _, e := range c.events {
		switch e.Kind {
		case Data:
			out += " " + strconv.Itoa(e.Data)
		case Position:
			out += " pos"
		case Reset:
			out += " reset"
		}
	}
	return out
}

func (c *client) lastID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.events[len(c.events)-1].ID
}

func publish(t *testing.T, h *Hub[int], topic string, values ...int) {
	t.Helper()
	for _, v := range values {
		if err := h.Publish(t.Context(), topic, "", v); err != nil {
			t.Fatal(err)
		}
	}
}

func want(t *testing.T, c *client, seen string) {
	t.Helper()
	synctest.Wait()
	if got := c.seen(); got != seen {
		t.Fatalf("got %q, want %q", got, seen)
	}
}

func TestHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub[int](WithHistory(10))
		a, ab, other := subscribe(t, h, "", "a"), subscribe(t, h, "", "a", "b", "a"), subscribe(t, h, "", "c")
		synctest.Wait()
		if h.Subscribers() != 3 {
			t.Fatal(h.Subscribers())
		}
		publish(t, h, "a", 1)
		publish(t, h, "b", 2, 3)
		publish(t, h, "a", 4)
		want(t, a, " pos 1 4")
		want(t, ab, " pos 1 2 3 4")
		want(t, other, " pos")

		// Resume where it was, also from the position given at the start.
		at := a.lastID()
		a.stop()
		<-a.done
		publish(t, h, "b", 5)
		publish(t, h, "a", 6, 7)
		want(t, subscribe(t, h, at, "a"), " pos 6 7")
		want(t, subscribe(t, h, other.lastID(), "a", "b"), " pos 1 2 3 4 5 6 7")
		// Unknown, or no longer kept.
		want(t, subscribe(t, h, "x-9", "a"), " reset")
		for i := range 10 {
			publish(t, h, "z", i)
		}
		want(t, subscribe(t, h, at, "a"), " reset")

		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		<-ab.done
		synctest.Wait()
		if h.Subscribers() != 0 {
			t.Fatal(h.Subscribers())
		}
		if err := h.Publish(t.Context(), "a", "", 1); !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
		c := subscribe(t, h, "", "a")
		<-c.done
		if !errors.Is(c.err, ErrClosed) {
			t.Fatal(c.err)
		}
	})
}

// A client may load its state as soon as the response starts, so it must get
// what is published since Subscribe was called, not since the events are read.
func TestSubscribeStartsAtOnce(t *testing.T) {
	read := func(events Events[int]) string {
		c := &client{}
		for e := range events {
			if c.events = append(c.events, e); e.Kind == Reset || e.Data == 2 {
				break
			}
		}
		return c.seen()
	}
	synctest.Test(t, func(t *testing.T) {
		h := NewHub[int]()
		defer h.Close()
		events := h.Subscribe(t.Context(), "", "a")
		publish(t, h, "a", 1, 2)
		if got := read(events); got != " pos 1 2" {
			t.Error(got)
		}

		// The broadcaster came between one thing and the other.
		b := newMemory()
		b.down = errors.New("down")
		shared := NewHub[int](WithBroadcaster(b), WithLogger(slog.New(slog.DiscardHandler)))
		defer shared.Close()
		events = shared.Subscribe(t.Context(), "", "a")
		b.change(func() { b.down = nil })
		time.Sleep(10 * time.Second)
		publish(t, shared, "a", 1)
		synctest.Wait()
		if got := read(events); got != " reset" {
			t.Error(got)
		}
	})
}

// A topic that nobody listens to and has no events kept leaves nothing behind.
func TestHubForgetsTopics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub[int](WithHistory(8))
		defer h.Close()
		for i := range 1000 {
			c := subscribe(t, h, "", "t"+strconv.Itoa(i))
			synctest.Wait()
			publish(t, h, "t"+strconv.Itoa(i), i)
			c.stop()
			<-c.done
		}
		if len(h.topics) != 8 || len(h.byID) != 8 {
			t.Fatal(len(h.topics), len(h.byID))
		}
	})
}

// A client that is slower than the events gets what it can, and a reset when
// it missed some. The others do not notice.
func TestHubSlowSubscriber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub[int](WithHistory(100))
		defer h.Close()
		fast := subscribe(t, h, "", "a")
		synctest.Wait()
		var slow []string
		gate := make(chan struct{})
		go func() {
			for e := range h.Subscribe(t.Context(), "", "a") {
				slow = append(slow, fmt.Sprint(e.Kind, e.Data))
				<-gate
			}
		}()
		synctest.Wait()
		all := " pos"
		for i := range 100 {
			publish(t, h, "a", i)
			all += " " + strconv.Itoa(i)
			synctest.Wait()
		}
		gate <- struct{}{} // position done: takes the first batch
		synctest.Wait()
		for i := 100; i < 300; i++ {
			publish(t, h, "a", i)
			all += " " + strconv.Itoa(i)
			synctest.Wait()
		}
		for range batch + 1 {
			gate <- struct{}{}
		}
		synctest.Wait()
		publish(t, h, "a", 300)
		gate <- struct{}{}
		synctest.Wait()
		want(t, fast, all+" 300")
		expected := []string{"1 0"}
		for i := range batch {
			expected = append(expected, "0 "+strconv.Itoa(i))
		}
		expected = append(expected, "2 0", "0 300")
		if fmt.Sprint(slow) != fmt.Sprint(expected) {
			t.Fatal(slow)
		}
	})
}

// Events of other topics move the position of a client along, so it does not
// have to load everything again for having been quiet.
func TestHubPosition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub[int](WithHistory(10))
		defer h.Close()
		c := subscribe(t, h, "", "a")
		for range 3 {
			synctest.Wait()
			for i := range 25 {
				publish(t, h, "b", i)
			}
			time.Sleep(positionEvery + time.Second)
		}
		time.Sleep(10 * positionEvery) // and nothing while nothing happens
		want(t, c, " pos pos pos pos")
		publish(t, h, "b", 1, 2, 3)
		publish(t, h, "a", 7)
		want(t, c, " pos pos pos pos 7")
		id := c.events[3].ID
		want(t, subscribe(t, h, id, "a"), " pos 7")
	})
}

// An event published again with its key is left out, long after the first one is
// no longer kept, and leaving it out changes nothing for a client that resumes.
func TestPublishOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		once := func(h *Hub[int], key string, v int) {
			t.Helper()
			if err := h.PublishOnce(t.Context(), key, "a", "", v); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		for name, opts := range map[string][]Option{"alone": nil, "shared": {WithBroadcaster(newMemory())}} {
			h := NewHub[int](append(opts, WithHistory(10))...)
			c := subscribe(t, h, "", "a")
			synctest.Wait()
			once(h, "k1", 1)
			once(h, "k1", 1)
			at := c.lastID()
			once(h, "k2", 2)
			once(h, "k2", 2)
			want(t, c, " pos 1 2")
			want(t, subscribe(t, h, at, "a"), " pos 2")
			at = c.lastID()
			once(h, "k1", 1)
			once(h, "", 3)
			once(h, "", 3)
			want(t, subscribe(t, h, at, "a"), " pos 3 3")
			want(t, c, " pos 1 2 3 3")
			fill := func(n int) {
				for i := range n {
					if err := h.PublishOnce(t.Context(), "f"+strconv.Itoa(i), "b", "", i); err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait()
			}
			fill(keysKept - 1)
			once(h, "k1", 1)
			want(t, c, " pos 1 2 3 3")
			fill(3 * keysKept)
			once(h, "k1", 4) // forgotten at last
			want(t, c, " pos 1 2 3 3 4")
			if n := len(h.keys[0]) + len(h.keys[1]); n > 2*keysKept {
				t.Errorf("%s: %d keys kept", name, n)
			}
			h.Close()
		}
	})
}

// A replica that started after the first event takes the second for news. Its
// clients resume from it in the others, which left it out.
func TestRepeatedElsewhere(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMemory()
		old := NewHub[int](WithBroadcaster(m), WithHistory(3))
		defer old.Close()
		once := func(key string, v int) {
			t.Helper()
			if err := old.PublishOnce(t.Context(), key, "a", "", v); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		once("k", 1)
		for i := range 5 {
			once("", 10+i)
		}
		young := NewHub[int](WithBroadcaster(m), WithHistory(3))
		defer young.Close()
		synctest.Wait()
		a, b := subscribe(t, old, "", "a"), subscribe(t, young, "", "a")
		synctest.Wait()
		once("k", 1)
		want(t, a, " pos")
		want(t, b, " pos 1")
		once("", 20)
		at := b.events[1].ID
		want(t, subscribe(t, old, at, "a"), " pos 20")
	})
}

func TestPublishInSimulation(t *testing.T) {
	h := NewHub[int]()
	defer h.Close()
	if err := h.Publish(sim.Mark(t.Context()), "a", "", 1); err != nil || h.next != 1 {
		t.Fatal(err, h.next)
	}
}

func TestMap(t *testing.T) {
	boom := errors.New("boom")
	in := func(yield func(Event[int], error) bool) {
		_ = yield(Event[int]{ID: "1", Name: "n", Data: 5}, nil) &&
			yield(Event[int]{ID: "2", Kind: Position}, nil) && yield(Event[int]{}, boom) && yield(Event[int]{Data: 9}, nil)
	}
	calls, got := 0, ""
	for e, err := range Map(in, func(n int) string { calls++; return strconv.Itoa(n * 2) }) {
		got += fmt.Sprintf("%+v %v;", e, err)
		if err != nil {
			break
		}
	}
	if got != "{ID:1 Name:n Data:10 Kind:0} <nil>;{ID:2 Name: Data: Kind:1} <nil>;{ID: Name: Data: Kind:0} boom;" || calls != 1 {
		t.Fatal(got, calls)
	}
	for range Map[int, int](nil, nil) {
		t.Fatal("no events expected")
	}
}

// log is a Broadcaster in memory, which can fail and lose its messages.
type memory struct {
	mu   sync.Mutex
	kept []Message
	n    int
	wake chan struct{}
	down error
}

func newMemory() *memory { return &memory{wake: make(chan struct{})} }

func (b *memory) change(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
	close(b.wake)
	b.wake = make(chan struct{})
}

func (b *memory) Publish(_ context.Context, m Message) (err error) {
	b.change(func() {
		if err = b.down; err == nil {
			b.n++
			m.ID = strconv.Itoa(b.n)
			b.kept = append(b.kept, m)
		}
	})
	return err
}

func (b *memory) Follow(ctx context.Context, after string, history int, deliver func(Message), ready func()) error {
	b.mu.Lock()
	at := max(b.n-history, 0)
	if after != "" {
		at, _ = strconv.Atoi(after)
		if len(b.kept) < b.n-at {
			b.mu.Unlock()
			return ErrGap
		}
	}
	for {
		if b.down != nil {
			defer b.mu.Unlock()
			return b.down
		}
		var news []Message
		for _, m := range b.kept {
			if n, _ := strconv.Atoi(m.ID); n > at {
				news = append(news, m)
				at = n
			}
		}
		wake := b.wake
		b.mu.Unlock()
		for _, m := range news {
			deliver(m)
		}
		if ready != nil {
			ready()
			ready = nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
		b.mu.Lock()
	}
}

func TestBroadcaster(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMemory()
		quiet := WithLogger(slog.New(slog.DiscardHandler))
		one := NewHub[int](WithBroadcaster(b), quiet, WithHistory(10))
		defer one.Close()
		c1 := subscribe(t, one, "", "a")
		synctest.Wait()
		publish(t, one, "a", 1, 2)
		want(t, c1, " pos 1 2")
		// The position before the first event is the same in every replica.
		start := c1.events[0].ID

		// Another replica knows what came before it, and the same IDs.
		two := NewHub[int](WithBroadcaster(b), quiet, WithHistory(10))
		defer two.Close()
		synctest.Wait()
		publish(t, two, "a", 3)
		want(t, c1, " pos 1 2 3")
		want(t, subscribe(t, one, start, "a"), " pos 1 2 3")
		want(t, subscribe(t, two, start, "a"), " reset") // it was not there
		c2 := subscribe(t, two, c1.events[1].ID, "a")
		want(t, c2, " pos 2 3")

		// It goes away for a while: nobody loses anything.
		b.change(func() { b.down = errors.New("down") })
		if one.Publish(t.Context(), "a", "", 9) == nil {
			t.Fatal("published to nowhere")
		}
		time.Sleep(20 * time.Second)
		b.change(func() { b.down = nil })
		publish(t, one, "a", 4)
		time.Sleep(10 * time.Second)
		want(t, c1, " pos 1 2 3 4")
		want(t, c2, " pos 2 3 4")

		// It comes back without some of them: one reset, and no old news.
		b.change(func() { b.down = errors.New("down") })
		time.Sleep(time.Second)
		b.change(func() { b.down = nil; b.n += 3; b.kept = []Message{{ID: "7", Topic: "a", Data: []byte("7")}} })
		time.Sleep(10 * time.Second)
		want(t, c1, " pos 1 2 3 4 reset")
		publish(t, two, "a", 8)
		want(t, c1, " pos 1 2 3 4 reset 8")
		want(t, c2, " pos 2 3 4 reset 8")
		want(t, subscribe(t, one, "7", "a"), " pos 8")

		// One that cannot be read is left out.
		_ = b.Publish(t.Context(), Message{Topic: "a", Data: []byte(`"x"`)})
		publish(t, two, "a", 10)
		want(t, c1, " pos 1 2 3 4 reset 8 10")
	})
}

// Without its broadcaster the hub still takes clients, and tells them to load
// their state once it is back.
func TestBroadcasterDownAtStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMemory()
		b.down = errors.New("down")
		h := NewHub[int](WithBroadcaster(b), WithLogger(slog.New(slog.DiscardHandler)))
		defer h.Close()
		c, resumed := subscribe(t, h, "", "a"), subscribe(t, h, "5", "a")
		time.Sleep(readyWait + time.Second)
		want(t, c, "")
		want(t, resumed, " reset")
		b.change(func() { b.down = nil })
		time.Sleep(10 * time.Second)
		publish(t, h, "a", 1)
		want(t, c, " reset 1")
		want(t, resumed, " reset reset 1")
	})
}

// Every subscriber gets every event of its topics, in order, however many
// publish, come and go at the same time.
func TestHubConcurrent(t *testing.T) {
	const topics, publishers, each, readers = 5, 8, 2000, 60
	h := NewHub[[2]int](WithHistory(topics * publishers * each))
	defer h.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var pub, read sync.WaitGroup
	var finished atomic.Int64
	for r := range readers {
		topic := strconv.Itoa(r % topics)
		started := make(chan struct{})
		read.Go(func() {
			last, after, n := [publishers]int{}, "", 0
			for n < publishers*each {
				for e, err := range h.Subscribe(ctx, after, topic) {
					if err != nil || e.Kind == Reset {
						t.Errorf("reader %d: %v %v", r, e, err)
						return
					}
					after = e.ID
					if e.Kind == Position {
						select {
						case <-started:
						default:
							close(started)
						}
						continue
					}
					p, v := e.Data[0], e.Data[1]
					if v != last[p]+1 {
						t.Errorf("reader %d: %d after %d", r, v, last[p])
						return
					}
					last[p] = v
					n++
					if n == publishers*each || rand.IntN(500) == 0 {
						break // and comes back
					}
				}
				if ctx.Err() != nil {
					return
				}
			}
			finished.Add(1)
		})
		<-started
	}
	for p := range publishers {
		pub.Go(func() {
			for v := 1; v <= each; v++ {
				for topic := range topics {
					if err := h.Publish(ctx, strconv.Itoa(topic), "", [2]int{p, v}); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	pub.Wait()
	timer := time.AfterFunc(60*time.Second, stop)
	defer timer.Stop()
	read.Wait()
	if finished.Load() != readers || h.Subscribers() != 0 {
		t.Fatalf("%d readers finished, %d left", finished.Load(), h.Subscribers())
	}
}

func BenchmarkPublish(b *testing.B) {
	for _, n := range []int{0, 100, 10000} {
		b.Run(fmt.Sprint(n, " subscribers"), func(b *testing.B) {
			h := NewHub[int]()
			ctx, stop := context.WithCancel(b.Context())
			var wg sync.WaitGroup
			for range n {
				wg.Go(func() {
					for range h.Subscribe(ctx, "", "a") {
					}
				})
			}
			for h.Subscribers() < n {
				time.Sleep(time.Millisecond)
			}
			for b.Loop() {
				_ = h.Publish(ctx, "a", "", 1)
			}
			stop()
			wg.Wait()
			h.Close()
		})
	}
}

// A stream that was empty, deleted and empty again: whoever comes from the
// first time missed something, and whoever comes from the second did not.
func TestEmptyStreamPositions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newMemory()
		h := NewHub[int](WithBroadcaster(b), WithLogger(slog.New(slog.DiscardHandler)), WithHistory(3))
		defer h.Close()
		c := subscribe(t, h, "", "a")
		want(t, c, " pos")
		first := c.lastID()
		publish(t, h, "a", 1)
		want(t, c, " pos 1")
		want(t, subscribe(t, h, first, "a"), " pos 1")

		b.change(func() { b.down = errors.New("down") })
		time.Sleep(time.Second)
		b.change(func() { b.down = nil; b.n += 2; b.kept = nil })
		time.Sleep(10 * time.Second)
		want(t, c, " pos 1 reset")
		second := c.lastID()
		if second == "" || second == first {
			t.Fatal(second)
		}
		publish(t, h, "a", 2)
		want(t, subscribe(t, h, second, "a"), " pos 2")
		want(t, subscribe(t, h, first, "a"), " reset")
		publish(t, h, "a", 3, 4, 5)
		synctest.Wait()
		want(t, subscribe(t, h, second, "a"), " reset") // no longer kept
		if len(h.byID) != 3 {
			t.Error(h.byID)
		}
	})
}

// TestEmptyStreamLost: a hub that lost the connection while the stream was
// empty has no event to go on from. Its clients get all that came meanwhile,
// or are told that some is missing.
func TestEmptyStreamLost(t *testing.T) {
	for n, seen := range map[int]string{5: " pos 1 2 3 4 5", 25: " pos reset"} {
		synctest.Test(t, func(t *testing.T) {
			b := newMemory()
			h := NewHub[int](WithBroadcaster(b), WithLogger(slog.New(slog.DiscardHandler)), WithHistory(10))
			defer h.Close()
			c := subscribe(t, h, "", "a")
			want(t, c, " pos")
			first := c.lastID()
			b.change(func() { b.down = errors.New("down") })
			time.Sleep(time.Second)
			late := subscribe(t, h, "", "a") // amid the outage
			b.change(func() {                // by another replica
				b.down = nil
				for i := 1; i <= n; i++ {
					b.n++
					b.kept = append(b.kept, Message{ID: strconv.Itoa(b.n), Topic: "a", Data: []byte(strconv.Itoa(i))})
				}
			})
			time.Sleep(10 * time.Second)
			want(t, c, seen)
			want(t, late, " pos reset")
			if n < 10 {
				want(t, subscribe(t, h, first, "a"), seen)
			} else {
				want(t, subscribe(t, h, first, "a"), " reset")
			}
			publish(t, h, "a", 99)
			want(t, c, seen+" 99")
		})
	}
}

// TestPublishOnceAgain: a key that comes again counts as recent.
func TestPublishOnceAgain(t *testing.T) {
	h := NewHub[int](WithHistory(10))
	defer h.Close()
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, after := range []int{0, keysKept + keysKept/2, keysKept / 2, keysKept - 1} {
		for k := range after {
			h.repeated(fmt.Sprint(i, "-", k))
		}
		if h.repeated("K") != (i > 0) {
			t.Errorf("time %d: after %d others", i+1, after)
		}
	}
}

// WithDedupWindow sets how many keys are remembered: the hub keeps two
// generations of that many.
func TestDedupWindow(t *testing.T) {
	for n, want := range map[int]int{-1: 1, 0: 1, 1: 1, 3: 3, 10_000_000: 10_000_000, 10_000_001: 10_000_000} {
		h := NewHub[int](WithDedupWindow(n))
		if h.o.keys != want {
			t.Errorf("WithDedupWindow(%d) keeps %d", n, h.o.keys)
		}
		h.Close()
	}
	plain := NewHub[int]()
	defer plain.Close()
	if plain.o.keys != 10_000 {
		t.Errorf("without it %d keys are kept", plain.o.keys)
	}
	h := NewHub[int](WithDedupWindow(3))
	defer h.Close()
	// sent reports whether an event with the key is one, or a repetition.
	sent := func(key string) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !h.repeated(key)
	}
	for i, c := range []struct {
		key string
		new bool
	}{
		{"a", true}, {"a", false}, {"b", true}, {"c", true},
		{"d", true},               // the 4th distinct key begins a second generation
		{"b", false},              // which still knows the first one, and takes the key again
		{"e", true}, {"d", false}, // the second generation is full: d, b, e
		{"f", true},  // the 7th begins a third one, and forgets the first
		{"c", true},  // only in the first one
		{"b", false}, // in the second one, as it came again
	} {
		if got := sent(c.key); got != c.new {
			t.Errorf("%d: %s: new %t, want %t", i, c.key, got, c.new)
		}
		if n := len(h.keys[0]) + len(h.keys[1]); n > 6 {
			t.Errorf("%d keys kept", n)
		}
	}
}
