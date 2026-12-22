package rabbitdovela

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/LautaroTiamat/dovela/messaging"
)

// The tests of this file and of outage_test.go need a RabbitMQ:
// RABBITDOVELA_URL=amqp://user:password@host:5672/.

var (
	testTopics = []string{"a", "b", "books.sold", "orders.placed"}
	testGroups = []string{"g", "h", "billing"}
)

// server returns settings for the test server with a prefix unique to the
// test, whose queues are deleted at the end.
func server(t testing.TB) Settings {
	t.Helper()
	u := os.Getenv("RABBITDOVELA_URL")
	if u == "" {
		t.Skip("RABBITDOVELA_URL is not set")
	}
	s := Settings{URL: u, Prefix: "test." + messaging.NewID() + ".", RetryDelay: 50 * time.Millisecond}
	t.Cleanup(func() {
		c, err := amqp.Dial(u)
		if err != nil {
			return
		}
		defer c.Close()
		ch, err := c.Channel()
		if err != nil {
			return
		}
		b, _ := New(s)
		_ = ch.ExchangeDelete(b.exchange(), false, false)
		for _, tp := range testTopics {
			_, _ = ch.QueueDelete(b.deadQueue(tp), false, false, false)
			for _, g := range testGroups {
				_, _ = ch.QueueDelete(b.queue(g, tp), false, false, false)
				_, _ = ch.QueueDelete(b.retry(g, tp), false, false, false)
			}
		}
	})
	return s
}

func broker(t testing.TB, s Settings, opts ...Option) *Broker {
	t.Helper()
	b, err := New(s, append([]Option{WithLogger(quietLog())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

type received struct {
	mu sync.Mutex
	ds []messaging.Delivery
}

func (r *received) add(d messaging.Delivery) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ds = append(r.ds, d)
}

func (r *received) all() []messaging.Delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ds)
}

func (r *received) ok(_ context.Context, d messaging.Delivery) error { r.add(d); return nil }

func eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// subscribe consumes in the background until the test ends, and returns once
// it receives messages.
func subscribe(t testing.TB, b *Broker, group string, topics []string, h messaging.Handler) (stop func()) {
	t.Helper()
	before := map[string]int{}
	for _, tp := range topics {
		before[tp] = inspect(b, b.queue(group, tp)).Consumers
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Subscribe(ctx, group, topics, h) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("subscribe: %v", err)
		}
	})
	t.Cleanup(stop)
	for _, tp := range topics {
		eventually(t, "consumer of "+tp, func() bool { return inspect(b, b.queue(group, tp)).Consumers > before[tp] })
	}
	return stop
}

// onChannel runs f on a channel of b.
func onChannel(t testing.TB, b *Broker, f func(*amqp.Channel) error) {
	t.Helper()
	if err := b.withChannel(context.Background(), f); err != nil {
		t.Fatal(err)
	}
}

// inspect returns the state of a queue; zero if it does not exist.
func inspect(b *Broker, queue string) (q amqp.Queue) {
	_ = b.withChannel(context.Background(), func(ch *amqp.Channel) (err error) {
		q, err = ch.QueueDeclarePassive(queue, true, false, false, false, nil)
		return err
	})
	return q
}

func publish(t testing.TB, b *Broker, msgs ...messaging.Message) {
	t.Helper()
	if err := b.Publish(context.Background(), msgs...); err != nil {
		t.Fatal(err)
	}
}

func numbered(topic string, n int) []messaging.Message {
	ms := make([]messaging.Message, n)
	for i := range ms {
		ms[i] = messaging.Message{ID: fmt.Sprint(i), Topic: topic, Payload: []byte(fmt.Sprint(i))}
	}
	return ms
}

func empty(t testing.TB, b *Broker, group, topic string) {
	t.Helper()
	for _, q := range []string{b.queue(group, topic), b.retry(group, topic)} {
		eventually(t, q+" is empty", func() bool { return inspect(b, q).Messages == 0 })
	}
}

