package dovela

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
)

func maxBody(n int64) *model.Limits { return &model.Limits{MaxBodyBytes: n} }

// patient are limits that make an endpoint extended without a larger body:
// its body may take longer than the server gives every body.
func patient() *model.Limits { return &model.Limits{TimeoutMS: 60_000, ReadTimeoutMS: 60_000} }

func fileEndpoint(id string, l *model.Limits) limitedEndpoint {
	return limitedEndpoint{model.Endpoint{ID: id, Method: http.MethodGet, Path: "/" + id, FileTypes: []string{"text/csv"}, Limits: l},
		func(w http.ResponseWriter, r *http.Request) error {
			n, _ := strconv.Atoi(r.URL.Query().Get("n"))
			return ServeFile(w, r, http.StatusOK, 0, nil, File{ContentType: "text/csv", Data: make([]byte, n)}, "text/csv")
		}}
}

// inUse is what b holds at this moment.
func inUse(b *bodyBudget) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// eventually waits for ok, and fails the test when it does not come.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
	}
}

// noteWith is the JSON of a note, size bytes long, whose text starts with
// prefix.
func noteWith(prefix string, size int) string {
	return `{"text":"` + prefix + strings.Repeat("a", size-len(prefix)-len(`{"text":""}`)) + `"}`
}

// held is a handler that reads a note and then keeps its request open: until
// release is closed when the text starts with "hold", until its client
// leaves when it starts with "wait". It panics for a text that starts with
// "panic".
func held(release <-chan struct{}) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		var n struct {
			Text string `json:"text"`
		}
		if err := rt.DecodeJSON(r, &n); err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(n.Text, "hold"):
			<-release
		case strings.HasPrefix(n.Text, "wait"):
			<-r.Context().Done()
			return r.Context().Err()
		case strings.HasPrefix(n.Text, "panic"):
			panic("kaboom")
		}
		_, err := io.WriteString(w, strconv.Itoa(len(n.Text)))
		return err
	}
}

// stalledWriter is a client that does not read its response until open is
// closed.
type stalledWriter struct {
	*httptest.ResponseRecorder
	open <-chan struct{}
}

func (s *stalledWriter) Write(p []byte) (int, error) {
	<-s.open
	return s.ResponseRecorder.Write(p)
}

// An endpoint with a higher body limit takes larger bodies than the server
// does, a JSON body or a file, and every other endpoint keeps the limit of
// the server.
func TestEndpointBodyLimitHigher(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{
		jsonEndpoint("big", maxBody(64<<10), nil), uploadEndpoint("file", maxBody(64<<10), nil), jsonEndpoint("small", nil, nil), uploadEndpoint("csv", nil, nil),
	}, withMaxBodyBytes(1<<10), withMemory(memoryConfig{bodyMemory: 128 << 10}))
	h := srv.Handler()
	for _, sized := range []bool{true, false} {
		if w := sendBody(h, "/big", "application/json", noteWith("", 32<<10), sized); w.Code != http.StatusOK || w.Body.String() != strconv.Itoa(32<<10-11) {
			t.Errorf("sized %v: a JSON body of 32 KiB: %d %s", sized, w.Code, w.Body)
		}
		if w := sendBody(h, "/big", "application/json", noteWith("", 64<<10), sized); w.Code != http.StatusOK {
			t.Errorf("sized %v: a JSON body at the limit: %d %s", sized, w.Code, w.Body)
		}
		if w := sendBody(h, "/file", "text/csv", strings.Repeat("x", 32<<10), sized); w.Code != http.StatusOK || w.Body.String() != strconv.Itoa(32<<10) {
			t.Errorf("sized %v: a file of 32 KiB: %d %s", sized, w.Code, w.Body)
		}
		for target, body := range map[string]string{"/big": noteWith("", 65<<10), "/file": strings.Repeat("x", 65<<10), "/small": noteWith("", 2<<10), "/csv": strings.Repeat("x", 2<<10)} {
			ct := "application/json"
			if target == "/file" || target == "/csv" {
				ct = "text/csv"
			}
			if w := sendBody(h, target, ct, body, sized); w.Code != http.StatusRequestEntityTooLarge || codeOf(w) != "body_too_large" || w.Header().Get("Connection") != "close" {
				t.Errorf("sized %v: %d bytes to %s: %d %s", sized, len(body), target, w.Code, w.Body)
			}
		}
		if w := sendBody(h, "/small", "application/json", noteWith("", 1<<10), sized); w.Code != http.StatusOK {
			t.Errorf("sized %v: the limit of the server: %d %s", sized, w.Code, w.Body)
		}
	}
	if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
		t.Errorf("room held after the requests: %d and %d", inUse(srv.bodies), inUse(srv.extendedBodies))
	}
}

