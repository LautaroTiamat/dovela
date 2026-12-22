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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recordingStore wraps a DocsStore: it counts the writes of each kind of
// key, and fails every call while failing is set.
type recordingStore struct {
	DocsStore
	failing atomic.Bool
	mu      sync.Mutex
	sets    map[string]int // by key prefix: "session", "seen"
}

var errStoreDown = errors.New("store down")

func newRecordingStore() *recordingStore {
	return &recordingStore{DocsStore: NewMemoryDocsStore(), sets: map[string]int{}}
}

func (s *recordingStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if s.failing.Load() {
		return nil, false, errStoreDown
	}
	return s.DocsStore.Get(ctx, key)
}

func (s *recordingStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if s.failing.Load() {
		return errStoreDown
	}
	kind, _, _ := strings.Cut(key, ":")
	s.mu.Lock()
	s.sets[kind]++
	s.mu.Unlock()
	return s.DocsStore.Set(ctx, key, value, ttl)
}

func (s *recordingStore) Take(ctx context.Context, key string) ([]byte, bool, error) {
	if s.failing.Load() {
		return nil, false, errStoreDown
	}
	return s.DocsStore.Take(ctx, key)
}

func (s *recordingStore) Delete(ctx context.Context, key string) error {
	if s.failing.Load() {
		return errStoreDown
	}
	return s.DocsStore.Delete(ctx, key)
}

func (s *recordingStore) Increment(ctx context.Context, key string, delta int64, window time.Duration) (int64, error) {
	if s.failing.Load() {
		return 0, errStoreDown
	}
	return s.DocsStore.Increment(ctx, key, delta, window)
}

func (s *recordingStore) setsOf(kind string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sets[kind]
}

// mem is the memory store under s.
func (s *recordingStore) mem() *memoryDocsStore { return s.DocsStore.(*memoryDocsStore) }

// keys lists the keys of the store with their values.
func (s *memoryDocsStore) dump() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, m := range s.kinds {
		for k, e := range m {
			out[k] = string(e.value)
		}
	}
	return out
}

// key returns the only key of the store that starts with prefix.
func (s *memoryDocsStore) key(t *testing.T, prefix string) string {
	t.Helper()
	var found []string
	for k := range s.dump() {
		if strings.HasPrefix(k, prefix) {
			found = append(found, k)
		}
	}
	if len(found) != 1 {
		t.Fatalf("keys with prefix %q: %v", prefix, found)
	}
	return found[0]
}

