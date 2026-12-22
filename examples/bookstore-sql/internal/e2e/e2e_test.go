// Package e2e runs the bookstore end to end: real SQLite through
// database/sql, the generated routes, sqldovela's unit of work and the docs
// UI's rolled-back simulations.
package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/adapters/store"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/dovelagen"
	"github.com/LautaroTiamat/dovela/messaging"
)

const (
	apiKey  = "e2e-api-key-0123456789abcdef"
	docsKey = "e2e-docs-key-0123456789abcdefghijkl"
)

type env struct {
	t      *testing.T
	srv    *httptest.Server
	c      *http.Client
	db     *sql.DB
	events *outbox.Store
}

func setup(t *testing.T) *env {
	t.Helper()
	src := sqldovela.Source{Driver: "sqlite", DSN: "file:" + filepath.Join(t.TempDir(), "e2e.db") + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"}
	db, err := sqldovela.Open(context.Background(), src, sqldovela.Settings{MaxOpenConns: 1, MaxIdleConns: 1}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	events, err := outbox.New(db, outbox.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	if err := events.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Dovela's defaults, with the keys, the docs over plain HTTP and no rate
	// limit: every request of the test comes from one address.
	st := dovela.DefaultSettings()
	st.APIKeys = []string{apiKey}
	st.Docs.AccessKey, st.Docs.InsecureCookie = docsKey, true
	st.HTTP.RateLimitRPS, st.HTTP.RateLimitBurst = 0, 0
	app, err := dovelagen.New(dovelagen.Deps{DB: db}, append(st.Options(),
		dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		dovela.WithSimulator(sqldovela.Simulator(db)),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &env{t: t, srv: srv, db: db, events: events, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (e *env) call(method, path, body string, header map[string]string) (int, http.Header, map[string]any) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, res.Header, out
}

var key = map[string]string{"X-API-Key": apiKey}

func TestCatalog(t *testing.T) {
	e := setup(t)
	book := `{"title":"Dune","author":"Frank Herbert","isbn":"9780441172719","price_cents":1999,"stock":3}`

	status, h, out := e.call("POST", "/api/v1/books", book, key)
	if status != 201 || out["id"] == nil || !strings.HasPrefix(h.Get("Location"), "/api/v1/books/") {
		t.Fatalf("create: %d %v %v", status, h.Get("Location"), out)
	}
	loc := h.Get("Location")

	if status, _, out := e.call("POST", "/api/v1/books", book, key); status != 409 || out["code"] != "duplicate_isbn" {
		t.Errorf("duplicate: %d %v", status, out)
	}
	if status, _, out := e.call("POST", "/api/v1/books", `{"title":"","author":"x","isbn":"12","price_cents":0,"stock":1}`, key); status != 400 || out["code"] != "invalid_input" {
		t.Errorf("invalid: %d %v", status, out)
	} else if errs, _ := out["errors"].([]any); len(errs) < 3 {
		t.Errorf("all field problems should be reported at once: %v", out["errors"])
	}
	if status, _, _ := e.call("POST", "/api/v1/books", book, nil); status != 401 {
		t.Errorf("no key: %d", status)
	}
	if status, _, out := e.call("GET", loc, "", nil); status != 200 || out["title"] != "Dune" {
		t.Errorf("get (public): %d %v", status, out)
	}
	if status, _, out := e.call("POST", loc+"/sales", `{"quantity":2}`, key); status != 200 || out["stock"] != float64(1) {
		t.Errorf("sell: %d %v", status, out)
	}
	if status, _, out := e.call("POST", loc+"/sales", `{"quantity":5}`, key); status != 409 || out["code"] != "out_of_stock" {
		t.Errorf("oversell: %d %v", status, out)
	}
	if status, _, out := e.call("DELETE", loc, "", key); status != 409 || out["code"] != "book_has_sales" {
		t.Errorf("delete sold: %d %v", status, out)
	}
	if status, _, out := e.call("GET", "/api/v1/books/999", "", nil); status != 404 || out["code"] != "book_not_found" {
		t.Errorf("missing: %d %v", status, out)
	}
	if status, _, out := e.call("GET", "/api/v1/books?size=500", "", nil); status != 400 {
		t.Errorf("bad query: %d %v", status, out)
	}
}

// Cursor pages: each page brings the cursor of the next, the last one none,
// and every book appears once. A cursor that cannot be read is a 400.
func TestPages(t *testing.T) {
	e := setup(t)
	for _, b := range []string{
		`{"title":"Dune","author":"Frank Herbert","isbn":"9780441172719","price_cents":1999,"stock":3}`,
		`{"title":"Solaris","author":"Stanislaw Lem","isbn":"9780156027601","price_cents":1599,"stock":5}`,
		`{"title":"Kindred","author":"Octavia E. Butler","isbn":"9780807083697","price_cents":1499,"stock":2}`,
	} {
		if status, _, out := e.call("POST", "/api/v1/books", b, key); status != 201 {
			t.Fatalf("create: %d %v", status, out)
		}
	}
	var titles []string
	path, pages := "/api/v1/books?size=2", 0
	for path != "" {
		status, _, out := e.call("GET", path, "", nil)
		if status != 200 {
			t.Fatalf("%s: %d %v", path, status, out)
		}
		for _, it := range out["items"].([]any) {
			titles = append(titles, it.(map[string]any)["title"].(string))
		}
		pages++
		path = ""
		if next, ok := out["next"].(string); ok {
			path = "/api/v1/books?size=2&after=" + url.QueryEscape(next)
		}
	}
	if pages != 2 || strings.Join(titles, ",") != "Dune,Solaris,Kindred" {
		t.Errorf("%d pages: %v", pages, titles)
	}
	if status, _, out := e.call("GET", "/api/v1/books?after=not-a-cursor", "", nil); status != 400 || out["code"] != "invalid_cursor" {
		t.Errorf("bad cursor: %d %v", status, out)
	}
}

func (e *env) docsLogin() string {
	e.t.Helper()
	form := url.Values{"key": {docsKey}}
	req, _ := http.NewRequest("POST", e.srv.URL+"/_dovela/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	res, err := e.c.Do(req)
	if err != nil || res.StatusCode != http.StatusSeeOther {
		e.t.Fatalf("docs login: %v %v", err, res)
	}
	res.Body.Close()
	res, err = e.c.Get(e.srv.URL + "/_dovela/")
	if err != nil {
		e.t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	m := regexp.MustCompile(`<meta name="dovela-csrf" content="([^"]+)">`).FindSubmatch(page)
	if m == nil {
		e.t.Fatal("no CSRF token")
	}
	return string(m[1])
}

func TestSimulationRollsBack(t *testing.T) {
	e := setup(t)
	_, h, _ := e.call("POST", "/api/v1/books", `{"title":"Dune","author":"Frank Herbert","isbn":"9780441172719","price_cents":1999,"stock":3}`, key)
	loc := h.Get("Location")
	id := loc[strings.LastIndex(loc, "/")+1:]
	csrf := e.docsLogin()

	body := `{"path":{"id":"` + id + `"},"body":{"quantity":2}}`
	status, _, res := e.call("POST", "/_dovela/api/simulate/books.sell", body, map[string]string{"X-Dovela-CSRF": csrf, "Origin": e.srv.URL})
	if status != 200 {
		t.Fatalf("simulate: %d %v", status, res)
	}
	if res["status"] != float64(200) || res["rolled_back"] != true {
		t.Errorf("result: status %v rolled_back %v", res["status"], res["rolled_back"])
	}
	spans, _ := res["spans"].([]any)
	queries, _ := res["queries"].([]any)
	layers := map[string]bool{}
	for _, s := range spans {
		layers[s.(map[string]any)["layer"].(string)] = true
	}
	for _, l := range []string{"inbound", "application", "outbound"} {
		if !layers[l] {
			t.Errorf("no %s span in %v", l, spans)
		}
	}
	if len(queries) < 3 {
		t.Errorf("queries = %d, want the select, update and insert", len(queries))
	}
	if _, _, out := e.call("GET", loc, "", nil); out["stock"] != float64(3) {
		t.Errorf("the simulation changed the data: stock %v", out["stock"])
	}
	if n := e.outboxCount(); n != 0 {
		t.Errorf("the simulation published %d messages", n)
	}

	// Without the CSRF token nothing runs.
	if status, _, _ := e.call("POST", "/_dovela/api/simulate/books.sell", body, map[string]string{"Origin": e.srv.URL}); status != 403 {
		t.Errorf("simulate without CSRF: %d", status)
	}
}

// Send from the docs is a real request: it needs the API key, commits its
// changes, and comes back with the same trace a simulation records.
func TestTracedSendCommits(t *testing.T) {
	e := setup(t)
	_, h, _ := e.call("POST", "/api/v1/books", `{"title":"Solaris","author":"Stanislaw Lem","isbn":"9780156027601","price_cents":1599,"stock":5}`, key)
	loc := h.Get("Location")
	id := loc[strings.LastIndex(loc, "/")+1:]
	csrf := e.docsLogin()
	docs := map[string]string{"X-Dovela-CSRF": csrf, "Origin": e.srv.URL}

	// Authentication is not bypassed: without the key the API answers 401.
	body := `{"path":{"id":"` + id + `"},"body":{"quantity":2}}`
	status, _, res := e.call("POST", "/_dovela/api/send/books.sell", body, docs)
	if status != 200 || res["status"] != float64(401) {
		t.Fatalf("send without a key: %d, API status %v", status, res["status"])
	}

	body = `{"path":{"id":"` + id + `"},"headers":{"X-API-Key":"` + apiKey + `"},"body":{"quantity":2}}`
	status, _, res = e.call("POST", "/_dovela/api/send/books.sell", body, docs)
	if status != 200 {
		t.Fatalf("send: %d %v", status, res)
	}
	if res["status"] != float64(200) || res["rolled_back"] != false {
		t.Errorf("result: status %v rolled_back %v", res["status"], res["rolled_back"])
	}
	spans, _ := res["spans"].([]any)
	queries, _ := res["queries"].([]any)
	if len(spans) < 3 || len(queries) < 3 {
		t.Errorf("trace: %d spans, %d queries", len(spans), len(queries))
	}
	if _, _, out := e.call("GET", loc, "", nil); out["stock"] != float64(3) {
		t.Errorf("the sale was not committed: stock %v", out["stock"])
	}
	if n := e.outboxCount(); n != 1 {
		t.Errorf("the sale stored %d messages, want 1", n)
	}

	// Without the CSRF token nothing runs.
	if status, _, _ := e.call("POST", "/_dovela/api/send/books.sell", body, map[string]string{"Origin": e.srv.URL}); status != 403 {
		t.Errorf("send without CSRF: %d", status)
	}
	if _, _, out := e.call("GET", loc, "", nil); out["stock"] != float64(3) {
		t.Errorf("a send without CSRF changed the data: stock %v", out["stock"])
	}
}

// The analyzer reads the tables of each endpoint from the SQL constants and
// trusts simulations because every statement goes through sqldovela.Conn.
func TestManifest(t *testing.T) {
	raw, err := os.ReadFile("../dovelagen/dovela.manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Simulation struct {
			Safe    bool     `json:"safe"`
			Reasons []string `json:"reasons"`
		} `json:"simulation"`
		Endpoints []struct {
			ID        string `json:"id"`
			Simulable bool   `json:"simulable"`
			Flow      []struct {
				Tables []struct {
					Table      string   `json:"table"`
					Operations []string `json:"operations"`
				} `json:"tables"`
			} `json:"flow"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if !m.Simulation.Safe {
		t.Errorf("simulations must be safe: %v", m.Simulation.Reasons)
	}
	want := map[string][]string{"books.sell": {"books:SELECT", "books:UPDATE", "sales:INSERT"}, "books.delete": {"books:DELETE", "books:SELECT", "sales:SELECT"}}
	for _, ep := range m.Endpoints {
		exp, ok := want[ep.ID]
		if !ok {
			continue
		}
		var got []string
		for _, s := range ep.Flow {
			for _, ta := range s.Tables {
				for _, op := range ta.Operations {
					if !slices.Contains(got, ta.Table+":"+op) {
						got = append(got, ta.Table+":"+op)
					}
				}
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, exp) || !ep.Simulable {
			t.Errorf("%s: tables %v (want %v), simulable %v", ep.ID, got, exp, ep.Simulable)
		}
		delete(want, ep.ID)
	}
	if len(want) > 0 {
		t.Errorf("endpoints not found: %v", want)
	}
}

func (e *env) outboxCount() int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow("SELECT COUNT(*) FROM dovela_outbox").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// recorder is a broker that keeps what it is given.
type recorder struct{ msgs []messaging.Message }

func (r *recorder) Publish(_ context.Context, msgs ...messaging.Message) error {
	r.msgs = append(r.msgs, msgs...)
	return nil
}

// A sale announces itself through the outbox: the message is stored with
// the sale and the relay takes it to the broker. A failed sale announces
// nothing.
func TestSaleIsAnnounced(t *testing.T) {
	e := setup(t)
	_, h, _ := e.call("POST", "/api/v1/books", `{"title":"Kindred","author":"Octavia E. Butler","isbn":"9780807083697","price_cents":1499,"stock":2}`, key)
	loc := h.Get("Location")
	id := loc[strings.LastIndex(loc, "/")+1:]
	if status, _, out := e.call("POST", loc+"/sales", `{"quantity":5}`, map[string]string{"X-API-Key": apiKey, "X-Request-Id": "oversell"}); status != 409 {
		t.Fatalf("oversell: %d %v", status, out)
	}
	if n := e.outboxCount(); n != 0 {
		t.Fatalf("a failed sale stored %d messages", n)
	}
	if status, _, out := e.call("POST", loc+"/sales", `{"quantity":2}`, map[string]string{"X-API-Key": apiKey, "X-Request-Id": "sale-1"}); status != 200 {
		t.Fatalf("sell: %d %v", status, out)
	}
	broker := &recorder{}
	relay := messaging.NewRelay(e.events, broker, messaging.RelaySettings{}, messaging.WithRelayLogger(slog.New(slog.DiscardHandler)))
	if n, err := relay.Flush(context.Background()); n != 1 || err != nil {
		t.Fatalf("flush: %d %v", n, err)
	}
	m := broker.msgs[0]
	if m.Topic != "books.sold" || m.Key != id || string(m.Payload) != `{"book_id":`+id+`,"quantity":2}` || m.Headers["X-Request-Id"] != "sale-1" {
		t.Fatalf("message %+v %s", m, m.Payload)
	}
	if n, err := relay.Flush(context.Background()); n != 0 || err != nil {
		t.Fatalf("published twice: %d %v", n, err)
	}
}
