package oidcdovela

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// gateOf returns a copy of the fail-fast of one kind of tokens.
func (in *introspector) gateOf(kind int) introGate {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.gate[kind]
}

// pauseLeft returns how long the unknown tokens stay stopped by a 429.
func (in *introspector) pauseLeft(now time.Time) time.Duration {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.limitedUntil.Sub(now)
}

// Only what says that the endpoint itself is in trouble counts towards the
// fail-fast. An answer that the sender of a token can cause (a 400 for a
// string the provider does not read, an answer that is too large) gives that
// token 503 and stops nobody else, however often one address repeats it.
func TestOneAddressCannotStopFirstTimeTokens(t *testing.T) {
	p := newProvider(t)
	big := `{"active":true,"sub":"user-1","aud":"shop-api","x":"` + strings.Repeat("a", introMaxResponse) + `"}`
	answers := map[string]func() (int, string){
		"400":       func() (int, string) { return 400, `{"error":"invalid_request"}` },
		"404":       func() (int, string) { return 404, `` },
		"413":       func() (int, string) { return 413, `` },
		"422":       func() (int, string) { return 422, `` },
		"302":       func() (int, string) { return 302, `` },
		"204":       func() (int, string) { return 204, `` },
		"too large": func() (int, string) { return 200, big },
		"not json":  func() (int, string) { return 200, `<html>blocked</html>` },
		"no active": func() (int, string) { return 200, `{"sub":"user-1"}` },
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			e := newIntroEndpoint(t)
			v, c, logs := introVerifier(t, p, e, nil)
			e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
				if strings.Contains(token, "..") {
					return answer()
				}
				return accepting(p, c)(e, r, token)
			})
			// One address, twenty times, one after the other.
			for i := range 20 {
				if _, err := v.Verify(from("192.0.2.66"), fmt.Sprintf("../../x-%d", i)); !isUnavailable(err) {
					t.Fatalf("token %d of the address: %v", i, err)
				}
			}
			if g := v.intro.gateOf(kindUnknown); g.open || g.failures != 0 {
				t.Fatalf("the fail-fast counted answers that one address chose: %+v", g)
			}
			hits := e.hits.Load()
			for i := range 50 {
				if _, err := v.Verify(from(fmt.Sprintf("198.51.100.%d", i)), fmt.Sprintf("good-first-time-%d", i)); err != nil {
					t.Fatalf("first-time token %d of another address: %v", i, err)
				}
			}
			if n := e.hits.Load() - hits; n != 50 {
				t.Errorf("the endpoint was asked %d times for 50 first-time tokens", n)
			}
			// Logged once a minute, as a failure for one token, without it.
			if n := strings.Count(logs.String(), "gave no answer about a token"); n != 1 || strings.Contains(logs.String(), "token introspection failed") || strings.Contains(logs.String(), "../") {
				t.Errorf("%d warnings: %s", n, logs)
			}
		})
	}

	// Such an answer does not end a count of failures either, and does not
	// close a fail-fast that is open.
	e := newIntroEndpoint(t)
	v, c, logs := introVerifier(t, p, e, nil)
	e.set(func(_ *introEndpoint, _ *http.Request, token string) (int, string) {
		if strings.Contains(token, "..") {
			return 400, ``
		}
		return 500, ``
	})
	for i := range introFailures - 1 {
		_, _ = v.Verify(from("192.0.2.1"), fmt.Sprintf("new-%d", i))
	}
	_, _ = v.Verify(from("192.0.2.66"), "../a")
	if g := v.intro.gateOf(kindUnknown); g.open || g.failures != introFailures-1 {
		t.Fatalf("after four failures and a 400: %+v", g)
	}
	_, _ = v.Verify(from("192.0.2.1"), "new-last")
	if g := v.intro.gateOf(kindUnknown); !g.open {
		t.Fatalf("five failures of the endpoint did not open the fail-fast: %+v", g)
	}
	// Both kinds of failure are logged, each on its own.
	if !strings.Contains(logs.String(), "token introspection failed") || !strings.Contains(logs.String(), "gave no answer about a token") {
		t.Errorf("logs: %s", logs)
	}
	c.add(introProbeEvery)
	hits := e.hits.Load()
	if _, err := v.Verify(from("192.0.2.66"), "../b"); !isUnavailable(err) || e.hits.Load() != hits+1 {
		t.Fatalf("the probe: %v", err)
	}
	if g := v.intro.gateOf(kindUnknown); !g.open || g.good != 0 || g.probing {
		t.Errorf("a 400 for the probe changed the fail-fast: %+v", g)
	}
	// It did not use up the turn of the others either: the next token is
	// asked about at once.
	if _, err := v.Verify(from("192.0.2.1"), "new-next"); !isUnavailable(err) || e.hits.Load() != hits+2 {
		t.Errorf("the token after a probe that got a 400: %v, %d requests", err, e.hits.Load()-hits)
	}
}

