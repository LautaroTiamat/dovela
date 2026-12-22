package redisdovela

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// The messages of the go-redis library are logged as structured warnings,
// each kind at most once a minute with the count of those dropped.
func TestLibraryLogger(t *testing.T) {
	var logs bytes.Buffer
	l := newLibraryLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	dial := "redis: connection pool: failed to dial after %d attempts: %v"
	for range 3 {
		l.Printf(context.Background(), dial, 1, "dial tcp: lookup valkey: i/o timeout")
	}
	//lint:ignore SA1012 the library may pass no context
	l.Printf(nil, "redis: other %s", "message")
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines:\n%s", len(lines), logs.String())
	}
	if !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[0], `"message":"connection pool: failed to dial after 1 attempts: dial tcp: lookup valkey: i/o timeout"`) ||
		!strings.Contains(lines[0], `"dropped_since_last":0`) {
		t.Errorf("first line: %s", lines[0])
	}
	now = now.Add(61 * time.Second)
	l.Printf(context.Background(), dial, 1, "x")
	if !strings.Contains(logs.String(), `"dropped_since_last":2`) {
		t.Errorf("after a minute the dropped ones are counted:\n%s", logs.String())
	}
}