// An event stream that is opened with a body reads it under the limit of its
// endpoint, before the stream starts.
func TestEndpointBodyLimitStream(t *testing.T) {
	t.Parallel()
	watch := func(w http.ResponseWriter, r *http.Request) error {
		var n struct {
			Text string `json:"text"`
		}
		if err := rt.DecodeJSON(r, &n); err != nil {
			return err
		}
		return ServeEvents(w, r, live.Events[item](func(yield func(live.Event[item], error) bool) {
			yield(live.Event[item]{ID: "1", Data: item{N: len(n.Text)}}, nil)
		}))
	}
	stream := func(id string, l *model.Limits) limitedEndpoint {
		e := jsonEndpoint(id, l, watch)
		e.Stream = true
		return e
	}
	srv := limitsServer(t, []limitedEndpoint{stream("wide", maxBody(64<<10)), stream("narrow", maxBody(16)), stream("plain", nil)},
		withMaxBodyBytes(1<<10), withMemory(memoryConfig{bodyMemory: 128 << 10}))
	h := srv.Handler()
	for _, c := range []struct {
		target string
		size   int
		status int
	}{
		{"/wide", 32 << 10, http.StatusOK}, {"/wide", 65 << 10, http.StatusRequestEntityTooLarge},
		{"/narrow", 16, http.StatusOK}, {"/narrow", 17, http.StatusRequestEntityTooLarge},
		{"/plain", 1 << 10, http.StatusOK}, {"/plain", 2 << 10, http.StatusRequestEntityTooLarge},
	} {
		for _, sized := range []bool{true, false} {
			w := sendBody(h, c.target, "application/json", noteWith("", c.size), sized)
			if w.Code != c.status {
				t.Errorf("sized %v: %d bytes to %s: %d %s, want %d", sized, c.size, c.target, w.Code, w.Body, c.status)
				continue
			}
			if c.status == http.StatusOK && (!strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(w.Body.String(), fmt.Sprintf(`{"n":%d`, c.size-11))) {
				t.Errorf("sized %v: %d bytes to %s: not the stream of the endpoint: %s %s", sized, c.size, c.target, w.Header().Get("Content-Type"), w.Body)
			}
			if c.status != http.StatusOK && codeOf(w) != "body_too_large" {
				t.Errorf("sized %v: %d bytes to %s: %s", sized, c.size, c.target, w.Body)
			}
		}
	}
	if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
		t.Errorf("room held after the streams: %d and %d", inUse(srv.bodies), inUse(srv.extendedBodies))
	}
}

// A lower limit needs no budget and only tightens.
func TestEndpointBodyLimitLower(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("tiny", maxBody(16), nil), jsonEndpoint("notes", nil, nil)})
	if srv.bodies != nil || srv.extendedBodies != nil {
		t.Fatal("a lower limit made a budget")
	}
	h := srv.Handler()
	for _, sized := range []bool{true, false} {
		if w := sendBody(h, "/tiny", "application/json", noteWith("", 16), sized); w.Code != http.StatusOK || w.Body.String() != "5" {
			t.Errorf("sized %v: 16 bytes: %d %s", sized, w.Code, w.Body)
		}
		if w := sendBody(h, "/tiny", "application/json", noteWith("", 17), sized); w.Code != http.StatusRequestEntityTooLarge || codeOf(w) != "body_too_large" {
			t.Errorf("sized %v: 17 bytes: %d %s", sized, w.Code, w.Body)
		}
		if w := sendBody(h, "/notes", "application/json", noteWith("", 17), sized); w.Code != http.StatusOK {
			t.Errorf("sized %v: another endpoint: %d %s", sized, w.Code, w.Body)
		}
	}
}

// The limit of the endpoint is the limit of its body through Server.Invoke
// as well, where the body is already in memory.
func TestEndpointBodyLimitInvoke(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("big", maxBody(64<<10), nil), jsonEndpoint("tiny", maxBody(16), nil), jsonEndpoint("notes", nil, nil)},
		withMaxBodyBytes(1<<10), withMemory(memoryConfig{bodyMemory: 128 << 10}))
	for _, c := range []struct {
		op   string
		size int
		want int
	}{{"big", 32 << 10, 200}, {"big", 64 << 10, 200}, {"big", 64<<10 + 1, 413}, {"tiny", 16, 200}, {"tiny", 17, 413}, {"notes", 1 << 10, 200}, {"notes", 1<<10 + 1, 413}} {
		res, err := srv.Invoke(context.Background(), Call{Operation: c.op, Body: []byte(noteWith("", c.size)), Transport: "test"})
		if err != nil || res.Status != c.want || c.want == 413 && problemCode(string(res.Body)) != "body_too_large" {
			t.Errorf("%s with %d bytes: %+v, %v, want %d", c.op, c.size, res, err, c.want)
		}
	}
	if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
		t.Errorf("room held after the calls: %d and %d", inUse(srv.bodies), inUse(srv.extendedBodies))
	}
}

// The requests that the documentation sends, and simulations, read their
// body under the limit of the endpoint too.
func TestEndpointBodyLimitDocs(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("big", maxBody(64<<10), nil), jsonEndpoint("tiny", maxBody(16), nil)},
		withMaxBodyBytes(1<<10), withMemory(memoryConfig{bodyMemory: 128 << 10}), WithSimulator(&rollbackSim{}))
	simulate, sendDocs := srv.simulationFunc(), srv.sendFunc()
	for _, c := range []struct {
		op   string
		size int
		want int
	}{{"big", 32 << 10, 200}, {"big", 64<<10 + 1, 413}, {"tiny", 16, 200}, {"tiny", 17, 413}} {
		req := sim.Request{Body: json.RawMessage(noteWith("", c.size))}
		if res, err := simulate(context.Background(), c.op, req); err != nil || res.Status != c.want {
			t.Errorf("simulated, %s with %d bytes: %+v, %v, want %d", c.op, c.size, res, err, c.want)
		}
		if res, err := sendDocs(httptest.NewRequest("POST", "/_dovela/send", nil), c.op, req); err != nil || res.Status != c.want {
			t.Errorf("sent, %s with %d bytes: %+v, %v, want %d", c.op, c.size, res, err, c.want)
		}
	}
}