// What counts: a request that cannot be sent, a timeout, a 5xx, and a 401 or
// 403 (the credentials of the service). Five in a row stop the requests.
func TestFailuresOfTheEndpointOpenTheFailFast(t *testing.T) {
	p := newProvider(t)
	for _, name := range []string{"500", "502", "503", "401", "403", "down", "hangs"} {
		t.Run(name, func(t *testing.T) {
			e := newIntroEndpoint(t)
			v, _, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 100 * time.Millisecond })
			switch name {
			case "down":
				e.srv.Close()
			case "hangs":
				e.set(func(e *introEndpoint, r *http.Request, _ string) (int, string) { e.hang(r); return 200, `{}` })
			default:
				var status int
				_, _ = fmt.Sscan(name, &status)
				e.set(func(*introEndpoint, *http.Request, string) (int, string) { return status, `` })
			}
			for i := range introFailures {
				if g := v.intro.gateOf(kindUnknown); g.open || g.failures != i {
					t.Fatalf("before failure %d: %+v", i, g)
				}
				if _, err := v.Verify(context.Background(), fmt.Sprintf("new-%d", i)); !isUnavailable(err) {
					t.Fatalf("failure %d: %v", i, err)
				}
			}
			hits := e.hits.Load()
			_, err := v.Verify(context.Background(), "new-x")
			if !isUnavailable(err) || !strings.Contains(err.Error(), "was not asked") || e.hits.Load() != hits {
				t.Errorf("after five failures: %v, %d requests", err, e.hits.Load()-hits)
			}
		})
	}
}

// oneAtATime makes the endpoint hold each request about a token that starts
// with "held" until the test lets one go.
func oneAtATime(t *testing.T, p *provider, c *clock, e *introEndpoint) (let func()) {
	t.Helper()
	turn := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(turn) }) })
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		if strings.HasPrefix(token, "held") {
			select {
			case <-turn:
			case <-r.Context().Done():
			}
		}
		return accepting(p, c)(e, r, strings.TrimPrefix(token, "held-"))
	})
	return func() { turn <- struct{}{} }
}

