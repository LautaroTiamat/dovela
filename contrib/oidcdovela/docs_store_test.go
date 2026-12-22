package oidcdovela

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// storeServer is a replica of a Dovela server whose docs sign in with i and
// keep their state in st; each replica has its own DocsSignIn.
func storeServer(t *testing.T, i *idp, st dovela.DocsStore) http.Handler {
	t.Helper()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	si, err := NewDocsSignIn(docsSettings(i, nil), WithLogger(discard))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(docsManifest), OpenAPI: []byte(`{}`), Routes: []dovela.Route{{
		ID: "orders.list", Method: "GET", Path: "/orders", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error { return nil },
	}}}, append(ssoSettings().Options(), dovela.WithLogger(discard), dovela.WithDocsSignIn(si), dovela.WithDocsStore(st))...)
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

// TestDocsSignInReplicas: with a shared store, a sign-in started on one
// replica finishes on another, once.
func TestDocsSignInReplicas(t *testing.T) {
	i := newIDP(t)
	st := dovela.NewMemoryDocsStore()
	a, b := storeServer(t, i, st), storeServer(t, i, st)
	br := &browser{h: a, cookies: map[string]*http.Cookie{}}
	start := br.do("GET", site+"/_dovela/login/sso?next=/model", nil)
	flowCookie := br.cookies["__Host-dovela_docs_oidc"]
	if flowCookie == nil || !flowCookie.Secure || !flowCookie.HttpOnly || flowCookie.Path != "/" || flowCookie.SameSite != http.SameSiteLaxMode || flowCookie.MaxAge != 600 {
		t.Fatalf("sign-in cookie %+v", flowCookie)
	}
	loc, _ := url.Parse(start.Header().Get("Location"))
	state := loc.Query().Get("state")
	if flowCookie.Value != state {
		t.Errorf("the cookie holds %q, want only the state", flowCookie.Value)
	}
	raw, ok, err := st.Get(context.Background(), flowKey(state))
	if err != nil || !ok {
		t.Fatalf("the sign-in is not in the store: %v %v", ok, err)
	}
	if strings.Contains(string(raw), state) || !strings.Contains(string(raw), `"r":"/_dovela/model"`) {
		t.Errorf("stored sign-in %s", raw)
	}

	br.h = b
	callback := i.authorize(start.Header().Get("Location"))
	if w := br.do("GET", callback, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/model" {
		t.Fatalf("callback on another replica: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	if _, ok, _ := st.Get(context.Background(), flowKey(state)); ok {
		t.Error("the sign-in stayed in the store")
	}
	br.h = a
	if page := br.do("GET", site+"/_dovela/", nil).Body.String(); !strings.Contains(page, "Grace Hopper") {
		t.Error("the session is not shared")
	}

	// The callback cannot be used again, on either replica.
	hits := i.tokenHits.Load()
	for _, h := range []http.Handler{a, b} {
		replay := &browser{h: h, cookies: map[string]*http.Cookie{flowCookie.Name: flowCookie}, ip: "198.51.100.30"}
		if w := replay.do("GET", callback, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("replayed callback: %d", w.Code)
		}
		if _, ok := replay.cookies["__Host-dovela_docs"]; ok {
			t.Error("a replayed callback opened a session")
		}
	}
	if i.tokenHits.Load() != hits {
		t.Error("a replayed callback reached the token endpoint")
	}
}

// TestDocsSignInStoreRefused: the callback must carry the state of this
// browser's cookie; a forged one does not use up the real sign-in.
func TestDocsSignInStoreRefused(t *testing.T) {
	i := newIDP(t)
	st := dovela.NewMemoryDocsStore()
	h := storeServer(t, i, st)
	n := 0
	for name, c := range map[string]struct {
		callback func(string) string
		cookie   func(*http.Cookie)
	}{
		"bad state":      {callback: func(u string) string { return regexp.MustCompile(`state=[^&]+`).ReplaceAllString(u, "state=forged") }},
		"no state":       {callback: func(u string) string { return regexp.MustCompile(`&?state=[^&]+`).ReplaceAllString(u, "") }},
		"no cookie":      {cookie: func(c *http.Cookie) { c.Name = "other" }},
		"other cookie":   {cookie: func(c *http.Cookie) { c.Value = random() }},
		"empty cookie":   {cookie: func(c *http.Cookie) { c.Value = "" }},
		"provider error": {callback: func(string) string { return docsRedirect + "?error=access_denied" }},
	} {
		n++
		t.Run(name, func(t *testing.T) {
			b := &browser{h: h, cookies: map[string]*http.Cookie{}, ip: fmt.Sprintf("198.51.100.%d", 40+n)}
			start := b.do("GET", site+"/_dovela/login/sso", nil)
			callback := i.authorize(start.Header().Get("Location"))
			genuine := callback
			if c.callback != nil {
				callback = c.callback(callback)
			}
			ck := b.cookies["__Host-dovela_docs_oidc"]
			if c.cookie != nil {
				delete(b.cookies, ck.Name)
				changed := *ck
				c.cookie(&changed)
				b.cookies[changed.Name] = &changed
			}
			if w := b.do("GET", callback, nil); w.Code != http.StatusUnauthorized {
				t.Errorf("callback: %d %s", w.Code, w.Body)
			}
			if _, ok := b.cookies["__Host-dovela_docs"]; ok {
				t.Error("a session was opened")
			}
			if name == "bad state" || name == "other cookie" {
				// The browser that started the sign-in still finishes it.
				victim := &browser{h: h, cookies: map[string]*http.Cookie{ck.Name: ck}, ip: b.ip}
				if w := victim.do("GET", genuine, nil); w.Code != http.StatusSeeOther {
					t.Errorf("the real callback after a forged one: %d", w.Code)
				}
			}
		})
	}
}

// TestDocsSignInWithoutStore: without a store, a sign-in must come back to
// the instance that started it.
func TestDocsSignInWithoutStore(t *testing.T) {
	i := newIDP(t)
	a, _ := docsServer(t, i, nil)
	b, _ := docsServer(t, i, nil)
	br := &browser{h: a, cookies: map[string]*http.Cookie{}}
	start := br.do("GET", site+"/_dovela/login/sso", nil)
	br.h = b
	if w := br.do("GET", i.authorize(start.Header().Get("Location")), nil); w.Code != http.StatusUnauthorized {
		t.Errorf("callback on another instance without a store: %d", w.Code)
	}
}

// downStore fails every call.
type downStore struct{}

var errDown = errors.New("store down")

func (downStore) Get(context.Context, string) ([]byte, bool, error) { return nil, false, errDown }
func (downStore) Set(context.Context, string, []byte, time.Duration) error {
	return errDown
}
func (downStore) Take(context.Context, string) ([]byte, bool, error) { return nil, false, errDown }
func (downStore) Delete(context.Context, string) error               { return errDown }
func (downStore) Increment(context.Context, string, int64, time.Duration) (int64, error) {
	return 0, errDown
}

// TestDocsSignInStoreDown: no sign-in starts or finishes while the store
// fails.
func TestDocsSignInStoreDown(t *testing.T) {
	i := newIDP(t)
	h := storeServer(t, i, downStore{})
	b := &browser{h: h, cookies: map[string]*http.Cookie{}}
	if w := b.do("GET", site+"/_dovela/login/sso", nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("start with the store down: %d", w.Code)
	}
	if _, ok := b.cookies["__Host-dovela_docs_oidc"]; ok {
		t.Error("a sign-in cookie was set")
	}
	si, err := NewDocsSignIn(docsSettings(i, nil))
	if err != nil {
		t.Fatal(err)
	}
	si.UseDocsStore(downStore{})
	r, _ := http.NewRequest("GET", docsRedirect+"?code=c&state=s", nil)
	r.AddCookie(&http.Cookie{Name: "__Host-dovela_docs_oidc", Value: "s"})
	if _, _, err := si.Finish(httptest.NewRecorder(), r); err == nil || !strings.Contains(err.Error(), "docs store") {
		t.Errorf("finish with the store down: %v", err)
	}
}
