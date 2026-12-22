package trace

import (
	"context"
	"errors"
	"testing"
)

// TestEndTwice: only the first End counts, whatever the order they come in.
func TestEndTwice(t *testing.T) {
	n := 0
	ctx := WithHooks(WithRecorder(context.Background(), NewRecorder()), &Hooks{SpanEnd: func(context.Context, SpanInfo, error) { n++ }})
	var spans []*Span
	for range 4 {
		_, sp := Start(ctx, LayerDomain, "X")
		spans = append(spans, sp)
	}
	for _, i := range []int{1, 1, 3, 0} {
		spans[i].End(nil)
	}
	endOpen(ctx, errors.New("cut"))
	spans[2].End(nil)
	if n != 4 {
		t.Errorf("%d ends, want 4", n)
	}
	for i, s := range FromContext(ctx).Spans() {
		if (s.Error == "cut") != (i == 2) {
			t.Errorf("span %d: %q", i, s.Error)
		}
	}
}

// TestSpansAreACopy: a goroutine that outlives the request may still set
// attributes while the copy is read.
func TestSpansAreACopy(t *testing.T) {
	rec := NewRecorder()
	_, sp := Start(WithRecorder(context.Background(), rec), LayerDomain, "X")
	sp.Set("k", 1)
	got := rec.Spans()
	sp.Set("k", 2)
	if got[0].Attrs["k"] != "1" {
		t.Errorf("the copy changed: %v", got[0].Attrs)
	}
}
