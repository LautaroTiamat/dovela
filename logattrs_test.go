package dovela

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/live"
)

// attrServer serves the endpoints of testManifest with handlers that call
// run with the context of the request, and logs as JSON from level on.
func attrServer(t *testing.T, level slog.Level, run func(ctx context.Context, r *http.Request), opts ...Option) (*Server, *records) {
	t.Helper()
	rec := &records{}
	handle := func(w http.ResponseWriter, r *http.Request) error {
		run(r.Context(), r)
		_, err := io.WriteString(w, "[]")
		return err
	}
	srv, err := New(App{Manifest: []byte(testManifest), Routes: []Route{
		{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: handle},
		{ID: "items.list", Method: "GET", Path: "/items", Security: "none", Handle: handle},
	}}, append([]Option{WithLogger(slog.New(slog.NewJSONHandler(rec, &slog.HandlerOptions{Level: level}))), withAPIKeys(testKey), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, rec
}

// requestLines returns the access-log lines written so far, as text and
// decoded.
func requestLines(t *testing.T, rec *records) (lines []string, decoded []map[string]any) {
	t.Helper()
	for _, line := range strings.Split(rec.logged(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil || m["msg"] != "request" {
			continue
		}
		lines, decoded = append(lines, line), append(decoded, m)
	}
	return lines, decoded
}

// lineOf runs one GET /items and returns its access-log line.
func lineOf(t *testing.T, srv *Server, rec *records) (string, map[string]any) {
	t.Helper()
	before, _ := requestLines(t, rec)
	if w := do(srv.Handler(), "GET", "/items", nil); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	lines, decoded := requestLines(t, rec)
	if len(lines) != len(before)+1 {
		t.Fatalf("%d access-log lines for one request", len(lines)-len(before))
	}
	return lines[len(lines)-1], decoded[len(decoded)-1]
}

type tenantName string

func (n tenantName) LogValue() slog.Value { return slog.StringValue("tenant:" + string(n)) }

func TestLogAttrs(t *testing.T) {
	when := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		LogAttrs(ctx)
		LogAttrs(ctx, slog.String("tenant", "acme"), slog.Int("rows", 3))
		LogAttrs(ctx, slog.Uint64("big", 1<<63), slog.Float64("ratio", 0.5), slog.Bool("cached", true),
			slog.Duration("waited", 1500*time.Millisecond), slog.Time("as_of", when), slog.Any("who", tenantName("x")))
		// The same key again replaces the value and keeps the place.
		LogAttrs(ctx, slog.String("tenant", "globex"))
		// Left out: a group, a value of another kind, and keys outside the rules.
		LogAttrs(ctx, slog.Group("g", slog.Int("a", 1)), slog.Any("list", []int{1, 2}), slog.Any("nothing", nil),
			slog.String("", "x"), slog.String(strings.Repeat("k", 65), "x"), slog.String("two words", "x"),
			slog.String("año", "x"), slog.String("a=b", "x"), slog.String("line\nbreak", "x"), slog.String(`q"uote`, "x"))
		LogAttrs(ctx, slog.String(strings.Repeat("k", 64), "longest key"), slog.String("A-b_c.9", "all the characters"))
	})
	line, m := lineOf(t, srv, rec)
	order := []string{`"request_id"`, `"tenant":"globex"`, `"rows":3`, `"big":9223372036854775808`, `"ratio":0.5`, `"cached":true`,
		`"waited":1500000000`, `"as_of":"2026-12-29T10:00:00Z"`, `"who":"tenant:x"`, `"` + strings.Repeat("k", 64) + `":"longest key"`, `"A-b_c.9":"all the characters"`}
	at := -1
	for _, part := range order {
		i := strings.Index(line, part)
		if i < 0 {
			t.Fatalf("no %s in %s", part, line)
		}
		if i < at {
			t.Errorf("%s is out of order in %s", part, line)
		}
		at = i
	}
	for _, key := range []string{"g", "list", "nothing", "", strings.Repeat("k", 65), "two words", "año", "a=b", "line\nbreak", `q"uote`} {
		if _, ok := m[key]; ok {
			t.Errorf("the attribute %q was logged", key)
		}
	}
	if strings.Contains(line, "acme") {
		t.Errorf("the replaced value is in the line: %s", line)
	}
}

func TestLogAttrsBounds(t *testing.T) {
	// 255 bytes, then runes of two bytes: a cut at 256 would split one.
	long := strings.Repeat("a", 255) + strings.Repeat("é", 100)
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		LogAttrs(ctx, slog.String("exact", strings.Repeat("b", 256)), slog.String("long", long), slog.String("longer", strings.Repeat("c", 100000)),
			slog.String("one_over", strings.Repeat("d", 257)))
		for i := range 20 { // 4 are there already
			LogAttrs(ctx, slog.Int(fmt.Sprintf("n%02d", i), i))
		}
		// A key that the request already has is still replaced when it is full.
		LogAttrs(ctx, slog.Int("n00", 100), slog.Int("late", 1))
	})
	line, m := lineOf(t, srv, rec)
	if got := m["exact"].(string); len(got) != 256 {
		t.Errorf("a string of 256 bytes became %d", len(got))
	}
	if got := m["long"].(string); got != strings.Repeat("a", 255) || !utf8.ValidString(got) {
		t.Errorf("long string cut to %d bytes: %q", len(got), got[max(0, len(got)-8):])
	}
	if got := m["longer"].(string); len(got) != 256 {
		t.Errorf("longer string cut to %d bytes", len(got))
	}
	if got := m["one_over"].(string); len(got) != 256 {
		t.Errorf("a string of 257 bytes cut to %d", len(got))
	}
	added := 0
	for k := range m {
		switch k {
		case "time", "level", "msg", "method", "path", "route", "status", "bytes", "duration_ms", "ip", "request_id":
		default:
			added++
		}
	}
	if added != 16 {
		t.Errorf("%d attributes added, want 16: %s", added, line)
	}
	if m["n11"] != float64(11) || m["n12"] != nil || m["late"] != nil || m["n00"] != float64(100) {
		t.Errorf("n11 %v, n12 %v, late %v, n00 %v", m["n11"], m["n12"], m["late"], m["n00"])
	}
	if len(line) > 16*(64+256+8)+400 {
		t.Errorf("a line of %d bytes", len(line))
	}
}

