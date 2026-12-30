package dovela

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/rt"
)

func withIdempotencyCap(n int64) Option { return func(s *settings) { s.idemMaxBytes = n } }

// The copies that the store keeps take their room from the share of the
// endpoints with extended limits: clients that do not read those responses
// leave the other half of the budget to every other endpoint.
func TestStoredCopiesOfExtendedRoutesStayInTheShare(t *testing.T) {
	big := jsonEndpoint("big", &model.Limits{TimeoutMS: 60_000, WriteTimeoutMS: 3_600_000}, func(w http.ResponseWriter, r *http.Request) error {
		return rt.WriteResponse(w, 200, 0, http.Header{}, shelfBody{Text: noise(2<<20 - shelfExtra)})
	})
	srv := limitsServer(t, []limitedEndpoint{big, jsonEndpoint("plain", nil, nil)}, withMaxBodyBytes(1<<20), withResponseBudget(0),
		withMemory(memoryConfig{bodyMemory: 8 << 20}), WithIdempotency(nil, 0), withIdempotencyCap(2<<20))
	var wg sync.WaitGroup
	var clients []*slowWriter
	for i := range 2 {
		w := newSlowWriter()
		clients = append(clients, w)
		req := httptest.NewRequest("POST", "/big", strings.NewReader(noteOf(3)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", strconv.Itoa(i))
		wg.Go(func() { srv.Handler().ServeHTTP(w, req) })
		<-w.started
	}
	if all, share := inUse(srv.bodies), inUse(srv.extendedBodies); all != share || all == 0 || share > srv.extendedBodies.max {
		t.Errorf("the clients hold %d bytes of the budget and %d of the share", all, share)
	}
	if p := sendBody(srv.Handler(), "/plain", "application/json", noteOf(1000), true); p.Code != 200 {
		t.Errorf("an ordinary body got %d", p.Code)
	}
	for _, w := range clients {
		close(w.release)
	}
	wg.Wait()
	if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
		t.Error("room was not given back")
	}
}

// A file that a raised cap lets the store keep is handed over after its
// response is stored, whatever its size: a slow sink does not outlive the
// claim, and a retry does not run the operation again.
func TestInvokedFileOverOneMiBIsStoredFirst(t *testing.T) {
	var runs atomic.Int64
	file := limitedEndpoint{model.Endpoint{ID: "file", Method: "POST", Path: "/file", FileTypes: []string{"text/csv"}}, func(w http.ResponseWriter, r *http.Request) error {
		runs.Add(1)
		return ServeFile(w, r, 200, 0, nil, File{Name: "a.csv", ContentType: "text/csv", Data: make([]byte, 2<<20)}, "text/csv")
	}}
	srv := limitsServer(t, []limitedEndpoint{file}, withMemory(memoryConfig{bodyMemory: 32 << 20}), WithIdempotency(nil, 0), withIdempotencyCap(8<<20),
		withTimeouts(requestTimeouts{ReadHeader: time.Second, Read: time.Second, Handler: 300 * time.Millisecond, Write: 600 * time.Millisecond, Idle: time.Second, Shutdown: time.Second}))
	call := func(sink func(http.Header, File) error) *Result {
		res, err := srv.Invoke(t.Context(), Call{Operation: "file", Header: http.Header{"Idempotency-Key": {"k"}}, FileSink: sink})
		if err != nil {
			t.Error(err)
			return &Result{}
		}
		return res
	}
	var retry *Result
	var got int
	call(func(_ http.Header, f File) error {
		retry = call(func(_ http.Header, f File) error { got = len(f.Data); return nil })
		return nil
	})
	if runs.Load() != 1 || retry.Status != 200 || retry.Header.Get("Idempotent-Replayed") != "true" || got != 2<<20 {
		t.Errorf("the retry got %d with %d bytes, replayed %q; the operation ran %d times", retry.Status, got, retry.Header.Get("Idempotent-Replayed"), runs.Load())
	}
	if n := inUse(srv.bodies); n != 0 {
		t.Errorf("%d bytes are still taken", n)
	}
}