func TestDeliver(t *testing.T) {
	s := server(t)
	var one, two, other received
	b := broker(t, s)
	stop := subscribe(t, b, "g", []string{"a", "b", "a"}, one.ok)
	stop2 := subscribe(t, broker(t, s), "g", []string{"a", "b"}, two.ok)
	stop3 := subscribe(t, b, "h", []string{"a"}, other.ok)
	m := messaging.Message{ID: "m1", Topic: "b", Key: "k", Payload: []byte(`{"n":1}`), Headers: map[string]string{"X-Request-Id": "r1"}, Time: time.UnixMilli(1700000000123).UTC()}
	publish(t, b, m)
	publish(t, b, numbered("a", 600)...)
	eventually(t, "601 and 600 messages", func() bool { return len(one.all())+len(two.all()) == 601 && len(other.all()) == 600 })
	if len(one.all()) == 0 || len(two.all()) == 0 {
		t.Errorf("the replicas shared the messages %d to %d", len(one.all()), len(two.all()))
	}
	for _, d := range append(one.all(), two.all()...) {
		if d.Topic == "b" && (d.ID != "m1" || d.Key != "k" || string(d.Payload) != `{"n":1}` || !d.Time.Equal(m.Time) || d.Attempt != 1 || !maps.Equal(d.Headers, m.Headers)) {
			t.Errorf("delivered %+v", d)
		}
	}
	stop()
	stop2()
	stop3()
	for _, tp := range []string{"a", "b"} {
		empty(t, b, "g", tp)
	}
}

// TestPublishRefusesSome: the messages that cannot travel do not hold back
// the others, not even one that makes the server close the channel.
func TestPublishRefusesSome(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	var got received
	subscribe(t, b, "g", []string{"a"}, got.ok)
	msgs := []messaging.Message{
		{ID: "0", Topic: "a"},
		{ID: "1"},
		{ID: "2", Topic: "a.#"},
		{ID: "3", Topic: "a", Headers: map[string]string{"CC": "b"}},
		{ID: "4", Topic: "b"},
		{ID: "5", Topic: "a"},
		{ID: "6", Topic: "a", Payload: make([]byte, 129<<20)}, // above the limit of 3.13 and 4
		{ID: "7", Topic: "a", Headers: map[string]string{"big": strings.Repeat("x", 70<<10)}},
		{ID: strings.Repeat("8", 300), Topic: "a"},
		{ID: "9", Topic: "a", Headers: map[string]string{"big": strings.Repeat("x", 60<<10)}},
	}
	err := b.Publish(t.Context(), msgs...)
	var pe *messaging.PublishError
	if !errors.As(err, &pe) {
		t.Fatalf("publish: %v", err)
	}
	if ix := slices.Sorted(maps.Keys(pe.Failed)); !slices.Equal(ix, []int{1, 2, 3, 4, 6, 7, 8}) {
		t.Fatalf("refused %v: %v", ix, pe.Failed)
	}
	for i, err := range pe.Failed {
		if messaging.IsPermanent(err) != (i != 4) {
			t.Errorf("message %d: permanent %v: %v", i, messaging.IsPermanent(err), err)
		}
	}
	eventually(t, "the others arrive", func() bool {
		ids := map[string]bool{}
		for _, d := range got.all() {
			ids[d.ID] = true
		}
		return len(ids) == 3 && ids["0"] && ids["5"] && ids["9"]
	})

	s.DropUnrouted = true
	if err := broker(t, s).Publish(t.Context(), messaging.Message{Topic: "b"}); err != nil {
		t.Errorf("publish without a queue, allowed: %v", err)
	}
}

type hookLog struct {
	mu  sync.Mutex
	log []string
}

func (h *hookLog) add(format string, a ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log = append(h.log, fmt.Sprintf(format, a...))
}

func (h *hookLog) hooks() messaging.BrokerHooks {
	return messaging.BrokerHooks{
		DeadLettered:       func(topic, group string, n int) { h.add("dead %s %s %d", topic, group, n) },
		DeadLettersRemoved: func(topic, reason string, n int64) { h.add("%s %s %d", reason, topic, n) },
	}
}

func (h *hookLog) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.log)
}

