package sim

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

// A simulation of an endpoint that reaches database code outside the unit of
// work says so in its result, when the request reached the handler. A real
// request (Trace) rolls nothing back, so it carries no such warning, and
// neither does the simulation of an endpoint without those places, or a
// request that was refused before the handler.
func TestOutsideUnitOfWorkWarning(t *testing.T) {
	// h does what generated code does: it opens the span of the inbound
	// layer and calls the handler.
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, span := trace.Start(r.Context(), trace.LayerInbound, "NoteHandler.Sync")
		span.End(nil)
		w.WriteHeader(http.StatusNoContent)
	})
	// refused answers as generated code does for an input that does not
	// validate: the handler is never called, so no span is opened.
	refused := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadRequest) })
	// failed is a handler that panics after it started.
	failed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trace.Start(r.Context(), trace.LayerInbound, "NoteHandler.Sync")
		w.WriteHeader(http.StatusInternalServerError)
	})
	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return nil }, nil
	}
	marked := &model.Endpoint{ID: "notes.sync", Method: "POST", Path: "/sync", Simulable: true,
		SimulationWarnings: []string{"internal/app/service.go:20 Sync (DOV501)"}}
	plain := &model.Endpoint{ID: "notes.get", Method: "GET", Path: "/notes", Simulable: true}

	res, err := Run(context.Background(), h, begin, marked, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(res.Warnings); n == 0 || res.Warnings[n-1] != WarnOutsideUnitOfWork {
		t.Errorf("simulation of an endpoint with places outside the unit of work: warnings = %q, want %q last", res.Warnings, WarnOutsideUnitOfWork)
	}
	if n := 0; true {
		for _, w := range res.Warnings {
			if w == WarnOutsideUnitOfWork {
				n++
			}
		}
		if n != 1 {
			t.Errorf("the warning is there %d times, want once: %q", n, res.Warnings)
		}
	}

	if !strings.HasSuffix(WarnOutsideUnitOfWork, " If that code ran, what it wrote was not rolled back.") {
		t.Errorf("the warning must not say that the code ran: %q", WarnOutsideUnitOfWork)
	}

	res, err = Run(context.Background(), refused, begin, marked, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != http.StatusBadRequest || slices.Contains(res.Warnings, WarnOutsideUnitOfWork) {
		t.Errorf("a request refused before the handler: status %d, warnings %q, want no warning about code that never ran", res.Status, res.Warnings)
	}

	// A handler that started and never closed its span did run.
	res, err = Run(context.Background(), failed, begin, marked, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.Warnings, WarnOutsideUnitOfWork) {
		t.Errorf("a handler that failed after it started: warnings %q, want %q", res.Warnings, WarnOutsideUnitOfWork)
	}

	res, err = Trace(context.Background(), h, marked, Request{}, "192.0.2.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(res.Warnings, WarnOutsideUnitOfWork) {
		t.Errorf("a real request carries the warning of a simulation: %q", res.Warnings)
	}

	res, err = Run(context.Background(), h, begin, plain, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(res.Warnings, WarnOutsideUnitOfWork) {
		t.Errorf("an endpoint without such places carries the warning: %q", res.Warnings)
	}

	// The entries of the manifest never reach the result: the result names
	// no file of the application.
	if _, err := Run(context.Background(), h, nil, marked, Request{}); err != ErrNotSimulable {
		t.Errorf("Run without a unit of work: %v, want ErrNotSimulable", err)
	}
}