func TestMemoryDocsStore(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryDocsStore().(*memoryDocsStore)
	now := time.Now()
	st.now = func() time.Time { return now }

	if _, ok, err := st.Get(ctx, "a"); ok || err != nil {
		t.Fatalf("missing key: %v %v", ok, err)
	}
	value := []byte("v1")
	if err := st.Set(ctx, "a", value, time.Minute); err != nil {
		t.Fatal(err)
	}
	value[0] = 'x' // the store keeps its own copy
	if v, ok, _ := st.Get(ctx, "a"); !ok || string(v) != "v1" {
		t.Fatalf("Get: %q %v", v, ok)
	}
	now = now.Add(time.Minute)
	if _, ok, _ := st.Get(ctx, "a"); ok {
		t.Error("a key outlived its TTL")
	}
	_ = st.Set(ctx, "b", []byte("v2"), time.Minute)
	if v, ok, _ := st.Take(ctx, "b"); !ok || string(v) != "v2" {
		t.Fatalf("Take: %q %v", v, ok)
	}
	if _, ok, _ := st.Take(ctx, "b"); ok {
		t.Error("a key was taken twice")
	}
	_ = st.Set(ctx, "c", []byte("v3"), time.Minute)
	if err := st.Delete(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(ctx, "c"); err != nil {
		t.Errorf("deleting a missing key: %v", err)
	}
	if _, ok, _ := st.Get(ctx, "c"); ok {
		t.Error("a deleted key is still there")
	}

	// Counters: the window starts with the first increment and does not move.
	if n, err := st.Increment(ctx, "n", -1, time.Minute); n != 0 || err != nil {
		t.Errorf("taking back from a missing counter: %d %v", n, err)
	}
	if len(st.dump()) != 0 {
		t.Errorf("a negative delta created a counter: %v", st.dump())
	}
	for want := int64(1); want <= 3; want++ {
		if n, _ := st.Increment(ctx, "n", 1, time.Minute); n != want {
			t.Errorf("increment: %d, want %d", n, want)
		}
		now = now.Add(10 * time.Second)
	}
	if v, ok, _ := st.Get(ctx, "n"); !ok || string(v) != "3" {
		t.Errorf("Get of a counter: %q", v)
	}
	if n, _ := st.Increment(ctx, "n", -1, time.Minute); n != 2 {
		t.Errorf("take back: %d", n)
	}
	now = now.Add(31 * time.Second) // 61 s after the first increment
	if n, _ := st.Increment(ctx, "n", 1, time.Minute); n != 1 {
		t.Errorf("after the window: %d, want a new counter", n)
	}
	if n, _ := st.Increment(ctx, "n", -5, time.Minute); n != 0 || len(st.dump()) != 0 {
		t.Errorf("a counter taken below zero: %d %v", n, st.dump())
	}
	_ = st.Set(ctx, "text", []byte("x"), time.Minute)
	if _, err := st.Increment(ctx, "text", 1, time.Minute); err == nil {
		t.Error("a value that is not a counter was incremented")
	}

	// Bounded: a flood of keys does not grow the store without limit.
	for i := range maxMemoryDocsEntries + 100 {
		_ = st.Set(ctx, fmt.Sprintf("k%d", i), nil, time.Hour)
	}
	if n := len(st.dump()); n > maxMemoryDocsEntries {
		t.Errorf("%d keys kept, more than %d", n, maxMemoryDocsEntries)
	}
}

// replicas returns two docs servers sharing st, as two replicas sharing
// Redis would.
func replicas(t *testing.T, st DocsStore, opts ...Option) (http.Handler, http.Handler) {
	t.Helper()
	o := append([]Option{withDocs(docsConfig{AccessKey: docsKey, Store: st, ReadRoles: anyReader})}, opts...)
	return newServer(t, o...), newServer(t, o...)
}

// TestDocsStoreReplicas: with a shared store, a session opened on one
// replica works on the other, and signing out on either ends it on both.
func TestDocsStoreReplicas(t *testing.T) {
	st := newRecordingStore()
	a, b := replicas(t, st)
	c := &client{h: a}
	c.login(t)
	tok := c.csrf(t)
	cookie := c.cookies["dovela_docs"].Value
	for k, v := range st.mem().dump() {
		if strings.Contains(k+v, cookie) || strings.Contains(k+v, tok) {
			t.Errorf("the store holds the session token or its CSRF token: %s", k)
		}
	}

	c.h = b
	if w := c.do("GET", "/_dovela/model", nil, nil); w.Code != http.StatusOK {
		t.Fatalf("the session of A on B: %d", w.Code)
	}
	// The CSRF token of a page served by A is valid on B.
	h := map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"}
	if w := c.do("POST", "/_dovela/api/simulate/items.get", nil, h); w.Code != http.StatusNotImplemented {
		t.Errorf("simulate on B with the token of A: %d %s", w.Code, w.Body)
	}
	if w := c.do("POST", "/_dovela/api/simulate/items.get", nil, map[string]string{"X-Dovela-CSRF": c.csrf(t) + "x", "Sec-Fetch-Site": "same-origin"}); w.Code != http.StatusForbidden {
		t.Errorf("a wrong CSRF token on B: %d", w.Code)
	}
	stolen := *c.cookies["dovela_docs"]
	if w := c.do("POST", "/_dovela/logout", url.Values{"csrf": {tok}}, sameSite); w.Code != http.StatusSeeOther {
		t.Fatalf("logout on B: %d %s", w.Code, w.Body)
	}
	replay := &client{h: a, cookies: map[string]*http.Cookie{"dovela_docs": &stolen}}
	if w := replay.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("A still accepts a session signed out on B: %d", w.Code)
	}
	if keys := st.mem().dump(); len(keys) != 0 {
		t.Errorf("keys left after sign-out: %v", keys)
	}

	// Single sign-on sessions keep the reader and its roles.
	f := &fakeSignIn{reader: DocsReader{Subject: "u-9", Name: "Ada Lovelace", Roles: []string{"docs-send"}}}
	a, b = replicas(t, st, WithDocsSignIn(f))
	c = &client{h: a}
	c.sso(t, "/")
	c.h = b
	if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Ada Lovelace") {
		t.Errorf("the reader of A on B: %d", w.Code)
	}
}

