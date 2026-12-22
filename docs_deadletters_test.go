package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDeadLetters is a DeadLetterAdmin in memory: topic "books.sold" has
// 30 dead letters, "books.lent" none.
type fakeDeadLetters struct {
	mu        sync.Mutex
	err       error
	requeued  []string
	discarded []string
}

func (f *fakeDeadLetters) DeadLetterTopics(context.Context) ([]DeadLetterTopic, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return []DeadLetterTopic{
		{Topic: "books.sold", Count: 30, Oldest: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Limit: 100},
		{Topic: "books.lent"},
	}, nil
}

func (f *fakeDeadLetters) DeadLetterPage(_ context.Context, topic, after string, count int) ([]DeadLetterEntry, error) {
	if topic != "books.sold" {
		return nil, nil
	}
	var out []DeadLetterEntry
	for i := range 30 {
		id := fmt.Sprintf("1-%02d", i)
		if id <= after || len(out) == count {
			continue
		}
		out = append(out, DeadLetterEntry{ID: id, Group: "billing", Attempts: 10, Error: "billing answered 422 <invalid>",
			MessageID: "m" + id, Key: "k", Time: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Headers: map[string]string{"X-Request-Id": "r-" + id}, Payload: []byte(`{"book":7,"note":"<script>"}`)})
	}
	return out, nil
}

func (f *fakeDeadLetters) RequeueDeadLetters(_ context.Context, topic string, ids ...string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requeued = append(f.requeued, ids...)
	return len(ids), nil
}

func (f *fakeDeadLetters) DiscardDeadLetters(_ context.Context, topic string, ids ...string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.discarded = append(f.discarded, ids...)
	return len(ids), nil
}