// A body limit over the limit of the server never runs without a body
// budget: New says which setting gives one.
func TestEndpointLimitNeedsBudget(t *testing.T) {
	t.Parallel()
	app := limitsApp(t, jsonEndpoint("notes.create", nil, nil), uploadEndpoint("avatars.put", maxBody(5<<20), nil), uploadEndpoint("imports.create", maxBody(200<<20), nil))
	_, err := New(app, quiet())
	const want = "dovela: endpoint imports.create takes bodies of up to 209715200 bytes (//dovela:maxbody), more than HTTP_MAX_BODY_BYTES (1048576): that needs a body budget; set HTTP_BODY_MEMORY to 419430400 or more, or MEMORY_LIMIT"
	if err == nil || err.Error() != want {
		t.Errorf("New: %v\nwant %s", err, want)
	}
	// Longer deadlines alone do not need one: without a budget there is no
	// room that time could exhaust.
	srv, err := New(limitsApp(t, jsonEndpoint("imports.create", patient(), nil), plainEndpoint("reports.export", ms(300_000), untilDone)), quiet())
	if err != nil || srv.bodies != nil || srv.extendedBodies != nil {
		t.Errorf("longer deadlines without a budget: %v", err)
	}
	// Nor does a limit raised to the limit of the server or under it.
	if _, err := New(limitsApp(t, uploadEndpoint("avatars.put", maxBody(1<<20), nil)), quiet()); err != nil {
		t.Errorf("a limit at the limit of the server: %v", err)
	}
}

// The body budget must hold twice the largest body of an endpoint with
// extended limits, whether the operator set it or it comes from the memory
// limit. The directive never raises it.
func TestBodyBudgetTwiceEndpointLimit(t *testing.T) {
	t.Parallel()
	const limit = 200 << 20
	app := limitsApp(t, uploadEndpoint("imports.create", maxBody(limit), nil), jsonEndpoint("notes.create", maxBody(4096), nil))
	refused := func(budget int64, note string) string {
		return "dovela: endpoint imports.create holds bodies of up to 209715200 bytes: the body budget must be at least twice that (419430400) and is " +
			strconv.FormatInt(budget, 10) + note + "; raise HTTP_BODY_MEMORY or MEMORY_LIMIT, or lower the limits of the endpoint"
	}
	for _, budget := range []int64{limit, 2*limit - 1} {
		if _, err := New(app, quiet(), withMemory(memoryConfig{bodyMemory: budget})); err == nil || err.Error() != refused(budget, "") {
			t.Errorf("a budget of %d: %v\nwant %s", budget, err, refused(budget, ""))
		}
	}
	srv, err := New(app, quiet(), withMemory(memoryConfig{bodyMemory: 2 * limit}))
	if err != nil || srv.bodies.max != 2*limit || srv.extendedBodies == nil || srv.extendedBodies.max != limit {
		t.Fatalf("a budget of twice the limit: %v", err)
	}

	// The automatic budget, an eighth of the memory limit, is held to the
	// same rule and stays what it is.
	_, err = New(app, quiet(), withMemory(memoryConfig{guard: true, limit: 512 << 20}))
	if want := refused(64<<20, " (an eighth of the memory limit)"); err == nil || err.Error() != want {
		t.Errorf("a memory limit of 512 MiB: %v\nwant %s", err, want)
	}
	srv, err = New(app, quiet(), withMemory(memoryConfig{guard: true, limit: 3200 << 20}))
	if err != nil || srv.mem.body != 400<<20 || srv.extendedBodies.max != 200<<20 {
		t.Errorf("a memory limit of 3200 MiB: %v", err)
	}

	// An endpoint that only extends its deadlines holds bodies of the limit
	// of the server: a budget that cannot hold two of them is refused too.
	slow := limitsApp(t, jsonEndpoint("imports.create", patient(), nil))
	_, err = New(slow, quiet(), withMemory(memoryConfig{bodyMemory: 1 << 20}))
	const want = "dovela: endpoint imports.create holds bodies of up to 1048576 bytes: the body budget must be at least twice that (2097152) and is 1048576; raise HTTP_BODY_MEMORY or MEMORY_LIMIT, or lower the limits of the endpoint"
	if err == nil || err.Error() != want {
		t.Errorf("deadlines with a budget of one body: %v\nwant %s", err, want)
	}
	if srv, err = New(slow, quiet(), withMemory(memoryConfig{bodyMemory: 2 << 20})); err != nil || srv.extendedBodies.max != 1<<20 {
		t.Errorf("deadlines with a budget of two bodies: %v", err)
	}
	// With a lower body limit of its own, that is the body it holds.
	lower := limitsApp(t, jsonEndpoint("imports.create", &model.Limits{TimeoutMS: 60_000, ReadTimeoutMS: 60_000, MaxBodyBytes: 4096}, nil))
	if srv, err = New(lower, quiet(), withMaxBodyBytes(8192), withMemory(memoryConfig{bodyMemory: 8192})); err != nil || srv.extendedBodies.max != 4096 {
		t.Errorf("a lower limit with longer deadlines: %v", err)
	}
	// An endpoint that answers with files and reads no body holds none.
	if srv, err = New(limitsApp(t, fileEndpoint("reports.export", ms(300_000))), quiet(), withMemory(memoryConfig{bodyMemory: 1 << 20})); err != nil || srv.extendedBodies.max != 512<<10 {
		t.Errorf("files with a longer timeout: %v", err)
	}
}

