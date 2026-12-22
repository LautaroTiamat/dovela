package trace_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/trace"
)

func TestNoRecorderIsANoOp(t *testing.T) {
	ctx, span := trace.Start(context.Background(), trace.LayerInbound, "H.M")
	if span != nil || ctx != context.Background() {
		t.Error("a span was opened without a recorder")
	}
	span.Set("k", "v") // a nil span must not panic
	span.End(errors.New("x"))
	trace.RecordQuery(ctx, trace.Query{SQL: "SELECT 1"})
}

func TestNesting(t *testing.T) {
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	ctx1, outer := trace.Start(ctx, trace.LayerInbound, "Handler.Get")
	ctx2, inner := trace.Start(ctx1, trace.LayerOutbound, "Repo.Find")
	trace.RecordQuery(ctx2, trace.Query{SQL: "SELECT * FROM items WHERE id = ?", Args: []any{7}, Rows: 1, Operation: "select", Tables: []string{"items"}})
	inner.Set("impl", "store.Repo")
	errNF := fault.NotFound("item_not_found", "Missing.")
	inner.End(fmt.Errorf("find: %w", errNF))
	outer.End(nil)

	spans := rec.Spans()
	if len(spans) != 2 {
		t.Fatalf("spans = %d", len(spans))
	}
	if spans[0].Parent != 0 || spans[1].Parent != spans[0].ID {
		t.Errorf("parents = %d, %d", spans[0].Parent, spans[1].Parent)
	}
	if spans[1].ErrorCode != "item_not_found" {
		t.Errorf("the code of a wrapped fault error was lost: %q", spans[1].ErrorCode)
	}
	if spans[1].Attrs["impl"] != "store.Repo" || spans[0].Error != "" {
		t.Errorf("attrs/error: %+v", spans)
	}
	q := rec.Queries()
	if len(q) != 1 || q[0].Span != spans[1].ID || q[0].Args[0] != "7" {
		t.Errorf("queries = %+v", q)
	}
}

// Placeholder values read like result cells: what a pointer holds, NULL for
// nil, times in RFC 3339.
func TestQueryArgs(t *testing.T) {
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	sku, none := "MOU-001", (*string)(nil)
	at := time.Date(2026, 12, 17, 10, 0, 0, 123e6, time.UTC)
	trace.RecordQuery(ctx, trace.Query{SQL: "INSERT", Args: []any{&sku, none, nil, at, int64(-1), sql.NullString{String: "x", Valid: true}, sql.NullInt64{}}})
	got := rec.Queries()[0].Args
	want := []string{"MOU-001", "NULL", "NULL", "2026-12-17T10:00:00.123Z", "-1", "x", "NULL"}
	if !slices.Equal(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestTruncation(t *testing.T) {
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	_, s := trace.Start(ctx, trace.LayerDomain, "x")
	s.Set("long", strings.Repeat("é", 1000))
	s.End(nil)
	v := rec.Spans()[0].Attrs["long"]
	if len(v) > 600 || !utf8.ValidString(v) || !strings.HasSuffix(v, "…") {
		t.Errorf("truncated value has %d bytes, valid UTF-8 %v", len(v), utf8.ValidString(v))
	}
	for i := 0; i < 2100; i++ {
		trace.Start(ctx, trace.LayerDomain, "y")
	}
	if !rec.Truncated() || len(rec.Spans()) != 2000 {
		t.Errorf("span limit: %d spans, truncated %v", len(rec.Spans()), rec.Truncated())
	}
}

func TestConcurrentUse(t *testing.T) {
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, s := trace.Start(ctx, trace.LayerOutbound, "Repo.Find")
			trace.RecordQuery(c, trace.Query{SQL: "SELECT 1"})
			s.Set("i", 1)
			s.End(nil)
		}()
	}
	wg.Wait()
	if len(rec.Spans()) != 50 || len(rec.Queries()) != 50 {
		t.Errorf("spans %d queries %d", len(rec.Spans()), len(rec.Queries()))
	}
}

// TestRedactErrors: a recorder that redacts errors keeps their kind and
// code, or their type, never their text; one that does not keeps the text.
func TestRedactErrors(t *testing.T) {
	const value = "4111-1111-1111-1111"
	plain := errors.New("card " + value + " declined")
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"fault", fault.Unprocessable("card_declined", "Declined.").WithDetail(value), "unprocessable: card_declined"},
		{"wrapped fault", fmt.Errorf("charge: %w", fault.Unavailable("gateway_down", "Down.").Wrap(plain)), "unavailable: gateway_down"},
		{"plain", plain, "error (*errors.errorString)"},
		{"wrapped plain", fmt.Errorf("charge %s: %w", value, plain), "error (*errors.errorString)"},
	} {
		rec := trace.NewRecorder()
		rec.RedactErrors()
		ctx := trace.WithRecorder(context.Background(), rec)
		_, sp := trace.Start(ctx, trace.LayerOutbound, "Gateway.Charge")
		trace.RecordQuery(ctx, trace.Query{SQL: "SELECT 1", Err: c.err})
		sp.End(c.err)
		if got := rec.Spans()[0].Error; got != c.want || strings.Contains(got, value) {
			t.Errorf("%s: span error %q, want %q", c.name, got, c.want)
		}
		if got := rec.Queries()[0].Error; got != c.want {
			t.Errorf("%s: query error %q, want %q", c.name, got, c.want)
		}
	}
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	_, sp := trace.Start(ctx, trace.LayerOutbound, "Gateway.Charge")
	sp.End(plain)
	if got := rec.Spans()[0].Error; got != plain.Error() {
		t.Errorf("without redaction: %q", got)
	}
}
