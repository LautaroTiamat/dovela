package kafkadovela

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/messaging"
)

// proxy is a TCP proxy to the server that tests cut and freeze.
type proxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	conns  []net.Conn
	frozen atomic.Bool
	down   atomic.Bool
}

// through returns a proxy of the server of s, for a broker made with
// p.dial: Kafka names its servers itself, so changing the settings would not
// do.
func through(t testing.TB, s Settings) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: s.Brokers[0]}
	go p.accept()
	t.Cleanup(func() {
		p.frozen.Store(false)
		ln.Close()
		p.cut()
	})
	return p
}

func (p *proxy) dial() Option {
	return WithClientOptions(kgo.Dialer(func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", p.ln.Addr().String())
	}))
}

func (p *proxy) accept() {
	for {
		in, err := p.ln.Accept()
		if err != nil {
			return
		}
		if p.down.Load() {
			in.Close()
			continue
		}
		out, err := net.Dial("tcp", p.target)
		if err != nil {
			in.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, in, out)
		p.mu.Unlock()
		go p.pipe(in, out)
		go p.pipe(out, in)
	}
}

func (p *proxy) pipe(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		for p.frozen.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

// TestConnectionsCut: while the connections of the publisher and the
// consumer are cut over and over, every message is handled, some twice.
func TestConnectionsCut(t *testing.T) {
	s := server(t)
	p := through(t, s)
	b := broker(t, s, p.dial())
	var got received
	var tried sync.Map
	subscribe(t, b, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
		if _, again := tried.LoadOrStore(d.ID, true); !again && d.ID[len(d.ID)-1] == '7' {
			return errors.New("the first attempt fails")
		}
		time.Sleep(time.Millisecond)
		got.add(d)
		return nil
	})
	stop := make(chan struct{})
	var cuts sync.WaitGroup
	cuts.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(1500 * time.Millisecond):
				p.cut()
			}
		}
	})
	const total = 3000
	failures := 0
	for batch := range slices.Chunk(numbered("a", total), 50) {
		for {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			err := b.Publish(ctx, batch...)
			cancel()
			if err == nil {
				break
			}
			var pe *messaging.PublishError
			if errors.As(err, &pe) {
				t.Fatalf("a cut blamed on messages: %v", err)
			}
			failures++
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(stop)
	cuts.Wait()
	eventually(t, "every message", func() bool {
		ids := map[string]bool{}
		for _, d := range got.all() {
			ids[d.ID] = true
		}
		return len(ids) == total
	})
	t.Logf("%d deliveries of %d messages, %d failed publications", len(got.all()), total, failures)
	if dead, err := b.DeadLetters(t.Context(), "a", "", 10); err != nil || len(dead) > 0 {
		t.Errorf("dead letters: %v %v", dead, err)
	}
	empty(t, broker(t, s), "g", "a")
}

// TestFrozenServer: a server that stops answering does not hold a caller past
// its deadline, and everything works again when it comes back.
func TestFrozenServer(t *testing.T) {
	s := server(t)
	p := through(t, s)
	b := broker(t, s, p.dial())
	var got received
	subscribe(t, b, "g", []string{"a"}, got.ok)
	stop := subscribe(t, broker(t, s, p.dial()), "h", []string{"a"}, got.ok)
	publish(t, b, messaging.Message{ID: "before", Topic: "a"})
	p.frozen.Store(true)
	for name, f := range map[string]func(context.Context) error{
		"publish": func(ctx context.Context) error { return b.Publish(ctx, messaging.Message{ID: "during", Topic: "a"}) },
		"big publish": func(ctx context.Context) error {
			return b.Publish(ctx, messaging.Message{Topic: "a", Payload: make([]byte, 900<<10)})
		},
		"list":  func(ctx context.Context) error { _, err := b.DeadLetters(ctx, "a", "", 5); return err },
		"stats": func(ctx context.Context) error { _, err := b.DeadLetterStats(ctx, "a"); return err },
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		start := time.Now()
		err := f(ctx)
		cancel()
		var pe *messaging.PublishError
		if took := time.Since(start); err == nil || errors.As(err, &pe) || took > 2*time.Second {
			t.Errorf("%s: %v after %v", name, err, took)
		}
	}
	start := time.Now()
	if stop(); time.Since(start) > 14*time.Second {
		t.Errorf("the consumer took %v to stop", time.Since(start))
	}
	p.frozen.Store(false)
	eventually(t, "publishing works again", func() bool { return b.Publish(t.Context(), messaging.Message{ID: "after", Topic: "a"}) == nil })
	eventually(t, "consuming works again", func() bool {
		return slices.ContainsFunc(got.all(), func(d messaging.Delivery) bool { return d.ID == "after" })
	})
	if _, err := b.DeadLetters(t.Context(), "a", "", 5); err != nil {
		t.Errorf("list: %v", err)
	}
}

// TestFrozenHandshake: while a connection is being made to a server that does
// not answer, the callers that wait for it keep their deadlines, and a
// consumer stops.
func TestFrozenHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts, says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	b := broker(t, Settings{Brokers: []string{ln.Addr().String()}})
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { _ = b.Publish(ctx, messaging.Message{Topic: "a"}) })
	wg.Go(func() {
		if err := b.Subscribe(ctx, "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil }); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(50 * time.Millisecond)
	short, done := context.WithTimeout(ctx, 100*time.Millisecond)
	defer done()
	start := time.Now()
	if err := b.Publish(short, messaging.Message{Topic: "a"}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Errorf("publish: %v after %v", err, time.Since(start))
	}
	start = time.Now()
	cancel()
	if wg.Wait(); time.Since(start) > time.Second {
		t.Errorf("stopping took %v", time.Since(start))
	}
}

func TestServerDownAtStart(t *testing.T) {
	s := server(t)
	p := through(t, s)
	p.down.Store(true)
	b := broker(t, s, p.dial())
	var got received
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- b.Subscribe(ctx, "g", []string{"a"}, got.ok) }()
	time.Sleep(300 * time.Millisecond)
	p.down.Store(false)
	eventually(t, "a message goes out", func() bool { return b.Publish(t.Context(), messaging.Message{Topic: "a"}) == nil })
	eventually(t, "its delivery", func() bool { return len(got.all()) > 0 })
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestTopicDeleted(t *testing.T) {
	s := server(t)
	var logs hookLog
	b := broker(t, s, WithLogger(slog.New(slog.NewTextHandler(writer(func(p []byte) { logs.add("%s", p) }), nil))))
	remove := func(n string) error {
		_, err := b.adm.DeleteTopics(context.Background(), n)
		logs.add("%s test: deleted %s: %v", time.Now().Format(time.StampMicro), n, err)
		return err
	}
	var got received
	var fail atomic.Bool
	subscribe(t, b, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
		logs.add("%s test: delivered %s, attempt %d", time.Now().Format(time.StampMicro), d.ID, d.Attempt)
		if fail.Swap(false) {
			return errors.Join(errors.New("its retries are gone"), remove(b.retry("g", "a")))
		}
		got.add(d)
		return nil
	})
	t.Cleanup(func() {
		if t.Failed() {
			for _, d := range got.all() {
				t.Logf("delivered %s, attempt %d", d.ID, d.Attempt)
			}
			for _, l := range logs.all() {
				t.Log(l)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			ends, err := b.adm.ListEndOffsets(ctx, b.events("a"), b.retry("g", "a"))
			ends.Each(func(o kadm.ListedOffset) { t.Logf("end of %s/%d: %d", o.Topic, o.Partition, o.Offset) })
			committed, err2 := b.adm.FetchOffsets(ctx, b.s.Prefix+"g")
			committed.Each(func(o kadm.OffsetResponse) {
				t.Logf("committed %s/%d: %d %q", o.Topic, o.Partition, o.At, o.Metadata)
			})
			if err != nil || err2 != nil {
				t.Log(err, err2)
			}
		}
	})
	publish(t, b, messaging.Message{ID: "0", Topic: "a"})
	eventually(t, "the first", func() bool { return len(got.all()) == 1 })
	if err := remove(b.events("a")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the topic is back", func() bool { return b.Publish(t.Context(), messaging.Message{ID: "1", Topic: "a"}) == nil })
	eventually(t, "a delivery", func() bool {
		return slices.ContainsFunc(got.all(), func(d messaging.Delivery) bool { return d.ID == "1" })
	})
	fail.Store(true)
	publish(t, b, messaging.Message{ID: "2", Topic: "a"})
	eventually(t, "the retry", func() bool {
		return slices.ContainsFunc(got.all(), func(d messaging.Delivery) bool { return d.ID == "2" && d.Attempt == 2 })
	})
}

// TestStoppedWhileMoving: a message that failed after others of its partition
// were handled, and whose retry was not stored yet when its consumer stopped,
// is delivered again as its next attempt.
func TestStoppedWhileMoving(t *testing.T) {
	s := server(t)
	s.Partitions = 1
	auto := s
	create := func() {
		if err := broker(t, auto).prepare(t.Context(), "g", []string{"a"}); err != nil {
			t.Fatal(err)
		}
	}
	create()
	s.ManualTopics = true // the retries cannot be stored while their topic is missing
	b := broker(t, s)
	var got received
	stop := subscribe(t, b, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
		got.add(d)
		if d.ID == "2" {
			return errors.New("not now")
		}
		return nil
	})
	publish(t, b, messaging.Message{ID: "1", Topic: "a"})
	eventually(t, "the first", func() bool { return lag(t, b, "g", b.events("a")) == 0 && len(got.all()) == 1 })
	if _, err := b.adm.DeleteTopics(t.Context(), b.retry("g", "a")); err != nil {
		t.Fatal(err)
	}
	publish(t, b, messaging.Message{ID: "2", Topic: "a"})
	eventually(t, "the second", func() bool { return len(got.all()) == 2 })
	stop()
	create()
	var again received
	subscribe(t, broker(t, s), "g", []string{"a"}, again.ok)
	eventually(t, "the second again", func() bool { return len(again.all()) > 0 })
	if ds := again.all(); ds[0].ID != "2" || ds[0].Attempt != 2 {
		t.Errorf("delivered %s, attempt %d; want 2, attempt 2", ds[0].ID, ds[0].Attempt)
	}
}

// TestStoppedWhileMovingSeveral: every message that failed while others ran
// along with it, and whose retry was not stored yet when its consumer
// stopped, is delivered again as its next attempt, not only the first.
func TestStoppedWhileMovingSeveral(t *testing.T) {
	s := server(t)
	s.Partitions, s.Concurrency = 1, 3
	auto := s
	create := func() {
		if err := broker(t, auto).prepare(t.Context(), "g", []string{"a"}); err != nil {
			t.Fatal(err)
		}
	}
	create()
	s.ManualTopics = true // the retries cannot be stored while their topic is missing
	b := broker(t, s)
	var got received
	stop := subscribe(t, b, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
		got.add(d)
		if d.ID != "0" {
			return errors.New("not now")
		}
		return nil
	})
	publish(t, b, messaging.Message{ID: "0", Topic: "a"})
	eventually(t, "the first", func() bool { return lag(t, b, "g", b.events("a")) == 0 && len(got.all()) == 1 })
	if _, err := b.adm.DeleteTopics(t.Context(), b.retry("g", "a")); err != nil {
		t.Fatal(err)
	}
	publish(t, b, messaging.Message{ID: "1", Topic: "a"}, messaging.Message{ID: "2", Topic: "a"}, messaging.Message{ID: "3", Topic: "a"})
	eventually(t, "the others", func() bool { return len(got.all()) == 4 })
	stop()
	create()
	var again received
	subscribe(t, broker(t, s), "g", []string{"a"}, again.ok)
	eventually(t, "the others again", func() bool { return len(again.all()) >= 3 })
	for _, d := range again.all() {
		if d.ID == "0" || d.Attempt != 2 {
			t.Errorf("delivered %s, attempt %d; want 1, 2 and 3, attempt 2", d.ID, d.Attempt)
		}
	}
}

// TestStopLeavesTheRest: a consumer that stops finishes what it is doing and
// leaves what it had only received.
func TestStopLeavesTheRest(t *testing.T) {
	s := server(t)
	s.Concurrency = 1
	b := broker(t, s)
	started, release := make(chan struct{}, 20), make(chan struct{})
	var first, rest received
	stop := subscribe(t, b, "g", []string{"a"}, func(_ context.Context, d messaging.Delivery) error {
		first.add(d)
		started <- struct{}{}
		<-release
		return nil
	})
	publish(t, b, numbered("a", 20)...)
	<-started
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	time.Sleep(200 * time.Millisecond)
	close(release)
	<-stopped
	if len(first.all()) != 1 {
		t.Errorf("handled %d after the stop", len(first.all())-1)
	}
	subscribe(t, broker(t, s), "g", []string{"a"}, rest.ok)
	eventually(t, "the other 19", func() bool { return len(rest.all()) == 19 })
}

const billingManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Billing", "version": "1.0.0", "module": "example.com/billing"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "invoices.create", "method": "POST", "path": "/invoices", "summary": "Creates an invoice.", "security": "apikey", "status": 201,
     "body": {"go_type": "map", "schema": {"type": "object"}}}
  ]
}`

// memoryStore is an outbox in memory.
type memoryStore struct {
	mu   sync.Mutex
	msgs []messaging.Pending
}

func (s *memoryStore) Add(_ context.Context, msgs ...messaging.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range msgs {
		s.msgs = append(s.msgs, messaging.Pending{Message: m})
	}
	return nil
}

func (s *memoryStore) Claim(_ context.Context, _ string, limit int, _ time.Duration) ([]messaging.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.msgs[:min(limit, len(s.msgs))]), nil
}

func (s *memoryStore) Sent(_ context.Context, _ string, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = slices.DeleteFunc(s.msgs, func(p messaging.Pending) bool { return slices.Contains(ids, p.ID) })
	return nil
}

func (s *memoryStore) Retry(context.Context, string, string, time.Time, string) error { return nil }
func (s *memoryStore) Purge(context.Context, time.Time) (int64, error)                { return 0, nil }

func (s *memoryStore) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.msgs)
}

// TestOutboxToOperation: a signed message goes from an outbox through the
// relay, RabbitMQ and the consumer to an operation, which fails once.
func TestOutboxToOperation(t *testing.T) {
	b := broker(t, server(t))
	const key = "billing-test-api-key-0123456789"
	bodies := make(chan string, 4)
	var busy atomic.Bool
	busy.Store(true)
	st := dovela.DefaultSettings()
	st.APIKeys = []string{key}
	st.Docs.Enabled = new(bool)
	srv, err := dovela.New(dovela.App{Manifest: []byte(billingManifest), Routes: []dovela.Route{
		{ID: "invoices.create", Method: "POST", Path: "/invoices", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			if busy.Swap(false) {
				return fault.Unavailable("busy", "Busy.")
			}
			body, _ := io.ReadAll(r.Body)
			bodies <- string(body)
			w.WriteHeader(201)
			return nil
		}},
	}}, append(st.Options(), dovela.WithLogger(quietLog()))...)
	if err != nil {
		t.Fatal(err)
	}
	signing := messaging.SigningSettings{Keys: []string{"k1:MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="}}
	sg, err := signing.Signer()
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := messaging.NewConsumer(b, "billing", []messaging.Route{
		{Topic: "orders.placed", Operation: "invoices.create", Header: http.Header{"X-API-Key": {key}}},
	}, messaging.WithConsumerLogger(quietLog()), messaging.WithSigning(signing))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- consumer.Serve(context.Background(), srv) }()
	store := &memoryStore{}
	relay := messaging.NewRelay(store, b, messaging.RelaySettings{}, messaging.WithRelayLogger(quietLog()))
	m, err := messaging.NewMessage("orders.placed", map[string]string{"order": "7"})
	if err != nil {
		t.Fatal(err)
	}
	if err := messaging.NewSignedOutbox(store, sg).Publish(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	eventually(t, "relayed", func() bool { _, _ = relay.Flush(t.Context()); return store.len() == 0 })
	select {
	case body := <-bodies:
		if body != `{"order":"7"}` {
			t.Errorf("body %s", body)
		}
	case <-time.After(20 * time.Second):
		t.Error("the operation did not run")
	}
	if err := consumer.Shutdown(context.Background()); err != nil {
		t.Error(err)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}