// withoutKeys is e with //dovela:noidempotency.
func withoutKeys(e limitedEndpoint) limitedEndpoint {
	e.NoIdempotency = true
	return e
}

func TestLargestBodyLimit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		eps    []limitedEndpoint
		id     string
		bytes  int64
		raised bool
	}{
		// The idempotency check reads the body of a POST or PATCH, bound or
		// not: with it, such an endpoint holds a body of the server's limit.
		{"idempotent: a longer timeout on a POST without a body", []limitedEndpoint{bodiless("a", http.MethodPost, ms(300_000))}, "a", 1 << 20, false},
		{"idempotent: a longer timeout on a PATCH without a body", []limitedEndpoint{bodiless("a", http.MethodPatch, ms(300_000))}, "a", 1 << 20, false},
		{"idempotent: a longer timeout on a PUT without a body", []limitedEndpoint{bodiless("a", http.MethodPut, ms(300_000))}, "", 0, false},
		{"idempotent: a longer timeout on a GET", []limitedEndpoint{plainEndpoint("a", ms(300_000), untilDone)}, "", 0, false},
		{"idempotent: a POST that ignores the key", []limitedEndpoint{withoutKeys(bodiless("a", http.MethodPost, ms(300_000)))}, "", 0, false},
		{"idempotent: a POST without limits", []limitedEndpoint{bodiless("a", http.MethodPost, nil)}, "", 0, false},
		{"idempotent: next to a raised body", []limitedEndpoint{bodiless("a", http.MethodPost, ms(300_000)), uploadEndpoint("b", maxBody(8<<20), nil)}, "b", 8 << 20, true},
		{"a longer timeout on a POST without a body", []limitedEndpoint{bodiless("a", http.MethodPost, ms(300_000))}, "", 0, false},
		{"no limits", []limitedEndpoint{jsonEndpoint("a", nil, nil)}, "", 0, false},
		{"only lower", []limitedEndpoint{jsonEndpoint("a", maxBody(4096), nil)}, "", 0, false},
		{"a longer timeout without a body", []limitedEndpoint{plainEndpoint("a", ms(300_000), untilDone)}, "", 0, false},
		{"longer deadlines", []limitedEndpoint{jsonEndpoint("a", patient(), nil), jsonEndpoint("b", nil, nil)}, "a", 1 << 20, false},
		{"raised", []limitedEndpoint{jsonEndpoint("a", patient(), nil), uploadEndpoint("b", maxBody(8<<20), nil), uploadEndpoint("c", maxBody(2<<20), nil)}, "b", 8 << 20, true},
		{"lower and extended", []limitedEndpoint{jsonEndpoint("a", &model.Limits{TimeoutMS: 60_000, ReadTimeoutMS: 60_000, MaxBodyBytes: 4096}, nil)}, "a", 4096, false},
	} {
		opts := []Option{withMemory(memoryConfig{bodyMemory: 64 << 20})}
		if strings.HasPrefix(c.name, "idempotent: ") {
			opts = append(opts, WithIdempotency(nil, 0))
		}
		srv := limitsServer(t, c.eps, opts...)
		if id, bytes, raised := srv.largestBodyLimit(srv.manifest); id != c.id || bytes != c.bytes || raised != c.raised {
			t.Errorf("%s: %q, %d, %v", c.name, id, bytes, raised)
		}
		if extended := c.name != "no limits" && c.name != "only lower" && c.name != "idempotent: a POST without limits"; (srv.extendedBodies != nil) != extended {
			t.Errorf("%s: a share of the budget: %v", c.name, srv.extendedBodies != nil)
		}
	}
}

// The memory plan of a server does not depend on the limits of its
// endpoints: a raised body limit is covered by the budget there is.
func TestAutomaticBodyBudgetNotRaised(t *testing.T) {
	t.Parallel()
	memory := withMemory(memoryConfig{guard: true, limit: 32 << 30})
	with, err := New(limitsApp(t, uploadEndpoint("imports.create", maxBody(1<<30), nil)), quiet(), memory)
	if err != nil {
		t.Fatal(err)
	}
	without, err := New(limitsApp(t, uploadEndpoint("imports.create", nil, nil)), quiet(), memory)
	if err != nil {
		t.Fatal(err)
	}
	a, b := with.mem, without.mem
	if a.limit != b.limit || a.source != b.source || a.goLimit != b.goLimit || a.conns != b.conns || a.body != b.body || a.socket != b.socket {
		t.Errorf("the plan with a raised limit is %+v, without %+v", a, b)
	}
	if a.body != 4<<30 || with.bodies.max != 4<<30 || without.extendedBodies != nil || with.extendedBodies.max != 2<<30 {
		t.Errorf("the budget is %d", a.body)
	}
	if with.settings.streams.max != without.settings.streams.max || with.settings.maxBodyBytes != without.settings.maxBodyBytes {
		t.Error("the settings changed with the limit")
	}
}

