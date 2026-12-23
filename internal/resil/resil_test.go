package resil

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)} }
func cfg() Config {
	return Config{FailureRatio: 0.5, MinCalls: 4, Window: 10 * time.Second, OpenFor: 15 * time.Second, HalfOpenCalls: 2}
}
func call(t *testing.T, b *Breaker, err error) { t.Helper(); callCtx(t, context.Background(), b, err) }

func callCtx(t *testing.T, ctx context.Context, b *Breaker, err error) {
	t.Helper()
	tk, aerr := b.Allow(ctx)
	if aerr != nil {
		t.Fatalf("call refused: %v", aerr)
	}
	tk.Done(ctx, err)
}

func newSet(c *clock, changes *[]Change) *Set {
	s := NewSet(cfg(), func(_ context.Context, ch Change) {
		if changes != nil {
			*changes = append(*changes, ch)
		}
	})
	s.now = c.now
	return s
}

var errDown = errors.New("dial tcp: connection refused")

func TestOpensAtFailureRatio(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	// Below MinCalls nothing opens, however bad.
	call(t, b, errDown)
	call(t, b, errDown)
	call(t, b, errDown)
	if len(changes) != 0 {
		t.Fatalf("opened below MinCalls: %+v", changes)
	}
	call(t, b, errDown)
	if len(changes) != 1 || changes[0].To != Open || changes[0].From != Closed || changes[0].Calls != 4 || changes[0].Failures != 4 || changes[0].Port != "Repo" {
		t.Fatalf("changes = %+v", changes)
	}
	_, err := b.Allow(context.Background())
	if !errors.Is(err, ErrOpen) {
		t.Fatalf("open breaker admitted a call: %v", err)
	}
	fe, _ := fault.As(err)
	if fe.Kind() != fault.KindUnavailable || fe.RetryAfter() != 15*time.Second {
		t.Errorf("kind %v, retry %s", fe.Kind(), fe.RetryAfter())
	}
	c.advance(10 * time.Second)
	_, err = b.Allow(context.Background())
	if fe, _ := fault.As(err); fe == nil || fe.RetryAfter() != 5*time.Second {
		t.Errorf("retry after 10s open = %v", err)
	}
}

func TestStaysClosedBelowRatio(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	for i := 0; i < 20; i++ {
		var err error
		if i%3 == 2 { // every third call fails: never over a third
			err = errDown
		}
		call(t, b, err)
	}
	if len(changes) != 0 {
		t.Fatalf("opened at 35%% failures: %+v", changes)
	}
}

