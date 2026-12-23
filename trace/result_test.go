package trace

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRecordQueryResult(t *testing.T) {
	rec := NewRecorder()
	ctx := WithRecorder(context.Background(), rec)
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var nilPtr *int
	RecordQuery(ctx, Query{
		SQL:     "SELECT * FROM users",
		Columns: []string{"id", "api_token", "created", "blob", "missing", "nil"},
		Values: [][]any{
			{int64(1), "abc", when, []byte{0xff, 0x00}, nil, nilPtr},
			{2}, // short rows leave NULL cells
		},
		MoreRows: true,
	})
	r := rec.Queries()[0].Result
	if r == nil || len(r.Rows) != 2 || !r.Truncated {
		t.Fatalf("result = %+v", r)
	}
	got := []string{*r.Rows[0][0], *r.Rows[0][1], *r.Rows[0][2], *r.Rows[0][3]}
	want := []string{"1", Redacted, "2026-01-02T03:04:05Z", "0xff00"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("cell %d = %q, want %q", i, got[i], want[i])
		}
	}
	if r.Rows[0][4] != nil || r.Rows[0][5] != nil || r.Rows[1][1] != nil {
		t.Error("NULL cells must be nil")
	}
	// No columns, no result; a budget keeps the recorder bounded.
	RecordQuery(ctx, Query{SQL: "UPDATE x"})
	if rec.Queries()[1].Result != nil {
		t.Error("a statement without columns recorded a result")
	}
	many := make([][]any, maxResultRows+100)
	for i := range many {
		many[i] = []any{i}
	}
	for range maxResultCells/maxResultRows + 1 {
		RecordQuery(ctx, Query{SQL: "SELECT", Columns: []string{"n"}, Values: many})
	}
	if rec.cells > maxResultCells || rec.bytes > maxResultBytes {
		t.Errorf("cells %d, bytes %d: over budget", rec.cells, rec.bytes)
	}
	if last := rec.Queries()[len(rec.Queries())-1].Result; last != nil {
		t.Errorf("result recorded past the budget: %d rows", len(last.Rows))
	}
}

func TestSensitiveColumns(t *testing.T) {
	for _, c := range []string{"password", "PasswordHash", "client_secret", "refresh-token", "APIKey", "salt", "session_id", "SessionCookie", "set-cookie"} {
		if !sensitive(c) {
			t.Errorf("%q should be redacted", c)
		}
	}
	for _, c := range []string{"id", "email", "name", "price", "stock"} {
		if sensitive(c) {
			t.Errorf("%q should be shown", c)
		}
	}
}

func TestResultByteBudget(t *testing.T) {
	rec := NewRecorder()
	ctx := WithRecorder(context.Background(), rec)
	big := make([][]any, maxResultRows)
	for i := range big {
		big[i] = []any{strings.Repeat("x", maxValue)}
	}
	for range 20 { // 20 × 500 × 512 B is more than the budget
		RecordQuery(ctx, Query{SQL: "SELECT", Columns: []string{"blob"}, Values: big})
	}
	if rec.bytes > maxResultBytes {
		t.Fatalf("bytes %d over budget %d", rec.bytes, maxResultBytes)
	}
	qs := rec.Queries()
	if r := qs[0].Result; r == nil || len(r.Rows) != maxResultRows || r.Truncated {
		t.Errorf("first result should be whole")
	}
	if r := qs[len(qs)-1].Result; r != nil {
		t.Errorf("result recorded past the byte budget: %d rows", len(r.Rows))
	}
}
