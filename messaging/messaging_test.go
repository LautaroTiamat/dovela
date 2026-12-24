package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

const apiKey = "messaging-test-api-key-0123456789"

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// memStore is an outbox in memory.
type memStore struct {
	mu       sync.Mutex
	rows     []*memRow
	claimErr error
	sentErr  error
	purged   []time.Time
}

type memRow struct {
	Pending
	owner     string
	lockedTo  time.Time
	available time.Time
	sent      time.Time
	lastError string
}

func (s *memStore) Add(_ context.Context, msgs ...Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range msgs {
		s.rows = append(s.rows, &memRow{Pending: Pending{Message: m}})
	}
	return nil
}

func (s *memStore) Claim(_ context.Context, owner string, limit int, lease time.Duration) ([]Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimErr != nil {
		return nil, s.claimErr
	}
	now := time.Now()
	var out []Pending
	for _, r := range s.rows {
		if len(out) == limit {
			break
		}
		if !r.sent.IsZero() || r.available.After(now) || r.lockedTo.After(now) {
			continue
		}
		r.owner, r.lockedTo = owner, now.Add(lease)
		r.Attempts++
		out = append(out, r.Pending)
	}
	return out, nil
}

func (s *memStore) Sent(_ context.Context, owner string, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sentErr != nil {
		return s.sentErr
	}
	for _, r := range s.rows {
		if r.owner == owner && slices.Contains(ids, r.ID) {
			r.sent, r.owner, r.lockedTo = time.Now(), "", time.Time{}
		}
	}
	return nil
}

func (s *memStore) Retry(_ context.Context, owner, id string, at time.Time, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rows {
		if r.owner == owner && r.ID == id {
			r.available, r.owner, r.lockedTo, r.lastError = at, "", time.Time{}, reason
			return nil
		}
	}
	return errors.New("not held")
}

func (s *memStore) Purge(_ context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purged = append(s.purged, before)
	var n int64
	kept := s.rows[:0]
	for _, r := range s.rows {
		if !r.sent.IsZero() && r.sent.Before(before) {
			n++
			continue
		}
		kept = append(kept, r)
	}
	s.rows = kept
	return n, nil
}

func (s *memStore) row(i int) memRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.rows[i]
}

// memBroker records published messages and fails the first fails calls.
type memBroker struct {
	mu        sync.Mutex
	published []Message
	fails     int
	handler   Handler
	group     string
	topics    []string
	subErr    error
}

func (b *memBroker) Publish(_ context.Context, msgs ...Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fails > 0 {
		b.fails--
		return errors.New("broker down")
	}
	b.published = append(b.published, msgs...)
	return nil
}