func TestDocsDeadLetters(t *testing.T) {
	var logs bytes.Buffer
	dead := &fakeDeadLetters{}
	f := &fakeSignIn{}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey), WithDeadLetters(dead),
		withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader, DeadLetterRoles: []string{"ops"}}))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// A key session holds no role: no link, the page refuses, and so does
	// an action.
	key := &client{h: h}
	key.login(t)
	if strings.Contains(key.do("GET", "/_dovela/", nil, nil).Body.String(), "/_dovela/dead-letters") {
		t.Error("link shown without the role")
	}
	if w := key.do("GET", "/_dovela/dead-letters", nil, nil); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ops") {
		t.Errorf("page without the role: %d", w.Code)
	}
	tok := key.csrf(t)
	if w := key.do("POST", "/_dovela/dead-letters", url.Values{"csrf": {tok}, "action": {"discard"}, "topic": {"books.sold"}, "id": {"1-00"}}, sameSite); w.Code != http.StatusForbidden {
		t.Errorf("action without the role: %d", w.Code)
	}

	f.as(DocsReader{Subject: "op-1", Roles: []string{"ops"}})
	op := &client{h: h}
	op.sso(t, "/")
	overview := op.do("GET", "/_dovela/", nil, nil).Body.String()
	if !strings.Contains(overview, `href="/_dovela/dead-letters"`) {
		t.Error("no link for a reader with the role")
	}
	w := op.do("GET", "/_dovela/dead-letters", nil, nil)
	page := w.Body.String()
	if w.Code != 200 || !strings.Contains(page, "books.sold") || !strings.Contains(page, "books.lent") || !strings.Contains(page, `value="30"`) {
		t.Fatalf("topics: %d %s", w.Code, page)
	}
	checkNoInlineCode(t, "dead letters", page)

	// A topic: a page of 25, escaped, with the payload indented, and a link
	// to the next page.
	page = op.do("GET", "/_dovela/dead-letters?topic=books.sold", nil, nil).Body.String()
	if n := strings.Count(page, `name="id"`); n != 25 {
		t.Errorf("%d dead letters on the first page", n)
	}
	if strings.Contains(page, "<script>") || strings.Contains(page, "<invalid>") || !strings.Contains(page, "&#34;book&#34;: 7") {
		t.Error("payload or error not escaped, or not indented")
	}
	if !strings.Contains(page, "after=1-24") {
		t.Error("no next page")
	}
	// The topic is shown alone, with a way back to the list of topics.
	if strings.Contains(page, "dl-topics") || strings.Contains(page, "books.lent") {
		t.Error("an open topic still lists the other topics")
	}
	if !strings.Contains(page, `class="dl-back"><a class="btn btn-sm btn-ghost" href="/_dovela/dead-letters">`) || !strings.Contains(page, "All topics") {
		t.Error("an open topic has no link back to the topics")
	}
	checkNoInlineCode(t, "dead letters of a topic", page)
	if page := op.do("GET", "/_dovela/dead-letters?topic=books.sold&after=1-24", nil, nil).Body.String(); strings.Count(page, `name="id"`) != 5 || strings.Contains(page, "after=1-29") {
		t.Error("second page")
	}
	if w := op.do("GET", "/_dovela/dead-letters?topic=other", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("unknown topic: %d", w.Code)
	}

	// Actions need the CSRF token, a known topic, and at most 50 IDs.
	tok = op.csrf(t)
	act := func(form url.Values) *http.Response {
		return op.do("POST", "/_dovela/dead-letters", form, sameSite).Result()
	}
	if r := act(url.Values{"action": {"requeue"}, "topic": {"books.sold"}, "id": {"1-00"}}); r.StatusCode != http.StatusForbidden {
		t.Errorf("without CSRF: %d", r.StatusCode)
	}
	r := act(url.Values{"csrf": {tok}, "action": {"requeue"}, "topic": {"books.sold"}, "id": {"1-00", "1-01"}, "after": {"1-24"}})
	if loc := r.Header.Get("Location"); r.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "done=requeued") || !strings.Contains(loc, "n=2") || !strings.Contains(loc, "after=1-24") {
		t.Errorf("requeue: %d %s", r.StatusCode, loc)
	}
	if !slices.Equal(dead.requeued, []string{"1-00", "1-01"}) {
		t.Errorf("requeued %v", dead.requeued)
	}
	if page := op.do("GET", r.Header.Get("Location"), nil, nil).Body.String(); !strings.Contains(page, "2 dead letters requeued.") {
		t.Error("no confirmation")
	}
	if r := act(url.Values{"csrf": {tok}, "action": {"discard"}, "topic": {"books.sold"}}); !strings.Contains(r.Header.Get("Location"), "done=none") {
		t.Errorf("nothing selected: %s", r.Header.Get("Location"))
	}
	if r := act(url.Values{"csrf": {tok}, "action": {"discard"}, "topic": {"other"}, "id": {"1-00"}}); r.StatusCode != http.StatusNotFound {
		t.Errorf("unknown topic: %d", r.StatusCode)
	}
	if r := act(url.Values{"csrf": {tok}, "action": {"delete"}, "topic": {"books.sold"}, "id": {"1-00"}}); r.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown action: %d", r.StatusCode)
	}
	many := url.Values{"csrf": {tok}, "action": {"discard"}, "topic": {"books.sold"}}
	for i := range 51 {
		many.Add("id", fmt.Sprint(i))
	}
	if r := act(many); r.StatusCode != http.StatusBadRequest {
		t.Errorf("51 IDs: %d", r.StatusCode)
	}
	if len(dead.discarded) != 0 {
		t.Errorf("discarded %v", dead.discarded)
	}

	// The broker down: the page says so, and an action reports it.
	dead.mu.Lock()
	dead.err = errors.New("valkey down")
	dead.mu.Unlock()
	if w := op.do("GET", "/_dovela/dead-letters", nil, nil); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "cannot be read right now") {
		t.Errorf("broker down: %d", w.Code)
	}

	// Every attempt is audited with the topic, the IDs and the count; one
	// with nothing selected is none.
	var got []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "docs action" && strings.HasPrefix(fmt.Sprint(rec["kind"]), "dead_letters") {
			got = append(got, rec)
		}
	}
	if len(got) != 4 || got[0]["kind"] != "dead_letters_discard" || got[0]["status"] != 403.0 ||
		got[1]["kind"] != "dead_letters_requeue" || got[1]["subject"] != "op-1" || got[1]["topic"] != "books.sold" || got[1]["count"] != 2.0 || fmt.Sprint(got[1]["ids"]) != "[1-00 1-01]" ||
		got[2]["status"] != 404.0 || got[2]["topic"] != "other" || got[3]["status"] != 400.0 || len(got[3]["ids"].([]any)) != 50 {
		t.Errorf("audit: %v", got)
	}
}

// scriptedDead has entries on the topic "t", and answers n and err to
// requeues and discards.
type scriptedDead struct {
	entries []DeadLetterEntry
	topics  error
	n       int
	err     error
	// page, when set, fails the reads of a page: by its cursor.
	page func(after string) error
}

