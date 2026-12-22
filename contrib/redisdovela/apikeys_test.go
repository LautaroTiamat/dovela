package redisdovela

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
)

func newRevocations(t *testing.T) (*APIKeyRevocations, *miniredis.Miniredis) {
	t.Helper()
	m := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	return NewAPIKeyRevocations(c, "keys:", time.Second), m
}

func TestAPIKeyRevocations(t *testing.T) {
	ctx := context.Background()
	r, m := newRevocations(t)
	if names, err := r.Revoked(ctx); err != nil || len(names) != 0 {
		t.Fatalf("no set: %v %v", names, err)
	}
	for _, n := range []string{"billing", "ops", "billing"} {
		if err := r.Revoke(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	names, err := r.Revoked(ctx)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"billing", "ops"}) {
		t.Fatalf("Revoked: %v %v", names, err)
	}
	if ok, _ := m.SIsMember("keys:revoked", "billing"); !ok {
		t.Error("the set is not <prefix>revoked")
	}
	if err := r.Restore(ctx, "billing"); err != nil {
		t.Fatal(err)
	}
	if err := r.Restore(ctx, "never-revoked"); err != nil {
		t.Errorf("restoring a key that is not revoked: %v", err)
	}
	if names, _ := r.Revoked(ctx); !slices.Equal(names, []string{"ops"}) {
		t.Errorf("after Restore: %v", names)
	}
	for _, bad := range []string{"", "Billing", "a b", strings.Repeat("a", 65), "ops\n"} {
		if err := r.Revoke(ctx, bad); err == nil || !strings.Contains(err.Error(), "lower-case") {
			t.Errorf("Revoke(%q): %v", bad, err)
		}
		if err := r.Restore(ctx, bad); err == nil {
			t.Errorf("Restore(%q) was accepted", bad)
		}
	}
	// Written by redis-cli, any member comes back; dovela ignores the
	// names no key has.
	if _, err := m.SAdd("keys:revoked", "Not A Name"); err != nil {
		t.Fatal(err)
	}
	if names, _ := r.Revoked(ctx); len(names) != 2 {
		t.Errorf("members: %v", names)
	}
}

func TestAPIKeyRevocationsBound(t *testing.T) {
	ctx := context.Background()
	r, m := newRevocations(t)
	members := make([]string, maxRevokedAPIKeys)
	for i := range members {
		members[i] = "k" + strconv.Itoa(i)
	}
	if _, err := m.SAdd("keys:revoked", members...); err != nil {
		t.Fatal(err)
	}
	if names, err := r.Revoked(ctx); err != nil || len(names) != maxRevokedAPIKeys {
		t.Fatalf("at the bound: %d %v", len(names), err)
	}
	_ = r.Revoke(ctx, "one-more")
	if names, err := r.Revoked(ctx); err == nil || names != nil || !strings.Contains(err.Error(), "too many revoked API keys") {
		t.Fatalf("over the bound: %d %v", len(names), err)
	}
}

func TestAPIKeyRevocationsErrors(t *testing.T) {
	ctx := context.Background()
	r, m := newRevocations(t)
	// Another type under the key.
	if err := m.Set("keys:revoked", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Revoked(ctx); err == nil || !strings.Contains(err.Error(), "reading the revoked API keys") {
		t.Errorf("wrong type: %v", err)
	}
	m.Close()
	if _, err := r.Revoked(ctx); err == nil {
		t.Error("a closed server answered")
	}
	if err := r.Revoke(ctx, "ops"); err == nil {
		t.Error("Revoke on a closed server")
	}
	// The timeout bounds a server that does not answer.
	m2 := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m2.Addr(), MaxRetries: -1, ContextTimeoutEnabled: true})
	t.Cleanup(func() { _ = c.Close() })
	m2.SetError("LOADING")
	if _, err := NewAPIKeyRevocations(c, "keys:", 50*time.Millisecond).Revoked(ctx); err == nil {
		t.Error("an error reply was accepted")
	}
}

// Keys of the end-to-end test.
const (
	revOps     = "ops-key-9f8e7d6c5b4a3210zyxw"
	revBilling = "billing-key-m3n4b5v6c7x8z9a0s1"
)

const revManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Rev", "version": "1.0.0", "module": "example.com/rev"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [{"id": "rev.read", "method": "GET", "path": "/read", "summary": "Reads.", "security": "apikey", "status": 200}]
}`

func TestSetupAPIKeyRevocation(t *testing.T) {
	m := miniredis.RunT(t)
	if _, err := m.SAdd("dovela:apikeys:revoked", "ops"); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	settings := dovela.DefaultSettings()
	settings.APIKeysNamed = []string{"ops|||" + revOps, "billing|||" + revBilling}
	settings.Docs.Enabled = new(bool)
	svc := dovela.NewService(context.Background(), settings, log)
	base := len(svc.Options())
	if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr(), APIKeyRevocation: true}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Stop() }()
	if len(svc.Options()) != base+2 {
		t.Errorf("options: %d, want the limiter and the revocations", len(svc.Options()))
	}
	if !strings.Contains(logs.String(), "API key revocations shared by replicas") || !strings.Contains(logs.String(), "set=dovela:apikeys:revoked") {
		t.Errorf("logs: %s", logs.String())
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(revManifest), Routes: []dovela.Route{{
		ID: "rev.read", Method: "GET", Path: "/read", Security: "apikey",
		Handle: func(w http.ResponseWriter, r *http.Request) error { w.WriteHeader(http.StatusNoContent); return nil },
	}}}, svc.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	get := func(key string) int {
		r := httptest.NewRequest("GET", "/read", nil)
		r.Header.Set("X-API-Key", key)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w.Code
	}
	// The list is fetched when the server is built.
	if get(revOps) != http.StatusUnauthorized || get(revBilling) != http.StatusNoContent {
		t.Fatal("the revoked key was accepted, or the other one refused")
	}

	// Off: nothing is added.
	svc = dovela.NewService(context.Background(), settings, log)
	base = len(svc.Options())
	if _, err := Setup(svc, Settings{URL: "redis://" + m.Addr()}); err != nil {
		t.Fatal(err)
	}
	if len(svc.Options()) != base+1 {
		t.Errorf("revocations off: %d options", len(svc.Options())-base)
	}
	_ = svc.Stop()

	// It needs the server.
	if c, err := Setup(svc, Settings{APIKeyRevocation: true}); c != nil || err == nil || !strings.Contains(err.Error(), "REDIS_APIKEY_REVOCATION needs REDIS_URL") {
		t.Errorf("without REDIS_URL: %v %v", c, err)
	}
}

func TestCheckAPIKeyRevocation(t *testing.T) {
	en, es := dovela.Settings{}, dovela.Settings{Language: "es"}
	for name, c := range map[string]struct {
		s    Settings
		st   dovela.Settings
		want string
	}{
		"no url":           {Settings{APIKeyRevocation: true}, en, "REDIS_APIKEY_REVOCATION needs REDIS_URL"},
		"no url es":        {Settings{APIKeyRevocation: true}, es, "REDIS_APIKEY_REVOCATION requiere REDIS_URL"},
		"both without":     {Settings{APIKeyRevocation: true, DocsState: true}, en, "REDIS_DOCS_STATE needs REDIS_URL"},
		"short refresh":    {Settings{URL: "redis://localhost", Timeout: time.Second, APIKeyRevocation: true, APIKeyRefresh: 500 * time.Millisecond}, en, "REDIS_APIKEY_REFRESH must be at least 1s"},
		"short refresh es": {Settings{URL: "redis://localhost", Timeout: time.Second, APIKeyRevocation: true, APIKeyRefresh: time.Millisecond}, es, "REDIS_APIKEY_REFRESH debe ser al menos 1s"},
	} {
		if err := c.s.Check(c.st); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if err := (Settings{APIKeyRevocation: true, DocsState: true}).Check(en); err == nil || !strings.Contains(err.Error(), "REDIS_APIKEY_REVOCATION needs REDIS_URL") {
		t.Errorf("both errors are reported: %v", err)
	}
	if err := (Settings{URL: "redis://localhost", Timeout: time.Second, APIKeyRevocation: true}).Check(en); err != nil {
		t.Errorf("valid: %v", err)
	}
	if err := (Settings{URL: "redis://localhost", Timeout: time.Second, APIKeyRefresh: time.Millisecond}).Check(en); err != nil {
		t.Errorf("the refresh of revocations that are off: %v", err)
	}
}
