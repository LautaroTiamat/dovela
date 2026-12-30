package dovela

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/resil"
	"github.com/LautaroTiamat/dovela/rt"
)

func TestParseBreakerPorts(t *testing.T) {
	base := breakerConfig{FailureRatio: 0.5, MinCalls: 20, Window: 10 * time.Second, OpenFor: 15 * time.Second, HalfOpenCalls: 3}
	off := base
	off.Disabled = true
	def := base.port()
	with := func(f func(*resil.PortConfig)) resil.PortConfig { c := def; f(&c); return c }
	for value, want := range map[string]map[string]resil.PortConfig{
		"":    {},
		"   ": {},
		"Payments failure_ratio=0.3 open_for=10s, Mailer enabled=false": {
			"Payments": with(func(c *resil.PortConfig) { c.FailureRatio, c.OpenFor = 0.3, 10*time.Second }),
			"Mailer":   with(func(c *resil.PortConfig) { c.Disabled = true }),
		},
		"  A   min_calls=2\twindow=1m   half_open_calls=1  ,B enabled=true": {
			"A": with(func(c *resil.PortConfig) { c.MinCalls, c.Window, c.HalfOpenCalls = 2, time.Minute, 1 }),
			"B": def,
		},
		"A failure_ratio=1,B failure_ratio=0.01": {
			"A": with(func(c *resil.PortConfig) { c.FailureRatio = 1 }),
			"B": with(func(c *resil.PortConfig) { c.FailureRatio = 0.01 }),
		},
	} {
		ports, problems := parseBreakerPorts(value)
		got := ports.configs(base)
		if len(problems) > 0 || len(got) != len(want) {
			t.Errorf("%q: %+v %+v", value, got, problems)
			continue
		}
		for name, c := range want {
			if got[name] != c {
				t.Errorf("%q: %s: %+v, want %+v", value, name, got[name], c)
			}
		}
	}
	// An entry follows the values of every port also when they are off.
	ports, _ := parseBreakerPorts("A min_calls=2, B enabled=true")
	if got := ports.configs(off); !got["A"].Disabled || got["B"].Disabled || !ports.enables() {
		t.Errorf("%+v", got)
	}

	many := make([]string, 65)
	for i := range many {
		many[i] = fmt.Sprintf("P%d min_calls=1", i)
	}
	if ports, problems := parseBreakerPorts(strings.Join(many[:64], ",")); len(ports) != 64 || len(problems) > 0 {
		t.Errorf("64 entries: %d %v", len(ports), problems)
	}
	for value, want := range map[string]string{
		strings.Join(many, ","):                 "BREAKER_PORTS: at most 64 entries",
		"A min_calls=1,":                        "entry #2: it is empty",
		"A min_calls=1,,B min_calls=1":          "entry #2: it is empty",
		",":                                     "entry #1: it is empty",
		"A":                                     `"A" has no values`,
		"min_calls=1":                           `not "min_calls=1"`,
		strings.Repeat("p", 129) + " window=1s": "at most 128 characters",
		"A min_calls=1, A window=1s":            `entry #2: "A" is listed twice`,
		"A min_calls=1 min_calls=2":             "min_calls is given twice",
		"A calls=1":                             `"calls=1" is not enabled`,
		"A Min_Calls=1":                         `"Min_Calls=1" is not enabled`,
		"A B min_calls=1":                       `"B" is not enabled`,
		"A enabled":                             `enabled must be true or false, not ""`,
		"A enabled=maybe":                       "enabled must be true or false",
		"A failure_ratio=0":                     "failure_ratio must be from 0.01 to 1",
		"A failure_ratio=1.01":                  "failure_ratio must be",
		"A failure_ratio=NaN":                   "failure_ratio must be",
		"A min_calls=0":                         "min_calls must be a whole number of at least 1",
		"A half_open_calls=1.5":                 "half_open_calls must be a whole number",
		"A window=999ms":                        "window must be a duration of at least 1s",
		"A open_for=10":                         "open_for must be a duration",
		"A open_for = 10s":                      "open_for must be a duration",
	} {
		_, problems := parseBreakerPorts(value)
		var texts []string
		for _, p := range problems {
			texts = append(texts, p.text(lang.English))
			if es := p.text(lang.Spanish); es == p.text(lang.English) || strings.Contains(es, "%!") || strings.Contains(p.text(lang.English), "%!") {
				t.Errorf("%q: %s", value, es)
			}
		}
		if !strings.Contains(strings.Join(texts, "\n"), want) {
			t.Errorf("%.40q: %q, want %q", value, texts, want)
		}
		s := plainSettings()
		s.Breakers.Ports = value
		if err := s.check(); err == nil {
			t.Errorf("%.40q: the settings accept it", value)
		}
		if _, err := settingsServer(t, s); err == nil {
			t.Errorf("%.40q: New accepts it", value)
		}
	}
	for reason := range portMessages[lang.English] {
		if portMessages[lang.Spanish][reason] == "" {
			t.Errorf("%s has no message in Spanish", reason)
		}
	}
}