// TestDocsStoreLimits: the replicas count failed sign-ins together.
func TestDocsStoreLimits(t *testing.T) {
	st := newRecordingStore()
	a, b := replicas(t, st)
	for i := range 10 {
		h := a
		if i%2 == 1 {
			h = b
		}
		c := &client{h: h, ip: "198.51.100.7"}
		if w := c.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite); w.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i, w.Code)
		}
	}
	for _, h := range []http.Handler{a, b} {
		c := &client{h: h, ip: "198.51.100.7"}
		if w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite); w.Code != http.StatusTooManyRequests || len(c.cookies) != 0 {
			t.Errorf("after 10 failures across replicas: %d", w.Code)
		}
	}
	mem := st.mem()
	if v := mem.dump()["fail:198.51.100.7"]; v != "10" {
		t.Errorf("refused attempts were counted: %q", v)
	}
	// Rotating IPv6 addresses inside one /56 shares one count.
	for i := range 10 {
		(&client{h: a, ip: fmt.Sprintf("2001:db8:1:%x::1", i+1)}).do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite)
	}
	if w := (&client{h: b, ip: "2001:db8:1:ff::2"}).do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite); w.Code != http.StatusTooManyRequests {
		t.Errorf("IPv6 rotation inside a /56: %d", w.Code)
	}
	// A successful sign-in takes its attempt back, on either counter.
	before := mem.dump()["fail:*"]
	for range 30 {
		(&client{h: b, ip: "192.0.2.1"}).login(t)
	}
	if after := mem.dump()["fail:*"]; after != before {
		t.Errorf("successful sign-ins counted: %q → %q", before, after)
	}
	if _, ok := mem.dump()["fail:192.0.2.1"]; ok {
		t.Error("a client whose sign-ins all succeeded is remembered")
	}

	// All clients together: past 1,000 attempts in 15 minutes the sign-in
	// is under pressure, and each client may try once, on any replica.
	if _, err := st.Increment(context.Background(), "fail:*", 1000, 15*time.Minute); err != nil {
		t.Fatal(err)
	}
	c := &client{h: a, ip: "203.0.113.50"}
	if w := c.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite); w.Code != http.StatusUnauthorized {
		t.Errorf("a client's first attempt under pressure: %d", w.Code)
	}
	g := mem.dump()["fail:*"]
	c.h = b
	if w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "each address may try once") {
		t.Errorf("a client's second attempt under pressure: %d", w.Code)
	}
	if mem.dump()["fail:*"] != g {
		t.Error("a refused attempt was counted toward the global limit")
	}
	if v := mem.dump()["fail:203.0.113.50"]; v != "1" {
		t.Errorf("a refused attempt was counted for its client: %q", v)
	}
	(&client{h: b, ip: "203.0.113.51"}).login(t) // the operator gets in
}

// TestDocsStoreSSOStarts: the replicas count the single sign-ons a client
// starts together, in "start:<client>"; a refused start is not counted.
func TestDocsStoreSSOStarts(t *testing.T) {
	st := newRecordingStore()
	f := &fakeSignIn{reader: DocsReader{Subject: "u"}}
	a, b := replicas(t, st, WithDocsSignIn(f))
	for n := range 20 {
		h := a
		if n%2 == 1 {
			h = b
		}
		if w := (&client{h: h, ip: "198.51.100.70"}).do("GET", "/_dovela/login/sso", nil, nil); w.Code != http.StatusSeeOther {
			t.Fatalf("start %d: %d", n, w.Code)
		}
	}
	if w := (&client{h: a, ip: "198.51.100.70"}).do("GET", "/_dovela/login/sso", nil, nil); w.Code != http.StatusTooManyRequests {
		t.Errorf("the 21st start: %d", w.Code)
	}
	if v := st.mem().dump()["start:198.51.100.70"]; v != "20" {
		t.Errorf("start counter %q, want 20", v)
	}
}

