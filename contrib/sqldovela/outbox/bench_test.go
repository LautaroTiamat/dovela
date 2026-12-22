package outbox_test

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
	"github.com/LautaroTiamat/dovela/messaging"
)

// The benchmarks run on SQLite in a file (WAL), the smallest real database:
// they show the cost of the store's statements, not of a network. With
// PostgreSQL or SQL Server each statement adds a round trip.
//
//	go test -run '^$' -bench . -benchmem

func benchStore(b *testing.B) (*sql.DB, *outbox.Store) {
	b.Helper()
	src := sqldovela.Source{Driver: "sqlite", DSN: "file:" + filepath.Join(b.TempDir(), "b.db") + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"}
	db, err := sqldovela.Open(b.Context(), src, sqldovela.Settings{}, slog.New(slog.DiscardHandler))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })
	store, err := outbox.New(db, outbox.SQLite)
	if err != nil {
		b.Fatal(err)
	}
	if err := store.Migrate(b.Context()); err != nil {
		b.Fatal(err)
	}
	return db, store
}

func benchMessage(b *testing.B, i int) messaging.Message {
	m, err := messaging.NewMessage("orders.placed", map[string]any{"order": i, "lines": []string{"a", "b", "c"}})
	if err != nil {
		b.Fatal(err)
	}
	m.Key = fmt.Sprint(i)
	return m
}

// BenchmarkInsertInTx is the floor of BenchmarkPublishInTx: one row of the
// same size in its own transaction, without the outbox.
func BenchmarkInsertInTx(b *testing.B) {
	db, _ := benchStore(b)
	if _, err := db.Exec(`CREATE TABLE rows (id INTEGER PRIMARY KEY AUTOINCREMENT, k TEXT, payload BLOB)`); err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		i++
		m := benchMessage(b, i)
		err := sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
			_, err := sqldovela.Conn(ctx, db).ExecContext(ctx, `INSERT INTO rows (k, payload) VALUES (?, ?)`, m.Key, m.Payload)
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPublishInTx is a use case that writes one message in its own
// transaction: what Outbox.Publish adds to a request.
func BenchmarkPublishInTx(b *testing.B) {
	db, store := benchStore(b)
	out := messaging.NewOutbox(store)
	ctx := context.Background()
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		i++
		err := sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
			return out.Publish(ctx, benchMessage(b, i))
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRelayFlush relays batches of 100 stored messages to a publisher
// that keeps nothing: claim, publish and mark as sent. msgs/s is the
// relay's ceiling with this database.
func BenchmarkRelayFlush(b *testing.B) {
	_, store := benchStore(b)
	relay := messaging.NewRelay(store, discard{}, messaging.RelaySettings{Batch: 100}, messaging.WithRelayLogger(slog.New(slog.DiscardHandler)))
	ctx := context.Background()
	batch := make([]messaging.Message, 100)
	total := 0
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		for i := range batch {
			batch[i] = benchMessage(b, total+i)
		}
		if err := store.Add(ctx, batch...); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		n, err := relay.Flush(ctx)
		if err != nil || n != len(batch) {
			b.Fatalf("flush %d %v", n, err)
		}
		total += n
	}
	b.ReportMetric(float64(total)/b.Elapsed().Seconds(), "msgs/s")
}

// BenchmarkInboxOnce records a new message in the inbox and runs an empty
// operation in the same transaction: what deduplication adds to a delivery.
func BenchmarkInboxOnce(b *testing.B) {
	_, store := benchStore(b)
	ctx := context.Background()
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		i++
		if err := store.Once(ctx, "billing:invoices.create", fmt.Sprint(i), func(context.Context) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
}

type discard struct{}

func (discard) Publish(context.Context, ...messaging.Message) error { return nil }