// Endpoints with extended limits share half of the body budget: requests
// that stall on them fill that half and no more, and every other endpoint
// keeps the rest. The same holds for the files they answer with. All the
// room comes back, also after a panic and after a client that left.
func TestExtendedShare(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	release := make(chan struct{})
	srv := limitsServer(t, []limitedEndpoint{
		jsonEndpoint("import", patient(), held(release)), jsonEndpoint("notes", nil, held(release)),
		fileEndpoint("export", ms(300_000)), fileEndpoint("download", nil),
	}, withMaxBodyBytes(512*kib), withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 50*time.Millisecond))
	h := srv.Handler()
	if srv.extendedBodies == nil || srv.extendedBodies.max != 512*kib {
		t.Fatalf("the share: %+v", srv.extendedBodies)
	}
	overloaded := func(w *httptest.ResponseRecorder) bool {
		return w.Code == http.StatusServiceUnavailable && codeOf(w) == "overloaded"
	}
	others := func(when string) {
		t.Helper()
		if w := sendBody(h, "/notes", "application/json", noteWith("", kib), true); w.Code != http.StatusOK {
			t.Errorf("%s: a small body on another endpoint: %d %s", when, w.Code, w.Body)
		}
		if w := sendBody(h, "/notes", "application/json", noteWith("", 500*kib), false); w.Code != http.StatusOK {
			t.Errorf("%s: a body that needs the other half: %d %s", when, w.Code, w.Body)
		}
		if w := do(h, "GET", "/download?n="+strconv.Itoa(500*kib), nil); w.Code != http.StatusOK || w.Body.Len() != 500*kib {
			t.Errorf("%s: a file on another endpoint: %d", when, w.Code)
		}
	}
	refused := func(when string) {
		t.Helper()
		start := time.Now()
		if w := sendBody(h, "/import", "application/json", noteWith("", 128*kib), true); !overloaded(w) || time.Since(start) < 50*time.Millisecond {
			t.Errorf("%s: one more body: %d %s after %s", when, w.Code, w.Body, time.Since(start))
		}
		if w := sendBody(h, "/import", "application/json", noteWith("", 64), false); !overloaded(w) {
			t.Errorf("%s: a small body on the endpoint: %d %s", when, w.Code, w.Body)
		}
		if w := do(h, "GET", "/export?n="+strconv.Itoa(64*kib), nil); !overloaded(w) {
			t.Errorf("%s: a file of an extended endpoint: %d %s", when, w.Code, w.Body)
		}
	}
	empty := func(when string) {
		t.Helper()
		eventually(t, when+": all the room is given back", func() bool { return inUse(srv.bodies) == 0 && inUse(srv.extendedBodies) == 0 })
	}

	// Four bodies of 128 KiB that stall fill the share.
	done := make(chan *httptest.ResponseRecorder, 4)
	for range 4 {
		go func() { done <- sendBody(h, "/import", "application/json", noteWith("hold", 128*kib), true) }()
	}
	eventually(t, "the bodies hold the share", func() bool { return inUse(srv.extendedBodies) == 512*kib && inUse(srv.bodies) == 512*kib })
	refused("bodies")
	others("bodies")
	if got := inUse(srv.extendedBodies); got != 512*kib {
		t.Errorf("the share holds %d bytes", got)
	}
	close(release)
	for range 4 {
		if w := <-done; w.Code != http.StatusOK {
			t.Errorf("a held body: %d %s", w.Code, w.Body)
		}
	}
	empty("bodies")

	// Two files of 256 KiB that their clients do not read fill it too.
	open := make(chan struct{})
	files := make(chan *stalledWriter, 2)
	for range 2 {
		go func() {
			w := &stalledWriter{ResponseRecorder: httptest.NewRecorder(), open: open}
			h.ServeHTTP(w, httptest.NewRequest("GET", "/export?n="+strconv.Itoa(256*kib), nil))
			files <- w
		}()
	}
	eventually(t, "the files hold the share", func() bool { return inUse(srv.extendedBodies) == 512*kib && inUse(srv.bodies) == 512*kib })
	refused("files")
	others("files")
	close(open)
	for range 2 {
		if w := <-files; w.Code != http.StatusOK || w.Body.Len() != 256*kib {
			t.Errorf("a held file: %d with %d bytes", w.Code, w.Body.Len())
		}
	}
	empty("files")

	// A handler that panics, and a client that leaves, give their room back.
	if w := sendBody(h, "/import", "application/json", noteWith("panic", 128*kib), true); w.Code != http.StatusInternalServerError {
		t.Errorf("a panic: %d %s", w.Code, w.Body)
	}
	empty("a panic")
	ctx, leave := context.WithCancel(context.Background())
	left := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "/import", strings.NewReader(noteWith("wait", 128*kib))).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		left <- w
	}()
	eventually(t, "the body of the client holds room", func() bool { return inUse(srv.extendedBodies) == 128*kib })
	leave()
	<-left
	empty("a client that left")

	// A client that leaves while it waits for room is not held either.
	hold := make(chan struct{})
	waiting := limitsServer(t, []limitedEndpoint{jsonEndpoint("import", patient(), held(hold))},
		withMaxBodyBytes(256*kib), withMemory(memoryConfig{bodyMemory: 512 * kib}), withMaxInFlight(0, time.Minute))
	wh := waiting.Handler()
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- sendBody(wh, "/import", "application/json", noteWith("hold", 256*kib), true) }()
	eventually(t, "the first body holds the share", func() bool { return inUse(waiting.extendedBodies) == 256*kib })
	ctx, leave = context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer leave()
	r := httptest.NewRequest(http.MethodPost, "/import", strings.NewReader(noteWith("", 64*kib))).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	start := time.Now()
	wh.ServeHTTP(w, r)
	if took := time.Since(start); took > 10*time.Second || overloaded(w) {
		t.Errorf("a client that left while it waited: %d %s after %s", w.Code, w.Body, took)
	}
	close(hold)
	<-first
	eventually(t, "the room of the waiting server is given back", func() bool { return inUse(waiting.bodies) == 0 && inUse(waiting.extendedBodies) == 0 })
}