// A handler cannot write, a second time or for the first, an attribute that
// Dovela, log/slog or Settings.Logger write, in any spelling that a log store
// takes for the same field: a line never says two things about who called or
// what happened.
func TestLogAttrsReservedKeys(t *testing.T) {
	// The list of the specification, the three of Settings.Logger, and the
	// names that collectors give to the time, the level and the message.
	reserved := []string{"method", "path", "route", "status", "bytes", "duration_ms", "ip", "request_id", "auth", "subject", "auth_error",
		"limit", "events", "stream_end", "messages", "transport", "client_cert", "time", "level", "msg", "source", "error", "code",
		"trace_id", "span_id", "service", "version", "env", "timestamp", "severity", "message"}
	if len(reserved) != len(reservedLogAttrs) {
		t.Errorf("%d reserved keys, the test knows %d", len(reservedLogAttrs), len(reserved))
	}
	var keys []string
	for _, k := range reserved {
		if !reservedLogAttrs[logKeyForm(k)] {
			t.Errorf("%q is not reserved", k)
		}
		keys = append(keys, k, strings.ToUpper(k), strings.ToUpper(k[:1])+k[1:], k+".code", k+".a.b", strings.ToUpper(k)+".id")
		if words := strings.Split(k, "_"); len(words) > 1 {
			camel := words[0]
			for _, w := range words[1:] {
				camel += strings.ToUpper(w[:1]) + w[1:]
			}
			keys = append(keys, strings.Join(words, "-"), strings.Join(words, "."), strings.Join(words, ""), camel,
				strings.ToUpper(strings.Join(words, "-")), words[0]+"_-."+words[1], camel+".x")
		}
	}
	keys = append(keys, "status.code", "request-id", "requestId", "Request_ID", "REQUEST.ID", "subject.id", "_status", "status_", "s.t.a.t.u.s", "-ip-", "i_p")
	fine := []string{"statuses", "my_subject", "tenant", "orders", "ip_v6", "time_zone", "status_code", "code2", "a.status", "order.code", "x.request_id", "messages_sent", "Env2"}
	for _, k := range fine {
		if reservedLogKey(k) {
			t.Errorf("%q is taken for a reserved key", k)
		}
	}
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		for _, k := range keys {
			LogAttrs(ctx, slog.String(k, "forged"))
		}
		for _, k := range fine {
			LogAttrs(ctx, slog.String(k, "fine"))
		}
	})
	r := httptest.NewRequest("GET", "/items/1", nil)
	r.Header.Set("X-API-Key", testKey)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	lines, decoded := requestLines(t, rec)
	if w.Code != 200 || len(lines) != 1 {
		t.Fatalf("status %d, %d lines", w.Code, len(lines))
	}
	line, m := lines[0], decoded[0]
	if strings.Contains(line, "forged") {
		t.Errorf("a reserved key was written: %s", line)
	}
	for _, k := range keys {
		if n := strings.Count(line, `"`+k+`":`); n > 1 || n == 1 && m[k] == "forged" {
			t.Errorf("%q appears %d times", k, n)
		}
	}
	if m["status"] != float64(200) || m["auth"] != "apikey" {
		t.Errorf("line %s", line)
	}
	for _, k := range fine {
		if m[k] != "fine" {
			t.Errorf("%q was left out: %s", k, line)
		}
	}
}

