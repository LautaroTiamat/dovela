package gormdovela_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/trace"
)

// The error of a failed statement reaches the logs, the trace and the hooks
// with the dialect's text, which leaves out the values the server repeats.
func TestErrorTextLeavesOutValues(t *testing.T) {
	const value = "value-of-a-user"
	outage.RegisterText("sqlite", func(err error) string {
		return strings.ReplaceAll(err.Error(), value, "(…)")
	})
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	db, err := gormdovela.Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "e.db")), gormdovela.Settings{}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gormdovela.Close(db) })

	rec := trace.NewRecorder()
	var hooked string
	ctx := trace.WithHooks(trace.WithRecorder(context.Background(), rec), &trace.Hooks{
		Query: func(_ context.Context, q trace.Query) {
			if q.Err != nil {
				hooked = q.Err.Error()
			}
		},
	})
	// SQLite names the missing table in its message.
	err = db.WithContext(ctx).Exec(`SELECT * FROM "` + value + `"`).Error
	if err == nil || !strings.Contains(err.Error(), value) {
		t.Fatalf("the application keeps the original error, got %v", err)
	}

	qs := rec.Queries()
	if len(qs) != 1 || qs[0].Error == "" || strings.Contains(qs[0].Error, value) {
		t.Errorf("trace error = %+v, want it without the value", qs)
	}
	if hooked == "" || strings.Contains(hooked, value) {
		t.Errorf("hook error = %q, want it without the value", hooked)
	}
	found := false
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var entry map[string]any
		if json.Unmarshal(line, &entry) != nil || entry["msg"] != "gormdovela: SQL statement failed" {
			continue
		}
		found = true
		if e, _ := entry["error"].(string); e == "" || strings.Contains(e, value) {
			t.Errorf("logged error = %q, want it without the value", e)
		}
	}
	if !found {
		t.Errorf("the failure was not logged:\n%s", logs.String())
	}
}
