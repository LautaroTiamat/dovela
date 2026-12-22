package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
	"github.com/LautaroTiamat/dovela/messaging"
)

// pub records what the relay publishes.
type pub struct {
	mu   sync.Mutex
	msgs []messaging.Message
}

func (p *pub) Publish(_ context.Context, msgs ...messaging.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.msgs = append(p.msgs, msgs...)
	return nil
}

func count(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// suite checks a store on db. create is the statement that creates the
// table "notes" (id, body) the inbox tests write to, in the dialect.
func suite(t *testing.T, db *sql.DB, d outbox.Dialect, insertNote string) {
	ctx := t.Context()
	store, err := outbox.New(db, d, outbox.WithTables("it_outbox", "it_inbox"))
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"it_outbox", "it_inbox"} {
		_, _ = db.Exec("DROP TABLE " + table)
	}
	t.Cleanup(func() {
		for _, table := range []string{"it_outbox", "it_inbox"} {
			_, _ = db.Exec("DROP TABLE " + table)
		}
	})
	for range 2 { // idempotent
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if s := store.Schema(); !strings.Contains(s, "it_outbox") || !strings.Contains(s, "it_inbox") {
		t.Fatalf("schema: %s", s)
	}
	events := messaging.NewOutbox(store)

	// Messages belong to the unit of work.
	rollback := errors.New("rollback")
	err = sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if err := events.Publish(ctx, messaging.Message{Topic: "lost"}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) || count(t, db, "SELECT COUNT(*) FROM it_outbox") != 0 {
		t.Fatalf("rolled back message stored: %v", err)
	}
	created := time.UnixMilli(time.Now().UnixMilli()).UTC()
	err = sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
		return events.Publish(ctx,
			messaging.Message{Topic: "a", Key: "k1", Payload: []byte(`{"n":1}`), Headers: map[string]string{"X-Request-Id": "r1"}, Time: created},
			messaging.Message{Topic: "b"},
			messaging.Message{Topic: "c", Payload: []byte{0, 1, 2, 255}},
		)
	})
	if err != nil || count(t, db, "SELECT COUNT(*) FROM it_outbox") != 3 {
		t.Fatalf("add: %v", err)
	}
	if err := store.Add(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", strings.Repeat("a", 101)} {
		if err := store.Add(ctx, messaging.Message{ID: id, Topic: "t"}); err == nil {
			t.Fatalf("message ID of %d bytes accepted", len(id))
		}
	}

	// Claims: oldest first, never twice while leased.
	first, err := store.Claim(ctx, "owner-1", 2, time.Minute)
	if err != nil || len(first) != 2 {
		t.Fatalf("claim: %v %v", first, err)
	}
	a := first[0]
	if a.Topic != "a" || a.Key != "k1" || string(a.Payload) != `{"n":1}` || a.Headers["X-Request-Id"] != "r1" || !a.Time.Equal(created) || a.Attempts != 1 || first[1].Topic != "b" || first[1].Headers != nil {
		t.Fatalf("claimed %+v", first)
	}
	second, err := store.Claim(ctx, "owner-2", 10, time.Minute)
	if err != nil || len(second) != 1 || second[0].Topic != "c" || string(second[0].Payload) != "\x00\x01\x02\xff" {
		t.Fatalf("second claim: %+v %v", second, err)
	}
	if none, err := store.Claim(ctx, "owner-3", 10, time.Minute); err != nil || len(none) != 0 {
		t.Fatalf("third claim: %v %v", none, err)
	}

	// Only the owner settles its messages.
	if err := store.Sent(ctx, "owner-2", []string{a.ID}); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "SELECT COUNT(*) FROM it_outbox WHERE sent_ms IS NOT NULL") != 0 {
		t.Fatal("a message was settled by another owner")
	}
	if err := store.Sent(ctx, "owner-1", []string{a.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.Sent(ctx, "owner-1", nil); err != nil {
		t.Fatal(err)
	}
	if err := store.Retry(ctx, "owner-1", first[1].ID, time.Now().Add(time.Hour), strings.Repeat("ñ😀", 300)); err != nil {
		t.Fatal(err)
	}
	if err := store.Retry(ctx, "owner-2", second[0].ID, time.Now().Add(-time.Second), "broker down"); err != nil {
		t.Fatal(err)
	}
	// b waits an hour; c is due again, with a second attempt.
	again, err := store.Claim(ctx, "owner-4", 10, time.Millisecond)
	if err != nil || len(again) != 1 || again[0].Topic != "c" || again[0].Attempts != 2 {
		t.Fatalf("after retry: %+v %v", again, err)
	}
	var lastError string
	if err := db.QueryRow("SELECT last_error FROM it_outbox WHERE topic = 'b'").Scan(&lastError); err != nil || len([]rune(lastError)) != 500 {
		t.Fatalf("last error: %d %v", len([]rune(lastError)), err)
	}
	// An expired lease lets another relay take the message.
	time.Sleep(20 * time.Millisecond)
	taken, err := store.Claim(ctx, "owner-5", 10, time.Minute)
	if err != nil || len(taken) != 1 || taken[0].ID != again[0].ID || taken[0].Attempts != 3 {
		t.Fatalf("expired lease: %+v %v", taken, err)
	}
	if err := store.Sent(ctx, "owner-4", []string{taken[0].ID}); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "SELECT COUNT(*) FROM it_outbox WHERE sent_ms IS NOT NULL") != 1 {
		t.Fatal("the former owner settled a message it lost")
	}

	// The relay takes the due messages to the broker.
	if err := store.Retry(ctx, "owner-5", taken[0].ID, time.Now().Add(-time.Second), "x"); err != nil {
		t.Fatal(err)
	}
	broker := &pub{}
	relay := messaging.NewRelay(store, broker, messaging.RelaySettings{Retention: time.Hour})
	if n, err := relay.Flush(ctx); n != 1 || err != nil || len(broker.msgs) != 1 || broker.msgs[0].Topic != "c" {
		t.Fatalf("relay: %d %v %v", n, err, broker.msgs)
	}
	if n, err := store.Purge(ctx, time.Now().Add(time.Second)); n != 2 || err != nil {
		t.Fatalf("purge: %d %v", n, err)
	}

	// Concurrent relays never claim a message twice.
	for i := range 40 {
		if err := events.Publish(ctx, messaging.Message{Topic: "load", Key: string(rune('a' + i%26))}); err != nil {
			t.Fatal(err)
		}
	}
	var (
		mu      sync.Mutex
		claimed []string
		wg      sync.WaitGroup
	)
	for w := range 4 {
		wg.Go(func() {
			for {
				batch, err := store.Claim(ctx, messaging.NewID(), 3, time.Minute)
				if err != nil {
					if d == outbox.SQLite || d == outbox.MySQL {
						continue // busy database or deadlock: try again
					}
					t.Errorf("worker %d: %v", w, err)
					return
				}
				if len(batch) == 0 {
					return
				}
				mu.Lock()
				for _, p := range batch {
					claimed = append(claimed, p.ID)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(claimed)
	if len(claimed) != 40 || len(slices.Compact(claimed)) != 40 {
		t.Fatalf("claimed %d messages, %d distinct", len(claimed), len(slices.Compact(slices.Clone(claimed))))
	}

	failSuite(t, store, events)

	// The inbox runs a message once, in the transaction of the operation.
	var runs atomic.Int32
	write := func(body string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			runs.Add(1)
			_, err := sqldovela.Conn(ctx, db).ExecContext(ctx, insertNote, body)
			if body == "fail" {
				return errors.New("operation failed")
			}
			return err
		}
	}
	if err := store.Once(ctx, "billing:invoices.create", "m1", write("one")); err != nil {
		t.Fatal(err)
	}
	if err := store.Once(ctx, "billing:invoices.create", "m1", write("one again")); err != nil {
		t.Fatal(err)
	}
	if err := store.Once(ctx, "other", "m1", write("other consumer")); err != nil {
		t.Fatal(err)
	}
	if err := store.Once(ctx, "billing:invoices.create", "m2", write("fail")); err == nil {
		t.Fatal("failure hidden")
	}
	if runs.Load() != 3 || count(t, db, "SELECT COUNT(*) FROM notes") != 2 || count(t, db, "SELECT COUNT(*) FROM it_inbox") != 2 {
		t.Fatalf("runs %d", runs.Load())
	}
	// A failed message runs again.
	if err := store.Once(ctx, "billing:invoices.create", "m2", write("two")); err != nil || runs.Load() != 4 {
		t.Fatalf("retry: %v", err)
	}
	// Concurrent deliveries of one message run it once.
	runs.Store(0)
	var cw sync.WaitGroup
	for range 4 {
		cw.Go(func() {
			for {
				err := store.Once(ctx, "billing:invoices.create", "m3", write("concurrent"))
				if err != nil && d == outbox.SQLite {
					continue // busy database: the broker would deliver again
				}
				if err != nil {
					t.Error(err)
				}
				return
			}
		})
	}
	cw.Wait()
	if n := count(t, db, "SELECT COUNT(*) FROM notes WHERE body = 'concurrent'"); n != 1 {
		t.Fatalf("concurrent deliveries ran %d times", n)
	}
	// IDs longer than the column, from other producers, are hashed: still
	// one run each.
	runs.Store(0)
	long := strings.Repeat("x", 150)
	for _, id := range []string{long, long, long[:149] + "y"} {
		if err := store.Once(ctx, "billing:invoices.create", id, write("long")); err != nil {
			t.Fatal(err)
		}
	}
	if runs.Load() != 2 {
		t.Fatalf("long IDs ran %d times, want 2", runs.Load())
	}
	// IDs and consumers outside ASCII stay apart (SQL Server's VARCHAR
	// turned both IDs into ??-1).
	runs.Store(0)
	for _, id := range []string{"東京-1", "京東-1", "東京-1"} {
		if err := store.Once(ctx, "facturación", id, write("unicode")); err != nil {
			t.Fatal(err)
		}
	}
	if runs.Load() != 2 {
		t.Fatalf("IDs outside ASCII ran %d times, want 2", runs.Load())
	}
	// Purge forgets old inbox records.
	if _, err := store.Purge(ctx, time.Now().Add(time.Second)); err != nil || count(t, db, "SELECT COUNT(*) FROM it_inbox") != 0 {
		t.Fatalf("purge inbox: %v", err)
	}

	if n, err := store.PurgeInbox(ctx, time.Now().Add(time.Second)); n != 0 || err != nil {
		t.Fatalf("purge inbox: %d %v", n, err)
	}
	if up := store.Upgrade(outbox.SchemaVersion); up != "" {
		t.Fatalf("upgrade of current tables: %q", up)
	}

	signedSuite(t, db, d)
	robustSuite(t, db, d)
	loadSuite(t, db, d, insertNote)
}

// refusing publishes every message but those of topic "poison", which it
// refuses permanently.
type refusing struct{ pub }

func (r *refusing) Publish(ctx context.Context, msgs ...messaging.Message) error {
	failed := map[int]error{}
	for i, m := range msgs {
		if m.Topic == "poison" {
			failed[i] = messaging.Permanent(errors.New("too big"))
		} else if err := r.pub.Publish(ctx, m); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return &messaging.PublishError{Failed: failed}
	}
	return nil
}

// failSuite checks the messages set aside and the backlog.
func failSuite(t *testing.T, store *outbox.Store, events *messaging.Outbox) {
	t.Helper()
	ctx := t.Context()
	before, err := store.Backlog(ctx)
	if err != nil || before.Pending == 0 || before.Oldest.IsZero() || before.Failed != 0 {
		t.Fatalf("backlog: %+v %v", before, err)
	}
	if err := events.Publish(ctx, messaging.Message{Topic: "poison"}); err != nil {
		t.Fatal(err)
	}
	relay := messaging.NewRelay(store, &refusing{}, messaging.RelaySettings{})
	if n, err := relay.Flush(ctx); n != 1 || err == nil {
		t.Fatalf("flush: %d %v", n, err)
	}
	failed, err := store.Failed(ctx, 0)
	if err != nil || len(failed) != 1 || failed[0].Topic != "poison" || failed[0].Error != "too big" || failed[0].Attempts != 1 || failed[0].FailedAt.IsZero() || failed[0].Created.IsZero() {
		t.Fatalf("failed: %+v %v", failed, err)
	}
	after, err := store.Backlog(ctx)
	if err != nil || after.Pending != before.Pending || after.Failed != 1 || !after.Oldest.Equal(before.Oldest) {
		t.Fatalf("backlog after: %+v %+v %v", before, after, err)
	}
	if n, err := relay.Flush(ctx); n != 0 || err != nil {
		t.Fatalf("a message set aside was claimed: %d %v", n, err)
	}
	if n, err := store.RetryFailed(ctx, failed[0].ID, "unknown"); n != 1 || err != nil {
		t.Fatalf("retry failed: %d %v", n, err)
	}
	if n, err := store.RetryFailed(ctx); n != 0 || err != nil {
		t.Fatalf("retry nothing: %d %v", n, err)
	}
	broker := &pub{}
	if n, err := messaging.NewRelay(store, broker, messaging.RelaySettings{}).Flush(ctx); n != 1 || err != nil || broker.msgs[0].Topic != "poison" {
		t.Fatalf("sent again: %d %v", n, err)
	}
	if b, err := store.Backlog(ctx); err != nil || b.Failed != 0 || b.Pending != before.Pending {
		t.Fatalf("backlog at the end: %+v %v", b, err)
	}
}

// loadSuite checks that deliveries of different messages do not fail or wait
// for each other, that an open transaction that published does not hold back
// the relay, and that a purge of many rows deletes exactly the old ones.
func loadSuite(t *testing.T, db *sql.DB, d outbox.Dialect, insertNote string) {
	t.Helper()
	ctx := t.Context()
	store, err := outbox.New(db, d, outbox.WithTables("it_load", "it_load_in"))
	if err != nil {
		t.Fatal(err)
	}
	drop := func() {
		for _, table := range []string{"it_load", "it_load_in"} {
			_, _ = db.Exec("DROP TABLE " + table)
		}
	}
	drop()
	t.Cleanup(drop)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	events := messaging.NewOutbox(store)

	if d != outbox.SQLite { // one writer at a time
		var wg sync.WaitGroup
		for w := range 8 {
			wg.Go(func() {
				for i := range 25 {
					if err := store.Once(ctx, "load", fmt.Sprintf("%d-%d", i, w), func(ctx context.Context) error {
						_, err := sqldovela.Conn(ctx, db).ExecContext(ctx, insertNote, "load")
						return err
					}); err != nil {
						t.Errorf("delivery %d-%d: %v", i, w, err)
					}
				}
			})
		}
		wg.Wait()
		// Two deliveries in progress at once: neither waits for the other.
		short, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := store.Once(short, "load", "p1", func(context.Context) error {
			return store.Once(short, "load", "p2", func(context.Context) error { return nil })
		}); err != nil {
			t.Errorf("a delivery waited for another message: %v", err)
		}

		// Published by a transaction still open: the relay takes the others.
		if err := events.Publish(ctx, messaging.Message{Topic: "ready"}); err != nil {
			t.Fatal(err)
		}
		if err := sqldovela.WithinTx(short, db, func(tx context.Context) error {
			if err := events.Publish(tx, messaging.Message{Topic: "open"}); err != nil {
				return err
			}
			got, err := store.Claim(short, "o", 10, time.Minute) // outside tx
			if err != nil || len(got) != 1 || got[0].Topic != "ready" {
				t.Errorf("claim with a transaction open: %+v %v", got, err)
			}
			return errors.New("rollback")
		}); err == nil || short.Err() != nil {
			t.Errorf("the claim waited: %v", err)
		}
	}

	const rows = 2300
	msgs := make([]messaging.Message, rows)
	for i := range msgs {
		msgs[i] = messaging.Message{Topic: "old"}
	}
	if err := events.Publish(ctx, msgs...); err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{
		"DELETE FROM it_load_in",
		"UPDATE it_load SET sent_ms = 1000",
		// Two consumers, so that the batches of the purge cross from one to the other.
		"INSERT INTO it_load_in (consumer, id, processed_ms) SELECT CASE WHEN seq % 3 = 0 THEN 'a' ELSE 'b' END, id, CASE WHEN seq % 10 = 0 THEN 9000 ELSE 1000 END FROM it_load WHERE topic = 'old'",
	} {
		if _, err := db.Exec(st); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
	}
	if err := events.Publish(ctx, messaging.Message{Topic: "kept"}); err != nil {
		t.Fatal(err)
	}
	recent := count(t, db, "SELECT COUNT(*) FROM it_load_in WHERE processed_ms = 9000")
	if n, err := store.PurgeInbox(ctx, time.UnixMilli(5000)); err != nil || n != int64(rows-recent) || recent == 0 {
		t.Errorf("purge inbox: %d of %d, %v", n, rows-recent, err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM it_load_in"); n != recent {
		t.Errorf("%d records left, want the %d recent ones", n, recent)
	}
	sent := count(t, db, "SELECT COUNT(*) FROM it_load WHERE sent_ms IS NOT NULL")
	if n, err := store.Purge(ctx, time.UnixMilli(5000)); err != nil || n != int64(sent) || n < rows {
		t.Errorf("purge: %d of %d, %v", n, sent, err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM it_load"); n != 1 {
		t.Errorf("%d messages left, want the one not sent", n)
	}
}

// robustSuite checks that one bad row does not hold back the others, that a
// Publish of any size is stored whole, and that a time ahead of the clock
// does not delay a message.
func robustSuite(t *testing.T, db *sql.DB, d outbox.Dialect) {
	t.Helper()
	ctx := t.Context()
	var logs strings.Builder
	store, err := outbox.New(db, d, outbox.WithTables("it_rob", "it_rob_in"), outbox.WithLogger(nil), outbox.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	drop := func() {
		for _, table := range []string{"it_rob", "it_rob_in"} {
			_, _ = db.Exec("DROP TABLE " + table)
		}
	}
	drop()
	t.Cleanup(drop)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	events := messaging.NewOutbox(store)

	if err := events.Publish(ctx, messaging.Message{ID: "bad", Topic: "t"}, messaging.Message{ID: "good", Topic: "t"}, messaging.Message{ID: "ahead", Topic: "t", Time: time.Now().Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE it_rob SET headers = '{"a":' WHERE id = 'bad'`); err != nil {
		t.Fatal(err)
	}
	broker := &pub{}
	if n, err := messaging.NewRelay(store, broker, messaging.RelaySettings{}).Flush(ctx); n != 2 || err != nil || len(broker.msgs) != 2 || broker.msgs[0].ID != "good" || broker.msgs[1].ID != "ahead" {
		t.Fatalf("with an unreadable row: %d %v %+v", n, err, broker.msgs)
	}
	if failed, err := store.Failed(ctx, 10); err != nil || len(failed) != 1 || failed[0].ID != "bad" || !strings.Contains(failed[0].Error, "invalid headers") {
		t.Fatalf("set aside: %+v %v", failed, err)
	}
	if !strings.Contains(logs.String(), "message_id=bad") {
		t.Errorf("not logged: %s", logs.String())
	}

	many := make([]messaging.Message, 4001)
	for i := range many {
		many[i] = messaging.Message{ID: fmt.Sprint("m", i), Topic: "t"}
	}
	if err := events.Publish(ctx, many...); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM it_rob WHERE sent_ms IS NULL AND failed_ms IS NULL"); n != len(many) {
		t.Fatalf("stored %d of %d", n, len(many))
	}
	// All or none: the last one repeats an ID.
	for i := range many {
		many[i].ID = fmt.Sprint("n", i)
	}
	many[len(many)-1].ID = "m0"
	if err := events.Publish(ctx, many...); err == nil {
		t.Fatal("repeated ID stored")
	}
	if n := count(t, db, "SELECT COUNT(*) FROM it_rob WHERE id LIKE 'n%'"); n != 0 {
		t.Fatalf("%d messages of a failed Publish", n)
	}
}