func TestWindowForgetsOldCalls(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	for i := 0; i < 3; i++ {
		call(t, b, errDown)
	}
	c.advance(11 * time.Second) // the three failures leave the window
	call(t, b, nil)
	call(t, b, nil)
	call(t, b, nil)
	call(t, b, errDown)
	if len(changes) != 0 {
		t.Fatalf("old failures counted: %+v", changes)
	}
	// Failures within the window do count across buckets.
	c.advance(3 * time.Second)
	call(t, b, errDown)
	call(t, b, errDown)
	if len(changes) != 1 || changes[0].Calls != 6 || changes[0].Failures != 3 {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestHalfOpen(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	for i := 0; i < 4; i++ {
		call(t, b, errDown)
	}
	c.advance(15 * time.Second)
	// Two probes may run at once; a third waits.
	p1, err1 := b.Allow(context.Background())
	p2, err2 := b.Allow(context.Background())
	_, err3 := b.Allow(context.Background())
	if err1 != nil || err2 != nil || !errors.Is(err3, ErrOpen) {
		t.Fatalf("probes: %v %v %v", err1, err2, err3)
	}
	if changes[len(changes)-1].To != HalfOpen {
		t.Fatalf("changes = %+v", changes)
	}
	p1.Done(context.Background(), nil)
	p2.Done(context.Background(), nil)
	if last := changes[len(changes)-1]; last.To != Closed || last.From != HalfOpen {
		t.Fatalf("changes = %+v", changes)
	}
	// Closed again with a clean window: three failures do not reopen it.
	for i := 0; i < 3; i++ {
		call(t, b, errDown)
	}
	if got := b.set.States()["Repo"]; got != Closed {
		t.Errorf("state %s", got)
	}
}

func TestFailedProbeReopens(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	for i := 0; i < 4; i++ {
		call(t, b, errDown)
	}
	c.advance(15 * time.Second)
	call(t, b, nil)
	call(t, b, errDown)
	if last := changes[len(changes)-1]; last.To != Open || last.From != HalfOpen || last.Reason != "a probe call failed" {
		t.Fatalf("changes = %+v", changes)
	}
	if _, err := b.Allow(context.Background()); !errors.Is(err, ErrOpen) {
		t.Fatal("reopened breaker admitted a call")
	}
}

func TestStaleResultsAreIgnored(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	slow, _ := b.Allow(context.Background()) // admitted while closed
	for i := 0; i < 4; i++ {
		call(t, b, errDown)
	}
	c.advance(15 * time.Second)
	probe, _ := b.Allow(context.Background())
	// The slow call of the closed period fails now: it must not reopen the
	// half-open breaker, whose probe is still out.
	slow.Done(context.Background(), errDown)
	if last := changes[len(changes)-1]; last.To != HalfOpen {
		t.Fatalf("a stale failure changed the state: %+v", changes)
	}
	probe.Done(context.Background(), nil)
	call(t, b, nil)
	if last := changes[len(changes)-1]; last.To != Closed {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestClassify(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	bg := context.Background()
	tests := []struct {
		ctx  context.Context
		err  error
		want outcome
	}{
		{bg, nil, success},
		{bg, errDown, failure},
		{bg, fmt.Errorf("query: %w", context.DeadlineExceeded), failure},
		{bg, fault.Internal("x", "y"), failure},
		{bg, fault.Unavailable("database_unavailable", "y"), failure},
		{bg, fault.NotFound("book_not_found", "y"), success},
		{bg, fault.Conflict("dup", "y"), success},
		{bg, fault.Invalid("bad", "y"), success},
		{bg, fault.NotImplemented("feature_off", "y"), success}, // the port answered: the deployment does not offer it
		{bg, ErrOpen, neutral},
		{bg, fmt.Errorf("wrapped: %w", ErrOpen.WithRetryAfter(time.Second)), neutral},
		{canceled, context.Canceled, neutral},
		{canceled, errDown, neutral},
		{bg, context.Canceled, failure}, // canceled by something else than the caller
	}
	for i, tc := range tests {
		if got := classify(tc.ctx, tc.err); got != tc.want {
			t.Errorf("#%d classify(%v) = %d, want %d", i, tc.err, got, tc.want)
		}
	}
}

func TestDomainErrorsAndCancelsNeverOpen(t *testing.T) {
	c := newClock()
	var changes []Change
	b := newSet(c, &changes).Get("Repo")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 50; i++ {
		call(t, b, fault.NotFound("book_not_found", "no"))
		callCtx(t, canceled, b, context.Canceled)
	}
	if len(changes) != 0 {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestPortsAreIndependent(t *testing.T) {
	c := newClock()
	s := newSet(c, nil)
	for i := 0; i < 4; i++ {
		call(t, s.Get("A"), errDown)
	}
	if _, err := s.Get("B").Allow(context.Background()); err != nil {
		t.Fatalf("B refused because A failed: %v", err)
	}
	if a, again := s.Get("A"), s.Get("A"); a != again {
		t.Error("Get returned a new breaker")
	}
	st := s.States()
	if st["A"] != Open || st["B"] != Closed {
		t.Errorf("states = %v", st)
	}
}

func TestDefaultsAndContext(t *testing.T) {
	s := NewSet(Config{}, nil)
	if s.cfg != Defaults {
		t.Errorf("cfg = %+v", s.cfg)
	}
	if From(context.Background()) != nil {
		t.Error("From found a set in an empty context")
	}
	if From(With(context.Background(), s)) != s {
		t.Error("From lost the set")
	}
	var zero Ticket
	zero.Done(context.Background(), errDown) // no breaker: nothing happens
	for st, name := range map[State]string{Closed: "closed", Open: "open", HalfOpen: "half_open"} {
		if st.String() != name {
			t.Errorf("%d.String() = %s", st, st.String())
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	s := NewSet(Config{MinCalls: 5, Window: time.Second, OpenFor: time.Millisecond}, func(context.Context, Change) {})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				b := s.Get(fmt.Sprint("P", i%3))
				tk, err := b.Allow(context.Background())
				if err != nil {
					continue
				}
				var e error
				if (i+g)%2 == 0 {
					e = errDown
				}
				tk.Done(context.Background(), e)
			}
		}(g)
	}
	wg.Wait()
	_ = s.States()
}

// Probes that never report back (a port call that panicked before Done) do
// not keep the breaker half open forever: once they have been out for
// OpenFor, the breaker opens again and probes anew later.
func TestLostProbesDoNotBlockForever(t *testing.T) {
	c := newClock()
	b := newSet(c, nil).Get("Repo")
	for i := 0; i < 4; i++ {
		call(t, b, errDown)
	}
	c.advance(15 * time.Second)
	for i := 0; i < 2; i++ { // both probe slots taken, never reported
		if _, err := b.Allow(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.Allow(context.Background()); !errors.Is(err, ErrOpen) {
		t.Fatal("a third probe was admitted")
	}
	c.advance(15 * time.Second) // the lost probes count as failures: open again
	if _, err := b.Allow(context.Background()); !errors.Is(err, ErrOpen) {
		t.Fatal("the breaker did not reopen")
	}
	c.advance(15 * time.Second) // and probes again
	call(t, b, nil)
	call(t, b, nil)
	if st := b.set.States()["Repo"]; st != Closed {
		t.Errorf("state %v, want closed after two good probes", st)
	}
}

// TestQuietHalfOpen: probes admitted long after the breaker became half open
// have the whole OpenFor to report.
func TestQuietHalfOpen(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	s := NewSet(Config{MinCalls: 1, Window: 10 * time.Second, OpenFor: time.Second, HalfOpenCalls: 3}, nil)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	b := s.Get("p")
	tk, _ := b.Allow(ctx)
	tk.Done(ctx, errors.New("down"))
	now = now.Add(time.Second)
	tk, err := b.Allow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tk.Done(ctx, nil)
	now = now.Add(time.Minute) // no traffic
	var probes []Ticket
	for range 4 {
		if tk, err := b.Allow(ctx); err == nil {
			probes = append(probes, tk)
		}
	}
	for _, tk := range probes {
		tk.Done(ctx, nil)
	}
	if st := s.States()["p"]; st != Closed {
		t.Errorf("state %v after %d probes that succeeded, want closed", st, len(probes))
	}
}

// TestBucketIndex: the bucket of a time is the remainder of a 64-bit number,
// which must not lose bits first where int has 32.
func TestBucketIndex(t *testing.T) {
	b := NewSet(Config{Window: 5 * time.Second}, nil).Get("p")
	for i := range 200 {
		b.bucket(time.Unix(1_800_000_000, 0).Add(time.Duration(i) * 100 * time.Millisecond))
	}
}