// An endpoint that comes back is not handed every request at once: after the
// fail-fast, the tokens are asked about one at a time until three requests
// in a row got an answer. One answer does not reopen the eight slots.
func TestFailFastReopensOneRequestAtATime(t *testing.T) {
	p := newProvider(t)
	for _, kind := range []int{kindUnknown, kindKnown} {
		t.Run(kindNames[kind], func(t *testing.T) {
			e := newIntroEndpoint(t)
			v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
			name := func(i int) string { return fmt.Sprintf("held-good-%d", i) }
			e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
				return accepting(p, c)(e, r, strings.TrimPrefix(token, "held-"))
			})
			if kind == kindKnown {
				for i := range 40 {
					if _, err := v.Verify(context.Background(), name(i)); err != nil {
						t.Fatal(err)
					}
				}
				c.add(11 * time.Second)
			}
			e.set(func(*introEndpoint, *http.Request, string) (int, string) { return 500, `` })
			for i := range introFailures {
				_, _ = v.Verify(from(fmt.Sprintf("192.0.2.%d", i)), name(i))
			}
			if g := v.intro.gateOf(kind); !g.open {
				t.Fatalf("not open: %+v", g)
			}
			let := oneAtATime(t, p, c, e)
			c.add(introProbeEvery)

			next := introFailures
			probe := func(step int) {
				t.Helper()
				hits := e.hits.Load()
				got := make(chan error, 1)
				token := name(next)
				next++
				go func() { _, err := v.Verify(from("192.0.2.100"), token); got <- err }()
				eventually(t, "the probe", func() bool { return e.inflight.Load() == 1 })
				// While it is in flight, the others are answered at once
				// and cost the provider nothing.
				for i := range 5 {
					start := time.Now()
					_, err := v.Verify(from(fmt.Sprintf("203.0.113.%d", i)), name(next))
					next++
					if !isUnavailable(err) || time.Since(start) > 2*time.Second {
						t.Fatalf("step %d: a token next to the probe: %v after %v", step, err, time.Since(start))
					}
				}
				if n := e.hits.Load() - hits; n != 1 {
					t.Fatalf("step %d: %d requests, want the probe alone", step, n)
				}
				let()
				if err := <-got; err != nil {
					t.Fatalf("step %d: the probe: %v", step, err)
				}
			}
			for step := 1; step <= introReopenAnswers; step++ {
				if g := v.intro.gateOf(kind); !g.open || g.good != step-1 || g.probing {
					t.Fatalf("before probe %d: %+v", step, g)
				}
				probe(step)
			}
			if g := v.intro.gateOf(kind); g != (introGate{}) {
				t.Fatalf("after %d answers in a row: %+v", introReopenAnswers, g)
			}
			// Closed: the slots are back.
			var wg sync.WaitGroup
			for i := range introUnknownSlots {
				token := name(next)
				next++
				wg.Go(func() {
					if _, err := v.Verify(from(fmt.Sprintf("198.51.100.%d", i)), token); err != nil {
						t.Errorf("after it closed: %v", err)
					}
				})
			}
			eventually(t, "eight requests at once", func() bool { return e.inflight.Load() == introUnknownSlots })
			for range introUnknownSlots {
				let()
			}
			wg.Wait()
		})
	}

	// A probe that fails starts the count again, a second later.
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	fail := func(*introEndpoint, *http.Request, string) (int, string) { return 503, `` }
	e.set(fail)
	for i := range introFailures {
		_, _ = v.Verify(context.Background(), fmt.Sprintf("new-%d", i))
	}
	c.add(introProbeEvery)
	e.set(accepting(p, c))
	for i := range introReopenAnswers - 1 {
		if _, err := v.Verify(context.Background(), fmt.Sprintf("good-probe-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	e.set(fail)
	if _, err := v.Verify(context.Background(), "good-probe-fails"); !isUnavailable(err) {
		t.Fatal(err)
	}
	if g := v.intro.gateOf(kindUnknown); !g.open || g.good != 0 || !g.until.Equal(c.now().Add(introProbeEvery)) {
		t.Fatalf("after a probe that failed: %+v", g)
	}
	e.set(accepting(p, c))
	hits := e.hits.Load()
	if _, err := v.Verify(context.Background(), "good-too-early"); !isUnavailable(err) || e.hits.Load() != hits {
		t.Errorf("a request in the second after a probe that failed: %v", err)
	}
	c.add(introProbeEvery)
	for i := range introReopenAnswers {
		if g := v.intro.gateOf(kindUnknown); !g.open {
			t.Fatalf("closed after %d answers", i)
		}
		if _, err := v.Verify(context.Background(), fmt.Sprintf("good-again-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if g := v.intro.gateOf(kindUnknown); g.open {
		t.Errorf("still open: %+v", g)
	}
}

// A probe for an unknown token does not wait for the turn of its address:
// while it did, no other probe could go.
func TestProbeDoesNotWaitForASlot(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	v.intro.wait = 10 * time.Second
	let := oneAtATime(t, p, c, e)
	// A request of one address is in flight when the fail-fast opens.
	first := make(chan error, 1)
	go func() { _, err := v.Verify(from("192.0.2.7"), "held-good-0"); first <- err }()
	eventually(t, "the request", func() bool { return e.inflight.Load() == 1 })
	v.intro.mu.Lock()
	v.intro.gate[kindUnknown].shut(c.now())
	v.intro.mu.Unlock()
	start := time.Now()
	if _, err := v.Verify(from("192.0.2.7"), "held-good-1"); !isUnavailable(err) || time.Since(start) > 2*time.Second {
		t.Fatalf("a probe of an address that is busy: %v after %v", err, time.Since(start))
	}
	if g := v.intro.gateOf(kindUnknown); g.probing {
		t.Fatalf("the probe that did not go is still counted as in flight: %+v", g)
	}
	// Another address goes at once.
	second := make(chan error, 1)
	go func() { _, err := v.Verify(from("192.0.2.8"), "held-good-2"); second <- err }()
	eventually(t, "the probe of another address", func() bool { return e.inflight.Load() == 2 })
	let()
	let()
	if err := <-first; err != nil {
		t.Error(err)
	}
	if err := <-second; err != nil {
		t.Error(err)
	}
	// The answer to the request sent before the fail-fast opened is not a
	// probe and does not count.
	if g := v.intro.gateOf(kindUnknown); !g.open || g.good != 1 {
		t.Errorf("after one probe and one older request: %+v", g)
	}
}

// A 429 means the provider limits the requests of the service. The unknown
// tokens stop for the time its Retry-After gives, between one second and one
// minute, or for five seconds without it; the known ones go on.
func TestA429StopsUnknownTokensForRetryAfter(t *testing.T) {
	p := newProvider(t)
	cases := []struct {
		name, header string
		date         time.Duration // the header is a date this far ahead
		want         time.Duration
	}{
		{name: "no header", want: introLimitedPause},
		{name: "seconds", header: "30", want: 30 * time.Second},
		{name: "spaces", header: " 12 ", want: 12 * time.Second},
		{name: "zero", header: "0", want: introMinPause},
		{name: "over the maximum", header: "3600", want: introMaxPause},
		{name: "huge", header: strings.Repeat("9", 40), want: introMaxPause},
		{name: "a date", date: 20 * time.Second, want: 20 * time.Second},
		{name: "a date in the past", date: -time.Hour, want: introMinPause},
		{name: "a date far ahead", date: 48 * time.Hour, want: introMaxPause},
		{name: "not a number", header: "soon", want: introLimitedPause},
		{name: "negative", header: "-30", want: introLimitedPause},
		{name: "a fraction", header: "1.5", want: introLimitedPause},
		{name: "a number of 65 digits", header: strings.Repeat("1", 65), want: introMaxPause},
		{name: "a second under the maximum", header: "59", want: 59 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newIntroEndpoint(t)
			v, c, _ := introVerifier(t, p, e, nil)
			if _, err := v.Verify(context.Background(), "good-known"); err != nil {
				t.Fatal(err)
			}
			c.add(11 * time.Second)
			header := tc.header
			if tc.date != 0 {
				// A date has whole seconds: one more, and the fraction is
				// allowed for below.
				header = c.now().Add(tc.date + time.Second).UTC().Format(http.TimeFormat)
			}
			e.limit(header)
			e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
				if token == "new-limited" {
					return 429, ``
				}
				return accepting(p, c)(e, r, token)
			})
			if _, err := v.Verify(from("192.0.2.1"), "new-limited"); !isUnavailable(err) {
				t.Fatal(err)
			}
			left := v.intro.pauseLeft(c.now())
			if tc.date != 0 && tc.want != introMinPause && tc.want != introMaxPause {
				if left <= tc.want-time.Second || left > tc.want+time.Second {
					t.Fatalf("stopped for %v, want about %v", left, tc.want)
				}
			} else if left != tc.want {
				t.Fatalf("stopped for %v, want %v", left, tc.want)
			}
			// Until then no unknown token costs the provider a request, from
			// any address.
			hits := e.hits.Load()
			c.add(left - time.Millisecond)
			for i := range 20 {
				_, err := v.Verify(from(fmt.Sprintf("198.51.100.%d", i)), fmt.Sprintf("good-new-%d", i))
				if !isUnavailable(err) || !strings.Contains(err.Error(), "429") {
					t.Fatalf("an unknown token during the pause: %v", err)
				}
			}
			if n := e.hits.Load() - hits; n != 0 {
				t.Fatalf("%d requests for unknown tokens during the pause", n)
			}
			// The tokens in use are asked about as before.
			if _, err := v.Verify(from("192.0.2.9"), "good-known"); err != nil || e.hits.Load() != hits+1 {
				t.Errorf("a known token during the pause: %v", err)
			}
			// After it, one request at a time.
			c.add(time.Millisecond)
			if _, err := v.Verify(from("198.51.100.1"), "good-new-1"); err != nil {
				t.Errorf("after the pause: %v", err)
			}
			if g := v.intro.gateOf(kindUnknown); !g.open || g.good != 1 {
				t.Errorf("after the first answer: %+v", g)
			}
		})
	}
}

// A 429 for a known token stops the unknown ones as well, and a 429 that
// comes during the pause does not shorten it.
func TestA429ForAKnownTokenStopsUnknownOnes(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	for i := range 3 {
		if _, err := v.Verify(context.Background(), fmt.Sprintf("good-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	c.add(11 * time.Second)
	e.limit("40")
	e.set(func(*introEndpoint, *http.Request, string) (int, string) { return 429, `` })
	if _, err := v.Verify(context.Background(), "good-0"); !isUnavailable(err) {
		t.Fatal(err)
	}
	if left := v.intro.pauseLeft(c.now()); left != 40*time.Second {
		t.Fatalf("stopped for %v, want 40s", left)
	}
	// Later answers with a shorter time do not bring the end forward, and
	// the pause after next is not doubled because of them.
	c.add(10 * time.Second)
	e.limit("5")
	if _, err := v.Verify(context.Background(), "good-1"); !isUnavailable(err) {
		t.Fatal(err)
	}
	if left := v.intro.pauseLeft(c.now()); left != 30*time.Second {
		t.Errorf("%v left after a 429 with a shorter time, want 30s", left)
	}
	// One with a longer time moves it.
	e.limit("50")
	if _, err := v.Verify(context.Background(), "good-2"); !isUnavailable(err) {
		t.Fatal(err)
	}
	if left := v.intro.pauseLeft(c.now()); left != 50*time.Second {
		t.Errorf("%v left after a 429 with a longer time, want 50s", left)
	}
	hits := e.hits.Load()
	if _, err := v.Verify(context.Background(), "good-new"); !isUnavailable(err) || e.hits.Load() != hits {
		t.Errorf("an unknown token: %v", err)
	}
	// Three failures are not five: the known tokens are still asked about.
	if g := v.intro.gateOf(kindKnown); g.open || g.failures != 3 {
		t.Errorf("the known tokens: %+v", g)
	}
}

// When the 429 comes back soon after the requests did, the next pause is
// twice as long, up to a minute: whatever sends the tokens is still there. A
// minute without a 429 forgets it.
func TestA429AgainDoublesThePause(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	limited := func(*introEndpoint, *http.Request, string) (int, string) { return 429, `` }
	e.set(limited)
	n := 0
	ask := func() error {
		n++
		_, err := v.Verify(context.Background(), fmt.Sprintf("good-%d", n))
		return err
	}
	for _, want := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute} {
		hits := e.hits.Load()
		if err := ask(); !isUnavailable(err) || e.hits.Load() != hits+1 {
			t.Fatalf("the request that gets the 429: %v", err)
		}
		if left := v.intro.pauseLeft(c.now()); left != want {
			t.Fatalf("stopped for %v, want %v", left, want)
		}
		c.add(want)
	}
	// It reopens and is limited again half a minute later: still doubled.
	e.set(accepting(p, c))
	for range introReopenAnswers {
		if err := ask(); err != nil {
			t.Fatal(err)
		}
	}
	c.add(30 * time.Second)
	e.set(limited)
	_ = ask()
	if left := v.intro.pauseLeft(c.now()); left != time.Minute {
		t.Fatalf("stopped for %v, want 1m", left)
	}
	// The Retry-After of the provider is honoured when it is longer than the
	// doubled pause, and the doubled pause when it is not.
	c.add(time.Minute)
	e.limit("2")
	_ = ask()
	if left := v.intro.pauseLeft(c.now()); left != time.Minute {
		t.Fatalf("stopped for %v with Retry-After 2 after a pause of a minute, want 1m", left)
	}
	// A minute of quiet after the pause, and the next 429 is the first again.
	c.add(time.Minute)
	e.set(accepting(p, c))
	for range introReopenAnswers {
		if err := ask(); err != nil {
			t.Fatal(err)
		}
	}
	c.add(introLimitedMemory)
	e.set(limited)
	_ = ask()
	if left := v.intro.pauseLeft(c.now()); left != 2*time.Second {
		t.Errorf("stopped for %v after a quiet minute, want the 2s of Retry-After", left)
	}
}

// The unknown tokens that wait for a turn when the 429 arrives are not asked
// about either: they are answered at once.
func TestTokensThatWaitAreNotAskedAfterA429(t *testing.T) {
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, func(s *Settings) { s.HTTPTimeout = 20 * time.Second })
	v.intro.wait = 30 * time.Second
	if _, err := v.Verify(context.Background(), "good-known"); err != nil {
		t.Fatal(err)
	}
	c.add(11 * time.Second)
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		switch {
		case token == "good-known":
			return 429, ``
		case strings.HasPrefix(token, "flood-"):
			e.hang(r)
		}
		return accepting(p, c)(e, r, token)
	})
	done, _ := flood(t, v, e, introUnknownSlots)
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() { _, errs[i] = v.Verify(from(fmt.Sprintf("203.0.113.%d", i)), fmt.Sprintf("good-waits-%d", i)) })
	}
	eventually(t, "the tokens that wait", func() bool {
		v.intro.mu.Lock()
		defer v.intro.mu.Unlock()
		return v.intro.waiting.Len() == len(errs)
	})
	start := time.Now()
	if _, err := v.Verify(context.Background(), "good-known"); !isUnavailable(err) {
		t.Fatal(err)
	}
	wg.Wait()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the tokens that waited were answered after %v", d)
	}
	e.open() // the eight requests end and their slots are free
	<-done
	for i, err := range errs {
		if !isUnavailable(err) {
			t.Errorf("token %d that waited: %v", i, err)
		}
	}
	if n := e.hits.Load(); n != 1+introUnknownSlots+1 {
		t.Errorf("%d requests, want the first, the eight in flight and the one that got the 429", n)
	}
	v.intro.mu.Lock()
	defer v.intro.mu.Unlock()
	if v.intro.waiting.Len() != 0 || len(v.intro.busy) != 0 || len(v.intro.flights) != 0 {
		t.Errorf("left behind: %d waiting, %d busy, %d flights", v.intro.waiting.Len(), len(v.intro.busy), len(v.intro.flights))
	}
}