// TestMemoryDocsStoreQuotas: each kind of key has its own quota. A flood of
// sign-ins in progress ("oidc:") or of other keys never evicts sessions or
// sign-in counters; a new sign-in is refused when its quota is full, and a
// full kind of counters makes room among its own keys, keeping "fail:*".
func TestMemoryDocsStoreQuotas(t *testing.T) {
	total := 0
	for _, q := range memoryDocsQuotas {
		total += q
	}
	if total != maxMemoryDocsEntries {
		t.Errorf("the quotas add up to %d, not %d", total, maxMemoryDocsEntries)
	}
	ctx := context.Background()
	st := NewMemoryDocsStore().(*memoryDocsStore)
	_ = st.Set(ctx, "session:live", []byte("s"), time.Hour)
	_ = st.Set(ctx, "seen:live", []byte("1"), time.Hour)
	_, _ = st.Increment(ctx, "fail:*", 7, time.Hour)
	_, _ = st.Increment(ctx, "fail:203.0.113.66", 10, time.Hour)

	var refused error
	for i := 0; i < memoryDocsQuotas["oidc"]+10 && refused == nil; i++ {
		refused = st.Set(ctx, fmt.Sprintf("oidc:%064x", i), []byte("{}"), 10*time.Minute)
	}
	if refused == nil || len(st.kinds["oidc"]) != memoryDocsQuotas["oidc"] {
		t.Fatalf("sign-ins in progress past their quota: %v, %d kept", refused, len(st.kinds["oidc"]))
	}
	for i := range memoryDocsQuotas[""] + 10 {
		_ = st.Set(ctx, fmt.Sprintf("other%d", i), nil, time.Hour)
	}
	for i := range memoryDocsQuotas["start"] + 10 {
		_, _ = st.Increment(ctx, fmt.Sprintf("start:10.0.%d.%d", i>>8, i&255), 1, time.Hour)
	}
	for i := range memoryDocsQuotas["fail"] + 10 {
		_, _ = st.Increment(ctx, fmt.Sprintf("fail:10.1.%d.%d", i>>8, i&255), 1, time.Hour)
	}
	keys := st.dump()
	for k, want := range map[string]string{"session:live": "s", "seen:live": "1"} {
		if keys[k] != want {
			t.Errorf("%s was evicted by a flood of other keys", k)
		}
	}
	if keys["fail:*"] != "7" {
		t.Errorf("the global count of sign-in attempts was evicted: %q", keys["fail:*"])
	}
	for kind, m := range st.kinds {
		if len(m) > memoryDocsQuotas[kind] {
			t.Errorf("%q keeps %d keys, more than its quota %d", kind, len(m), memoryDocsQuotas[kind])
		}
	}
	// Expired sign-ins make room again.
	now := time.Now().Add(11 * time.Minute)
	st.now = func() time.Time { return now }
	if err := st.Set(ctx, "oidc:new", []byte("{}"), 10*time.Minute); err != nil {
		t.Errorf("a sign-in after the others expired: %v", err)
	}
}

// TestDocsStoreFailsClosed: while the store fails, nobody signs in and
// signed-in readers get 503, never the docs.
func TestDocsStoreFailsClosed(t *testing.T) {
	var logs bytes.Buffer
	st := newRecordingStore()
	f := &fakeSignIn{reader: DocsReader{Subject: "u-1"}}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey),
		withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader}), WithDocsStore(st))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	signedIn := &client{h: h}
	signedIn.login(t)
	tok := signedIn.csrf(t)

	st.failing.Store(true)
	c := &client{h: h, ip: "198.51.100.9"}
	w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite)
	if w.Code != http.StatusServiceUnavailable || len(c.cookies) != 0 || !strings.Contains(w.Body.String(), "cannot check sessions") {
		t.Errorf("sign-in with the store down: %d %v", w.Code, c.cookies)
	}
	if w := c.do("GET", "/_dovela/login/callback?code=x&state=y", nil, nil); w.Code != http.StatusServiceUnavailable || len(c.cookies) != 0 {
		t.Errorf("single sign-on with the store down: %d", w.Code)
	}
	es := &client{h: h, cookies: map[string]*http.Cookie{"dovela_docs_lang": {Name: "dovela_docs_lang", Value: "es"}}}
	if w := es.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "no puede verificar las sesiones") {
		t.Errorf("Spanish: %d", w.Code)
	}
	if w := signedIn.do("GET", "/_dovela/model", nil, nil); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "dovela-csrf") {
		t.Errorf("a signed-in page with the store down: %d", w.Code)
	}
	if w := signedIn.do("GET", "/_dovela/search.json", nil, nil); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"docs_unavailable"`) {
		t.Errorf("the docs API with the store down: %d %s", w.Code, w.Body)
	}
	if w := signedIn.do("POST", "/_dovela/logout", url.Values{"csrf": {tok}}, sameSite); w.Code != http.StatusServiceUnavailable || signedIn.cookies["dovela_docs"] == nil {
		t.Errorf("sign-out with the store down: %d", w.Code)
	}
	if w := signedIn.do("GET", "/_dovela/login/sso", nil, nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("starting single sign-on with a session and the store down: %d", w.Code)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"dovela: the docs state store failed"`) || strings.Contains(logs.String(), docsKey) {
		t.Errorf("logs: %s", logs.String())
	}

	// Back up: the session still works, and a sign-in that failed while the
	// store was down did not count.
	st.failing.Store(false)
	if w := signedIn.do("GET", "/_dovela/model", nil, nil); w.Code != http.StatusOK {
		t.Errorf("after the outage: %d", w.Code)
	}
	if _, ok := st.mem().dump()["fail:198.51.100.9"]; ok {
		t.Error("an attempt refused by the outage was counted")
	}
}

