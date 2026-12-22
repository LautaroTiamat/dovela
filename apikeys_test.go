package dovela

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const keysManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Keys", "version": "1.0.0", "module": "example.com/keys"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "keys.read", "method": "GET", "path": "/read", "summary": "Reads.", "security": "apikey", "status": 200},
    {"id": "keys.write", "method": "POST", "path": "/write", "summary": "Writes.", "security": "apikey bearer", "scopes": ["orders:write"], "status": 200}
  ]
}`

func keysRoutes() []Route {
	return []Route{
		{ID: "keys.read", Method: "GET", Path: "/read", Security: "apikey", Handle: echoPrincipal},
		{ID: "keys.write", Method: "POST", Path: "/write", Security: "apikey bearer", Scopes: []string{"orders:write"}, Handle: echoPrincipal},
	}
}

// Keys of the named key tests: random-looking, long enough.
const (
	keyOps     = "ops-key-9f8e7d6c5b4a3210zyxw"
	keyWriter  = "writer-key-0a1b2c3d4e5f6g7h8i"
	keyReader  = "reader-key-q1w2e3r4t5y6u7i8o9"
	keyExpired = "expired-key-z9x8c7v6b5n4m3l2"
)

func keysServer(t *testing.T, log *slog.Logger, opts ...Option) http.Handler {
	t.Helper()
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	srv, err := New(App{Manifest: []byte(keysManifest), Routes: keysRoutes()}, append([]Option{
		WithLogger(log), withAPIKeys(testKey),
		withNamedAPIKeys(
			apiKeyEntry{Name: "ops", Key: keyOps},
			apiKeyEntry{Name: "writer", Key: keyWriter, Scopes: []string{"orders:write", "orders:read"}, Expires: time.Now().Add(365 * 24 * time.Hour)},
			apiKeyEntry{Name: "reader", Key: keyReader, Scopes: []string{"orders:read"}},
			apiKeyEntry{Name: "old", Key: keyExpired, Expires: time.Now().Add(-time.Hour)},
		),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

func TestNamedAPIKeys(t *testing.T) {
	var logs strings.Builder
	h := keysServer(t, jsonLogger(&logs))
	cases := []struct {
		name, method, path, key string
		status                  int
		code, subject           string
		scopes                  []string
	}{
		{name: "legacy key", method: "GET", path: "/read", key: testKey, status: 200, subject: "apikey:1"},
		{name: "named key", method: "GET", path: "/read", key: keyOps, status: 200, subject: "apikey:ops"},
		{name: "scoped key on a route without scopes", method: "GET", path: "/read", key: keyReader, status: 200, subject: "apikey:reader", scopes: []string{"orders:read"}},
		{name: "unscoped key is not checked", method: "POST", path: "/write", key: keyOps, status: 200, subject: "apikey:ops"},
		{name: "legacy key is not checked", method: "POST", path: "/write", key: testKey, status: 200, subject: "apikey:1"},
		{name: "scoped key with the scope", method: "POST", path: "/write", key: keyWriter, status: 200, subject: "apikey:writer", scopes: []string{"orders:write", "orders:read"}},
		{name: "scoped key without the scope", method: "POST", path: "/write", key: keyReader, status: 403, code: "insufficient_scope"},
		{name: "expired key", method: "GET", path: "/read", key: keyExpired, status: 401, code: "invalid_api_key"},
		{name: "unknown key", method: "GET", path: "/read", key: keyOps + "x", status: 401, code: "invalid_api_key"},
		{name: "no key", method: "GET", path: "/read", status: 401, code: "invalid_api_key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hdr := map[string]string{}
			if c.key != "" {
				hdr["X-API-Key"] = c.key
			}
			w := do(h, c.method, c.path, hdr)
			if w.Code != c.status {
				t.Fatalf("status %d, want %d: %s", w.Code, c.status, w.Body)
			}
			if c.code != "" {
				if p := problemOf(t, w); p.Code != c.code {
					t.Fatalf("code %q, want %q", p.Code, c.code)
				}
				return
			}
			m := bodyOf(t, w)
			if m["scheme"] != "apikey" || m["subject"] != c.subject {
				t.Fatalf("principal %v, want subject %s", m, c.subject)
			}
			var got []string
			if s, ok := m["scopes"].([]any); ok {
				for _, v := range s {
					got = append(got, v.(string))
				}
			}
			if !slices.Equal(got, c.scopes) {
				t.Fatalf("scopes %v, want %v", got, c.scopes)
			}
		})
	}
	out := logs.String()
	if !strings.Contains(out, `"auth_error":"expired API key apikey:old"`) {
		t.Errorf("the access log does not say the key expired:\n%s", out)
	}
	if !strings.Contains(out, `"auth_error":"missing scope orders:write"`) || !strings.Contains(out, `"subject":"apikey:reader"`) {
		t.Errorf("the access log does not say which scope was missing:\n%s", out)
	}
	for _, k := range []string{testKey, keyOps, keyWriter, keyReader, keyExpired} {
		if strings.Contains(out, k) {
			t.Fatal("a key was logged")
		}
	}
}

func TestNamedAPIKeysAlone(t *testing.T) {
	// Named keys alone satisfy apikey endpoints.
	srv, err := New(App{Manifest: []byte(keysManifest), Routes: keysRoutes()}, quiet(), withNamedAPIKeys(apiKeyEntry{Name: "ops", Key: keyOps}))
	if err != nil {
		t.Fatal(err)
	}
	if w := do(srv.Handler(), "GET", "/read", map[string]string{"X-API-Key": keyOps}); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestNamedAPIKeysRefused(t *testing.T) {
	app := App{Manifest: []byte(keysManifest), Routes: keysRoutes()}
	cases := []struct {
		name string
		opts []Option
		want string
	}{
		{"bad name", []Option{withNamedAPIKeys(apiKeyEntry{Name: "Ops Team", Key: keyOps})}, "the name must have"},
		{"empty name", []Option{withNamedAPIKeys(apiKeyEntry{Key: keyOps})}, "#1: the name must have"},
		{"repeated name", []Option{withNamedAPIKeys(apiKeyEntry{Name: "a", Key: keyOps}, apiKeyEntry{Name: "a", Key: keyWriter})}, "#2 (a): the name is used by another key"},
		{"short key", []Option{withNamedAPIKeys(apiKeyEntry{Name: "a", Key: "short-key"})}, "shorter than 24"},
		{"weak key", []Option{withNamedAPIKeys(apiKeyEntry{Name: "a", Key: strings.Repeat("ab12", 8)})}, "too easy to guess"},
		{"repeated key", []Option{withNamedAPIKeys(apiKeyEntry{Name: "a", Key: keyOps}, apiKeyEntry{Name: "b", Key: keyOps})}, "#2 (b): the key is the same as another key"},
		{"repeated legacy key", []Option{withAPIKeys(keyOps, keyWriter, keyOps)}, "API key #3 repeats an earlier key"},
		{"key in both lists", []Option{withAPIKeys(keyOps), withNamedAPIKeys(apiKeyEntry{Name: "a", Key: keyOps})}, `"a" is also in API_KEYS`},
		{"key in both lists, other order", []Option{withNamedAPIKeys(apiKeyEntry{Name: "a", Key: keyOps}), withAPIKeys(keyOps)}, `"a" is also in API_KEYS`},
		{"bad scope", []Option{withNamedAPIKeys(apiKeyEntry{Name: "a", Key: keyOps, Scopes: []string{`x"y`}})}, "invalid scope"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := New(app, append([]Option{quiet()}, c.opts...)...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			for _, k := range []string{keyOps, keyWriter, "short-key", strings.Repeat("ab12", 8)} {
				if strings.Contains(err.Error(), k) {
					t.Fatal("the error reveals a key")
				}
			}
		})
	}
}