func (f *scriptedDead) DeadLetterTopics(context.Context) ([]DeadLetterTopic, error) {
	return []DeadLetterTopic{{Topic: "t", Count: int64(len(f.entries))}}, f.topics
}
func (f *scriptedDead) DeadLetterPage(_ context.Context, _, after string, n int) ([]DeadLetterEntry, error) {
	if f.page != nil {
		if err := f.page(after); err != nil {
			return nil, err
		}
	}
	return f.entries[:min(len(f.entries), n)], nil
}
func (f *scriptedDead) RequeueDeadLetters(context.Context, string, ...string) (int, error) {
	return f.n, f.err
}
func (f *scriptedDead) DiscardDeadLetters(context.Context, string, ...string) (int, error) {
	return f.n, f.err
}

func deadServer(t *testing.T, f *scriptedDead, logs *bytes.Buffer, cfg docsConfig, opts ...Option) *client {
	t.Helper()
	cfg.AccessKey = docsKey
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		append([]Option{WithLogger(slog.New(slog.NewJSONHandler(logs, nil))), withAPIKeys(testKey), WithDeadLetters(f), withDocs(cfg)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler()}
	c.login(t)
	return c
}

// Whoever publishes messages chooses every byte of a dead letter: none of
// them may make the page huge or unreadable.
func TestDocsDeadLettersHostileMessages(t *testing.T) {
	binary := bytes.Repeat([]byte{0xff, 0xfe, 0x00, 'A'}, 4096)
	headers := map[string]string{"a": strings.Repeat("&", 1<<20)}
	for i := range 200 {
		headers[fmt.Sprintf("h%03d", i)] = "v"
	}
	long := strings.Repeat("ñ", 1<<19)
	f := &scriptedDead{entries: []DeadLetterEntry{
		{ID: "1-0", Payload: []byte(strings.Repeat("[", 4096) + strings.Repeat("]", 4096))},
		{ID: "1-1", Payload: []byte(strings.Repeat("[", 30) + strings.Repeat("1,", 4000) + "1" + strings.Repeat("]", 30))},
		{ID: "1-2", Payload: binary[:4096]},
		{ID: "1-3", Payload: binary},
		{ID: "1-4", Headers: headers},
		{ID: strings.Repeat("9", 1<<20), Group: long, Error: long, MessageID: long, Key: long},
		{ID: "1-6", Payload: []byte("x" + long)},
		{ID: "1-7", Payload: []byte(`{"a":"[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[\\\"[","b":[1]}`)},
	}}
	var logs bytes.Buffer
	c := deadServer(t, f, &logs, docsConfig{})
	w := c.do("GET", "/_dovela/dead-letters?topic=t", nil, nil)
	page := w.Body.String()
	if w.Code != http.StatusOK || len(page) > 200<<10 {
		t.Errorf("page: %d, %d bytes", w.Code, len(page))
	}
	if n := strings.Count(page, "Binary payload of"); n != 2 {
		t.Errorf("%d binary payloads", n)
	}
	if !strings.Contains(page, "151 more not shown.") {
		t.Error("headers not shown are not counted")
	}
	if strings.Contains(page, "\uFFFD") {
		t.Error("a cut left half a character")
	}
	if !strings.Contains(page, "&#34;b&#34;: [") {
		t.Error("shallow JSON not indented")
	}
	if n := strings.Count(page, `name="id"`); n != len(f.entries)-1 || !strings.Contains(page, `<input type="checkbox" disabled`) {
		t.Errorf("%d selectable", n)
	}
	if w := c.do("GET", "/_dovela/dead-letters?topic=t&after="+strings.Repeat("9", 65), nil, nil); w.Code != http.StatusBadRequest {
		t.Errorf("long after: %d", w.Code)
	}
}

// The page after an action tells what happened, and only for an action that
// did.
func TestDocsDeadLettersOutcomes(t *testing.T) {
	var logs bytes.Buffer
	f := &scriptedDead{entries: []DeadLetterEntry{{ID: "1-0"}}}
	c := deadServer(t, f, &logs, docsConfig{})
	tok := c.csrf(t)
	for _, tc := range []struct {
		n    int
		err  error
		want string
	}{
		{1, nil, "1 dead letters discarded."},
		{0, nil, "Nothing changed"},
		{7, errors.New("boom"), "stopped after 7"},
		{0, errors.New("boom"), "The action failed."},
	} {
		f.n, f.err = tc.n, tc.err
		w := c.do("POST", "/_dovela/dead-letters", url.Values{"csrf": {tok}, "action": {"discard"}, "topic": {"t"}, "id": {"1-0"}}, sameSite)
		page := c.do("GET", w.Header().Get("Location"), nil, nil).Body.String()
		if !strings.Contains(page, tc.want) || strings.Contains(page, `class="notice" role="status"`) != (tc.err == nil && tc.n > 0) {
			t.Errorf("n=%d err=%v: %s lacks %q or has the wrong style", tc.n, tc.err, w.Header().Get("Location"), tc.want)
		}
		forged := strings.Replace(w.Header().Get("Location"), fmt.Sprintf("n=%d", tc.n), "n=999", 1)
		if page := c.do("GET", forged, nil, nil).Body.String(); strings.Contains(page, `class="notice" role="status"`) || strings.Contains(page, `class="alert" role="status"`) {
			t.Errorf("forged outcome shown: %s", forged)
		}
	}
}

// Failed attempts are audited, and no record grows with the request.
func TestDocsDeadLettersAuditsAttempts(t *testing.T) {
	var logs bytes.Buffer
	rec := &auditRecorder{}
	f := &scriptedDead{topics: errors.New("down")}
	c := deadServer(t, f, &logs, docsConfig{}, WithAuditSink(rec.sink))
	h := map[string]string{"X-Dovela-CSRF": c.csrf(t)}
	for k, v := range sameSite {
		h[k] = v
	}
	rec.take()
	act := func(topic string, ids ...string) int {
		return c.do("POST", "/_dovela/dead-letters", url.Values{"action": {"discard"}, "topic": {topic}, "id": ids}, h).Code
	}
	if s := act("t", "1-0"); s != http.StatusServiceUnavailable {
		t.Errorf("broker down: %d", s)
	}
	if s := act("t", strings.Repeat("9", 65)); s != http.StatusBadRequest {
		t.Errorf("long ID: %d", s)
	}
	f.topics = nil
	if s := act(strings.Repeat("A", 5000), "1-0"); s != http.StatusNotFound {
		t.Errorf("long topic: %d", s)
	}
	if s := act(strings.Repeat("A", 1<<20), "1-0"); s != http.StatusBadRequest {
		t.Errorf("huge form: %d", s)
	}
	var got []string
	for _, e := range rec.take() {
		if e.Action != "docs.dead_letters_discard" {
			continue
		}
		got = append(got, fmt.Sprintf("%d %d %d", e.Status, len(e.IDs), e.Count))
		if len(e.Topic) > 300 || len(e.IDs[0]) > 100 {
			t.Errorf("record of %d and %d bytes", len(e.Topic), len(e.IDs[0]))
		}
	}
	if !slices.Equal(got, []string{"503 1 0", "400 1 0", "404 1 0"}) {
		t.Errorf("audited %v", got)
	}
}

// Without roles, every reader manages the dead letters: that is said at
// startup where the readers are many.
func TestDocsDeadLettersRolesWarning(t *testing.T) {
	for _, tc := range []struct {
		cfg  docsConfig
		dead bool
		want bool
	}{
		{docsConfig{SignIn: &fakeSignIn{}, ReadRoles: anyReader}, true, true},
		{docsConfig{SignIn: &fakeSignIn{}, ReadRoles: anyReader, DeadLetterRoles: []string{"ops"}}, true, false},
		{docsConfig{SignIn: &fakeSignIn{}, ReadRoles: anyReader}, false, false},
		{docsConfig{}, true, false},
	} {
		var logs bytes.Buffer
		tc.cfg.AccessKey = docsKey
		opts := []Option{WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey), withDocs(tc.cfg)}
		if tc.dead {
			opts = append(opts, WithDeadLetters(&scriptedDead{}))
		}
		if _, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()}, opts...); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(logs.String(), "DOCS_DEAD_LETTER_ROLES (only"); got != tc.want {
			t.Errorf("%+v %v: warned %v", tc.cfg.DeadLetterRoles, tc.dead, got)
		}
	}
}

