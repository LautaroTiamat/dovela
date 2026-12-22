package trace_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/trace"
)

type spanKey struct{}

// fakeExporter records what the hooks receive, and nests spans through the
// context as a real exporter would.
type fakeExporter struct {
	mu      sync.Mutex
	events  []string
	queries []trace.Query
	ends    []trace.SpanInfo
}

func (f *fakeExporter) log(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, s)
}

func (f *fakeExporter) hooks() *trace.Hooks {
	return &trace.Hooks{
		SpanStart: func(ctx context.Context, s trace.SpanInfo) context.Context {
			parent, _ := ctx.Value(spanKey{}).(string)
			f.log("start " + s.Component + " parent=" + parent)
			return context.WithValue(ctx, spanKey{}, s.Component)
		},
		SpanAttribute: func(ctx context.Context, key string, value any) {
			name, _ := ctx.Value(spanKey{}).(string)
			f.log("attr " + name + " " + key)
		},
		SpanEnd: func(ctx context.Context, s trace.SpanInfo, err error) {
			name, _ := ctx.Value(spanKey{}).(string)
			msg := "end " + name
			if err != nil {
				msg += " err=" + fault.CodeOf(err)
			}
			f.log(msg)
			f.mu.Lock()
			f.ends = append(f.ends, s)
			f.mu.Unlock()
		},
		Query: func(ctx context.Context, q trace.Query) {
			name, _ := ctx.Value(spanKey{}).(string)
			f.log("query " + name)
			f.mu.Lock()
			f.queries = append(f.queries, q)
			f.mu.Unlock()
		},
	}
}

func TestHooks(t *testing.T) {
	f := &fakeExporter{}
	ctx := trace.WithHooks(context.Background(), f.hooks())
	if !trace.Traced(ctx) || trace.FromContext(ctx) != nil {
		t.Fatal("hooks alone: traced, but no recorder")
	}

	ctx1, handler := trace.Start(ctx, trace.LayerInbound, "BookHandler.Get")
	ctx2, svc := trace.Start(ctx1, trace.LayerApplication, "Catalog.Get")
	svc.Set("book", 7)
	trace.RecordQuery(ctx2, trace.Query{
		SQL: "SELECT * FROM books WHERE id = @p1", Args: []any{"secret"}, Rows: 1, Operation: "select",
		Tables: []string{"books"}, System: "sqlserver",
		Columns: []string{"id"}, Values: [][]any{{"secret"}}, MoreRows: true,
	})
	svc.End(fault.NotFound("book_not_found", "No book."))
	handler.End(nil)

	want := []string{
		"start BookHandler.Get parent=",
		"start Catalog.Get parent=BookHandler.Get",
		"attr Catalog.Get book",
		"query Catalog.Get",
		"end Catalog.Get err=book_not_found",
		"end BookHandler.Get",
	}
	if strings.Join(f.events, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(f.events, "\n"), strings.Join(want, "\n"))
	}
	q := f.queries[0]
	if q.Args != nil || q.Columns != nil || q.Values != nil || q.MoreRows {
		t.Errorf("values reached the hooks: %+v", q)
	}
	if q.SQL == "" || q.System != "sqlserver" || q.Operation != "select" || q.Rows != 1 || q.Tables[0] != "books" {
		t.Errorf("query description lost: %+v", q)
	}
	for _, e := range f.ends {
		if e.Start.IsZero() || e.Duration < 0 || e.Layer == "" {
			t.Errorf("span info: %+v", e)
		}
	}
}

func TestHooksAndRecorderTogether(t *testing.T) {
	f := &fakeExporter{}
	rec := trace.NewRecorder()
	// The order of attachment does not matter: each keeps the other.
	ctx := trace.WithRecorder(trace.WithHooks(context.Background(), f.hooks()), rec)
	ctx2 := trace.WithHooks(trace.WithRecorder(context.Background(), rec), f.hooks())
	for _, c := range []context.Context{ctx, ctx2} {
		c1, sp := trace.Start(c, trace.LayerOutbound, "Repo.Save")
		trace.RecordQuery(c1, trace.Query{SQL: "INSERT", Args: []any{1}})
		sp.End(errors.New("boom"))
	}
	if n := len(rec.Spans()); n != 2 {
		t.Errorf("recorder spans: %d", n)
	}
	if qs := rec.Queries(); len(qs) != 2 || len(qs[0].Args) != 1 {
		t.Errorf("the recorder keeps the arguments: %+v", qs)
	}
	if len(f.queries) != 2 || len(f.ends) != 2 {
		t.Errorf("hooks: %d queries, %d ends", len(f.queries), len(f.ends))
	}
}

func TestPartialAndDetachedHooks(t *testing.T) {
	// A hook with no fields set is valid.
	ctx := trace.WithHooks(context.Background(), &trace.Hooks{})
	c, sp := trace.Start(ctx, trace.LayerInbound, "H")
	sp.Set("k", "v")
	trace.RecordQuery(c, trace.Query{SQL: "SELECT 1"})
	sp.End(nil)

	// WithHooks(nil) detaches them.
	off := trace.WithHooks(ctx, nil)
	if trace.Traced(off) {
		t.Error("detached hooks still trace")
	}
	if _, sp := trace.Start(off, trace.LayerInbound, "H"); sp != nil {
		t.Error("a span without recorder or hooks")
	}
}

func TestHooksSeeEndAfterStart(t *testing.T) {
	var start, end time.Time
	h := &trace.Hooks{
		SpanStart: func(ctx context.Context, s trace.SpanInfo) context.Context { start = s.Start; return ctx },
		SpanEnd:   func(_ context.Context, s trace.SpanInfo, _ error) { end = s.Start.Add(s.Duration) },
	}
	_, sp := trace.Start(trace.WithHooks(context.Background(), h), trace.LayerInbound, "H")
	time.Sleep(2 * time.Millisecond)
	sp.End(nil)
	if !end.After(start) {
		t.Errorf("start %v, end %v", start, end)
	}
}
