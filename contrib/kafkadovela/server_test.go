package kafkadovela

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/LautaroTiamat/dovela/messaging"
)

// The tests of this file and of outage_test.go need a Kafka:
// KAFKADOVELA_BROKERS=host:9092.

// server returns settings for the test cluster with a prefix unique to the
// test, whose topics are deleted at the end.
func server(t testing.TB) Settings {
	t.Helper()
	u := os.Getenv("KAFKADOVELA_BROKERS")
	if u == "" {
		t.Skip("KAFKADOVELA_BROKERS is not set")
	}
	s := Settings{Brokers: strings.Split(u, ","), Prefix: "test-" + messaging.NewID() + ".", RetryDelay: 50 * time.Millisecond, Partitions: 4}
	t.Cleanup(func() {
		b, err := New(s, WithLogger(quietLog()))
		if err != nil {
			return
		}
		defer b.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		all, err := b.adm.ListTopics(ctx)
		if err != nil {
			return
		}
		var mine []string
		for _, n := range all.Names() {
			if strings.HasPrefix(n, s.Prefix) {
				mine = append(mine, n)
			}
		}
		_, _ = b.adm.DeleteTopics(ctx, mine...)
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

// members is how many replicas a group has, once it settled.
func members(t testing.TB, b *Broker, group string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gs, err := b.adm.DescribeGroups(ctx, b.s.Prefix+group)
	if err != nil {
		return 0
	}
	g := gs[b.s.Prefix+group]
	if g.State != "Stable" {
		return -1
	}
	return len(g.Members)
}

// subscribe consumes in the background until the test ends, and returns once
// it is part of the group.
func subscribe(t testing.TB, b *Broker, group string, topics []string, h messaging.Handler) (stop func()) {
	t.Helper()
	before := max(0, members(t, b, group))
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
	eventually(t, "the group has another member", func() bool { return members(t, b, group) > before })
	return stop
}

// lag is how many messages of a Kafka topic a group has not committed.
func lag(t testing.TB, b *Broker, group, name string) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ends, err := b.adm.ListEndOffsets(ctx, name)
	if err != nil {
		return -1
	}
	at, err := b.adm.FetchOffsets(ctx, b.s.Prefix+group)
	if err != nil {
		return -1
	}
	n := int64(0)
	ends.Each(func(o kadm.ListedOffset) {
		c, _ := at.Lookup(o.Topic, o.Partition)
		n += o.Offset - max(c.At, 0)
	})
	return n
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

// empty waits until group committed every message of topic and its retries.
func empty(t testing.TB, b *Broker, group, topic string) {
	t.Helper()
	for _, n := range []string{b.events(topic), b.retry(group, topic)} {
		eventually(t, n+" is done", func() bool { return lag(t, b, group, n) <= int64(b.markers(t, n)) })
	}
}

// markers is how many partitions of a Kafka topic may end with the marker of
// a transaction, which nobody receives.
func (b *Broker) markers(t testing.TB, name string) int {
	if !strings.Contains(name, "dovela.retry.") {
		return 0
	}
	return 64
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
// the others.
func TestPublishRefusesSome(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	var got received
	subscribe(t, b, "g", []string{"a"}, got.ok)
	noise := make([]byte, 2<<20)
	_, _ = rand.Read(noise)
	msgs := []messaging.Message{
		{ID: "0", Topic: "a"},
		{ID: "1"},
		{ID: "2", Topic: "a b"},
		{ID: "3", Topic: "a", Headers: map[string]string{"dovela.id": "b"}},
		{ID: "4", Topic: "dovela.dead.a"},
		{ID: "5", Topic: "a"},
		{ID: "6", Topic: "a", Payload: noise},
		{ID: "7", Topic: "a", Headers: map[string]string{"": "x"}},
		{ID: "8", Topic: strings.Repeat("x", 240)},
		{ID: "9", Topic: "a", Headers: map[string]string{"big": strings.Repeat("x", 60<<10)}},
		{ID: "10", Topic: "new"}, // nobody consumes it yet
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
		if !messaging.IsPermanent(err) {
			t.Errorf("message %d: not permanent: %v", i, err)
		}
	}
	eventually(t, "the others arrive", func() bool {
		ids := map[string]bool{}
		for _, d := range got.all() {
			ids[d.ID] = true
		}
		return len(ids) == 3 && ids["0"] && ids["5"] && ids["9"]
	})
	var late received
	subscribe(t, b, "h", []string{"new"}, late.ok)
	eventually(t, "a later group gets it", func() bool { return len(late.all()) == 1 })

	s.ManualTopics = true
	m := broker(t, s)
	err = m.Publish(t.Context(), messaging.Message{Topic: "a"}, messaging.Message{Topic: "missing"})
	if !errors.As(err, &pe) || len(pe.Failed) != 1 || messaging.IsPermanent(pe.Failed[1]) || !errors.Is(pe.Failed[1], errMissing) {
		t.Errorf("a missing topic: %v", err)
	}
	if err := m.Subscribe(t.Context(), "g", []string{"missing"}, got.ok); !errors.Is(err, errMissing) {
		t.Errorf("subscribe to a missing topic: %v", err)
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
	if err := b.prepare(context.Background(), "g", []string{topic}); err != nil {
		t.Fatal(err)
	}
	var recs []*kgo.Record
	for i := range n {
		r, err := record(b.events(topic), messaging.Message{ID: fmt.Sprint(i), Topic: topic, Payload: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		d := again(b.deadTopic(topic), r, header(headerGroup, "g"), header(headerDeaths, "1"))
		id := messaging.NewID()
		d.Key = []byte(id)
		ids = append(ids, id)
		recs = append(recs, d)
	}
	if err := b.inner.ProduceSync(context.Background(), recs...).FirstErr(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

// records counts what a reader of committed messages finds in a Kafka topic.
func records(t testing.TB, b *Broker, name string) int {
	t.Helper()
	ends, err := b.adm.ListCommittedOffsets(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	cl, err := b.client(kgo.ConsumeTopics(name), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.KeepControlRecords())
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	left, n := int64(0), 0
	ends.Each(func(o kadm.ListedOffset) { left += o.Offset })
	for left > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		fs := cl.PollFetches(ctx)
		cancel()
		if fs.Empty() {
			break // what was aborted is not returned
		}
		fs.EachRecord(func(r *kgo.Record) {
			left--
			if !r.Attrs.IsControl() {
				n++
			}
		})
	}
	return n
}

func TestDeadLetterPages(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	ids := bury(t, b, "a", 3000)
	for _, size := range []int{25, 400, 5000} {
		var got []string
		other := broker(t, s)
		for after := ""; ; after = got[len(got)-1] {
			page, err := other.DeadLetters(t.Context(), "a", after, size)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range page {
				got = append(got, d.ID)
			}
			if len(page) < size {
				break
			}
		}
		if !slices.Equal(got, ids) {
			t.Errorf("pages of %d: %d dead letters, in order %v", size, len(got), slices.IsSorted(got))
		}
	}
	// Those far apart, with deleted ones in between.
	if n, err := b.Discard(t.Context(), "a", ids[1:2999]...); n != 2998 || err != nil {
		t.Fatalf("discard: %d %v", n, err)
	}
	for _, b := range []*Broker{b, broker(t, s)} {
		if page, err := b.DeadLetters(t.Context(), "a", "", 10); err != nil || len(page) != 2 || page[0].ID != ids[0] || page[1].ID != ids[2999] {
			t.Errorf("left %v %v", page, err)
		}
		if page, err := b.DeadLetters(t.Context(), "a", ids[1500], 10); err != nil || len(page) != 1 || page[0].ID != ids[2999] {
			t.Errorf("after one that left: %v %v", page, err)
		}
	}
}

// TestDeadLetterStoredTwice: one stored again after its answer was lost is one
// dead letter, and leaves whole.
func TestDeadLetterStoredTwice(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	ids := bury(t, b, "a", 3)
	put := func(v []byte) {
		t.Helper()
		r := &kgo.Record{Topic: b.deadTopic("a"), Key: []byte(ids[1]), Value: v, Headers: []kgo.RecordHeader{header(headerGroup, "g")}}
		if err := b.inner.ProduceSync(t.Context(), r).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	count := func(want int) {
		t.Helper()
		for _, b := range []*Broker{b, broker(t, s)} {
			d, err := b.DeadLetters(t.Context(), "a", "", 10)
			st, serr := b.DeadLetterStats(t.Context(), "a")
			if err != nil || serr != nil || len(d) != want || st[0].Count != int64(want) {
				t.Fatalf("%d dead letters %v, stats %v %v, want %d", len(d), err, st, serr, want)
			}
		}
	}
	count(3)
	put([]byte("again"))
	count(3)
	if n, err := b.Discard(t.Context(), "a", ids[1]); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	count(2)
	put([]byte("late")) // the one that was discarded arrives once more
	count(3)
}

// TestPublishBatchTooLarge: messages that fit alone are stored although their
// batch does not, in order, and only the one that never fits is refused.
func TestPublishBatchTooLarge(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	var r received
	subscribe(t, b, "g", []string{"a"}, r.ok)
	limit := "100000"
	if _, err := b.adm.AlterTopicConfigs(t.Context(), []kadm.AlterConfig{{Name: "max.message.bytes", Value: &limit}}, b.events("a")); err != nil {
		t.Fatal(err)
	}
	const n = 60
	msgs := make([]messaging.Message, n)
	for i := range msgs {
		size := 20 << 10
		if i == 30 {
			size = 200 << 10
		}
		p := make([]byte, size)
		_, _ = rand.Read(p) // so that compression does not help
		msgs[i] = messaging.Message{ID: fmt.Sprintf("%03d", i), Topic: "a", Key: "k", Payload: p}
	}
	err := b.Publish(t.Context(), msgs...)
	var pe *messaging.PublishError
	if !errors.As(err, &pe) || len(pe.Failed) != 1 || !messaging.IsPermanent(pe.Failed[30]) {
		t.Fatalf("publish: %v", err)
	}
	eventually(t, "the others arrive", func() bool { return len(r.all()) >= n-1 })
	offsets := records(t, b, b.events("a"))
	if offsets != n-1 {
		t.Errorf("%d stored, want %d", offsets, n-1)
	}
}

// TestDeadLettersReadInParts: a reader without time for all the dead letters
// goes on where it left off.
func TestDeadLettersReadInParts(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	ids := bury(t, b, "a", 3000)
	for d := time.Millisecond; ; d += time.Millisecond {
		other := broker(t, s)
		x := other.index("a")
		if _, err := other.adm.ListBrokers(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), d)
		err := other.refresh(ctx, "a", x, false)
		cancel()
		if err == nil {
			break // too much time
		}
		if x.id == ([16]byte{}) {
			continue // not even the topic
		}
		if time.Since(x.read) > time.Minute {
			t.Fatal("the next reading starts again from the beginning")
		}
		if page, err := other.DeadLetters(t.Context(), "a", "", 5000); err != nil || len(page) != len(ids) || page[2999].ID != ids[2999] {
			t.Fatalf("%d dead letters, %v", len(page), err)
		}
		break
	}
}

// TestRetryClockAhead: a replica whose clock is ahead does not hold back the
// retries of the others.
func TestRetryClockAhead(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	var r received
	subscribe(t, b, "g", []string{"a"}, r.ok)
	rec := &kgo.Record{Topic: b.retry("g", "a"), Value: []byte("{}"), Headers: []kgo.RecordHeader{header(headerID, "m"), header(headerDue, strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10))}}
	if err := b.inner.ProduceSync(t.Context(), rec).FirstErr(); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	eventually(t, "the retry arrives", func() bool { return len(r.all()) == 1 })
	if d := time.Since(began); d > 10*time.Second {
		t.Errorf("it waited %s", d)
	}
}

// TestRequeueLarge: more content than one transaction takes.
func TestRequeueLarge(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	if err := b.prepare(t.Context(), "g", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for range 5 {
		id := messaging.NewID()
		ids = append(ids, id)
		r := &kgo.Record{Topic: b.deadTopic("a"), Key: []byte(id), Value: make([]byte, 12<<20), Headers: []kgo.RecordHeader{header(headerID, id), header(headerGroup, "g")}}
		if err := b.inner.ProduceSync(t.Context(), r).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := b.Requeue(t.Context(), "a", ids...); n != 5 || err != nil {
		t.Fatalf("requeued %d %v", n, err)
	}
	if n := records(t, b, b.retry("g", "a")); n != 5 {
		t.Errorf("%d went back, want 5", n)
	}
	if d, err := b.DeadLetters(t.Context(), "a", "", 10); len(d) != 0 || err != nil {
		t.Errorf("left %d %v", len(d), err)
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
	if n := records(t, first, first.retry("g", "a")); n != int(requeued.Load()) {
		t.Errorf("%d in the retries of the group, %d requeued", n, requeued.Load())
	}
	if st, err := first.DeadLetterStats(t.Context(), "a"); err != nil || st[0].Count != 0 {
		t.Errorf("dead letters left: %v %v", st, err)
	}
	t.Logf("%d requeued, %d discarded", requeued.Load(), discarded.Load())
}

func TestDeadLetterGroupGone(t *testing.T) {
	s := server(t)
	b := broker(t, s)
	ids := bury(t, b, "a", 3)
	if _, err := b.adm.DeleteTopics(t.Context(), b.retry("g", "a")); err != nil {
		t.Fatal(err)
	}
	b.known.Clear()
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

// TestCrashLoopEnds: a message that kills every process that handles it goes
// to the dead letters without running again, and the ones around it are
// handled.
func TestCrashLoopEnds(t *testing.T) {
	s := server(t)
	s.MaxAttempts, s.Partitions = 2, 1
	b := broker(t, s)
	publish(t, b, numbered("a", 20)...)
	var handled received
	ran := 0
	for range 30 {
		// A process that dies as it handles message 7: from then on it
		// reaches nothing. The next one takes its place at once, by its name.
		died := make(chan struct{})
		var once sync.Once
		p := through(t, s)
		r := broker(t, s, p.dial(), WithClientOptions(kgo.InstanceID("one")))
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			_ = r.Subscribe(ctx, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
				if d.ID != "7" {
					handled.add(d)
					return nil
				}
				once.Do(func() { ran++; close(died) })
				<-ctx.Done()
				return errors.New("killed")
			})
		}()
		killed := false
		select {
		case <-died:
			killed = true
			time.Sleep(300 * time.Millisecond) // the others may finish and commit
			p.down.Store(true)
			p.cut()
		case <-time.After(8 * time.Second):
		}
		cancel()
		if !killed {
			<-ended
			break
		}
	}
	d, err := b.DeadLetters(t.Context(), "a", "", 10)
	if err != nil || len(d) != 1 || d[0].Message.ID != "7" || !strings.Contains(d[0].Error, "without an outcome") {
		t.Fatalf("dead letters %+v %v, after %d runs", d, err, ran)
	}
	if want := s.MaxAttempts + interrupted; ran < want || ran > want+suspicious {
		t.Errorf("it ran %d times, want about %d", ran, want)
	}
	ids := map[string]bool{}
	for _, d := range handled.all() {
		ids[d.ID] = true
	}
	if len(ids) != 19 {
		t.Errorf("%d others were handled, want 19", len(ids))
	}
}

// TestStopIsNotACrash: a replica that stops before the first message of a
// partition started does not count as one that died handling it.
func TestStopIsNotACrash(t *testing.T) {
	s := server(t)
	s.Concurrency, s.Partitions = 1, 6
	b := broker(t, s)
	publish(t, b, numbered("a", 60)...)
	for range 3 {
		began := make(chan struct{}, 100)
		hold := make(chan struct{})
		stop := subscribe(t, broker(t, s), "g", []string{"a"}, func(context.Context, messaging.Delivery) error {
			began <- struct{}{}
			<-hold
			return nil
		})
		<-began
		time.AfterFunc(300*time.Millisecond, func() { close(hold) })
		stop()
	}
	at, err := b.adm.FetchOffsets(t.Context(), b.s.Prefix+"g")
	if err != nil {
		t.Fatal(err)
	}
	at.Each(func(o kadm.OffsetResponse) {
		if o.Metadata != "" {
			t.Errorf("%s/%d at %d: %q", o.Topic, o.Partition, o.At, o.Metadata)
		}
	})
}

// TestRetentionOvertakes: the messages Kafka deleted before the group read them
// are told, and the rest arrive.
func TestRetentionOvertakes(t *testing.T) {
	s := server(t)
	s.Partitions = 1
	var logs hookLog
	b := broker(t, s)
	var got received
	publish(t, b, numbered("a", 5)...)
	stop := subscribe(t, b, "g", []string{"a"}, got.ok)
	empty(t, b, "g", "a")
	stop()
	publish(t, b, numbered("a", 20)...)
	if _, err := b.adm.DeleteRecords(t.Context(), kadm.Offsets{b.events("a"): {0: {Topic: b.events("a"), Partition: 0, At: 15}}}); err != nil {
		t.Fatal(err)
	}
	lg := slog.New(slog.NewTextHandler(writer(func(p []byte) { logs.add("%s", p) }), nil))
	subscribe(t, broker(t, s, WithLogger(lg)), "g", []string{"a"}, got.ok)
	eventually(t, "the rest arrives", func() bool { return len(got.all()) >= 15 })
	if n := len(got.all()); n != 15 {
		t.Errorf("%d messages, want 15", n)
	}
	told := slices.DeleteFunc(logs.all(), func(l string) bool { return !strings.Contains(l, "Kafka deleted messages") })
	if len(told) != 1 || !strings.Contains(told[0], "level=ERROR") || !strings.Contains(told[0], "up_to=10") {
		t.Errorf("logs %q", told)
	}
}

type writer func([]byte)

func (w writer) Write(p []byte) (int, error) { w(p); return len(p), nil }

func TestRefusedAtStart(t *testing.T) {
	s := server(t)
	s.User, s.Password, s.Mechanism = "nobody", "wrong-password", "PLAIN"
	b := broker(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var pe *messaging.PublishError
	if err := b.Publish(ctx, messaging.Message{Topic: "a"}); err == nil || errors.As(err, &pe) || messaging.IsPermanent(err) || strings.Contains(err.Error(), "wrong-password") {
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
	if err := b.inner.ProduceSync(t.Context(), &kgo.Record{Topic: b.events("a"), Key: []byte("k"), Value: []byte("raw"), Headers: []kgo.RecordHeader{{Key: "s", Value: []byte("text")}}}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	var dead []messaging.DeadLetter
	eventually(t, "dead letter", func() bool { dead, _ = b.DeadLetters(t.Context(), "a", "", 5); return len(dead) == 1 })
	ds := got.all()
	if len(ds) != 2 || ds[0].ID == "" || ds[0].ID != ds[1].ID || dead[0].Message.ID != ds[0].ID || dead[0].Message.Key != "k" || ds[1].Key != "k" || !ds[0].Time.Equal(ds[1].Time) || string(ds[1].Payload) != "raw" || !maps.Equal(ds[1].Headers, map[string]string{"s": "text"}) {
		t.Errorf("deliveries %+v, dead letter %+v", ds, dead[0])
	}
	fixed.Store(true)
	if n, err := b.Requeue(t.Context(), "a", dead[0].ID); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	eventually(t, "again", func() bool { ds := got.all(); return len(ds) == 3 && ds[2].ID == ds[0].ID && ds[2].Attempt == 1 })
}