// The case the limits exist for: a provider that allows the service a number
// of requests per window, and a flood of invalid tokens from many addresses
// that uses them up. The flood cannot be kept from spending a window, but it
// is not given every window: the tokens in use fail in a small part of them.
func TestFloodAgainstAProviderWithAQuota(t *testing.T) {
	const (
		window = 10 * time.Second
		quota  = 20
		inUse  = 5
		floods = 16
	)
	p := newProvider(t)
	e := newIntroEndpoint(t)
	v, c, _ := introVerifier(t, p, e, nil)
	start := c.now()
	var mu sync.Mutex
	used := map[int64]int{}
	cost := 0 // the requests about tokens of the flood
	e.set(func(e *introEndpoint, r *http.Request, token string) (int, string) {
		since := c.now().Sub(start)
		mu.Lock()
		used[int64(since/window)]++
		over := used[int64(since/window)] > quota
		if strings.HasPrefix(token, "flood-") {
			cost++
		}
		mu.Unlock()
		if over {
			e.limit(fmt.Sprint(int((window - since%window + time.Second - 1) / time.Second)))
			return 429, ``
		}
		return accepting(p, c)(e, r, token)
	})
	// The tokens in use were first seen two seconds apart, so their answers
	// expire at different moments of a window.
	for i := range inUse {
		if _, err := v.Verify(from("192.0.2.1"), fmt.Sprintf("good-%d", i)); err != nil {
			t.Fatal(err)
		}
		c.add(2 * time.Second)
	}
	presented, failed, sent := 0, 0, 0
	for second := 1; second <= 600; second++ {
		c.add(time.Second)
		// The flood goes first in every second, two tokens for each address.
		for a := range floods {
			for range 2 {
				sent++
				if _, err := v.Verify(from(fmt.Sprintf("198.51.100.%d", a)), fmt.Sprintf("flood-%d", sent)); err == nil {
					t.Fatal("a token of the flood was accepted")
				}
			}
		}
		for i := range inUse {
			presented++
			if _, err := v.Verify(from("192.0.2.1"), fmt.Sprintf("good-%d", i)); err != nil {
				if !isUnavailable(err) {
					t.Fatalf("a token in use: %v", err)
				}
				failed++
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("tokens in use: %d of %d presentations got 503; the flood sent %d tokens and cost the provider %d requests", failed, presented, sent, cost)
	if failed*10 > presented {
		t.Errorf("%d of %d presentations of tokens in use got 503 during the flood, want under a tenth", failed, presented)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"":                              0,
		"7":                             7 * time.Second,
		"0":                             time.Nanosecond,
		"60":                            time.Minute,
		"61":                            61 * time.Second,
		"999999999":                     999999999 * time.Second,
		"1000000000":                    1 << 62,
		"99999999999999999999999999999": 1 << 62,
		"Fri, 01 May 2026 12:00:30 GMT": 30 * time.Second,
		"Fri, 01 May 2026 11:00:00 GMT": time.Nanosecond,
		"Sat, 02 May 2026 12:00:00 GMT": 24 * time.Hour,
		"tomorrow":                      0,
		"-1":                            0,
		"+5":                            0,
		"5s":                            0,
		"0x10":                          0,
	} {
		h := http.Header{}
		if header != "" {
			h.Set("Retry-After", header)
		}
		if got := retryAfter(h, now); got != want {
			t.Errorf("Retry-After %q: %v, want %v", header, got, want)
		}
	}
}
