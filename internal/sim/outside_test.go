package sim

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// A simulation of an endpoint that reaches database code outside the unit of
// work says so in its result. A real request (Trace) rolls nothing back, so
// it carries no such warning, and neither does the simulation of an endpoint
// without those places.
func TestOutsideUnitOfWorkWarning(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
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