// takeBoth takes from both budgets or from neither.
func TestTakeBoth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	part, all := newBodyBudget(100), newBodyBudget(200)
	if err := takeBoth(ctx, part, all, 60, 0); err != nil || inUse(part) != 60 || inUse(all) != 60 {
		t.Fatalf("the first: %v, %d and %d", err, inUse(part), inUse(all))
	}
	// No room in the part.
	if err := takeBoth(ctx, part, all, 60, 0); !errors.Is(err, errNoRoom) || inUse(part) != 60 || inUse(all) != 60 {
		t.Errorf("over the part: %v, %d and %d", err, inUse(part), inUse(all))
	}
	// Room in the part, none in the whole: the part is given back.
	if err := all.take(ctx, 120, 0); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := takeBoth(ctx, part, all, 30, 40*time.Millisecond); !errors.Is(err, errNoRoom) || inUse(part) != 60 || inUse(all) != 180 {
		t.Errorf("over the whole: %v, %d and %d", err, inUse(part), inUse(all))
	}
	if took := time.Since(start); took < 40*time.Millisecond || took > 5*time.Second {
		t.Errorf("waited %s", took)
	}
	// It waits for room in either, once in all.
	go func() {
		time.Sleep(20 * time.Millisecond)
		all.give(120)
	}()
	if err := takeBoth(ctx, part, all, 30, 5*time.Second); err != nil || inUse(part) != 90 || inUse(all) != 90 {
		t.Errorf("after room was given back: %v, %d and %d", err, inUse(part), inUse(all))
	}
	// A request whose time is up, or whose client left, is no refusal.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := takeBoth(gone, part, all, 30, time.Second); !errors.Is(err, context.Canceled) || inUse(part) != 90 || inUse(all) != 90 {
		t.Errorf("a client that left: %v, %d and %d", err, inUse(part), inUse(all))
	}
	giveBoth(part, all, 90)
	if inUse(part) != 0 || inUse(all) != 0 {
		t.Errorf("given back: %d and %d", inUse(part), inUse(all))
	}
	// Without a part it is the budget alone.
	if err := takeBoth(ctx, nil, all, 200, 0); err != nil || inUse(all) != 200 || mostOf(nil, all) != 200 || mostOf(part, all) != 100 {
		t.Errorf("without a part: %v, %d", err, inUse(all))
	}
	giveBoth(nil, all, 200)
}

// One upload that sends all that its raised limit allows and then stalls
// holds the share of the endpoints with extended limits and nothing else:
// every other endpoint goes on.
func TestStalledLargeUploadLeavesRoom(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	release := make(chan struct{})
	srv := limitsServer(t, []limitedEndpoint{uploadEndpoint("import", maxBody(128*kib), nil), jsonEndpoint("notes", nil, held(release))},
		withMaxBodyBytes(64*kib), withMemory(memoryConfig{bodyMemory: 256 * kib}), withMaxInFlight(0, 50*time.Millisecond))
	h := srv.Handler()
	for _, sized := range []bool{true, false} {
		pr, pw := io.Pipe()
		stalled := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r := httptest.NewRequest(http.MethodPost, "/import", pr)
			if sized {
				r.ContentLength = 128 * kib
			}
			r.Header.Set("Content-Type", "text/csv")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			stalled <- w
		}()
		if _, err := pw.Write(make([]byte, 128*kib-1)); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the upload holds the share", func() bool { return inUse(srv.extendedBodies) == 128*kib })
		if got := inUse(srv.bodies); got != 128*kib {
			t.Errorf("sized %v: the upload holds %d bytes of the budget", sized, got)
		}
		if w := sendBody(h, "/notes", "application/json", noteWith("", kib), true); w.Code != http.StatusOK {
			t.Errorf("sized %v: a small body: %d %s", sized, w.Code, w.Body)
		}
		// Two bodies that together need all the other half.
		one := make(chan *httptest.ResponseRecorder, 1)
		hold := noteWith("hold", 64*kib)
		go func() { one <- sendBody(h, "/notes", "application/json", hold, true) }()
		eventually(t, "a held body takes room", func() bool { return inUse(srv.bodies) == 192*kib })
		if w := sendBody(h, "/notes", "application/json", noteWith("", 64*kib), true); w.Code != http.StatusOK {
			t.Errorf("sized %v: a body that needs the rest of the other half: %d %s", sized, w.Code, w.Body)
		}
		// Another upload waits for the share and is refused.
		if w := sendBody(h, "/import", "text/csv", "id\n1\n", true); w.Code != http.StatusServiceUnavailable || codeOf(w) != "overloaded" {
			t.Errorf("sized %v: a second upload: %d %s", sized, w.Code, w.Body)
		}
		release <- struct{}{}
		if w := <-one; w.Code != http.StatusOK {
			t.Errorf("sized %v: the held body: %d %s", sized, w.Code, w.Body)
		}
		// The client of the upload goes away.
		_ = pw.CloseWithError(io.ErrUnexpectedEOF)
		if w := <-stalled; w.Code != http.StatusBadRequest {
			t.Errorf("sized %v: the upload that was cut: %d %s", sized, w.Code, w.Body)
		}
		eventually(t, "the room is given back", func() bool { return inUse(srv.bodies) == 0 && inUse(srv.extendedBodies) == 0 })
	}
}

// watchedBody is a body that reports, before each read, how large the buffer
// it is read into must be: what was read and the room for this read.
type watchedBody struct {
	r     io.Reader
	read  int
	check func(buffer int)
}