func TestRetryAndDeadLetters(t *testing.T) {
	s := server(t)
	s.MaxAttempts = 3
	var hooks hookLog
	b := broker(t, s, WithHooks(hooks.hooks()))
	var tries, other received
	var fixed atomic.Bool
	subscribe(t, b, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
		tries.add(d)
		switch {
		case fixed.Load() || d.ID == "fine" || d.ID == "second" && d.Attempt == 2:
			return nil
		case d.ID == "never":
			return messaging.Permanent(errors.New("invalid"))
		case d.ID == "panics":
			panic("boom")
		}
		return errors.New("busy")
	})
	subscribe(t, b, "h", []string{"a"}, other.ok)
	for _, id := range []string{"fine", "second", "never", "panics", "busy"} {
		publish(t, b, messaging.Message{ID: id, Topic: "a", Key: "k-" + id, Headers: map[string]string{"H": id}, Payload: []byte(id)})
	}
	var dead []messaging.DeadLetter
	eventually(t, "3 dead letters", func() bool {
		var err error
		if dead, err = b.DeadLetters(t.Context(), "a", "", 10); err != nil {
			t.Fatal(err)
		}
		return len(dead) == 3
	})
	attempts := map[string][]int{}
	for _, d := range tries.all() {
		attempts[d.ID] = append(attempts[d.ID], d.Attempt)
	}
	for id, want := range map[string][]int{"fine": {1}, "second": {1, 2}, "never": {1}, "panics": {1, 2, 3}, "busy": {1, 2, 3}} {
		if !slices.Equal(attempts[id], want) {
			t.Errorf("%s: attempts %v, want %v", id, attempts[id], want)
		}
	}
	type outcome struct {
		n   int
		err string
	}
	ids := map[string]string{}
	for i, d := range dead {
		m := d.Message
		ids[m.ID] = d.ID
		want := map[string]outcome{"never": {1, "invalid"}, "panics": {3, "boom"}, "busy": {3, "busy"}}[m.ID]
		if d.Group != "g" || d.Attempts != want.n || !strings.Contains(d.Error, want.err) || m.Key != "k-"+m.ID || string(m.Payload) != m.ID || !maps.Equal(m.Headers, map[string]string{"H": m.ID}) {
			t.Errorf("dead letter %+v", d)
		}
		if i > 0 && d.ID <= dead[i-1].ID {
			t.Error("the dead letters are not in order")
		}
	}
	st, err := b.DeadLetterStats(t.Context(), "a", "b")
	if err != nil || len(st) != 2 || st[0].Count != 3 || st[0].Limit != 100_000 || st[0].Oldest.IsZero() || st[1].Count != 0 || !st[1].Oldest.IsZero() {
		t.Errorf("stats %+v %v", st, err)
	}

	fixed.Store(true)
	seen := len(other.all())
	if n, err := b.Requeue(t.Context(), "a", ids["busy"], ids["busy"], messaging.NewID()); n != 1 || err != nil {
		t.Fatalf("requeue: %d %v", n, err)
	}
	if n, err := b.Requeue(t.Context(), "a", ids["busy"]); n != 0 || err != nil {
		t.Fatalf("requeue again: %d %v", n, err)
	}
	eventually(t, "the requeued one", func() bool {
		ds := tries.all()
		last := ds[len(ds)-1]
		return last.ID == "busy" && last.Attempt == 1 && last.Key == "k-busy"
	})
	if n, err := b.Discard(t.Context(), "a", ids["never"], ids["busy"]); n != 1 || err != nil {
		t.Fatalf("discard: %d %v", n, err)
	}
	if dead, err = b.DeadLetters(t.Context(), "a", "", 10); err != nil || len(dead) != 1 || dead[0].ID != ids["panics"] {
		t.Errorf("left %+v %v", dead, err)
	}
	if n := len(other.all()); n != seen {
		t.Errorf("the other group got %d more", n-seen)
	}
	log := hooks.all()
	slices.Sort(log)
	if want := []string{"dead a g 1", "dead a g 3", "dead a g 3", "discarded a 1", "requeued a 1"}; !slices.Equal(log, want) {
		t.Errorf("hooks %v, want %v", log, want)
	}
	empty(t, b, "g", "a")
}