func TestWeakKey(t *testing.T) {
	for k, want := range map[string]bool{
		strings.Repeat("a", 40):                  true,
		"passwordpasswordpassword":               true, // 7 distinct
		"abcdefgh":                               false,
		"abcdefghabcdefghabcdefgh":               true, // a repeated pattern
		"abcdefghabcdefghabcdefghX":              false,
		keyOps:                                   false,
		"0123456789abcdef0123456789abcdef":       true,
		"f3a9c1e07b2d4c58a6e1f09b3d7c2a4e":       false,
		"Kq8-zP2_vN5.wR7~tY1+uM4/xL6=sB3!":       false,
		"aaaaaaaaaaaaaaaaaaaaaaaabcdefghij":      false, // distinct enough, not periodic
		"changeme-changeme-changeme-changeme-ch": true,
	} {
		if got := weakKey(k); got != want {
			t.Errorf("weakKey(%q) = %v, want %v", k, got, want)
		}
	}
}

func TestParseNamedKeys(t *testing.T) {
	keys, problems := parseNamedKeys([]string{
		"ops||" + "|" + keyOps,
		"writer|orders:write  orders:read|2030-01-31|" + keyWriter + "\nreader|orders:read||key|with|pipes-0123456789abcdef",
	})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if len(keys) != 3 {
		t.Fatalf("%d keys", len(keys))
	}
	if keys[0].Name != "ops" || keys[0].Key != keyOps || keys[0].Scopes != nil || !keys[0].Expires.IsZero() {
		t.Errorf("first key %+v", keys[0])
	}
	if !slices.Equal(keys[1].Scopes, []string{"orders:write", "orders:read"}) || !keys[1].Expires.Equal(time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("second key %+v", keys[1])
	}
	if keys[2].Key != "key|with|pipes-0123456789abcdef" {
		t.Errorf("the key may contain '|': %q", keys[2].Key)
	}

	_, problems = parseNamedKeys([]string{"just-a-key-0123456789abcdef", "ok||tomorrow|" + keyOps})
	if len(problems) != 2 || problems[0].reason != "format" || problems[1].reason != "date" || problems[1].entry != 2 || problems[1].name != "ok" {
		t.Fatalf("problems %+v", problems)
	}
	if txt := problems[0].text("es"); !strings.Contains(txt, "nombre|scopes|vencimiento|clave") || strings.Contains(txt, "0123456789") {
		t.Errorf("message %q", txt)
	}
}