func (w *watchedBody) Read(p []byte) (int, error) {
	w.check(w.read + len(p))
	n, err := w.r.Read(p[:min(len(p), 1000)])
	w.read += n
	return n, err
}

// On a route with extended limits the budget counts the buffer that a body
// is read into, before it is made. On every other route it counts the bytes
// read, to the granule, as it always did.
func TestBudgetCountsBufferCapacity(t *testing.T) {
	t.Parallel()
	const size = 100_000
	var srv *Server
	var after atomic.Int64 // what the budget held once the body was read
	read := func(w http.ResponseWriter, r *http.Request) error {
		err := readCSV(w, r)
		after.Store(inUse(srv.bodies))
		return err
	}
	srv = limitsServer(t, []limitedEndpoint{uploadEndpoint("import", maxBody(256<<10), read), uploadEndpoint("plain", nil, read)},
		withMaxBodyBytes(128<<10), withMemory(memoryConfig{bodyMemory: 1 << 20}))
	for _, c := range []struct {
		target   string
		extended bool
		want     int64
	}{{"/import", true, 131072}, {"/plain", false, 102400}} {
		var short, buffers int
		body := &watchedBody{r: strings.NewReader(strings.Repeat("x", size))}
		body.check = func(buffer int) {
			buffers++
			if int64(buffer) > inUse(srv.bodies) || c.extended && int64(buffer) > inUse(srv.extendedBodies) {
				short++
			}
		}
		r := httptest.NewRequest(http.MethodPost, c.target, body)
		r.Header.Set("Content-Type", "text/csv")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Body.String() != strconv.Itoa(size) || buffers < 100 {
			t.Fatalf("%s: %d %s after %d reads", c.target, w.Code, w.Body, buffers)
		}
		if c.extended && short != 0 {
			t.Errorf("%s: the budget held less than the buffer at %d of %d reads", c.target, short, buffers)
		}
		if !c.extended && short == 0 {
			t.Errorf("%s: the budget counted the buffer on a route without limits", c.target)
		}
		if got := after.Load(); got != c.want {
			t.Errorf("%s: the budget held %d bytes for a body of %d, want %d", c.target, got, size, c.want)
		}
		if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
			t.Errorf("%s: room held after the request", c.target)
		}
	}
}

// neverRead is a body that must not be read.
type neverRead struct{ reads atomic.Int64 }

func (n *neverRead) Read([]byte) (int, error) {
	n.reads.Add(1)
	return 0, io.ErrUnexpectedEOF
}

// rawRequest sends head to addr and returns the connection, with what the
// server answers.
func rawRequest(t *testing.T, addr, head string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := io.WriteString(conn, head); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	return conn, bufio.NewReader(conn)
}

// A request that announces more than the limit of its endpoint is refused
// before a byte of its body is read: the client that sends nothing gets its
// 413 at once, not when the time to read the body is up.
func TestEarly413(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("notes", nil, nil), uploadEndpoint("files", nil, nil)},
		withMaxBodyBytes(1<<10), WithIdempotency(nil, time.Hour))
	addr := serveOn(t, srv)
	for name, head := range map[string]string{
		"JSON":       "POST /notes HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 5000000\r\n\r\n",
		"upload":     "POST /files HTTP/1.1\r\nHost: x\r\nContent-Type: text/csv\r\nContent-Length: 5000000\r\n\r\n",
		"with a key": "POST /notes HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nIdempotency-Key: k1\r\nContent-Length: 5000000\r\n\r\n",
		"one over":   "POST /notes HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 1025\r\n\r\n",
	} {
		start := time.Now()
		_, br := rawRequest(t, addr, head)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("%s: no answer after %s: %v", name, time.Since(start), err)
		}
		if got := textOf(t, resp); resp.StatusCode != http.StatusRequestEntityTooLarge || problemCode(got) != "body_too_large" || !resp.Close {
			t.Errorf("%s: %d %s (close %v)", name, resp.StatusCode, got, resp.Close)
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("%s: the answer took %s", name, took)
		}
	}
	// A body within the limit is read as always, also at the limit.
	if w := sendBody(srv.Handler(), "/notes", "application/json", noteWith("", 1<<10), true); w.Code != http.StatusOK {
		t.Errorf("at the limit: %d %s", w.Code, w.Body)
	}
	// Not one byte is read, whatever reads the body.
	for _, target := range []string{"/notes", "/files"} {
		for _, key := range []string{"", "k2"} {
			body := &neverRead{}
			r := httptest.NewRequest(http.MethodPost, target, body)
			r.ContentLength = 1<<10 + 1
			r.Header.Set("Content-Type", map[string]string{"/notes": "application/json", "/files": "text/csv"}[target])
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusRequestEntityTooLarge || codeOf(w) != "body_too_large" || w.Header().Get("Connection") != "close" || body.reads.Load() != 0 {
				t.Errorf("%s (key %q): %d %s after %d reads", target, key, w.Code, w.Body, body.reads.Load())
			}
		}
	}
}

