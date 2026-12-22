package queue_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/messaging"
)

var quiet = queue.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

// fast are settings for tests.
var fast = queue.Settings{Interval: 50 * time.Millisecond, Concurrency: 4, Lease: 1500 * time.Millisecond, RetryDelay: 20 * time.Millisecond, MaxRetryDelay: 100 * time.Millisecond, MaxAttempts: 3}

// bench is a database to test on.
type bench struct {
	db *sql.DB
	d  queue.Dialect
}

func (b bench) q(query string) string {
	prefix := map[queue.Dialect]string{queue.Postgres: "$", queue.SQLServer: "@p"}[b.d]
	if prefix == "" {
		return query
	}
	for n := 1; strings.Contains(query, "?"); n++ {
		query = strings.Replace(query, "?", fmt.Sprint(prefix, n), 1)
	}
	return query
}

func (b bench) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := b.db.QueryRow(b.q(query), args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (b bench) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := b.db.Exec(b.q(query), args...); err != nil {
		t.Fatal(err)
	}
}

// open returns a queue on a new table.
func (b bench) open(t *testing.T, table string, s queue.Settings) *queue.Queue {
	t.Helper()
	drop := func() { _, _ = b.db.Exec("DROP TABLE " + table) }
	drop()
	t.Cleanup(drop)
	q := b.same(t, table, s)
	// Several replicas that start at once, and again later.
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := q.Migrate(t.Context()); err != nil {
				t.Errorf("migrate: %v", err)
			}
		})
	}
	wg.Wait()
	if err := q.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return q
}

// same returns another queue on a table.
func (b bench) same(t *testing.T, table string, s queue.Settings) *queue.Queue {
	t.Helper()
	q, err := queue.New(b.db, b.d, s, queue.WithTable(table), quiet)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// consume subscribes h to topics until the function it returns is called.
func consume(t *testing.T, q *queue.Queue, h messaging.Handler, topics ...string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- q.Subscribe(ctx, "shop", topics, h) }()
	return sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("subscribe: %v", err)
		}
	})
}

func wait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for start := time.Now(); time.Since(start) < time.Minute; time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// suite checks a queue on a database.
func suite(t *testing.T, db *sql.DB, d queue.Dialect) {
	b := bench{db, d}
	t.Run("publish", b.publish)
	t.Run("outcomes", b.outcomes)
	t.Run("dead letters", b.deadLetters)
	t.Run("long job", b.longJob)
	t.Run("interrupted", b.interrupted)
	t.Run("chaos", b.chaos)
	t.Run("throughput", b.throughput)
}

