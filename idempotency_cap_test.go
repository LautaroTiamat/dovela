package dovela

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const blobManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Blobs", "version": "1.0.0", "module": "example.com/blobs"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "blobs.make", "method": "POST", "path": "/blobs", "summary": "Answers with a blob.", "security": "none", "status": 201}
  ]
}`

// blobs answers POST /blobs?size=N&status=S with S and N bytes, and records
// how much of the body budget was taken while its response was written.
type blobs struct {
	srv    *Server
	runs   atomic.Int64
	during atomic.Int64
}

func newBlobs(t *testing.T, opts ...Option) *blobs {
	t.Helper()
	b := &blobs{}
	var err error
	b.srv, err = New(App{Manifest: []byte(blobManifest), Routes: []Route{
		{ID: "blobs.make", Method: "POST", Path: "/blobs", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			b.runs.Add(1)
			q := r.URL.Query()
			size, _ := strconv.Atoi(q.Get("size"))
			status, _ := strconv.Atoi(q.Get("status"))
			if q.Get("panic") != "" {
				defer panic("kaboom")
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(status)
			chunk := []byte(strings.Repeat("x", 32<<10))
			for left := size; left > 0; left -= len(chunk) {
				if _, err := w.Write(chunk[:min(left, len(chunk))]); err != nil {
					return err
				}
			}
			b.during.Store(Memory().Bodies)
			return nil
		}},
	}}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// post sends one request with the key, and reports the size of the answer,
// whether it was a replay and how many times the handler has run.
func (b *blobs) post(t *testing.T, key string, size, status int, more ...string) (got int, replayed bool, runs int64) {
	t.Helper()
	q := url.Values{"size": {strconv.Itoa(size)}, "status": {strconv.Itoa(status)}}
	for i := 0; i+1 < len(more); i += 2 {
		q.Set(more[i], more[i+1])
	}
	r := httptest.NewRequest("POST", "/blobs?"+q.Encode(), nil)
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	b.srv.Handler().ServeHTTP(w, r)
	if len(more) == 0 && w.Code != status {
		t.Fatalf("status %d, want %d: %.200s", w.Code, status, w.Body)
	}
	n, _ := io.Copy(io.Discard, w.Body)
	return int(n), w.Header().Get("Idempotent-Replayed") == "true", b.runs.Load()
}

// stored reports whether a response of size bytes and status is kept: a
// second request with the same key gets it back without running.
func (b *blobs) stored(t *testing.T, size, status int) bool {
	t.Helper()
	key := fmt.Sprintf("k-%d-%d-%d", size, status, b.runs.Load())
	n, replayed, before := b.post(t, key, size, status)
	if n != size || replayed {
		t.Fatalf("first answer: %d bytes, replayed %t", n, replayed)
	}
	n, replayed, after := b.post(t, key, size, status)
	if n != size {
		t.Fatalf("second answer: %d bytes, want %d", n, size)
	}
	if replayed != (after == before) {
		t.Fatalf("replayed %t, but the handler ran %d times", replayed, after-before+1)
	}
	return replayed
}

func idemSize(n int64) Option { return func(s *settings) { s.idemMaxBytes = n } }

const kib = 1 << 10

func TestIdempotencyMaxBytes(t *testing.T) {
	base := Memory().Bodies
	check := func(name string, b *blobs) {
		t.Helper()
		if got := Memory().Bodies; got != base {
			t.Errorf("%s: %d bytes of the body budget are still taken", name, got-base)
		}
		if b.srv.bodies != nil {
			b.srv.bodies.mu.Lock()
			used := b.srv.bodies.used
			b.srv.bodies.mu.Unlock()
			if used != 0 {
				t.Errorf("%s: the budget holds %d bytes", name, used)
			}
		}
	}

	// The default is the constant of v1.2.0, and takes nothing from a budget.
	for name, opts := range map[string][]Option{
		"default":             {WithIdempotency(nil, 0)},
		"default with budget": {WithIdempotency(nil, 0), withMemory(memoryConfig{bodyMemory: 16 * mib})},
		"1 MiB by hand":       {WithIdempotency(nil, 0), idemSize(mib)},
	} {
		b := newBlobs(t, opts...)
		if !b.stored(t, mib, 201) || b.during.Load() != base {
			t.Errorf("%s: 1 MiB is not stored, or took %d bytes of the budget", name, b.during.Load()-base)
		}
		if b.stored(t, mib+1, 201) {
			t.Errorf("%s: 1 MiB + 1 is stored", name)
		}
		if !b.stored(t, 64*kib, 422) || b.stored(t, 64*kib+1, 422) {
			t.Errorf("%s: the cap of error responses is not 64 KiB", name)
		}
		check(name, b)
	}

	// A larger cap: the copy takes room in the body budget while the
	// request lasts, and gives it back.
	b := newBlobs(t, WithIdempotency(nil, 0), idemSize(4*mib), withMemory(memoryConfig{bodyMemory: 16 * mib}))
	if !b.stored(t, 2*mib, 201) {
		t.Error("2 MiB is not stored with a cap of 4 MiB")
	}
	// Two copies are held until the store has the response: the buffer,
	// which doubles up to the cap, and the copy for the store.
	if took := b.during.Load() - base; took != 2*mib+2*mib {
		t.Errorf("a response of 2 MiB took %d bytes of the budget", took)
	}
	if b.post(t, "between", 2*mib+1, 201); b.during.Load()-base != 4*mib+2*mib+idempotentStep {
		t.Errorf("a response of 2 MiB + 1 took %d bytes of the budget", b.during.Load()-base)
	}
	if b.post(t, "small", 512*kib, 201); b.during.Load() != base {
		t.Errorf("a copy of 512 KiB took %d bytes of the budget", b.during.Load()-base)
	}
	if !b.stored(t, 4*mib, 201) || b.stored(t, 4*mib+1, 201) {
		t.Error("the cap is not 4 MiB")
	}
	if !b.stored(t, 64*kib, 404) || b.stored(t, 64*kib+1, 404) {
		t.Error("the cap of error responses is not 64 KiB")
	}
	check("4 MiB", b)
	// A response over the cap, or a handler that panics, gives the room back.
	if n, _, _ := b.post(t, "over", 5*mib, 201); n != 5*mib {
		t.Errorf("a response over the cap was cut to %d bytes", n)
	}
	check("over the cap", b)
	b.post(t, "panic", 3*mib, 201, "panic", "1")
	check("panic", b)

	// With the budget full, the response is sent and not stored, as every
	// response over 1 MiB was; smaller ones are stored as before.
	b = newBlobs(t, WithIdempotency(nil, 0), idemSize(4*mib), withMemory(memoryConfig{bodyMemory: 8 * mib}))
	if err := b.srv.bodies.take(t.Context(), 7*mib, 0); err != nil {
		t.Fatal(err)
	}
	if b.stored(t, 2*mib, 201) {
		t.Error("2 MiB is stored without room in the budget")
	}
	if !b.stored(t, 512*kib, 201) || !b.stored(t, mib, 201) {
		t.Error("a response of 1 MiB or less is not stored with the budget full")
	}
	b.srv.bodies.give(7 * mib)
	if !b.stored(t, 2*mib, 201) {
		t.Error("2 MiB is not stored once there is room")
	}
	check("full budget", b)

	// A smaller cap applies to every status.
	b = newBlobs(t, WithIdempotency(nil, 0), idemSize(1024))
	for _, status := range []int{201, 422} {
		if b.stored(t, 2*kib, status) || b.stored(t, 1025, status) {
			t.Errorf("status %d: 2 KiB is stored with a cap of 1024", status)
		}
		if !b.stored(t, 1024, status) || !b.stored(t, 500, status) {
			t.Errorf("status %d: a response within the cap is not stored", status)
		}
	}
	check("1024", b)
}

// The body budget counts all that a request holds of a response over 1 MiB:
// the capacity of the buffer that records it, and the copy of its size that
// the store gets. The buffer never grows over the cap.
func TestIdempotencyRecorderCountsBothCopies(t *testing.T) {
	const limit = 5*mib + 300*kib
	b := newBlobs(t, WithIdempotency(nil, 0), idemSize(limit), withMemory(memoryConfig{bodyMemory: 64 * mib}))
	for name, chunks := range map[string][]int{
		"one write":         {3 * mib},
		"1 MiB and a byte":  {mib, 1},
		"32 KiB at a time":  slices.Repeat([]int{32 * kib}, 150),
		"odd sizes":         {700 * kib, 700 * kib, 5, 1900 * kib, 1, 2 * mib},
		"up to the cap":     {limit},
		"the cap in pieces": {mib, mib, mib, mib, mib, 300 * kib},
	} {
		rec := &idempotencyRecorder{ResponseWriter: httptest.NewRecorder(), srv: b.srv}
		for _, n := range chunks {
			if _, err := rec.Write(make([]byte, n)); err != nil {
				t.Fatal(err)
			}
			if size := rec.body.Len(); size > mib {
				if got := int64(rec.body.Cap() + size); rec.held < got {
					t.Fatalf("%s: at %d bytes the request holds %d (a buffer of %d and the copy for the store) and the budget counts %d", name, size, got, rec.body.Cap(), rec.held)
				}
				if rec.body.Cap() > limit {
					t.Fatalf("%s: the buffer grew to %d bytes, over the cap", name, rec.body.Cap())
				}
			} else if rec.held != 0 {
				t.Fatalf("%s: %d bytes of the budget for a copy of %d", name, rec.held, size)
			}
		}
		if rec.overflow {
			t.Errorf("%s: not recorded", name)
		}
		rec.release()
	}
	// One byte over the cap: nothing is kept, and the room goes back.
	rec := &idempotencyRecorder{ResponseWriter: httptest.NewRecorder(), srv: b.srv}
	_, _ = rec.Write(make([]byte, limit))
	_, _ = rec.Write([]byte{1})
	if !rec.overflow || rec.held != 0 || rec.body.Cap() != 0 {
		t.Errorf("over the cap: overflow %t, %d bytes of the budget, a buffer of %d", rec.overflow, rec.held, rec.body.Cap())
	}
	b.srv.bodies.mu.Lock()
	used := b.srv.bodies.used
	b.srv.bodies.mu.Unlock()
	if used != 0 {
		t.Errorf("the budget holds %d bytes", used)
	}
}

// A store in a variable set after the settings (contrib/redisdovela does it)
// has the cap of the settings.
func TestIdempotencyMaxBytesWithAnotherStore(t *testing.T) {
	s := plainSettings()
	s.HTTP.Idempotency, s.HTTP.IdempotencyMaxBytes, s.HTTP.BodyMemory, s.HTTP.RateLimitRPS, s.HTTP.RateLimitBurst = true, 2*mib, 16*mib, 0, 0
	store := &keyRecorder{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)}
	b := newBlobs(t, append(s.Options(), WithIdempotency(store, 0))...)
	if !b.stored(t, 2*mib, 201) || b.stored(t, 2*mib+1, 201) || store.last() == "" {
		t.Error("the cap of the settings does not reach a store set afterwards")
	}
	// Read from the environment.
	t.Setenv("HTTP_IDEMPOTENCY", "true")
	t.Setenv("HTTP_IDEMPOTENCY_MAX_BYTES", "3145728")
	t.Setenv("HTTP_BODY_MEMORY", "16777216")
	t.Setenv("DOCS_ENABLED", "false")
	loaded, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if b = newBlobs(t, loaded.Options()...); !b.stored(t, 3*mib, 201) || b.stored(t, 3*mib+1, 201) {
		t.Error("the cap of HTTP_IDEMPOTENCY_MAX_BYTES is not 3 MiB")
	}
	t.Setenv("HTTP_IDEMPOTENCY_MAX_BYTES", "100")
	if _, err := LoadSettings(); err == nil || !strings.Contains(err.Error(), "HTTP_IDEMPOTENCY_MAX_BYTES") {
		t.Errorf("100 bytes with idempotency on: %v", err)
	}
	t.Setenv("HTTP_IDEMPOTENCY", "false")
	if _, err := LoadSettings(); err != nil {
		t.Errorf("100 bytes with idempotency off: %v", err)
	}
}