// bury adds n dead letters of group g without a consumer, and returns their
// IDs in order.
func bury(t testing.TB, b *Broker, topic string, n int) (ids []string) {
	t.Helper()
	onChannel(t, b, func(ch *amqp.Channel) error { return errors.Join(b.declare(ch, "g", topic), b.declareDead(ch, topic)) })
	var out []outgoing
	for i := range n {
		p, err := publishing(messaging.Message{ID: fmt.Sprint(i), Topic: topic, Payload: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		id := messaging.NewID()
		p.Headers[headerDeadID], p.Headers[headerGroup], p.Headers[headerDeaths] = id, "g", int64(1)
		ids = append(ids, id)
		out = append(out, outgoing{key: b.deadQueue(topic), p: p})
		if i%50 == 49 {
			time.Sleep(time.Millisecond) // the IDs of one millisecond are in any order
		}
	}
	for batch := range slices.Chunk(out, publishBatch) {
		c, err := b.channel(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.publish(context.Background(), b.pub, "", true, batch); err != nil {
			t.Fatal(err)
		}
		b.release(c, nil)
	}
	slices.Sort(ids)
	return ids
}

func TestDeadLetterPages(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	ids := bury(t, b, "a", 3000)
	for _, size := range []int{25, 400, 5000} {
		var got []string
		for after := ""; ; after = got[len(got)-1] {
			page, err := b.DeadLetters(t.Context(), "a", after, size)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range page {
				got = append(got, d.ID)
			}
			if len(page) < size || size == 25 && len(got) >= 500 {
				break
			}
		}
		if n := min(len(got), len(ids)); len(got) > len(ids) || !slices.Equal(got, ids[:n]) || size > 25 && n != len(ids) {
			t.Errorf("pages of %d: %d dead letters, in order %v", size, len(got), slices.Equal(got, ids[:n]))
		}
	}
	if n := inspect(b, b.deadQueue("a")).Messages; n != 3000 {
		t.Errorf("%d dead letters after reading them", n)
	}
}

// TestDeadLettersFarFromTheStart: removing some makes room for others, which
// are not skipped.
func TestDeadLettersFarFromTheStart(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	ids := bury(t, b, "a", 60)
	if n, err := b.Requeue(t.Context(), "a", ids[25:50]...); n != 25 || err != nil {
		t.Errorf("requeued %d of the second page, %v", n, err)
	}
	if d, err := b.DeadLetters(t.Context(), "a", "", 100); len(d) != 35 || err != nil {
		t.Errorf("%d left, %v", len(d), err)
	}
	ids = bury(t, b, "b", 700)
	if n, err := b.Discard(t.Context(), "b", ids[:500]...); n != 500 || err != nil {
		t.Errorf("discarded %d, %v", n, err)
	}
	// The limit drops the oldest ones.
	s.DeadMaxLen = 50
	broker(t, s).trim(t.Context(), "b")
	d, err := b.DeadLetters(t.Context(), "b", "", 100)
	if err != nil || len(d) != 50 || d[0].ID != ids[650] || d[49].ID != ids[699] {
		t.Errorf("after the limit: %d, %v", len(d), err)
	}
}

// TestDeadLettersRace: several replicas requeue, discard and list the same
// dead letters at once; each one leaves once.
func TestDeadLettersRace(t *testing.T) {
	s := server(t)
	first := broker(t, s)
	ids := bury(t, first, "a", 400)
	var requeued, discarded atomic.Int64
	var wg sync.WaitGroup
	for r := range 4 {
		b := broker(t, s)
		wg.Go(func() {
			for c := range slices.Chunk(ids, 50) {
				var n int
				var err error
				if r == 3 {
					n, err = b.Discard(t.Context(), "a", c...)
					discarded.Add(int64(n))
				} else {
					n, err = b.Requeue(t.Context(), "a", c...)
					requeued.Add(int64(n))
				}
				if err != nil {
					t.Error(err)
				}
				if _, err := b.DeadLetters(t.Context(), "a", "", 10); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if requeued.Load()+discarded.Load() != 400 {
		t.Errorf("%d requeued and %d discarded, of 400", requeued.Load(), discarded.Load())
	}
	if n := inspect(first, first.queue("g", "a")).Messages; n != int(requeued.Load()) {
		t.Errorf("%d in the queue of the group, %d requeued", n, requeued.Load())
	}
	if n := inspect(first, first.deadQueue("a")).Messages; n != 0 {
		t.Errorf("%d dead letters left", n)
	}
}

func TestDeadLetterGroupGone(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	ids := bury(t, b, "a", 3)
	onChannel(t, b, func(ch *amqp.Channel) error {
		_, err := ch.QueueDelete(b.queue("g", "a"), false, false, false)
		return err
	})
	if n, err := b.Requeue(t.Context(), "a", ids...); n != 0 || err == nil || !strings.Contains(err.Error(), "no longer consumes") {
		t.Errorf("requeue: %d %v", n, err)
	}
	if page, err := b.DeadLetters(t.Context(), "a", "", 10); len(page) != 3 || err != nil {
		t.Errorf("%d dead letters left, %v", len(page), err)
	}
}

func TestDeadLetterLimitAndRetention(t *testing.T) {
	s := server(t)
	s.DeadMaxLen = 5
	var hooks hookLog
	b := broker(t, s, WithHooks(hooks.hooks()))
	stop := subscribe(t, b, "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return messaging.Permanent(errors.New("no")) })
	publish(t, b, numbered("a", 12)...)
	eventually(t, "7 dropped", func() bool {
		n := 0
		for _, l := range hooks.all() {
			var k int
			if _, err := fmt.Sscanf(l, "dropped a %d", &k); err == nil {
				n += k
			}
		}
		return n == 7
	})
	if page, err := b.DeadLetters(t.Context(), "a", "", 20); len(page) != 5 || err != nil {
		t.Errorf("%d dead letters, %v", len(page), err)
	}
	stop()

	s.DeadRetention = time.Second
	subscribe(t, broker(t, s, WithHooks(hooks.hooks())), "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil })
	eventually(t, "the retention deletes them", func() bool {
		n := 0
		for _, l := range hooks.all() {
			var k int
			if _, err := fmt.Sscanf(l, "expired a %d", &k); err == nil {
				n += k
			}
		}
		return n == 5
	})
}

// TestCrashLoopEnds: a message whose deliveries end without an outcome, as
// when it kills the process, goes to the dead letters without running.
func TestCrashLoopEnds(t *testing.T) {
	s := server(t)
	s.MaxAttempts = 2
	b := broker(t, s)
	onChannel(t, b, func(ch *amqp.Channel) error { return b.declare(ch, "g", "a") })
	publish(t, b, messaging.Message{ID: "killer", Topic: "a"})
	for i := range s.MaxAttempts + interrupted {
		c, err := amqp.Dial(s.URL)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := c.Channel()
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "delivery", func() bool {
			d, ok, err := ch.Get(b.queue("g", "a"), false)
			if err != nil {
				t.Fatal(err)
			}
			if ok && attempt(&d) != i+1 {
				t.Errorf("delivery %d has attempt %d", i+1, attempt(&d))
			}
			return ok
		})
		c.Close()
	}
	eventually(t, "the server forgets the last reader", func() bool { return inspect(b, b.queue("g", "a")).Consumers == 0 })
	var got received
	subscribe(t, b, "g", []string{"a"}, got.ok)
	eventually(t, "dead letter", func() bool {
		d, err := b.DeadLetters(t.Context(), "a", "", 1)
		if err != nil {
			t.Fatal(err)
		}
		return len(d) == 1 && d[0].Message.ID == "killer" && d[0].Attempts == s.MaxAttempts+interrupted && strings.Contains(d[0].Error, "without an outcome")
	})
	if len(got.all()) != 0 {
		t.Error("the message ran")
	}
}

func TestRefusedAtStart(t *testing.T) {
	s := server(t)
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("nobody", "wrong-password")
	s.URL = u.String()
	b := broker(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := b.Subscribe(ctx, "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil }); err == nil || strings.Contains(err.Error(), "wrong-password") {
		t.Errorf("wrong credentials: %v", err)
	}
	var pe *messaging.PublishError
	if err := b.Publish(ctx, messaging.Message{Topic: "a"}); err == nil || errors.As(err, &pe) || messaging.IsPermanent(err) {
		t.Errorf("publish: %v", err)
	}
}

// TestOtherProducers: messages written by something else are delivered, and
// keep what they carried through retries and the dead letters.
func TestOtherProducers(t *testing.T) {
	s := server(t)
	s.MaxAttempts = 2
	b := broker(t, s)
	var got received
	var fixed atomic.Bool
	subscribe(t, b, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
		got.add(d)
		if fixed.Load() {
			return nil
		}
		return errors.New("no")
	})
	onChannel(t, b, func(ch *amqp.Channel) error {
		return ch.PublishWithContext(t.Context(), b.exchange(), "a", true, false, amqp.Publishing{Body: []byte("raw"), CorrelationId: "c", Headers: amqp.Table{"n": int32(7), "s": "text"}})
	})
	var dead []messaging.DeadLetter
	eventually(t, "dead letter", func() bool { dead, _ = b.DeadLetters(t.Context(), "a", "", 5); return len(dead) == 1 })
	ds := got.all()
	if len(ds) != 2 || ds[0].ID == "" || ds[0].ID != ds[1].ID || dead[0].Message.ID != ds[0].ID || string(ds[1].Payload) != "raw" || !maps.Equal(ds[1].Headers, map[string]string{"s": "text"}) {
		t.Errorf("deliveries %+v, dead letter %+v", ds, dead[0])
	}
	fixed.Store(true)
	if n, err := b.Requeue(t.Context(), "a", dead[0].ID); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	eventually(t, "again", func() bool { ds := got.all(); return len(ds) == 3 && ds[2].ID == ds[0].ID && ds[2].Attempt == 1 })
}