// Without WithDeadLetters, the page does not exist.
func TestDocsWithoutDeadLetters(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	if w := c.do("GET", "/_dovela/dead-letters", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("page: %d", w.Code)
	}
	if strings.Contains(c.do("GET", "/_dovela/", nil, nil).Body.String(), "dead-letters") {
		t.Error("link shown")
	}
}

// TestDocsDeadLettersPageNumbers checks the page number that the links of
// the dead letters carry: shown only when it fits the count, carried on to
// the next page, the language and theme links and the redirect of an action,
// and never taken from anything but an integer.
func TestDocsDeadLettersPageNumbers(t *testing.T) {
	f := &fakeSignIn{}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		withAPIKeys(testKey), WithDeadLetters(&fakeDeadLetters{}),
		withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader, DeadLetterRoles: []string{"ops"}}))
	if err != nil {
		t.Fatal(err)
	}
	f.as(DocsReader{Subject: "op-1", Roles: []string{"ops"}})
	op := &client{h: srv.Handler()}
	op.sso(t, "/")
	get := func(query string) string {
		t.Helper()
		w := op.do("GET", "/_dovela/dead-letters?"+query, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", query, w.Code)
		}
		return w.Body.String()
	}

	// 30 dead letters, 25 a page: two pages.
	first := get("topic=books.sold")
	if !strings.Contains(first, "Page 1 of 2") || !strings.Contains(first, "after=1-24&amp;page=2") {
		t.Error("the first page is not numbered, or its next link carries no number")
	}
	second := get("topic=books.sold&after=1-24&page=2")
	if !strings.Contains(second, "Page 2 of 2") || !strings.Contains(second, `name="page" value="2"`) {
		t.Error("the second page is not numbered, or its form does not carry the number")
	}
	for _, l := range []string{"after=1-24&amp;lang=es&amp;page=2&amp;topic=books.sold", "after=1-24&amp;page=2&amp;theme=dark&amp;topic=books.sold"} {
		if !strings.Contains(second, l) {
			t.Errorf("no link %s: the language and theme links must keep the page", l)
		}
	}
	for _, bad := range []string{"", "&page=0", "&page=1", "&page=-1", "&page=abc", "&page=3", "&page=9999999999999999999", "&page=2.0", "&page=%202"} {
		if page := get("topic=books.sold&after=1-24" + bad); strings.Contains(page, "Page ") && strings.Contains(page, " of 2") {
			t.Errorf("page%q shows a number", bad)
		}
	}
	if page := get("topic=books.sold&page=2"); !strings.Contains(page, "Page 1 of 2") {
		t.Error("a page without a cursor is not the first")
	}

	// An action goes back to the page it was sent from, numbered only when
	// the number is an integer above 1.
	tok := op.csrf(t)
	for page, want := range map[string]string{"2": "page=2", "abc": "", "1": "", "-4": "", "99999999999999999999": ""} {
		r := op.do("POST", "/_dovela/dead-letters", url.Values{"csrf": {tok}, "action": {"requeue"}, "topic": {"books.sold"},
			"id": {"1-25"}, "after": {"1-24"}, "page": {page}}, sameSite).Result()
		loc := r.Header.Get("Location")
		if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/_dovela/dead-letters?") {
			t.Fatalf("page %q: %d %s", page, r.StatusCode, loc)
		}
		if got := strings.Contains(loc, "page="); got != (want != "") || (want != "" && !strings.Contains(loc, want)) {
			t.Errorf("page %q: redirect %s", page, loc)
		}
	}
}

// A cursor the broker refuses is a bad link (400, no warning); a broker
// that fails every read is unavailable (503, a warning).
func TestDocsDeadLettersBadCursor(t *testing.T) {
	var logs bytes.Buffer
	f := &scriptedDead{entries: []DeadLetterEntry{{ID: "1-0"}}, page: func(after string) error {
		if after == "" {
			return nil
		}
		return errors.New("not a dead letter ID")
	}}
	c := deadServer(t, f, &logs, docsConfig{})
	if w := c.do("GET", "/_dovela/dead-letters?topic=t&after=http://www.example.com/", nil, nil); w.Code != http.StatusBadRequest {
		t.Errorf("a refused cursor: %d", w.Code)
	}
	if strings.Contains(logs.String(), "reading the dead letters failed") {
		t.Error("a bad link was logged as a failure of the broker")
	}
	f.page = func(string) error { return errors.New("connection refused") }
	if w := c.do("GET", "/_dovela/dead-letters?topic=t&after=1-0", nil, nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker down: %d", w.Code)
	}
	if !strings.Contains(logs.String(), "reading the dead letters failed") {
		t.Error("a broker down was not logged")
	}
}