// TestDocsStoreExpiry: the last use is written at most once a minute, and
// sessions end after an hour idle or their lifetime, whichever comes first.
func TestDocsStoreExpiry(t *testing.T) {
	ctx := context.Background()
	st := newRecordingStore()
	a, b := replicas(t, st)
	c := &client{h: a}
	c.login(t)
	seen := st.setsOf("seen")
	for _, h := range []http.Handler{a, b, a, b} {
		c.h = h
		if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusOK {
			t.Fatalf("overview: %d", w.Code)
		}
	}
	if n := st.setsOf("seen"); n != seen {
		t.Errorf("%d writes of the last use within a minute, want none", n-seen)
	}
	mem := st.mem()
	seenKey := mem.key(t, "seen:")
	sessionKey := mem.key(t, "session:")
	if seenKey[len("seen:"):] != sessionKey[len("session:"):] {
		t.Fatalf("keys %q and %q name different sessions", seenKey, sessionKey)
	}
	setSeen := func(ago time.Duration) {
		t.Helper()
		v := strconv.AppendInt(nil, time.Now().Add(-ago).UnixMilli(), 10)
		if err := st.DocsStore.Set(ctx, seenKey, v, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	setSeen(2 * time.Minute)
	if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusOK || st.setsOf("seen") != seen+1 {
		t.Errorf("an old last use was not written again: %d, %d writes", w.Code, st.setsOf("seen")-seen)
	}
	if v, _, _ := st.Get(ctx, seenKey); time.Since(time.UnixMilli(mustInt(t, string(v)))) > time.Minute {
		t.Errorf("last use not refreshed: %s", v)
	}

	// An hour idle ends the session, on every replica.
	setSeen(61 * time.Minute)
	if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("after an hour idle: %d", w.Code)
	}
	if _, ok := mem.dump()[sessionKey]; ok {
		t.Error("an idle session was not deleted")
	}

	// The absolute lifetime counts from the sign-in, however active.
	c = &client{h: a}
	c.login(t)
	sessionKey = mem.key(t, "session:")
	raw, _, _ := st.Get(ctx, sessionKey)
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil || s["method"] != "key" {
		t.Fatalf("stored session %s: %v", raw, err)
	}
	s["created"] = time.Now().Add(-12*time.Hour - time.Minute)
	raw, _ = json.Marshal(s)
	_ = st.DocsStore.Set(ctx, sessionKey, raw, time.Hour)
	c.h = b
	if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("after the lifetime: %d", w.Code)
	}

	// A session the docs did not write is refused.
	c = &client{h: a}
	c.login(t)
	sessionKey = mem.key(t, "session:")
	recent := time.Now().Add(-time.Minute).Format(time.RFC3339)
	for _, forged := range []string{`{"created":"` + recent + `","method":"sso"}`, `{"method":"key"}`, `not json`, `{"created":"` + recent + `","method":"root"}`} {
		_ = st.DocsStore.Set(ctx, sessionKey, []byte(forged), time.Hour)
		if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
			t.Errorf("stored session %s: %d", forged, w.Code)
		}
	}
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// storeSignIn is a fakeSignIn that takes the docs store.
type storeSignIn struct {
	fakeSignIn
	store DocsStore
}

func (s *storeSignIn) UseDocsStore(st DocsStore) { s.store = st }

// TestDocsStoreForSignIn: a sign-in with UseDocsStore gets the store,
// however it was configured, and only when there is one.
func TestDocsStoreForSignIn(t *testing.T) {
	st := NewMemoryDocsStore()
	si := &storeSignIn{}
	newServer(t, withDocs(docsConfig{SignIn: si, ReadRoles: anyReader}))
	if si.store != nil {
		t.Error("UseDocsStore was called without a store")
	}
	newServer(t, withDocs(docsConfig{SignIn: si, ReadRoles: anyReader}), WithDocsStore(st))
	if si.store != st {
		t.Error("WithDocsStore did not reach the sign-in")
	}
	si = &storeSignIn{}
	other := NewMemoryDocsStore()
	newServer(t, WithDocsSignIn(si), withDocs(docsConfig{AccessKey: docsKey, Store: other, ReadRoles: anyReader}), WithDocsStore(st))
	if si.store != other {
		t.Error("docsConfig.Store did not win over WithDocsStore")
	}
}