func TestNamedAPIKeySettings(t *testing.T) {
	entries := "ops|||" + keyOps + ",writer|orders:write|2099-12-31|" + keyWriter
	var cfg Settings
	code, _, stderr, _ := runWith(t, map[string]string{"API_KEYS_NAMED": entries, "DOCS_ENABLED": "false"}, &cfg, func(svc *Service) (*Server, error) {
		return New(App{Manifest: []byte(keysManifest), Routes: keysRoutes()}, svc.Options()...)
	})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(cfg.APIKeysNamed) != 2 {
		t.Fatalf("%v", len(cfg.APIKeysNamed))
	}

	// From a file, one entry per line.
	file := "ops|||" + keyOps + "\nwriter|orders:write||" + keyWriter + "\n"
	var out, errOut bytes.Buffer
	code = run(context.Background(), nil, &Settings{}, func(svc *Service) (*Server, error) {
		srv, err := New(App{Manifest: []byte(keysManifest), Routes: keysRoutes()}, svc.Options()...)
		if err == nil {
			if w := do(srv.Handler(), "POST", "/write", map[string]string{"X-API-Key": keyWriter}); w.Code != 200 {
				t.Errorf("status %d", w.Code)
			}
		}
		return srv, err
	}, runIO{
		lookup:   envOf(map[string]string{"API_KEYS_NAMED_FILE": "/run/secrets/keys", "DOCS_ENABLED": "false"}),
		readFile: func(string) ([]byte, error) { return []byte(file), nil },
		stdout:   &out,
		stderr:   &errOut,
		serve:    func(context.Context, *Server, string) error { return nil },
	})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}

	// Problems are reported with the other configuration errors, translated,
	// without the keys.
	code, _, stderr, _ = runWith(t, map[string]string{
		"APP_LANGUAGE": "es", "API_KEYS": keyOps,
		"API_KEYS_NAMED": "Bad|||" + keyWriter + ",dup|||" + keyOps + ",weak|||" + strings.Repeat("xy", 20),
	}, &Settings{}, testServer)
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"API_KEYS_NAMED, entrada #1: el nombre", "#2 (dup): la clave es igual a otra clave", "#3 (weak): la clave es demasiado fácil"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("missing %q in:\n%s", want, stderr)
		}
	}
	for _, k := range []string{keyOps, keyWriter, strings.Repeat("xy", 20)} {
		if strings.Contains(stderr, k) {
			t.Fatal("a key was printed")
		}
	}

	code, _, stderr, _ = runWith(t, map[string]string{"API_KEYS_NAMED": "a|||" + runDocsKey, "DOCS_ACCESS_KEY": runDocsKey}, &Settings{}, testServer)
	if code != 1 || !strings.Contains(stderr, "DOCS_ACCESS_KEY must differ from every key in API_KEYS_NAMED") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestKeyWarnings(t *testing.T) {
	var logs strings.Builder
	_, err := New(App{Manifest: []byte(keysManifest), Routes: keysRoutes()}, WithLogger(jsonLogger(&logs)),
		withAPIKeys(testKey, strings.Repeat("ab", 12)),
		withNamedAPIKeys(
			apiKeyEntry{Name: "soon", Key: keyWriter, Expires: time.Now().Add(72 * time.Hour)},
			apiKeyEntry{Name: "later", Key: keyReader, Expires: time.Now().Add(30 * 24 * time.Hour)},
			apiKeyEntry{Name: "old", Key: keyExpired, Expires: time.Now().Add(-time.Minute)},
		))
	if err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	for _, want := range []string{`"key":"apikey:2"`, "easy to guess", `"key":"apikey:soon"`, "expires soon", `"key":"apikey:old"`, "has expired"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "apikey:later") || strings.Contains(out, "apikey:1\"") {
		t.Errorf("warned about a good key:\n%s", out)
	}
	for _, k := range []string{testKey, strings.Repeat("ab", 12), keyWriter, keyReader, keyExpired} {
		if strings.Contains(out, k) {
			t.Fatal("a key was logged")
		}
	}
}