func (b bench) publish(t *testing.T) {
	ctx := t.Context()
	// A long lease: this test checks what a job carries, not leases. With the
	// lease of fast, a statement gets a quarter of 1.5s, and on a slow database
	// a claim that the server commits after that time is delivered again, so
	// the jobs below would not all arrive on their first attempt.
	s := fast
	s.Lease = 20 * time.Second
	q := b.open(t, "it_q_publish", s)
	rows := func() int { return b.count(t, "SELECT COUNT(*) FROM it_q_publish") }

	// A job exists only if the transaction that published it commits.
	rollback := errors.New("rollback")
	err := sqldovela.WithinTx(ctx, b.db, func(ctx context.Context) error {
		if err := q.Publish(ctx, messaging.Message{Topic: "a"}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) || rows() != 0 {
		t.Fatalf("rolled back: %v, %d rows", err, rows())
	}
	// One with the ID of another that is there is left out, also in the same
	// call, and the transaction goes on.
	err = sqldovela.WithinTx(ctx, b.db, func(ctx context.Context) error {
		for range 2 {
			if err := q.Publish(ctx, messaging.Message{ID: "one", Topic: "a"}, messaging.Message{ID: "two", Topic: "b"}, messaging.Message{ID: "one", Topic: "a"}); err != nil {
				return err
			}
		}
		return q.Publish(ctx, messaging.Message{ID: "three", Topic: "a"})
	})
	if err != nil || rows() != 3 {
		t.Fatalf("duplicates: %v, %d rows", err, rows())
	}
	if err := q.Publish(ctx, messaging.Message{ID: strings.Repeat("x", 101), Topic: "a"}); err == nil {
		t.Error("an ID that does not fit was accepted")
	}
	if err := q.Publish(ctx, messaging.Message{}); err == nil {
		t.Error("a job without a topic was accepted")
	}
	// Delayed, and canceled.
	if err := q.PublishAt(ctx, time.Now().Add(time.Hour), messaging.Message{ID: "later", Topic: "a"}); err != nil {
		t.Fatal(err)
	}
	if bl, err := q.Backlog(ctx); err != nil || bl.Pending != 4 || bl.Failed != 0 || bl.Oldest.IsZero() || time.Since(bl.Oldest) > time.Minute {
		t.Errorf("backlog: %+v %v", bl, err)
	}
	if n, err := q.Cancel(ctx, "one", "two", "three", "later", "none"); n != 4 || err != nil || rows() != 0 {
		t.Fatalf("cancel: %d %v, %d rows", n, err, rows())
	}
	if bl, err := q.Backlog(ctx); err != nil || bl != (messaging.Backlog{}) {
		t.Errorf("empty backlog: %+v %v", bl, err)
	}
	// Many at once, in order, with everything they had.
	many := make([]messaging.Message, 450)
	for i := range many {
		many[i] = messaging.Message{ID: fmt.Sprint("m-", i), Topic: "many", Key: "clé ☕", Payload: []byte{0, 255, byte(i)}, Headers: map[string]string{"n": fmt.Sprint(i), "é": "☕"}, Time: time.UnixMilli(int64(1000 + i)).UTC()}
	}
	if err := q.Publish(ctx, many...); err != nil || rows() != len(many) {
		t.Fatalf("many: %v, %d rows", err, rows())
	}
	// And the delayed ones only when it is their time.
	at := time.Now().Add(700 * time.Millisecond)
	if err := q.PublishAt(ctx, at, messaging.Message{ID: "soon", Topic: "soon"}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := map[string]messaging.Delivery{}
	var soon time.Time
	stop := consume(t, q, func(_ context.Context, d messaging.Delivery) error {
		mu.Lock()
		defer mu.Unlock()
		if d.ID == "soon" {
			soon = time.Now()
		}
		got[d.ID] = d
		return nil
	}, "many", "soon")
	defer stop()
	wait(t, "every job", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == len(many)+1 })
	stop()
	for _, m := range many {
		d := got[m.ID]
		if d.Attempt != 1 || d.Key != m.Key || !slices.Equal(d.Payload, m.Payload) || d.Headers["n"] != m.Headers["n"] || d.Headers["é"] != "☕" || !d.Time.Equal(m.Time) || d.Topic != "many" {
			t.Fatalf("%+v\n%+v", d, m)
		}
	}
	if soon.Before(at.Truncate(time.Millisecond)) || soon.After(at.Add(5*time.Second)) {
		t.Errorf("delayed job ran %s after its time", soon.Sub(at))
	}
	if rows() != 0 {
		t.Errorf("%d rows left", rows())
	}
}

func (b bench) outcomes(t *testing.T) {
	q := b.open(t, "it_q_outcomes", fast)
	b.exec(t, "CREATE TABLE it_q_notes (body VARCHAR(100) NOT NULL)")
	t.Cleanup(func() { b.exec(t, "DROP TABLE it_q_notes") })
	note := func(ctx context.Context, body string) error {
		_, err := sqldovela.Conn(ctx, b.db).ExecContext(ctx, b.q("INSERT INTO it_q_notes (body) VALUES (?)"), body)
		return err
	}
	var mu sync.Mutex
	tries := map[string]int{}
	asked := map[string][]time.Time{}
	stop := consume(t, q, func(ctx context.Context, d messaging.Delivery) error {
		mu.Lock()
		tries[d.ID]++
		n := tries[d.ID]
		asked[d.ID] = append(asked[d.ID], time.Now())
		mu.Unlock()
		if n != d.Attempt {
			t.Errorf("%s: try %d, attempt %d", d.ID, n, d.Attempt)
		}
		return q.Once(ctx, "", d.ID, func(ctx context.Context) error {
			if err := note(ctx, d.ID); err != nil {
				return err
			}
			// What it publishes belongs to the same transaction.
			if err := q.Publish(ctx, messaging.Message{ID: "next-" + d.ID, Topic: "later"}); err != nil {
				return err
			}
			switch {
			case d.ID == "second" && n == 1:
				return errors.New("not yet")
			case d.ID == "patient" && n == 1:
				return fault.Unavailable("busy", "Busy.").WithRetryAfter(600 * time.Millisecond)
			case d.ID == "panics":
				panic("no")
			case d.ID == "refused":
				return messaging.Permanent(errors.New("bad \x00 \xff"))
			}
			return nil
		})
	}, "work")
	defer stop()
	for _, id := range []string{"first", "second", "patient", "panics", "refused"} {
		if err := q.Publish(t.Context(), messaging.Message{ID: id, Topic: "work"}); err != nil {
			t.Fatal(err)
		}
	}
	wait(t, "the outcomes", func() bool {
		return b.count(t, "SELECT COUNT(*) FROM it_q_outcomes WHERE topic = 'work' AND failed_ms IS NULL") == 0
	})
	stop()
	for id, want := range map[string]int{"first": 1, "second": 2, "patient": 2, "panics": 3, "refused": 1} {
		if tries[id] != want {
			t.Errorf("%s: %d attempts, not %d", id, tries[id], want)
		}
		kept := 1
		if id == "panics" || id == "refused" {
			kept = 0
		}
		if n := b.count(t, "SELECT COUNT(*) FROM it_q_notes WHERE body = ?", id); n != kept {
			t.Errorf("%s: %d notes, not %d", id, n, kept)
		}
		if n := b.count(t, "SELECT COUNT(*) FROM it_q_outcomes WHERE id = ?", "next-"+id); n != kept {
			t.Errorf("%s: %d jobs published, not %d", id, n, kept)
		}
	}
	if a := asked["patient"]; len(a) == 2 && a[1].Sub(a[0]) < 590*time.Millisecond {
		t.Errorf("tried again after %s, before the error asked", a[1].Sub(a[0]))
	}
	ls, err := q.DeadLetters(t.Context(), "work", "", 10)
	if err != nil || len(ls) != 2 || ls[0].Message.ID != "panics" || ls[0].Attempts != 3 || !strings.Contains(ls[0].Error, "panicked: no") || ls[0].Group != "shop" ||
		ls[1].Message.ID != "refused" || ls[1].Attempts != 1 || ls[1].Error != "bad  \uFFFD" {
		t.Errorf("%+v %v", ls, err)
	}
	// A queue is the inbox of its deliveries only.
	if err := q.Once(t.Context(), "", "x", func(context.Context) error { return nil }); err == nil {
		t.Error("took a delivery that is not its own")
	}
}

func (b bench) deadLetters(t *testing.T) {
	ctx := t.Context()
	q := b.open(t, "it_q_dead", fast)
	var mu sync.Mutex
	events := map[string]int64{}
	q.AddHooks(messaging.BrokerHooks{
		DeadLettered: func(topic, group string, attempts int) {
			mu.Lock()
			defer mu.Unlock()
			events[fmt.Sprint(topic, " ", group, " ", attempts)]++
		},
		DeadLettersRemoved: func(topic, reason string, n int64) {
			mu.Lock()
			defer mu.Unlock()
			events[topic+" "+reason] += n
		},
	})
	var fine atomic.Bool
	var ran atomic.Int64
	h := func(_ context.Context, d messaging.Delivery) error {
		if fine.Load() {
			ran.Add(1)
			return nil
		}
		return messaging.Permanent(errors.New("no"))
	}
	ids := func(ls []messaging.DeadLetter) (out []string) {
		for _, l := range ls {
			out = append(out, l.ID)
		}
		return out
	}
	stop := consume(t, q, h, "x", "y")
	defer func() { stop() }()
	for i := range 5 {
		if err := q.Publish(ctx, messaging.Message{Topic: "x", Payload: []byte("{}"), Headers: map[string]string{"k": fmt.Sprint(i)}}); err != nil {
			t.Fatal(err)
		}
	}
	// A row changed by hand.
	if err := q.Publish(ctx, messaging.Message{ID: "odd", Topic: "y"}); err != nil {
		t.Fatal(err)
	}
	wait(t, "the dead letters", func() bool {
		sts, err := q.DeadLetterStats(ctx, "y", "x", "z")
		return err == nil && sts[0].Count == 1 && sts[1].Count == 5
	})
	sts, err := q.DeadLetterStats(ctx, "y", "x", "z")
	if err != nil || sts[1].Topic != "x" || time.Since(sts[1].Oldest) > time.Minute || sts[2] != (messaging.DeadLetterStats{Topic: "z"}) {
		t.Errorf("%+v %v", sts, err)
	}
	first, err := q.DeadLetters(ctx, "x", "", 3)
	if err != nil || len(first) != 3 || first[2].Message.Headers["k"] != "2" {
		t.Fatalf("%+v %v", first, err)
	}
	rest, err := q.DeadLetters(ctx, "x", first[2].ID, 3)
	if err != nil || len(rest) != 2 {
		t.Fatalf("%+v %v", rest, err)
	}
	if _, err := q.DeadLetters(ctx, "x", "odd", 3); err == nil {
		t.Error("an ID that is not one was accepted")
	}
	// Not the ones of another topic, nor what is not an ID.
	if n, err := q.Requeue(ctx, "y", append(ids(first), "odd", "")...); n != 0 || err != nil {
		t.Errorf("requeued %d of another topic: %v", n, err)
	}
	if n, err := q.Discard(ctx, "x", ids(rest)...); n != 2 || err != nil {
		t.Errorf("discarded %d: %v", n, err)
	}
	if n, err := q.Cancel(ctx, first[0].Message.ID); n != 0 || err != nil {
		t.Errorf("canceled %d dead letters: %v", n, err)
	}
	fine.Store(true)
	for _, want := range []int{3, 0} {
		if n, err := q.Requeue(ctx, "x", ids(first)...); n != want || err != nil {
			t.Errorf("requeued %d, not %d: %v", n, want, err)
		}
	}
	wait(t, "the requeued", func() bool { return ran.Load() == 3 })
	stop()
	// With a retention they expire.
	s := fast
	s.DeadRetention = 100 * time.Millisecond
	old := b.same(t, "it_q_dead", s)
	expired := make(chan int64, 1)
	old.AddHooks(messaging.BrokerHooks{DeadLettersRemoved: func(topic, reason string, n int64) {
		if topic == "y" && reason == messaging.RemovedExpired {
			expired <- n
		}
	}})
	stop = consume(t, old, h, "y")
	if n := <-expired; n != 1 {
		t.Errorf("%d expired", n)
	}
	stop()
	if n := b.count(t, "SELECT COUNT(*) FROM it_q_dead"); n != 0 {
		t.Errorf("%d rows left", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if events["x shop 1"] != 5 || events["y shop 1"] != 1 || events["x requeued"] != 3 || events["x discarded"] != 2 || len(events) != 4 {
		t.Errorf("%v", events)
	}
}

// longJob: a job that takes longer than its lease runs once, also while there
// are other consumers; and Subscribe returns when it ends.
func (b bench) longJob(t *testing.T) {
	q := b.open(t, "it_q_long", fast)
	var ran, ended atomic.Int64
	h := func(ctx context.Context, d messaging.Delivery) error {
		ran.Add(1)
		select {
		case <-ctx.Done():
			t.Errorf("canceled: %v", context.Cause(ctx))
		case <-time.After(4 * time.Second):
		}
		ended.Add(1)
		return nil
	}
	stop := consume(t, q, h, "long")
	other := consume(t, b.same(t, "it_q_long", fast), h, "long")
	defer other()
	if err := q.Publish(t.Context(), messaging.Message{Topic: "long"}); err != nil {
		t.Fatal(err)
	}
	wait(t, "the start", func() bool { return ran.Load() > 0 })
	if n, err := q.Cancel(t.Context(), "long"); n != 0 || err != nil {
		t.Errorf("canceled a running job: %d %v", n, err)
	}
	stop()
	other()
	if ran.Load() != 1 || ended.Load() != 1 || b.count(t, "SELECT COUNT(*) FROM it_q_long") != 0 {
		t.Errorf("ran %d times, ended %d", ran.Load(), ended.Load())
	}

	// One that takes longer than it may is canceled.
	s := fast
	s.Timeout, s.MaxAttempts = 100*time.Millisecond, 1
	slow := b.same(t, "it_q_long", s)
	defer consume(t, slow, func(ctx context.Context, _ messaging.Delivery) error {
		<-ctx.Done()
		return ctx.Err()
	}, "slow")()
	if err := slow.Publish(t.Context(), messaging.Message{Topic: "slow"}); err != nil {
		t.Fatal(err)
	}
	wait(t, "the timeout", func() bool {
		ls, err := slow.DeadLetters(t.Context(), "slow", "", 1)
		return err == nil && len(ls) == 1 && strings.Contains(ls[0].Error, "longer than 100ms")
	})
}

// interrupted: the jobs of a process that died come back, but not forever, and
// neither does one with a row nobody can read.
func (b bench) interrupted(t *testing.T) {
	q := b.open(t, "it_q_died", fast)
	for _, id := range []string{"again", "enough", "odd"} {
		if err := q.Publish(t.Context(), messaging.Message{ID: id, Topic: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	b.exec(t, "UPDATE it_q_died SET owner = 'gone', attempts = 5 WHERE id = 'again'")
	b.exec(t, "UPDATE it_q_died SET owner = 'gone', attempts = 6 WHERE id = 'enough'")
	b.exec(t, "UPDATE it_q_died SET headers = '[' WHERE id = 'odd'")
	var ran sync.Map
	defer consume(t, q, func(_ context.Context, d messaging.Delivery) error { ran.Store(d.ID, d.Attempt); return nil }, "x")()
	wait(t, "the end", func() bool { return b.count(t, "SELECT COUNT(*) FROM it_q_died WHERE failed_ms IS NULL") == 0 })
	n := 0
	ran.Range(func(id, attempt any) bool {
		n++
		if id != "again" || attempt != 6 {
			t.Errorf("%v ran on attempt %v", id, attempt)
		}
		return true
	})
	ls, err := q.DeadLetters(t.Context(), "x", "", 10)
	if n != 1 || err != nil || len(ls) != 2 || !strings.Contains(ls[0].Error, "without an outcome") || !strings.Contains(ls[1].Error, "invalid headers") {
		t.Errorf("%d ran; %+v %v", n, ls, err)
	}
}

// plug is the database as seen by a replica that can lose it.
type plug struct {
	sqldovela.Querier
	out *atomic.Bool
}

var errOut = errors.New("unplugged")

func (p plug) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if p.out.Load() {
		return nil, errOut
	}
	return p.Querier.ExecContext(ctx, query, args...)
}

func (p plug) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if p.out.Load() {
		return nil, errOut
	}
	return p.Querier.QueryContext(ctx, query, args...)
}

// chaos: with replicas that lose the database halfway, and jobs that fail and
// panic, what each job changes happens exactly once.
func (b bench) chaos(t *testing.T) {
	if b.d == queue.SQLite {
		t.Skip("one writer: the jobs of a replica would wait for each other's transactions longer than the lease of the test")
	}
	ctx := t.Context()
	s := fast
	s.MaxAttempts = 1000
	q := b.open(t, "it_q_chaos", s)
	b.exec(t, "CREATE TABLE it_q_effects (job VARCHAR(100) NOT NULL, part INT NOT NULL)")
	t.Cleanup(func() { b.exec(t, "DROP TABLE it_q_effects") })

	var outs []*atomic.Bool
	var stops []func()
	var deliveries atomic.Int64
	for range 4 {
		out := &atomic.Bool{}
		r, err := queue.NewWith(func(ctx context.Context) sqldovela.Querier { return plug{sqldovela.Conn(ctx, b.db), out} },
			func(ctx context.Context, fn func(context.Context) error) error {
				return sqldovela.WithinTx(ctx, b.db, fn)
			}, b.d, s, queue.WithTable("it_q_chaos"), quiet)
		if err != nil {
			t.Fatal(err)
		}
		outs = append(outs, out)
		stops = append(stops, consume(t, r, func(ctx context.Context, d messaging.Delivery) error {
			deliveries.Add(1)
			return r.Once(ctx, "", d.ID, func(ctx context.Context) error {
				for part := range 2 {
					if _, err := sqldovela.Conn(ctx, b.db).ExecContext(ctx, b.q("INSERT INTO it_q_effects (job, part) VALUES (?, ?)"), d.ID, part); err != nil {
						return err
					}
					if part == 0 {
						switch rand.N(12) {
						case 0:
							return errors.New("no")
						case 1:
							panic("no")
						case 2:
							time.Sleep(700 * time.Millisecond) // it is renewed
						case 3:
							time.Sleep(50 * time.Millisecond)
						}
					}
				}
				return nil
			})
		}, "a", "b", "c"))
	}
	const jobs = 600
	published := make(chan struct{})
	go func() {
		defer close(published)
		for i := range jobs {
			m := messaging.Message{ID: fmt.Sprint("job-", i), Topic: string(rune('a' + i%3))}
			if err := q.Publish(ctx, m); err != nil {
				t.Errorf("publish: %v", err)
			}
			if i%10 == 0 {
				time.Sleep(100 * time.Millisecond)
			}
		}
	}()
	for i := range 4 {
		time.Sleep(300 * time.Millisecond)
		outs[i].Store(true)
		time.Sleep(2 * time.Second) // longer than the lease
		outs[i].Store(false)
	}
	<-published
	wait(t, "every job", func() bool { return b.count(t, "SELECT COUNT(*) FROM it_q_chaos") == 0 })
	for _, stop := range stops {
		stop()
	}
	if n, d := b.count(t, "SELECT COUNT(*) FROM it_q_effects"), b.count(t, "SELECT COUNT(*) FROM (SELECT DISTINCT job, part FROM it_q_effects) e"); n != 2*jobs || d != 2*jobs {
		t.Errorf("%d effects, %d of them different, of %d jobs", n, d, jobs)
	}
	t.Logf("%d jobs in %d deliveries", jobs, deliveries.Load())
}

// throughput tells how many jobs that do nothing a second two replicas get
// through, with and without a transaction. QUEUE_BENCH is how many jobs.
func (b bench) throughput(t *testing.T) {
	jobs := 1000
	if v := os.Getenv("QUEUE_BENCH"); v != "" {
		_, _ = fmt.Sscan(v, &jobs)
	}
	s := queue.Settings{Concurrency: 16}
	q := b.open(t, "it_q_speed", s)
	for _, once := range []bool{false, true} {
		for batch := range slices.Chunk(make([]messaging.Message, jobs), 500) {
			for i := range batch {
				batch[i].Topic, batch[i].Payload = "x", []byte(`{"id": 1234567}`)
			}
			if err := q.Publish(t.Context(), batch...); err != nil {
				t.Fatal(err)
			}
		}
		var ran atomic.Int64
		start := time.Now()
		var stops []func()
		for range 2 {
			r := b.same(t, "it_q_speed", s)
			stops = append(stops, consume(t, r, func(ctx context.Context, d messaging.Delivery) error {
				ran.Add(1)
				if once {
					return r.Once(ctx, "", d.ID, func(context.Context) error { return nil })
				}
				return nil
			}, "x"))
		}
		wait(t, "the jobs", func() bool { return ran.Load() >= int64(jobs) })
		took := time.Since(start)
		for _, stop := range stops {
			stop()
		}
		if ran.Load() != int64(jobs) || b.count(t, "SELECT COUNT(*) FROM it_q_speed") != 0 {
			t.Errorf("%d of %d jobs ran", ran.Load(), jobs)
		}
		t.Logf("in a transaction %v: %.0f jobs/s", once, float64(jobs)/took.Seconds())
	}
}
