package trace

import (
	"context"
	"testing"
)

// BenchmarkSpanNoRecorder is what the generated tracing decorators cost on
// every port call of a normal request (no docs run, so nothing is recorded).
func BenchmarkSpanNoRecorder(b *testing.B) {
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		_, s := Start(ctx, LayerOutbound, "Repo.Find")
		s.End(nil)
	}
}

// BenchmarkSpanRecorded is the same call during a simulation or a traced Send.
func BenchmarkSpanRecorded(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		ctx := WithRecorder(context.Background(), NewRecorder())
		_, s := Start(ctx, LayerOutbound, "Repo.Find")
		s.End(nil)
	}
}