// A client that asks first (Expect: 100-continue) is not told to send a body
// that is refused: the answer is the 413, with no 100 Continue before it.
func TestEarly413ExpectContinue(t *testing.T) {
	t.Parallel()
	addr := serveOn(t, limitsServer(t, []limitedEndpoint{jsonEndpoint("notes", nil, nil)}, withMaxBodyBytes(1<<10)))
	_, br := rawRequest(t, addr, "POST /notes HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nExpect: 100-continue\r\nContent-Length: 5000000\r\n\r\n")
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 413 ") {
		t.Fatalf("the first line of the answer is %q (%v)", line, err)
	}
	// A body within the limit is asked for.
	_, br = rawRequest(t, addr, "POST /notes HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nExpect: 100-continue\r\nContent-Length: 12\r\n\r\n")
	if line, err = br.ReadString('\n'); err != nil || !strings.HasPrefix(line, "HTTP/1.1 100 ") {
		t.Errorf("within the limit, the first line of the answer is %q (%v)", line, err)
	}
}

// What was decided before the body is read still wins over its size: the
// credentials and the media type.
func TestEarly413Order(t *testing.T) {
	t.Parallel()
	secured := jsonEndpoint("secured", nil, nil)
	secured.Security = model.SecurityAPIKey
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("notes", nil, nil), uploadEndpoint("files", nil, nil), secured}, withMaxBodyBytes(1<<10), withAPIKeys(testKey))
	for _, c := range []struct {
		target, contentType, key string
		status                   int
		code                     string
	}{
		{"/notes", "text/plain", "", 400, "unsupported_media_type"},
		{"/files", "image/png", "", 415, "unsupported_upload_type"},
		{"/secured", "application/json", "", 401, "invalid_api_key"},
		{"/secured", "application/json", testKey, 413, "body_too_large"},
	} {
		body := &neverRead{}
		r := httptest.NewRequest(http.MethodPost, c.target, body)
		r.ContentLength = 5_000_000
		r.Header.Set("Content-Type", c.contentType)
		if c.key != "" {
			r.Header.Set("X-API-Key", c.key)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != c.status || codeOf(w) != c.code || body.reads.Load() != 0 {
			t.Errorf("%s as %s: %d %s after %d reads, want %d %s", c.target, c.contentType, w.Code, w.Body, body.reads.Load(), c.status, c.code)
		}
	}
}

// Under memory pressure the answer stays 503 overloaded: the body is not
// read either way.
func TestEarly413UnderPressure(t *testing.T) {
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("notes", nil, nil)}, withMaxBodyBytes(1<<10))
	srv.mem.limit = 1 // as if it watched
	big := func() *bodyGuard {
		r := httptest.NewRequest(http.MethodPost, "/notes", nil)
		return &bodyGuard{rc: io.NopCloser(strings.NewReader(strings.Repeat("x", 5000))), w: httptest.NewRecorder(), ctx: r.Context(), srv: srv, limit: 1 << 10, announced: 5000}
	}
	var mbe *http.MaxBytesError
	if _, err := big().Read(make([]byte, 8)); !errors.As(err, &mbe) || mbe.Limit != 1<<10 {
		t.Fatalf("without pressure: %v", err)
	}
	early := big()
	early.share = newBodyBudget(1 << 20)
	if err := early.Grow(512); !errors.As(err, &mbe) || mbe.Limit != 1<<10 || inUse(early.share) != 0 {
		t.Fatalf("without pressure, before the buffer is made: %v, %d taken", err, inUse(early.share))
	}
	memWatch.pressure.Store(true)
	t.Cleanup(func() { memWatch.pressure.Store(false) })
	if _, err := big().Read(make([]byte, 8)); !errors.Is(err, ErrOverloaded) {
		t.Errorf("under pressure: %v", err)
	}
	// On a route with extended limits the buffer is announced before the
	// first read: the order is the same there.
	extended := big()
	extended.share = newBodyBudget(1 << 20)
	if err := extended.Grow(512); !errors.Is(err, ErrOverloaded) {
		t.Errorf("under pressure, before the buffer is made: %v", err)
	}
	if err := extended.Grow(512); !errors.Is(err, ErrOverloaded) || inUse(extended.share) != 0 {
		t.Errorf("a body that was stopped: %v, %d taken", err, inUse(extended.share))
	}
	// Through the server, the request is refused before its route: the same
	// 503 as ever.
	body := &neverRead{}
	r := httptest.NewRequest(http.MethodPost, "/notes", body)
	r.ContentLength = 5_000_000
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || codeOf(w) != "overloaded" || body.reads.Load() != 0 {
		t.Errorf("under pressure: %d %s", w.Code, w.Body)
	}
}

// The limit that decides is the one of the endpoint: a higher one admits
// what the server would refuse, a lower one refuses early what the server
// would read.
func TestEarly413EndpointLimit(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("big", maxBody(64<<10), nil), jsonEndpoint("tiny", maxBody(16), nil), jsonEndpoint("notes", nil, nil)},
		withMaxBodyBytes(1<<10), withMemory(memoryConfig{bodyMemory: 128 << 10}))
	h := srv.Handler()
	if w := sendBody(h, "/big", "application/json", noteWith("", 32<<10), true); w.Code != http.StatusOK {
		t.Errorf("a higher limit: %d %s", w.Code, w.Body)
	}
	for target, announced := range map[string]int64{"/big": 64<<10 + 1, "/tiny": 17, "/notes": 1<<10 + 1} {
		body := &neverRead{}
		r := httptest.NewRequest(http.MethodPost, target, body)
		r.ContentLength = announced
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusRequestEntityTooLarge || codeOf(w) != "body_too_large" || body.reads.Load() != 0 {
			t.Errorf("%s announcing %d bytes: %d %s after %d reads", target, announced, w.Code, w.Body, body.reads.Load())
		}
	}
	if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
		t.Errorf("room held after the requests: %d and %d", inUse(srv.bodies), inUse(srv.extendedBodies))
	}
}
