// Package e2e runs the bookstore end to end: real SQLite, the generated
// routes, gormdovela's unit of work and the docs UI's rolled-back simulations.
package e2e

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/wsdovela"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/adapters/store"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/dovelagen"
	"github.com/LautaroTiamat/dovela/live"
)

const (
	apiKey  = "e2e-api-key-0123456789abcdef"
	docsKey = "e2e-docs-key-0123456789abcdefghijkl"
)

type env struct {
	t   *testing.T
	srv *httptest.Server
	c   *http.Client
}

func setup(t *testing.T) *env {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "e2e.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := gormdovela.Instrument(db); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(store.Models()...); err != nil {
		t.Fatal(err)
	}
	// Dovela's defaults, with the keys, the docs over plain HTTP and no rate
	// limit: every request of the test comes from one address.
	st := dovela.DefaultSettings()
	st.APIKeys = []string{apiKey}
	st.Docs.AccessKey, st.Docs.InsecureCookie = docsKey, true
	st.HTTP.RateLimitRPS, st.HTTP.RateLimitBurst = 0, 0
	hub := live.NewHub[domain.StockChange]()
	app, err := dovelagen.New(dovelagen.Deps{DB: db, Hub: hub}, append(st.Options(),
		dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		dovela.WithSimulator(gormdovela.Simulator(db)),
		wsdovela.Settings{}.Option(),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(func() { hub.Close() }) // before srv, which waits for the streams
	jar, _ := cookiejar.New(nil)
	return &env{t: t, srv: srv, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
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

// Numbered pages: the total, and the books of each page in a stable order.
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
	_, _, first := e.call("GET", "/api/v1/books?size=2", "", nil)
	_, _, second := e.call("GET", "/api/v1/books?size=2&page=2", "", nil)
	if first["total"] != float64(3) || len(first["items"].([]any)) != 2 || len(second["items"].([]any)) != 1 || second["page"] != float64(2) {
		t.Errorf("pages: %v %v", first, second)
	}
	if title := second["items"].([]any)[0].(map[string]any)["title"]; title != "Kindred" {
		t.Errorf("the last page holds the last book added: %v", title)
	}
}

// The export is a CSV file: an attachment with its name, and the books of
// the filter, with text that a spreadsheet would read as a formula quoted.
func TestExport(t *testing.T) {
	e := setup(t)
	for _, b := range []string{
		`{"title":"Dune","author":"Frank Herbert","isbn":"9780441172719","price_cents":1999,"stock":3}`,
		`{"title":"=1+1","author":"Stanislaw Lem","isbn":"9780156027601","price_cents":1599,"stock":5}`,
	} {
		if status, _, out := e.call("POST", "/api/v1/books", b, key); status != 201 {
			t.Fatalf("create: %d %v", status, out)
		}
	}
	get := func(path string, header map[string]string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		res, err := e.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	res, body := get("/api/v1/books/export", key)
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/csv; charset=utf-8" ||
		res.Header.Get("Content-Disposition") != `attachment; filename="books.csv"` || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("export: %d %v", res.StatusCode, res.Header)
	}
	want := "\ufeffid,title,author,isbn,price_cents,stock\n"
	if !strings.HasPrefix(body, want) || !strings.Contains(body, ",Dune,Frank Herbert,9780441172719,1999,3\n") || !strings.Contains(body, ",'=1+1,Stanislaw Lem,") {
		t.Errorf("export body:\n%s", body)
	}
	if res.ContentLength != int64(len(body)) {
		t.Errorf("Content-Length %d for %d bytes", res.ContentLength, len(body))
	}
	if _, body := get("/api/v1/books/export?author=Frank+Herbert", key); strings.Contains(body, "Lem") || !strings.Contains(body, "Dune") {
		t.Errorf("filtered export:\n%s", body)
	}
	if res, _ := get("/api/v1/books/export", nil); res.StatusCode != 401 {
		t.Errorf("export without a key: %d", res.StatusCode)
	}
}

// The import takes a CSV file as the body: the export of the catalog goes
// back in, a file of another type is refused before it is read, and a file
// with a bad line adds nothing.
func TestImport(t *testing.T) {
	e := setup(t)
	post := func(ct, body string, header map[string]string) (int, http.Header, map[string]any) {
		h := map[string]string{"Content-Type": ct}
		for k, v := range header {
			h[k] = v
		}
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/books/import", strings.NewReader(body))
		for k, v := range h {
			req.Header.Set(k, v)
		}
		res, err := e.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, res.Header, out
	}
	file := "\ufeffid,title,author,isbn,price_cents,stock\n" +
		"1,Dune,Frank Herbert,9780441172719,1999,3\n" +
		"2,Solaris,Stanislaw Lem,9780156027601,1599,5\n"
	if status, _, out := post("text/csv; charset=utf-8", file, key); status != 200 || out["imported"] != float64(2) {
		t.Fatalf("import: %d %v", status, out)
	}
	if status, _, out := e.call("GET", "/api/v1/books?author=Stanislaw+Lem", "", nil); status != 200 || out["total"] != float64(1) {
		t.Fatalf("imported books: %d %v", status, out)
	}
	if status, hdr, out := post("application/json", `{}`, key); status != 415 || out["code"] != "unsupported_upload_type" || hdr.Get("Accept") != "text/csv" {
		t.Errorf("JSON body: %d %v %v", status, hdr, out)
	}
	bad := "title,author,isbn,price_cents,stock\nNew,Someone,9780000000001,100,1\nBroken,Someone,123,100,1\n"
	if status, _, out := post("text/csv", bad, key); status != 400 || out["code"] != "invalid_book_list" || !strings.Contains(out["detail"].(string), "line 3") {
		t.Errorf("bad line: %d %v", status, out)
	}
	if status, _, out := e.call("GET", "/api/v1/books?author=Someone", "", nil); out["total"] != float64(0) {
		t.Errorf("a file with a bad line added books: %d %v", status, out)
	}
	// One transaction: the new book before a taken ISBN is not kept.
	dup := "title,author,isbn,price_cents,stock\nNew,Someone,9780000000001,100,1\nDune,Frank Herbert,9780441172719,1999,3\n"
	if status, _, out := post("text/csv", dup, key); status != 409 || out["code"] != "duplicate_isbn" {
		t.Errorf("taken ISBN: %d %v", status, out)
	}
	if status, _, out := e.call("GET", "/api/v1/books?author=Someone", "", nil); out["total"] != float64(0) {
		t.Errorf("a failed import kept a book: %d %v", status, out)
	}
	if status, _, _ := post("text/csv", file, nil); status != 401 {
		t.Errorf("import without a key: %d", status)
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

	// Without the CSRF token nothing runs.
	if status, _, _ := e.call("POST", "/_dovela/api/send/books.sell", body, map[string]string{"Origin": e.srv.URL}); status != 403 {
		t.Errorf("send without CSRF: %d", status)
	}
	if _, _, out := e.call("GET", loc, "", nil); out["stock"] != float64(3) {
		t.Errorf("a send without CSRF changed the data: stock %v", out["stock"])
	}
}

// Whoever watches the stock hears of each sale once it is stored, and of
// nothing that was rolled back.
func TestWatchStock(t *testing.T) {
	e := setup(t)
	_, h, _ := e.call("POST", "/api/v1/books", `{"title":"Ubik","author":"Philip K. Dick","isbn":"9780547572291","price_cents":1499,"stock":9}`, key)
	loc := h.Get("Location")
	watch := func(last string) (*bufio.Reader, func()) {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", e.srv.URL+"/api/v1/books/stock/events", nil)
		req.Header.Set("Last-Event-ID", last)
		res, err := e.c.Do(req)
		if err != nil || res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatal(res, err)
		}
		r := bufio.NewReader(res.Body)
		next(t, r) // retry
		return r, func() { res.Body.Close() }
	}
	r, leave := watch("")
	next(t, r) // where it starts
	sell := func() {
		t.Helper()
		if status, _, out := e.call("POST", loc+"/sales", `{"quantity":2}`, key); status != 200 {
			t.Fatal(status, out)
		}
	}
	sell()
	first := next(t, r)
	if first["event"] != "stock" || first["data"] != `{"book_id":1,"stock":7}` || first["id"] == "" {
		t.Fatal(first)
	}

	// A simulated sale, and one that fails, announce nothing.
	docs := map[string]string{"X-Dovela-CSRF": e.docsLogin(), "Origin": e.srv.URL}
	if status, _, res := e.call("POST", "/_dovela/api/simulate/books.sell", `{"path":{"id":"1"},"body":{"quantity":2}}`, docs); status != 200 || res["status"] != float64(200) {
		t.Fatal(status, res)
	}
	if status, _, _ := e.call("POST", loc+"/sales", `{"quantity":50}`, key); status != 409 {
		t.Fatal(status)
	}
	sell()
	if got := next(t, r); got["data"] != `{"book_id":1,"stock":5}` {
		t.Fatal(got)
	}

	// Gone for a while, it gets what it missed.
	leave()
	sell()
	r, leave = watch(first["id"])
	defer leave()
	next(t, r)
	for _, want := range []string{`{"book_id":1,"stock":5}`, `{"book_id":1,"stock":3}`} {
		if got := next(t, r); got["data"] != want {
			t.Errorf("%v, want %s", got, want)
		}
	}

	// The console of the docs listens for a few seconds.
	status, _, res := e.call("POST", "/_dovela/api/send/books.watch_stock", `{"headers":{"Last-Event-ID":"`+first["id"]+`"}}`, docs)
	if text, _ := res["body_text"].(string); status != 200 || res["status"] != float64(200) || !strings.Contains(text, `data: {"book_id":1,"stock":3}`) {
		t.Errorf("console: %d %v", status, res)
	}
}

// A till sells over its WebSocket and hears of every sale, its own included.
func TestTill(t *testing.T) {
	e := setup(t)
	_, h, _ := e.call("POST", "/api/v1/books", `{"title":"Ubik","author":"Philip K. Dick","isbn":"9780547572291","price_cents":1499,"stock":9}`, key)
	loc := h.Get("Location")
	till := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/api/v1/books/till"
	if _, res, err := websocket.Dial(t.Context(), till, nil); err == nil || res.StatusCode != 401 {
		t.Fatal(res, err)
	}
	// As browsers send the key: they cannot send headers.
	open := func(after string) (*websocket.Conn, func() map[string]any) {
		t.Helper()
		c, _, err := websocket.Dial(t.Context(), till+"?after="+url.QueryEscape(after), &websocket.DialOptions{Subprotocols: []string{"dovela.v1", "dovela.apikey." + base64.RawURLEncoding.EncodeToString([]byte(apiKey))}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.CloseNow() })
		return c, func() map[string]any {
			t.Helper()
			_, b, err := c.Read(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatalf("%s: %v", b, err)
			}
			return m
		}
	}
	c, read := open("")
	start := read()
	if start["id"] == "" || len(start) != 1 {
		t.Fatal(start)
	}
	sell := func(id, data string) {
		t.Helper()
		if err := c.Write(t.Context(), websocket.MessageText, []byte(`{"id":"`+id+`","data":`+data+`}`)); err != nil {
			t.Fatal(err)
		}
	}
	// The answer and the event come in any order.
	sell("a", `{"book_id":1,"quantity":2}`)
	for range 2 {
		m := read()
		if data, _ := m["data"].(map[string]any); m["re"] != "a" && (m["event"] != "stock" || data["stock"] != float64(7)) || m["re"] == "a" && m["event"] != "dovela.ok" {
			t.Error(m)
		}
	}
	for data, code := range map[string]string{
		`{"book_id":1,"quantity":50}`: "out_of_stock", `{"book_id":9,"quantity":1}`: "book_not_found",
		`{"book_id":1,"quantity":0}`: "invalid_input", `{"book_id":1,"price":0}`: "invalid_json",
	} {
		sell("b", data)
		if m := read(); m["re"] != "b" || m["event"] != "dovela.problem" || m["data"].(map[string]any)["code"] != code {
			t.Errorf("%s: %v", data, m)
		}
	}
	if status, _, out := e.call("POST", loc+"/sales", `{"quantity":1}`, key); status != 200 {
		t.Fatal(status, out)
	}
	if m := read(); m["data"].(map[string]any)["stock"] != float64(6) {
		t.Error(m)
	}

	// Connected again, it gets what it missed.
	_, read = open(start["id"].(string))
	read()
	for _, want := range []float64{7, 6} {
		if m := read(); m["data"].(map[string]any)["stock"] != want {
			t.Error(m)
		}
	}

	// A simulation of the docs rolls the sale back, and nobody else hears of it.
	docs := map[string]string{"X-Dovela-CSRF": e.docsLogin(), "Origin": e.srv.URL}
	status, _, res := e.call("POST", "/_dovela/api/simulate/books.till", `{"body":{"book_id":1,"quantity":3}}`, docs)
	if text, _ := res["body_text"].(string); status != 200 || res["status"] != float64(101) || res["rolled_back"] != true || !strings.Contains(text, `{"re":"1","event":"dovela.ok"}`) {
		t.Errorf("simulation: %d %v", status, res)
	}
	if _, _, out := e.call("GET", loc, "", nil); out["stock"] != float64(6) {
		t.Errorf("the simulation changed the data: %v", out["stock"])
	}
}

// next reads an event.
func next(t *testing.T, r *bufio.Reader) map[string]string {
	t.Helper()
	out := map[string]string{}
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if l == "\n" {
			return out
		}
		k, v, _ := strings.Cut(strings.TrimSuffix(l, "\n"), ": ")
		out[k] = v
	}
}