// A key added again in another letter case is the same key: the line has it
// once, as it was first written, with the last value. A store that folds the
// case of field names would otherwise see two values for one field.
func TestLogAttrsKeyCase(t *testing.T) {
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		LogAttrs(ctx, slog.String("Tenant", "a"), slog.Int("orders", 1))
		LogAttrs(ctx, slog.String("tenant", "b"), slog.String("TENANT", "c"), slog.Int("Orders", 2))
		// Another key, not another spelling: only the case is folded.
		LogAttrs(ctx, slog.String("tenant_id", "t1"), slog.String("tenantid", "t2"))
	})
	line, m := lineOf(t, srv, rec)
	if m["Tenant"] != "c" || m["orders"] != float64(2) || m["tenant_id"] != "t1" || m["tenantid"] != "t2" {
		t.Errorf("line %s", line)
	}
	if n := strings.Count(strings.ToLower(line), `"tenant":`) + strings.Count(strings.ToLower(line), `"orders":`); n != 2 {
		t.Errorf("%d fields tenant and orders, want one of each: %s", n, line)
	}
	if strings.Contains(line, `"a"`) || strings.Contains(line, `"b"`) {
		t.Errorf("a replaced value is in the line: %s", line)
	}
}

func TestLogAttrsOutsideARequest(t *testing.T) {
	LogAttrs(context.Background(), slog.String("tenant", "acme")) // does nothing
	LogAttrs(context.Background())
	var mu sync.Mutex
	var first context.Context
	n := 0
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if n++; n == 1 {
			first = ctx
			LogAttrs(ctx, slog.String("tenant", "acme"))
			return
		}
		// The context of a request that ended adds nothing to this one.
		LogAttrs(first, slog.String("leak", "from the first"))
	})
	if _, m := lineOf(t, srv, rec); m["tenant"] != "acme" {
		t.Errorf("first line %v", m)
	}
	line, m := lineOf(t, srv, rec)
	if m["tenant"] != nil || m["leak"] != nil || strings.Contains(line, "acme") {
		t.Errorf("the second request has attributes of the first: %s", line)
	}
}

func TestLogAttrsConcurrent(t *testing.T) {
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 100 {
					LogAttrs(ctx, slog.Int(fmt.Sprintf("k%d", i%24), g), slog.String("shared", "x"))
				}
			}()
		}
		wg.Wait()
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			do(srv.Handler(), "GET", "/items", nil)
		}()
	}
	wg.Wait()
	lines, decoded := requestLines(t, rec)
	if len(lines) != 4 {
		t.Fatalf("%d lines", len(lines))
	}
	for i, m := range decoded {
		if len(m) != 11+16 {
			t.Errorf("%d attributes in %s", len(m), lines[i])
		}
	}
}

// reentrant is a value that adds an attribute while it is resolved.
type reentrant struct{ ctx context.Context }

func (v reentrant) LogValue() slog.Value {
	LogAttrs(v.ctx, slog.String("inner", "added while resolving"))
	return slog.StringValue("outer")
}

func TestLogAttrsValueThatCallsBack(t *testing.T) {
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			LogAttrs(ctx, slog.Any("outer", reentrant{ctx}))
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("LogAttrs did not return")
		}
	})
	if _, m := lineOf(t, srv, rec); m["outer"] != "outer" || m["inner"] != "added while resolving" {
		t.Errorf("line %v", m)
	}
}