func (b *memBroker) Subscribe(ctx context.Context, group string, topics []string, h Handler) error {
	b.mu.Lock()
	b.group, b.topics, b.handler = group, topics, h
	err := b.subErr
	b.mu.Unlock()
	if err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func (b *memBroker) deliver(ctx context.Context, d Delivery) error {
	b.mu.Lock()
	h := b.handler
	b.mu.Unlock()
	return h(ctx, d)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for range 300 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestNewID(t *testing.T) {
	seen := map[string]bool{}
	prev := ""
	for range 1000 {
		id := NewID()
		if len(id) != 36 || id[14] != '7' || !strings.ContainsAny(id[19:20], "89ab") || seen[id] {
			t.Fatalf("id %s", id)
		}
		if id[:13] < prev[:min(13, len(prev))] {
			t.Fatalf("ids not ordered by time: %s after %s", id, prev)
		}
		seen[id], prev = true, id
	}
}

func TestNewMessageAndPermanent(t *testing.T) {
	m, err := NewMessage("books.sold", map[string]int{"id": 7})
	if err != nil || m.Topic != "books.sold" || string(m.Payload) != `{"id":7}` || m.ID == "" || m.Time.IsZero() {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := NewMessage("x", make(chan int)); err == nil {
		t.Fatal("a channel encoded")
	}
	base := errors.New("bad")
	p := Permanent(base)
	if !IsPermanent(p) || !errors.Is(p, base) || p.Error() != "bad" || IsPermanent(base) || Permanent(nil) != nil {
		t.Fatal("Permanent")
	}
	if !IsPermanent(errors.Join(errors.New("x"), p)) {
		t.Fatal("wrapped Permanent")
	}
}

func TestOutbox(t *testing.T) {
	store := &memStore{}
	ob := NewOutbox(store)
	if err := ob.Publish(t.Context()); err != nil || len(store.rows) != 0 {
		t.Fatal("empty publish")
	}
	if err := ob.Publish(t.Context(), Message{}); err == nil {
		t.Fatal("message without topic stored")
	}
	headers := map[string]string{"k": "v"}
	if err := ob.Publish(t.Context(), Message{Topic: "a", Headers: headers}, Message{Topic: "b", ID: "fixed", Time: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	a, b := store.row(0), store.row(1)
	if a.ID == "" || a.Time.IsZero() || a.Headers["X-Request-Id"] != "" || b.ID != "fixed" || !b.Time.Equal(time.Unix(1, 0)) {
		t.Fatalf("%+v %+v", a, b)
	}

	// Within a request, the request ID goes with the message; the caller's
	// headers are not changed.
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: testRoutes(nil, ob)}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/orders", strings.NewReader(`{}`))
	req.Header.Set("X-Request-Id", "req-1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if c := store.row(2); c.Topic != "orders.placed" || c.Headers["X-Request-Id"] != "req-1" || c.Headers["k"] != "v" {
		t.Fatalf("%+v", c)
	}
	if _, set := headers["X-Request-Id"]; set {
		t.Fatal("the caller's headers changed")
	}
}

func TestRelay(t *testing.T) {
	store := &memStore{}
	broker := &memBroker{fails: 1}
	r := NewRelay(store, broker, RelaySettings{Batch: 2, MaxBackoff: time.Second, Retention: 168 * time.Hour}, WithRelayLogger(quiet()))
	ob := NewOutbox(store)
	for _, topic := range []string{"a", "b", "c"} {
		if err := ob.Publish(t.Context(), Message{Topic: topic}); err != nil {
			t.Fatal(err)
		}
	}
	// The broker is down: the batch is released for later, and Flush
	// reports why.
	n, err := r.Flush(t.Context())
	if n != 2 || err == nil || !strings.Contains(err.Error(), "broker down") || len(broker.published) != 0 {
		t.Fatalf("flush: %d %v", n, err)
	}
	if a := store.row(0); a.lastError != "broker down" || !a.available.After(time.Now()) || a.Attempts != 1 || a.owner != "" {
		t.Fatalf("row: %+v", a)
	}
	// The third message is still due; the first two wait for their backoff.
	if n, err := r.Flush(t.Context()); n != 1 || err != nil || len(broker.published) != 1 || broker.published[0].Topic != "c" {
		t.Fatalf("second flush: %d %v %v", n, err, broker.published)
	}
	if store.row(2).sent.IsZero() {
		t.Fatal("not marked sent")
	}
	// Retention purges once an hour.
	if len(store.purged) != 1 || time.Since(store.purged[0]) < 167*time.Hour {
		t.Fatalf("purged %v", store.purged)
	}
	// Errors of the store.
	store.claimErr = errors.New("db down")
	if _, err := r.Flush(t.Context()); err == nil {
		t.Fatal("claim error hidden")
	}
	store.claimErr = nil
	store.mu.Lock()
	for _, row := range store.rows {
		row.available = time.Time{}
	}
	store.mu.Unlock()
	store.sentErr = errors.New("db down")
	if n, err := r.Flush(t.Context()); n != 2 || err == nil {
		t.Fatalf("sent error: %d %v", n, err)
	}
}

func TestRelayServe(t *testing.T) {
	store := &memStore{}
	broker := &memBroker{}
	r := NewRelay(store, broker, RelaySettings{Interval: 10 * time.Millisecond, Batch: 1, Retention: -1})
	if r.Name() != "outbox" {
		t.Fatal(r.Name())
	}
	done := make(chan error, 1)
	go func() { done <- r.Serve(t.Context(), nil) }()
	ob := NewOutbox(store)
	for range 3 {
		_ = ob.Publish(t.Context(), Message{Topic: "t"})
	}
	waitFor(t, func() bool {
		broker.mu.Lock()
		defer broker.mu.Unlock()
		return len(broker.published) == 3
	})
	if err := r.Serve(t.Context(), nil); err == nil {
		t.Fatal("served twice")
	}
	// A claim error is logged, not fatal.
	store.mu.Lock()
	store.claimErr = errors.New("db down")
	store.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	if err := r.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := r.Serve(t.Context(), nil); err != nil {
		t.Fatal("serve after shutdown")
	}
	if store.purged != nil {
		t.Fatal("purged with retention off")
	}
	// Shutdown before Serve, and a shutdown that runs out of time.
	r2 := NewRelay(store, broker, RelaySettings{})
	if err := r2.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	r3 := NewRelay(store, &blockingBroker{}, RelaySettings{Interval: time.Millisecond}, WithRelayLogger(quiet()))
	store.mu.Lock()
	store.claimErr = nil
	store.rows = append(store.rows, &memRow{Pending: Pending{Message: Message{ID: "x", Topic: "t"}}})
	store.mu.Unlock()
	go func() { _ = r3.Serve(t.Context(), nil) }()
	waitFor(t, func() bool { r3.mu.Lock(); defer r3.mu.Unlock(); return r3.done != nil })
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := r3.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown: %v", err)
	}
}

// blockingBroker never answers.
type blockingBroker struct{}

func (blockingBroker) Publish(ctx context.Context, _ ...Message) error {
	<-ctx.Done()
	time.Sleep(time.Second)
	return ctx.Err()
}

func TestBackoffAndReason(t *testing.T) {
	r := NewRelay(nil, nil, RelaySettings{MaxBackoff: time.Minute})
	for attempts, limit := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 4: 8 * time.Second, 10: time.Minute, 100: time.Minute} {
		for range 50 {
			if d := r.backoff(attempts); d < limit/2 || d > limit {
				t.Fatalf("backoff(%d) = %v", attempts, d)
			}
		}
	}
	long := strings.Repeat("é", 400)
	if s := reason(errors.New(long)); len(s) > 500 || !strings.HasPrefix(long, s) {
		t.Fatalf("reason %d", len(s))
	}
	if reason(errors.New("short")) != "short" {
		t.Fatal("short reason")
	}
}

const testManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Billing", "version": "1.0.0", "module": "example.com/billing"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "invoices.watch", "method": "GET", "path": "/invoices/events", "summary": "Sends events.", "security": "none", "status": 200, "stream": true},
    {"id": "invoices.create", "method": "POST", "path": "/invoices", "summary": "Creates an invoice.", "security": "apikey", "status": 201,
     "body": {"go_type": "map", "schema": {"type": "object"}}},
    {"id": "invoices.cancel", "method": "DELETE", "path": "/invoices/{id}", "summary": "Cancels.", "security": "none", "status": 204,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true},
                {"name": "reason", "in": "query", "field": "Reason", "schema": {"type": "string"}},
                {"name": "X-Tenant", "in": "header", "field": "Tenant", "schema": {"type": "string"}}]},
    {"id": "orders.place", "method": "POST", "path": "/orders", "summary": "Places an order.", "security": "none", "status": 201,
     "body": {"go_type": "map", "schema": {"type": "object"}}}
  ]
}`

type seenCall struct {
	path, query, tenant, requestID, body string
	header                               http.Header
}

func testRoutes(seen chan<- seenCall, ob *Outbox) []dovela.Route {
	return []dovela.Route{
		{ID: "invoices.create", Method: "POST", Path: "/invoices", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			b, _ := io.ReadAll(r.Body)
			var in map[string]string
			_ = json.Unmarshal(b, &in)
			switch in["fail"] {
			case "retry":
				return fault.Unavailable("busy", "Busy.")
			case "bad":
				return fault.Invalid("invalid_input", "Bad.")
			case "off":
				return fault.NotImplemented("invoices_off", "Invoices are not offered here.")
			}
			if seen != nil {
				seen <- seenCall{body: string(b), requestID: r.Header.Get("X-Request-Id")}
			}
			w.WriteHeader(201)
			return nil
		}},
		{ID: "invoices.cancel", Method: "DELETE", Path: "/invoices/{id}", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			if seen != nil {
				b, _ := io.ReadAll(r.Body)
				seen <- seenCall{path: r.PathValue("id"), query: r.URL.Query().Get("reason"), tenant: r.Header.Get("X-Tenant"), body: string(b), header: r.Header.Clone()}
			}
			w.WriteHeader(204)
			return nil
		}},
		{ID: "orders.place", Method: "POST", Path: "/orders", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			if ob != nil {
				if err := ob.Publish(r.Context(), Message{Topic: "orders.placed", Headers: map[string]string{"k": "v"}}); err != nil {
					return err
				}
			}
			w.WriteHeader(201)
			return nil
		}},
	}
}

// memInbox remembers processed IDs.
type memInbox struct {
	mu   sync.Mutex
	done map[string]bool
}

func (in *memInbox) Once(ctx context.Context, consumer, id string, fn func(context.Context) error) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.done[consumer+"/"+id] {
		return nil
	}
	if err := fn(ctx); err != nil {
		return err
	}
	in.done[consumer+"/"+id] = true
	return nil
}

func TestConsumer(t *testing.T) {
	seen := make(chan seenCall, 10)
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: testRoutes(seen, nil)}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	broker := &memBroker{}
	inbox := &memInbox{done: map[string]bool{}}
	c, err := NewConsumer(broker, "billing", []Route{
		{Topic: "orders.placed", Operation: "invoices.create", Header: http.Header{"x-api-key": {apiKey}}},
		{Topic: "orders.cancelled", Operation: "invoices.cancel"},
	}, WithInbox(inbox), WithConsumerLogger(quiet()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Name() != "messaging" {
		t.Fatal(c.Name())
	}
	done := make(chan error, 1)
	go func() { done <- c.Serve(t.Context(), srv) }()
	waitFor(t, func() bool { broker.mu.Lock(); defer broker.mu.Unlock(); return broker.handler != nil })
	slices.Sort(broker.topics)
	if broker.group != "billing" || !slices.Equal(broker.topics, []string{"orders.cancelled", "orders.placed"}) {
		t.Fatalf("subscribed %s %v", broker.group, broker.topics)
	}
	ctx := t.Context()

	// The payload is the body; a message header cannot replace the
	// route's credentials.
	d := Delivery{Message: Message{ID: "m1", Topic: "orders.placed", Payload: []byte(`{"order":"7"}`), Headers: map[string]string{"X-Request-Id": "r-1", "X-Api-Key": "forged"}}, Attempt: 1}
	if err := broker.deliver(ctx, d); err != nil {
		t.Fatal(err)
	}
	if s := <-seen; s.body != `{"order":"7"}` || s.requestID != "r-1" {
		t.Fatalf("%+v", s)
	}
	// Delivered again: the inbox absorbs it.
	if err := broker.deliver(ctx, d); err != nil || len(seen) != 0 {
		t.Fatalf("duplicate ran: %v", err)
	}
	// Parameters come from headers; operations without a body get none.
	// Only declared header parameters and tracing headers reach the
	// operation: a message never brings credentials of its own.
	d = Delivery{Message: Message{ID: "m2", Topic: "orders.cancelled", Payload: []byte(`{"x":1}`), Headers: map[string]string{"id": "a/b", "reason": "late",
		"x-tenant": "acme", "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "Authorization": "Bearer forged",
		"X-Api-Key": "forged", "Cookie": "s=1", "X-Other": "x"}}}
	if err := broker.deliver(ctx, d); err != nil {
		t.Fatal(err)
	}
	if s := <-seen; s.path != "a/b" || s.query != "late" || s.tenant != "acme" || s.body != "" || s.header.Get("Traceparent") == "" ||
		s.header.Get("Authorization") != "" || s.header.Get("X-Api-Key") != "" || s.header.Get("Cookie") != "" || s.header.Get("X-Other") != "" {
		t.Fatalf("%+v", s)
	}
	// Failures: retryable, permanent, and a call that cannot be made.
	err = broker.deliver(ctx, Delivery{Message: Message{ID: "m3", Topic: "orders.placed", Payload: []byte(`{"fail":"retry"}`)}})
	if err == nil || IsPermanent(err) || !strings.Contains(err.Error(), "503 busy") {
		t.Fatalf("retryable: %v", err)
	}
	err = broker.deliver(ctx, Delivery{Message: Message{ID: "m4", Topic: "orders.placed", Payload: []byte(`{"fail":"bad"}`)}})
	if !IsPermanent(err) {
		t.Fatalf("permanent: %v", err)
	}
	// An operation that the deployment does not offer (501) is not retried.
	err = broker.deliver(ctx, Delivery{Message: Message{ID: "m4b", Topic: "orders.placed", Payload: []byte(`{"fail":"off"}`)}})
	if !IsPermanent(err) || !strings.Contains(err.Error(), "501 invoices_off") {
		t.Fatalf("not implemented: %v", err)
	}
	if err := broker.deliver(ctx, Delivery{Message: Message{ID: "m5", Topic: "orders.cancelled"}}); !IsPermanent(err) {
		t.Fatalf("no path parameter: %v", err)
	}
	if err := broker.deliver(ctx, Delivery{Message: Message{ID: "m6", Topic: "other"}}); !IsPermanent(err) {
		t.Fatalf("unknown topic: %v", err)
	}
	// Failed messages are not recorded in the inbox: they run again.
	if inbox.done["billing:invoices.create/m3"] {
		t.Fatal("failed message recorded")
	}

	if err := c.Serve(ctx, srv); err == nil {
		t.Fatal("served twice")
	}
	if err := c.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(ctx, srv); err != nil {
		t.Fatal("serve after shutdown")
	}
}

func TestConsumerErrors(t *testing.T) {
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: testRoutes(nil, nil)}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	broker := &memBroker{}
	for _, bad := range []struct {
		group  string
		routes []Route
	}{
		{"", []Route{{Topic: "a", Operation: "invoices.cancel"}}},
		{"g", nil},
		{"g", []Route{{Topic: "a"}}},
		{"g", []Route{{Topic: "a", Operation: "invoices.cancel"}, {Topic: "a", Operation: "invoices.create"}}},
	} {
		if _, err := NewConsumer(broker, bad.group, bad.routes); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	c, _ := NewConsumer(broker, "g", []Route{{Topic: "a", Operation: "nope"}})
	if err := c.Serve(t.Context(), srv); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown operation: %v", err)
	}
	c, _ = NewConsumer(broker, "g", []Route{{Topic: "a", Operation: "invoices.watch"}})
	if err := c.Serve(t.Context(), srv); err == nil || !strings.Contains(err.Error(), "stream of events") {
		t.Fatalf("stream operation: %v", err)
	}
	// A file goes to nobody: a route to an operation that answers with one is
	// refused at startup.
	files, err := dovela.New(dovela.App{Manifest: []byte(`{"schema": 1, "generator": "dovela test",
  "app": {"name": "Files", "version": "1.0.0", "module": "example.com/files"}, "security": {"api_key_header": "X-API-Key"},
  "endpoints": [{"id": "invoices.pdf", "method": "GET", "path": "/pdf", "summary": "A PDF.", "security": "none", "status": 200,
    "file_types": ["application/pdf"]}]}`), Routes: []dovela.Route{{ID: "invoices.pdf", Method: "GET", Path: "/pdf", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { t.Error("the file operation ran"); return nil }}}},
		append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	c, _ = NewConsumer(broker, "g", []Route{{Topic: "pdf", Operation: "invoices.pdf"}})
	if err := c.Serve(t.Context(), files); err == nil || !strings.Contains(err.Error(), "topic pdf routes to invoices.pdf, which answers with a file") {
		t.Fatalf("file operation: %v", err)
	}
	// Nor does a message carry an upload: a route to an operation that takes
	// one is refused at startup too.
	uploads, err := dovela.New(dovela.App{Manifest: []byte(`{"schema": 1, "generator": "dovela test",
  "app": {"name": "Uploads", "version": "1.0.0", "module": "example.com/uploads"}, "security": {"api_key_header": "X-API-Key"},
  "endpoints": [{"id": "books.import", "method": "POST", "path": "/import", "summary": "An import.", "security": "none", "status": 200,
    "upload_types": ["text/csv"]}]}`), Routes: []dovela.Route{{ID: "books.import", Method: "POST", Path: "/import", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { t.Error("the upload operation ran"); return nil }}}},
		append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	c, _ = NewConsumer(broker, "g", []Route{{Topic: "csv", Operation: "books.import"}})
	if err := c.Serve(t.Context(), uploads); err == nil || !strings.Contains(err.Error(), "topic csv routes to books.import, which takes a file as its body") {
		t.Fatalf("upload operation: %v", err)
	}
	// A failing subscription ends Serve with its error.
	broker.subErr = errors.New("broker down")
	c, _ = NewConsumer(broker, "g", []Route{{Topic: "a", Operation: "invoices.cancel"}})
	if err := c.Serve(t.Context(), srv); err == nil || err.Error() != "broker down" {
		t.Fatalf("subscribe error: %v", err)
	}
	// Shutdown before Serve, and a shutdown that runs out of time.
	c, _ = NewConsumer(broker, "g", []Route{{Topic: "a", Operation: "invoices.cancel"}})
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	stuck := &stuckBroker{entered: make(chan struct{})}
	c, _ = NewConsumer(stuck, "g", []Route{{Topic: "a", Operation: "invoices.cancel"}})
	go func() { _ = c.Serve(context.Background(), srv) }()
	<-stuck.entered
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := c.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown: %v", err)
	}
	if !retryable(408) || !retryable(429) || !retryable(500) || !retryable(502) || !retryable(503) || retryable(404) || retryable(409) || retryable(501) {
		t.Fatal("retryable")
	}
}

// stuckBroker ignores cancellation for a while.
type stuckBroker struct{ entered chan struct{} }

func (*stuckBroker) Publish(context.Context, ...Message) error { return nil }

func (s *stuckBroker) Subscribe(ctx context.Context, _ string, _ []string, _ Handler) error {
	close(s.entered)
	<-ctx.Done()
	time.Sleep(200 * time.Millisecond)
	return nil
}

// TestRelayBacksOffWhileTheBrokerIsDown checks that a broker outage does not
// turn the relay into a loop on the database: each failure in a row waits
// longer, even when the batch was full.
func TestRelayBacksOffWhileTheBrokerIsDown(t *testing.T) {
	store := &memStore{}
	for i := range 1000 {
		m, _ := NewMessage("orders.placed", i)
		_ = store.Add(t.Context(), m)
	}
	const down = 1 << 30
	broker := &memBroker{fails: down}
	relay := NewRelay(store, broker, RelaySettings{Interval: 20 * time.Millisecond, Batch: 10, MaxBackoff: time.Second}, WithRelayLogger(quiet()))
	done := make(chan error, 1)
	go func() { done <- relay.Serve(context.Background(), nil) }()
	time.Sleep(400 * time.Millisecond)
	if err := relay.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done
	broker.mu.Lock()
	attempts := down - broker.fails
	broker.mu.Unlock()
	// Waits of 40, 80, 160 and 320 ms: about 4 attempts, not hundreds.
	if attempts < 2 || attempts > 6 {
		t.Fatalf("%d publish attempts in 400ms", attempts)
	}
	// Flush reports the failure.
	if _, err := relay.Flush(t.Context()); err == nil || !strings.Contains(err.Error(), "broker down") {
		t.Fatalf("flush: %v", err)
	}
}

// downStore is a Store whose database is down.
type downStore struct {
	Store
	claims atomic.Int32
}

func (s *downStore) Claim(context.Context, string, int, time.Duration) ([]Pending, error) {
	s.claims.Add(1)
	return nil, errors.New("down")
}

// The pauses after failures in a row never overflow, however long the interval.
func TestRelayPausesWithALongInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &downStore{}
		r := NewRelay(store, &memBroker{},
			RelaySettings{Interval: 5 * time.Hour, MaxBackoff: 6 * time.Hour, Retention: -1}, WithRelayLogger(quiet()))
		ctx, cancel := context.WithTimeout(t.Context(), 30*24*time.Hour)
		defer cancel()
		_ = r.Serve(ctx, nil)
		if n := store.claims.Load(); n < 100 || n > 150 {
			t.Errorf("%d claims in 30 days, want one every 6 hours", n)
		}
	})
}