// //dovela:scope on an endpoint that takes API keys alone: named keys with
// scopes must hold them; the keys of withAPIKeys and named keys without
// scopes are trusted service credentials.
func TestScopesOnAPIKeyRoutes(t *testing.T) {
	const manifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Keys", "version": "1.0.0", "module": "example.com/keys"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "books.read", "method": "GET", "path": "/books", "summary": "Reads.", "security": "apikey", "scopes": ["books:read"], "status": 200},
    {"id": "books.write", "method": "POST", "path": "/books", "summary": "Writes.", "security": "apikey", "scopes": ["books:write"], "status": 200}
  ]
}`
	routes := []Route{
		{ID: "books.read", Method: "GET", Path: "/books", Security: "apikey", Scopes: []string{"books:read"}, Handle: echoPrincipal},
		{ID: "books.write", Method: "POST", Path: "/books", Security: "apikey", Scopes: []string{"books:write"}, Handle: echoPrincipal},
	}
	var logs strings.Builder
	srv, err := New(App{Manifest: []byte(manifest), Routes: routes}, WithLogger(jsonLogger(&logs)), withAPIKeys(testKey),
		withNamedAPIKeys(
			apiKeyEntry{Name: "ops", Key: keyOps},
			apiKeyEntry{Name: "writer", Key: keyWriter, Scopes: []string{"books:read", "books:write"}},
			apiKeyEntry{Name: "reader", Key: keyReader, Scopes: []string{"books:read"}},
		))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	for _, c := range []struct {
		name, method, key string
		status            int
	}{
		{"reader reads", "GET", keyReader, 200},
		{"reader cannot write", "POST", keyReader, 403},
		{"writer writes", "POST", keyWriter, 200},
		{"unscoped named key", "POST", keyOps, 200},
		{"key of withAPIKeys", "POST", testKey, 200},
		{"no key", "POST", "", 401},
	} {
		hdr := map[string]string{}
		if c.key != "" {
			hdr["X-API-Key"] = c.key
		}
		w := do(h, c.method, "/books", hdr)
		if w.Code != c.status {
			t.Errorf("%s: %d, want %d: %s", c.name, w.Code, c.status, w.Body)
		}
		if w.Code == 403 {
			if p := problemOf(t, w); p.Code != "insufficient_scope" || w.Header().Get("WWW-Authenticate") != "" {
				t.Errorf("%s: %s %v", c.name, p.Code, w.Header())
			}
		}
	}
	if strings.Contains(logs.String(), "restrict nothing") {
		t.Error("warned although endpoints declare scopes")
	}
	// A public endpoint still cannot require scopes.
	_, err = New(App{Manifest: []byte(manifest), Routes: []Route{{ID: "books.read", Method: "GET", Path: "/books", Security: "none", Scopes: []string{"books:read"}, Handle: echoPrincipal}}},
		quiet(), withAPIKeys(testKey))
	if err == nil || !strings.Contains(err.Error(), "scopes need apikey or bearer security") {
		t.Errorf("scopes on a public route: %v", err)
	}
}

// Scopes on named keys while no endpoint declares any restrict nothing:
// Dovela warns at startup.
func TestScopedKeysWithoutScopedRoutes(t *testing.T) {
	for _, c := range []struct {
		name   string
		keys   []apiKeyEntry
		warned bool
	}{
		{"scoped key", []apiKeyEntry{{Name: "reader", Key: keyReader, Scopes: []string{"books:read"}}}, true},
		{"unscoped key", []apiKeyEntry{{Name: "ops", Key: keyOps}}, false},
	} {
		var logs strings.Builder
		routes := []Route{{ID: "keys.read", Method: "GET", Path: "/read", Security: "apikey", Handle: echoPrincipal}}
		if _, err := New(App{Manifest: []byte(keysManifest), Routes: routes}, WithLogger(jsonLogger(&logs)), withNamedAPIKeys(c.keys...)); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(logs.String(), "scopes on named API keys restrict nothing"); got != c.warned {
			t.Errorf("%s: warned %v, want %v", c.name, got, c.warned)
		}
	}
}
