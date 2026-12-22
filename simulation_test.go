package dovela

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

type rollbackSim struct{ began, rolled atomic.Int32 }

func (s *rollbackSim) BeginSimulation(ctx context.Context) (context.Context, func() error, error) {
	s.began.Add(1)
	return ctx, func() error { s.rolled.Add(1); return nil }, nil
}

// TestOverlappingRoutesAreAnError: net/http panics on conflicting patterns;
// New reports it instead.
func TestOverlappingRoutesAreAnError(t *testing.T) {
	routes := append(testRoutes(), Route{ID: "items.notify", Method: "GET", Path: "/items/{name}", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { return nil }})
	_, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: routes}, quiet(), withAPIKeys(testKey))
	if err == nil || !strings.Contains(err.Error(), "/items/{name}") {
		t.Fatalf("New with overlapping routes: err = %v", err)
	}
}

// TestSimulationRunsOnlyTheRequestedEndpoint: a simulation authorized for one
// endpoint must never run another route, even if its URL leads there.
func TestSimulationRunsOnlyTheRequestedEndpoint(t *testing.T) {
	var listed atomic.Int32
	routes := testRoutes()
	routes[1].Handle = func(w http.ResponseWriter, r *http.Request) error {
		listed.Add(1)
		_, err := io.WriteString(w, "[]")
		return err
	}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: routes}, quiet(), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.withMiddleware(srv.routes, false)
	begin := (&rollbackSim{}).BeginSimulation

	// The endpoint as authorized, but with a path that reaches items.list.
	forged := &model.Endpoint{ID: "items.get", Method: "GET", Path: "/items", Simulable: true}
	res, err := sim.Run(context.Background(), h, begin, forged, sim.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if listed.Load() != 0 {
		t.Fatal("a simulation of items.get ran items.list")
	}
	if res.Status != http.StatusConflict {
		t.Errorf("status %d, want 409 simulation_mismatch", res.Status)
	}

	// The real endpoint still runs, authentication bypassed as designed.
	get, _ := srv.manifest.Endpoint("items.get")
	ep := *get
	ep.Simulable = true
	res, err = sim.Run(context.Background(), h, begin, &ep, sim.Request{Path: map[string]string{"id": "1"}})
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("simulating items.get: %v %+v", err, res)
	}
}

type failingSim struct{}

func (failingSim) BeginSimulation(context.Context) (context.Context, func() error, error) {
	return nil, nil, errors.New("database down")
}

// TestSeveralSimulators: an application with several databases adds one
// simulator for each; a simulation begins all of them and rolls all back.
func TestSeveralSimulators(t *testing.T) {
	a, b := &rollbackSim{}, &rollbackSim{}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		quiet(), withAPIKeys(testKey), WithSimulator(a), WithSimulator(b), WithSimulator(a))
	if err != nil {
		t.Fatal(err)
	}
	if len(srv.settings.simulators) != 2 {
		t.Fatalf("%d simulators, want 2 (the same one twice counts once)", len(srv.settings.simulators))
	}
	ctx, rollback, err := srv.beginSimulation(context.Background())
	if err != nil || ctx == nil {
		t.Fatal(err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if a.began.Load() != 1 || b.began.Load() != 1 || a.rolled.Load() != 1 || b.rolled.Load() != 1 {
		t.Fatalf("began %d/%d, rolled back %d/%d", a.began.Load(), b.began.Load(), a.rolled.Load(), b.rolled.Load())
	}

	// If one cannot begin, those already begun are rolled back.
	c := &rollbackSim{}
	srv, err = New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		quiet(), withAPIKeys(testKey), WithSimulator(c), WithSimulator(failingSim{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.beginSimulation(context.Background()); err == nil || c.rolled.Load() != 1 {
		t.Fatalf("err %v, rolled back %d", err, c.rolled.Load())
	}
}

func TestSimulating(t *testing.T) {
	if Simulating(context.Background()) || !Simulating(sim.Mark(context.Background())) {
		t.Fatal("Simulating does not follow the simulation mark")
	}
}

// TestNoSimulatorInProduction: a simulator added in code is refused when the
// settings say production, as DOCS_SIMULATION is.
func TestNoSimulatorInProduction(t *testing.T) {
	s := DefaultSettings()
	s.Env = "production"
	opts := append(s.Options(), quiet(), withAPIKeys(testKey), WithSimulator(&rollbackSim{}))
	_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, opts...)
	if err == nil || !strings.Contains(err.Error(), "not allowed in production") {
		t.Fatalf("error %v", err)
	}
	s.Env = "development"
	off := false
	s.Docs.Enabled = &off
	opts = append(s.Options(), quiet(), withAPIKeys(testKey), WithSimulator(&rollbackSim{}))
	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, opts...); err != nil {
		t.Fatal(err)
	}
}