// The first attribute that is left out is reported once in the process, by
// key and reason, never by value, and only where the access log is written.
func TestLogAttrsReportsTheFirstDrop(t *testing.T) {
	logAttrDropped.Store(false)
	t.Cleanup(func() { logAttrDropped.Store(false) })
	drop := func(ctx context.Context, _ *http.Request) {
		LogAttrs(ctx, slog.String("fine", "x"), slog.String("status\x1b[31m and more", "the secret value"), slog.String("subject", "another secret"))
	}
	debugLines := func(rec *records) (out []map[string]any) {
		for _, line := range strings.Split(rec.logged(), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil && m["level"] == "DEBUG" {
				out = append(out, m)
			}
		}
		return out
	}

	// Without the access log (the logger takes errors only) nothing is said,
	// and the report stays due.
	srv, rec := attrServer(t, slog.LevelError, drop)
	do(srv.Handler(), "GET", "/items", nil)
	if rec.logged() != "" || logAttrDropped.Load() {
		t.Fatalf("logged %q, reported %t", rec.logged(), logAttrDropped.Load())
	}
	// A logger without DEBUG shows no report.
	srv, rec = attrServer(t, slog.LevelInfo, drop)
	lineOf(t, srv, rec)
	if got := debugLines(rec); len(got) != 0 {
		t.Fatalf("report at level INFO: %v", got)
	}

	logAttrDropped.Store(false)
	srv, rec = attrServer(t, slog.LevelDebug, drop)
	_, first := lineOf(t, srv, rec)
	lineOf(t, srv, rec)
	got := debugLines(rec)
	if len(got) != 1 {
		t.Fatalf("%d reports for two requests: %v", len(got), got)
	}
	report := got[0]
	if report["reason"] != "the key may hold letters, digits, _, . and - only" || report["request_id"] != first["request_id"] {
		t.Errorf("report %v", report)
	}
	if key, _ := report["key"].(string); key == "" || strings.ContainsAny(key, "\x1b\n") || len(key) > 64 {
		t.Errorf("key %q", key)
	}
	if strings.Contains(rec.logged(), "secret") {
		t.Errorf("a value was logged: %s", rec.logged())
	}
	// A request that leaves nothing out reports nothing, and a 17th
	// attribute is a reason too.
	logAttrDropped.Store(false)
	srv, rec = attrServer(t, slog.LevelDebug, func(ctx context.Context, r *http.Request) {
		for i := range len(r.URL.Query()["n"]) + 16 {
			LogAttrs(ctx, slog.Int(fmt.Sprintf("n%d", i), i))
		}
	})
	lineOf(t, srv, rec)
	if got := debugLines(rec); len(got) != 0 {
		t.Fatalf("report without a drop: %v", got)
	}
	do(srv.Handler(), "GET", "/items?n=1", nil)
	if got := debugLines(rec); len(got) != 1 || got[0]["reason"] != "the request already has 16 attributes" || got[0]["key"] != "n16" {
		t.Fatalf("report %v", got)
	}
}

// Each message of a WebSocket is a request of its own, with its own line and
// attributes; the line of the conversation has the ones of its handshake.
func TestLogAttrsSocketMessages(t *testing.T) {
	srv, u, rec := socketServer(t, func(ctx context.Context) (live.Socket[item, item], error) {
		LogAttrs(ctx, slog.String("desk", "north"))
		return live.Socket[item, item]{Receive: func(ctx context.Context, m item) error {
			if m.N%2 == 1 {
				LogAttrs(ctx, slog.Int("odd", m.N))
			}
			return nil
		}}, nil
	})
	c := dial(t, srv, u, "/items/desk")
	for i := 1; i <= 4; i++ {
		c.in <- fmt.Sprintf(`{"id":"m%d","data":{"n":%d}}`, i, i)
		if a := answerOf(t, c.next(t)); a.Event != "dovela.ok" {
			t.Fatalf("answer %+v", a)
		}
	}
	close(c.in)
	c.ended(t)
	var messages, handshake []string
	for range 1000 {
		messages, handshake = nil, nil
		for _, line := range strings.Split(rec.logged(), "\n") {
			switch {
			case !strings.Contains(line, "msg=request"):
			case strings.Contains(line, "transport=websocket"):
				messages = append(messages, line)
			default:
				handshake = append(handshake, line)
			}
		}
		if len(handshake) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(messages) != 4 || len(handshake) != 1 {
		t.Fatalf("%d message lines, %d handshake lines:\n%s", len(messages), len(handshake), rec.logged())
	}
	for i, line := range messages {
		n := i + 1
		if has := strings.Contains(line, fmt.Sprintf(" odd=%d", n)); has != (n%2 == 1) || strings.Count(line, "odd=") > n%2 || strings.Contains(line, "desk=") {
			t.Errorf("message %d: %s", n, line)
		}
	}
	if !strings.Contains(handshake[0], "desk=north") || strings.Contains(handshake[0], "odd=") {
		t.Errorf("handshake: %s", handshake[0])
	}
}

// An invocation goes through the same middleware, so its line has them too.
func TestLogAttrsInvoke(t *testing.T) {
	srv, rec := attrServer(t, slog.LevelInfo, func(ctx context.Context, _ *http.Request) {
		LogAttrs(ctx, slog.String("tenant", "acme"), slog.String("transport", "forged"))
	})
	res, err := srv.Invoke(t.Context(), Call{Operation: "items.list", Transport: "grpc"})
	if err != nil || res.Status != 200 {
		t.Fatalf("invoke: %v %v", res, err)
	}
	lines, decoded := requestLines(t, rec)
	if len(lines) != 1 || decoded[0]["tenant"] != "acme" || decoded[0]["transport"] != "grpc" {
		t.Fatalf("lines %v", lines)
	}
}