// failing makes n calls to port that fail, and returns the error of the one
// after them.
func failing(ctx context.Context, port string, n int) error {
	for range n {
		if c, err := rt.CircuitStart(ctx, port); err == nil {
			c.End(ctx, errors.New("down"))
		}
	}
	_, err := rt.CircuitStart(ctx, port)
	return err
}

func TestBreakerPorts(t *testing.T) {
	t.Setenv("BREAKER_PORTS", "Payments min_calls=2, Mailer enabled=false")
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	off := false
	s.Docs.Enabled = &off
	var events []CircuitEvent
	srv, err := settingsServer(t, s, WithObserver(Observer{CircuitChange: func(_ context.Context, e CircuitEvent) { events = append(events, e) }}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := srv.Context(context.Background())
	if err := failing(ctx, "Payments", 2); !errors.Is(err, ErrDependencyUnavailable) {
		t.Errorf("Payments after 2 failures: %v", err)
	}
	if err := failing(ctx, "Mailer", 100); err != nil {
		t.Errorf("Mailer has no breaker: %v", err)
	}
	if err := failing(ctx, "Repo", 19); err != nil {
		t.Errorf("Repo after 19 failures: %v", err)
	}
	if err := failing(ctx, "Repo", 1); !errors.Is(err, ErrDependencyUnavailable) {
		t.Errorf("Repo after 20 failures: %v", err)
	}
	if len(events) != 2 || events[0] != (CircuitEvent{Port: "Payments", From: "closed", To: "open", Calls: 2, Failures: 2}) || events[1].Port != "Repo" {
		t.Errorf("%+v", events)
	}
	if states := srv.breakers.States(); len(states) != 2 || states["Payments"] != resil.Open {
		t.Errorf("%v", states)
	}

	// Off for every port but one.
	s.Breakers.Enabled, s.Breakers.Ports = &off, "Payments enabled=true min_calls=2"
	if srv, err = settingsServer(t, s); err != nil {
		t.Fatal(err)
	}
	ctx = srv.Context(context.Background())
	if err := failing(ctx, "Payments", 2); !errors.Is(err, ErrDependencyUnavailable) {
		t.Errorf("Payments: %v", err)
	}
	if err := failing(ctx, "Repo", 100); err != nil {
		t.Errorf("Repo: %v", err)
	}
	// And for every one.
	s.Breakers.Ports = "Payments min_calls=2"
	if srv, err = settingsServer(t, s); err != nil || srv.breakers != nil {
		t.Errorf("breakers of nobody: %v", err)
	}
}

// The ports are those that the generator wrote for an example.
func TestBreakerPortsWarning(t *testing.T) {
	written, err := os.ReadFile("examples/bookstore/internal/dovelagen/dovela.manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Ports json.RawMessage }
	if err := json.Unmarshal(written, &m); err != nil || len(m.Ports) < 10 {
		t.Fatal(string(m.Ports), err)
	}
	manifest := strings.Replace(testManifest, `"endpoints"`, `"ports": `+string(m.Ports)+`, "endpoints"`, 1)
	s := plainSettings()
	s.Breakers.Ports = "BookRepository min_calls=2, ports.BookRepository min_calls=2, Bookrepository min_calls=2, Catalog min_calls=2"
	rec := &records{}
	if _, err := New(App{Manifest: []byte(manifest), Routes: testRoutes()}, append(s.Options(), withAPIKeys(testKey), WithLogger(slogTo(rec)))...); err != nil {
		t.Fatal(err)
	}
	log := rec.logged()
	if strings.Count(log, "BREAKER_PORTS names a port") != 3 || strings.Count(log, `outbound_ports="[BookRepository StockFeed UnitOfWork]"`) != 3 || strings.Contains(log, "port=BookRepository ") ||
		!strings.Contains(log, "port=ports.BookRepository ") || !strings.Contains(log, "port=Bookrepository ") || !strings.Contains(log, "port=Catalog ") {
		t.Error(log)
	}
}

func slogTo(rec *records) *slog.Logger { return slog.New(slog.NewTextHandler(rec, nil)) }
