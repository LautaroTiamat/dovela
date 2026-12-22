package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

// A real request (Send) shows its statements without the values they carried
// or returned; a simulation shows them.
func TestSendHidesValues(t *testing.T) {
	t.Parallel()
	ep := &model.Endpoint{ID: "notes.list", Method: http.MethodGet, Path: "/notes", Simulable: true}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trace.RecordQuery(r.Context(), trace.Query{
			SQL:     "SELECT email FROM users WHERE id = ?",
			Args:    []any{7},
			Columns: []string{"email"},
			Values:  [][]any{{"someone@example.com"}},
		})
		w.WriteHeader(http.StatusNoContent)
	})

	sent, err := Trace(context.Background(), handler, ep, Request{}, "192.0.2.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if len(sent.Queries) != 1 || sent.Queries[0].SQL == "" {
		t.Fatalf("the statement must be shown: %+v", sent.Queries)
	}
	if q := sent.Queries[0]; q.Args != nil || q.Result != nil || !sent.ValuesHidden {
		t.Errorf("a sent request must hide values: args %v, result %+v, hidden %v", q.Args, q.Result, sent.ValuesHidden)
	}

	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return nil }, nil
	}
	simulated, err := Run(context.Background(), handler, begin, ep, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if q := simulated.Queries[0]; len(q.Args) != 1 || q.Result == nil || simulated.ValuesHidden {
		t.Errorf("a simulation shows values: args %v, result %+v, hidden %v", q.Args, q.Result, simulated.ValuesHidden)
	}
}

// A rollback that fails is reported: the result is not marked rolled back,
// it carries a warning, and the cause stays on the server.
func TestRollbackFailure(t *testing.T) {
	t.Parallel()
	ep := &model.Endpoint{ID: "notes.list", Method: http.MethodGet, Path: "/notes", Simulable: true}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	cause := errors.New("connection lost")
	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return cause }, nil
	}
	res, err := Run(context.Background(), handler, begin, ep, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.RolledBack || !errors.Is(res.RollbackError, cause) || !slices.Contains(res.Warnings, WarnRollbackFailed) {
		t.Errorf("rolled back %v, error %v, warnings %v", res.RolledBack, res.RollbackError, res.Warnings)
	}
}

// dbError stands for a database driver's error, which repeats the value
// that broke a constraint.
type dbError struct{ msg string }

func (e *dbError) Error() string { return e.msg }

// A real request (Send) shows the errors of its spans and statements by kind
// and type, never their text, which may repeat real values; a simulation
// shows them in full.
func TestSendHidesErrorText(t *testing.T) {
	t.Parallel()
	const secret = "alice@example.com"
	dup := &dbError{msg: `duplicate key value violates unique constraint "users_email_key": Key (email)=(` + secret + `) already exists`}
	ep := &model.Endpoint{ID: "users.create", Method: http.MethodPost, Path: "/users", Simulable: true}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, outer := trace.Start(r.Context(), trace.LayerInbound, "Users.Create")
		ctx, inner := trace.Start(ctx, trace.LayerOutbound, "UserRepo.Insert")
		trace.RecordQuery(ctx, trace.Query{SQL: "INSERT INTO users (email) VALUES (?)", Args: []any{secret}, Err: dup})
		inner.End(fmt.Errorf("insert user: %w", dup))
		outer.End(fault.Conflict("email_taken", "The e-mail is taken.").WithDetail(secret).Wrap(dup))
		w.WriteHeader(http.StatusConflict)
	})

	sent, err := Trace(context.Background(), handler, ep, Request{}, "192.0.2.1:0")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sent)
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "duplicate key") {
		t.Fatalf("a sent request's trace shows the error text: %s", raw)
	}
	if len(sent.Spans) != 2 || sent.Spans[0].Error != "conflict: email_taken" || sent.Spans[0].ErrorCode != "email_taken" ||
		sent.Spans[1].Error != "error (*sim.dbError)" || sent.Queries[0].Error != "error (*sim.dbError)" {
		t.Errorf("spans %+v, queries %+v", sent.Spans, sent.Queries)
	}

	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return nil }, nil
	}
	simulated, err := Run(context.Background(), handler, begin, ep, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(simulated.Spans[1].Error, secret) || !strings.Contains(simulated.Queries[0].Error, secret) {
		t.Errorf("a simulation shows the full errors: %+v %+v", simulated.Spans, simulated.Queries)
	}
}
