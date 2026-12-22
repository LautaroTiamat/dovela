package dovela

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// syncLog is a log destination that goroutines may share.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *syncLog) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

func (l *syncLog) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// More keys of the rotation tests.
const (
	keyBilling = "billing-key-m3n4b5v6c7x8z9a0s1"
	keyStable  = "stable-key-p0o9i8u7y6t5r4e3w2"
)

// writeKeyFile writes a key file and gives it a modification time of its
// own: file systems may keep times coarser than the tests run.
func writeKeyFile(t *testing.T, path, content string, version int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Date(2026, 1, 1, 0, 0, version, 0, time.UTC)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

// quietLog is a log without the access log records.
func quietLog(out string) string {
	var keep []string
	for line := range strings.Lines(out) {
		if !strings.Contains(line, `"msg":"request"`) {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "")
}

func fileServer(t *testing.T, log *slog.Logger, opts ...Option) *Server {
	t.Helper()
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	srv, err := New(App{Manifest: []byte(keysManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: keysRoutes()}, append([]Option{WithLogger(log)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func status(h http.Handler, key string) int {
	return do(h, "GET", "/read", map[string]string{"X-API-Key": key}).Code
}

// reloadNow makes the next request check the key files.
func reloadNow(srv *Server) { srv.keyFiles.next.Store(0) }

func TestAPIKeyFilesReload(t *testing.T) {
	dir := t.TempDir()
	keys, named := filepath.Join(dir, "keys"), filepath.Join(dir, "named")
	writeKeyFile(t, keys, testKey, 1)
	writeKeyFile(t, named, "ops|||"+keyOps+"\nstable|||"+keyStable+"\n", 1)
	var logs syncLog
	srv := fileServer(t, logs.logger(), withAPIKeyFiles(keys, named, time.Second))
	h := srv.Handler()
	for key, want := range map[string]int{testKey: 200, keyOps: 200, keyStable: 200, keyBilling: 401} {
		if got := status(h, key); got != want {
			t.Fatalf("before the reload: status %d, want %d", got, want)
		}
	}

	// Add billing, remove ops, rotate stable's neighbor: the next check
	// picks the change up, for that same request.
	writeKeyFile(t, named, "billing|orders:read||"+keyBilling+"\nstable|||"+keyStable+"\n", 2)
	writeKeyFile(t, keys, keyReader, 2)
	reloadNow(srv)
	if got := status(h, keyBilling); got != 200 {
		t.Fatalf("added key: status %d", got)
	}
	for key, want := range map[string]int{testKey: 401, keyReader: 200, keyOps: 401, keyStable: 200} {
		if got := status(h, key); got != want {
			t.Errorf("after the reload: status %d, want %d", got, want)
		}
	}
	w := do(h, "GET", "/read", map[string]string{"X-API-Key": keyBilling})
	if m := bodyOf(t, w); m["subject"] != "apikey:billing" {
		t.Errorf("principal %v", m)
	}
	out := logs.String()
	if !strings.Contains(out, `"msg":"dovela: API keys reloaded","keys":1,"named_keys":2,"added":["billing"],"removed":["ops"],"changed":[]`) {
		t.Errorf("reload log:\n%s", out)
	}
	for _, k := range []string{testKey, keyOps, keyStable, keyBilling, keyReader} {
		if strings.Contains(out, k) {
			t.Fatal("a key was logged")
		}
	}

	// A key renewed under the same name is reported as changed.
	logs.Reset()
	writeKeyFile(t, named, "billing|orders:read||"+keyWriter+"\nstable|||"+keyStable+"\n", 3)
	reloadNow(srv)
	if status(h, keyWriter) != 200 || status(h, keyBilling) != 401 {
		t.Error("the renewed key was not applied")
	}
	if !strings.Contains(logs.String(), `"changed":["billing"]`) {
		t.Errorf("reload log:\n%s", logs.String())
	}

	// Nothing changed: nothing is logged.
	logs.Reset()
	reloadNow(srv)
	status(h, keyWriter)
	if quietLog(logs.String()) != "" {
		t.Errorf("a check without changes logged:\n%s", logs.String())
	}
}

func TestAPIKeyFilesThrottled(t *testing.T) {
	dir := t.TempDir()
	named := filepath.Join(dir, "named")
	writeKeyFile(t, named, "ops|||"+keyOps, 1)
	srv := fileServer(t, nil, withAPIKeyFiles("", named, time.Hour))
	h := srv.Handler()
	writeKeyFile(t, named, "billing|||"+keyBilling, 2)
	for range 5 {
		if status(h, keyOps) != 200 || status(h, keyBilling) != 401 {
			t.Fatal("the files were checked before the interval passed")
		}
	}
	reloadNow(srv)
	if status(h, keyBilling) != 200 || status(h, keyOps) != 401 {
		t.Fatal("the files were not checked once the interval passed")
	}
	if n := srv.keyFiles.next.Load(); n < time.Now().Add(59*time.Minute).UnixNano() {
		t.Error("the next check is not an interval away")
	}
}

func TestAPIKeyFilesKeepCodeLists(t *testing.T) {
	// A list without a file keeps the keys given in code.
	dir := t.TempDir()
	named := filepath.Join(dir, "named")
	writeKeyFile(t, named, "ops|||"+keyOps, 1)
	srv := fileServer(t, nil, withAPIKeys(testKey), withNamedAPIKeys(apiKeyEntry{Name: "code", Key: keyReader}), withAPIKeyFiles("", named, time.Second))
	h := srv.Handler()
	if status(h, testKey) != 200 || status(h, keyOps) != 200 || status(h, keyReader) != 401 {
		t.Fatal("the named file replaces the named keys of code, and only them")
	}
	writeKeyFile(t, named, "billing|||"+keyBilling, 2)
	reloadNow(srv)
	if status(h, testKey) != 200 || status(h, keyBilling) != 200 || status(h, keyOps) != 401 {
		t.Fatal("reload")
	}
}

func TestAPIKeyFilesRefused(t *testing.T) {
	dir := t.TempDir()
	keys, named := filepath.Join(dir, "keys"), filepath.Join(dir, "named")
	writeKeyFile(t, keys, testKey, 1)
	writeKeyFile(t, named, "ops|||"+keyOps+"\nstable|||"+keyStable, 1)
	var logs syncLog
	srv := fileServer(t, logs.logger(), withDocs(docsConfig{AccessKey: runDocsKey}), withAPIKeyFiles(keys, named, time.Second))
	h := srv.Handler()
	cases := []struct {
		name, keys, named, want string
	}{
		{"short key", testKey, "ops|||short-key", "#1 (ops): the key is shorter than 24"},
		{"bad entry", testKey, "ops||" + keyOps, "must be name|scopes|expiry|key"},
		{"weak key", testKey, "ops|||" + strings.Repeat("ab12", 8), "too easy to guess"},
		{"repeated name", testKey, "ops|||" + keyOps + "\nops|||" + keyBilling, "the name is used by another key"},
		{"key in both lists", keyOps, "ops|||" + keyOps, "is also in API_KEYS"},
		{"short legacy key", "short-key", "ops|||" + keyOps, "API key #1 is shorter than 24"},
		{"docs access key", testKey, "ops|||" + runDocsKey, "equals the docs access key"},
		{"no key at all", "", "", "hold no key"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logs.Reset()
			writeKeyFile(t, keys, c.keys, 10+i)
			writeKeyFile(t, named, c.named, 10+i)
			reloadNow(srv)
			if status(h, keyOps) != 200 || status(h, testKey) != 200 || status(h, keyStable) != 200 {
				t.Fatal("the current keys must stay in use")
			}
			out := logs.String()
			if !strings.Contains(out, "reloading the API keys failed; the current keys stay in use") || !strings.Contains(out, c.want) {
				t.Fatalf("log, want %q:\n%s", c.want, out)
			}
			for _, k := range []string{"short-key", keyOps, keyBilling, strings.Repeat("ab12", 8), runDocsKey, testKey} {
				if strings.Contains(out, k) {
					t.Fatal("a key was logged")
				}
			}
			// The same version is not tried, nor reported, again.
			logs.Reset()
			reloadNow(srv)
			status(h, keyOps)
			if quietLog(logs.String()) != "" {
				t.Fatalf("the failed version was reported twice:\n%s", logs.String())
			}
		})
	}

	// A missing file keeps the keys too, and is logged at most once a minute.
	logs.Reset()
	_ = os.Remove(named)
	reloadNow(srv)
	status(h, keyOps)
	reloadNow(srv)
	if status(h, keyOps) != 200 {
		t.Fatal("a missing file removed the keys")
	}
	if n := strings.Count(logs.String(), "checking the API key files failed"); n != 1 {
		t.Errorf("%d errors for a missing file:\n%s", n, logs.String())
	}

	// Fixed files are applied.
	writeKeyFile(t, keys, testKey, 100)
	writeKeyFile(t, named, "billing|||"+keyBilling, 100)
	reloadNow(srv)
	if status(h, keyBilling) != 200 || status(h, keyOps) != 401 {
		t.Fatal("fixed files were not applied")
	}
}

func TestAPIKeyFilesSymlinkSwap(t *testing.T) {
	// A Kubernetes secret volume: the file is a link through "..data", a
	// link to a directory of the current version that is swapped at once.
	dir := t.TempDir()
	v1, v2 := filepath.Join(dir, "..2026_01_01_v1"), filepath.Join(dir, "..2026_01_02_v2")
	for i, v := range []string{v1, v2} {
		if err := os.Mkdir(v, 0o700); err != nil {
			t.Fatal(err)
		}
		content := "ops|||" + keyOps
		if i == 1 {
			content = "billing|||" + keyBilling
		}
		writeKeyFile(t, filepath.Join(v, "named"), content, i+1)
	}
	data := filepath.Join(dir, "..data")
	if err := os.Symlink(filepath.Base(v1), data); err != nil {
		t.Skip("symbolic links are not available:", err)
	}
	named := filepath.Join(dir, "named")
	if err := os.Symlink(filepath.Join("..data", "named"), named); err != nil {
		t.Fatal(err)
	}
	srv := fileServer(t, nil, withAPIKeyFiles("", named, time.Second))
	h := srv.Handler()
	if status(h, keyOps) != 200 {
		t.Fatal("first version")
	}
	tmp := filepath.Join(dir, "..data_tmp")
	if err := os.Symlink(filepath.Base(v2), tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, data); err != nil {
		t.Fatal(err)
	}
	reloadNow(srv)
	if status(h, keyBilling) != 200 || status(h, keyOps) != 401 {
		t.Fatal("the swapped link was not followed")
	}
}

func TestAPIKeyFilesRenameIntoPlace(t *testing.T) {
	dir := t.TempDir()
	named := filepath.Join(dir, "named")
	writeKeyFile(t, named, "ops|||"+keyOps, 1)
	srv := fileServer(t, nil, withAPIKeyFiles("", named, time.Second))
	h := srv.Handler()
	tmp := filepath.Join(dir, ".named.tmp")
	writeKeyFile(t, tmp, "billing|||"+keyBilling, 2)
	if err := os.Rename(tmp, named); err != nil {
		t.Fatal(err)
	}
	reloadNow(srv)
	if status(h, keyBilling) != 200 || status(h, keyOps) != 401 {
		t.Fatal("the file renamed into place was not read")
	}
}

func TestAPIKeyFilesConcurrent(t *testing.T) {
	// Requests during reloads see one table or the other, never a mix: the
	// stable key always works. Run with -race.
	dir := t.TempDir()
	named := filepath.Join(dir, "named")
	writeKeyFile(t, named, "stable|||"+keyStable+"\nops|||"+keyOps, 1)
	srv := fileServer(t, nil, withRateLimit(0, 0), withAPIKeyFiles("", named, time.Second))
	h := srv.Handler()
	var wg sync.WaitGroup
	var bad atomic.Int32
	stop := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if status(h, keyStable) != 200 {
					bad.Add(1)
				}
				if c := status(h, keyOps); c != 200 && c != 401 {
					bad.Add(1)
				}
			}
		})
	}
	for i := 2; i < 40; i++ {
		content := "stable|||" + keyStable
		if i%2 == 1 {
			content += "\nops|||" + keyOps
		}
		// Written atomically, as Kubernetes does: a file rewritten in place
		// can be read half written.
		tmp := named + ".tmp"
		writeKeyFile(t, tmp, content, i)
		if err := os.Rename(tmp, named); err != nil {
			t.Fatal(err)
		}
		reloadNow(srv)
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wg.Wait()
	if bad.Load() > 0 {
		t.Fatalf("%d requests saw a broken table", bad.Load())
	}
}

func TestAPIKeyFilesAtStartup(t *testing.T) {
	dir := t.TempDir()
	named := filepath.Join(dir, "named")
	app := App{Manifest: []byte(keysManifest), Routes: keysRoutes()}
	for name, c := range map[string]struct {
		opt  Option
		file string
		want string
	}{
		"missing file":  {withAPIKeyFiles("", filepath.Join(dir, "missing"), time.Second), "", "API key files: open"},
		"invalid key":   {withAPIKeyFiles("", named, time.Second), "ops|||" + strings.Repeat("ab12", 8), "too easy to guess"},
		"no file":       {withAPIKeyFiles("", "", time.Second), "", "needs API_KEYS_FILE"},
		"interval":      {withAPIKeyFiles("", named, 500*time.Millisecond), "", "at least 1s"},
		"negative":      {withAPIKeyFiles("", named, -time.Second), "", "at least 1s"},
		"no key at all": {withAPIKeyFiles("", named, time.Second), "", "some endpoints require an API key but none is configured"},
	} {
		writeKeyFile(t, named, c.file, 1)
		_, err := New(app, quiet(), c.opt)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		} else if strings.Contains(err.Error(), "ab12ab12") {
			t.Errorf("%s: the error reveals a key", name)
		}
	}
}

func TestAPIKeyReloadSettings(t *testing.T) {
	dir := t.TempDir()
	named := filepath.Join(dir, "named")
	writeKeyFile(t, named, "ops|||"+keyOps, 1)
	var cfg Settings
	var srv *Server
	var logs syncLog
	code := run(context.Background(), nil, &cfg, func(svc *Service) (*Server, error) {
		var err error
		srv, err = New(App{Manifest: []byte(keysManifest), Routes: keysRoutes()}, svc.Options(WithLogger(logs.logger()))...)
		return srv, err
	}, runIO{
		lookup:   envOf(map[string]string{"API_KEYS_NAMED_FILE": named, "API_KEYS_RELOAD": "30s", "DOCS_ENABLED": "false"}),
		readFile: os.ReadFile, stdout: &logs, stderr: &logs,
		serve: func(context.Context, *Server, string) error { return nil },
	})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, logs.String())
	}
	if cfg.APIKeysNamedFile != named || cfg.APIKeysReload != 30*time.Second || len(cfg.APIKeysNamed) != 1 {
		t.Fatalf("settings %q %v %d", cfg.APIKeysNamedFile, cfg.APIKeysReload, len(cfg.APIKeysNamed))
	}
	if srv.keyFiles == nil || srv.keyFiles.every != 30*time.Second {
		t.Fatal("API_KEYS_RELOAD did not turn the reload on")
	}
	writeKeyFile(t, named, "billing|||"+keyBilling, 2)
	reloadNow(srv)
	if status(srv.Handler(), keyBilling) != 200 {
		t.Fatal("the named file was not reloaded")
	}

	// Without files the reload can do nothing: a warning says so.
	logs.Reset()
	code, stdout, stderr, _ := runWith(t, map[string]string{"API_KEYS": runAPIKey, "API_KEYS_RELOAD": "1m", "DOCS_ENABLED": "false"}, &Settings{}, testServer)
	if code != 0 || !strings.Contains(stdout, "API_KEYS_RELOAD is set, but the API keys come from environment variables") {
		t.Errorf("exit %d: %s %s", code, stdout, stderr)
	}
	// Off by default: no reload, no warning.
	code, stdout, _, _ = runWith(t, map[string]string{"API_KEYS": runAPIKey, "DOCS_ENABLED": "false"}, &Settings{}, testServer)
	if code != 0 || strings.Contains(stdout, "API_KEYS_RELOAD") {
		t.Errorf("exit %d: %s", code, stdout)
	}
	for vars, want := range map[string]string{
		"en": "API_KEYS_RELOAD must be 0 (off) or at least 1s",
		"es": "API_KEYS_RELOAD debe ser 0 (apagado) o al menos 1s",
	} {
		code, _, stderr, _ = runWith(t, map[string]string{"API_KEYS": runAPIKey, "API_KEYS_RELOAD": "500ms", "APP_LANGUAGE": vars, "DOCS_ENABLED": "false"}, &Settings{}, testServer)
		if code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("%s: exit %d: %s", vars, code, stderr)
		}
	}
	code, _, stderr, _ = runWith(t, map[string]string{"API_KEYS": runAPIKey, "API_KEYS_RELOAD": "-1s", "DOCS_ENABLED": "false"}, &Settings{}, testServer)
	if code != 1 || !strings.Contains(stderr, "API_KEYS_RELOAD must be at least 0s") {
		t.Errorf("negative: exit %d: %s", code, stderr)
	}
}

// revocationSource is an APIKeyRevocations for tests.
type revocationSource struct {
	mu    sync.Mutex
	names []string
	err   error
	panic bool
	calls atomic.Int32
}

func (r *revocationSource) Revoked(ctx context.Context) ([]string, error) {
	r.calls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.panic {
		panic("store exploded")
	}
	return append([]string(nil), r.names...), r.err
}

func (r *revocationSource) set(err error, names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names, r.err = names, err
}

func revocationServer(t *testing.T, log *slog.Logger, src APIKeyRevocations) *Server {
	t.Helper()
	return fileServer(t, log, withAPIKeys(testKey),
		withNamedAPIKeys(apiKeyEntry{Name: "ops", Key: keyOps}, apiKeyEntry{Name: "billing", Key: keyBilling}),
		WithAPIKeyRevocations(src, time.Second))
}

// unauthorized is a 401 response without what changes from one request to
// the next.
func unauthorized(t *testing.T, h http.Handler, key string) (map[string]any, http.Header) {
	t.Helper()
	w := do(h, "GET", "/read", map[string]string{"X-API-Key": key})
	if w.Code != 401 {
		t.Fatalf("status %d, want 401", w.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "request_id")
	hdr := w.Header().Clone()
	hdr.Del("X-Request-Id")
	return m, hdr
}

func TestAPIKeyRevocations(t *testing.T) {
	src := &revocationSource{names: []string{"ops", "1", "nobody", "Not A Name"}}
	var logs syncLog
	srv := revocationServer(t, logs.logger(), src)
	h := srv.Handler()
	if src.calls.Load() != 1 {
		t.Fatalf("%d fetches at startup, want 1", src.calls.Load())
	}
	// Revoked: the same answer as an unknown key.
	revokedBody, revokedHdr := unauthorized(t, h, keyOps)
	unknownBody, unknownHdr := unauthorized(t, h, keyOps+"x")
	if !reflect.DeepEqual(revokedBody, unknownBody) || !reflect.DeepEqual(revokedHdr, unknownHdr) {
		t.Errorf("a revoked key is answered differently from an unknown one:\n%v %v\n%v %v", revokedBody, revokedHdr, unknownBody, unknownHdr)
	}
	if revokedBody["code"] != "invalid_api_key" {
		t.Errorf("code %v", revokedBody["code"])
	}
	// Only named keys are revoked: "1" does not revoke apikey:1.
	if status(h, testKey) != 200 || status(h, keyBilling) != 200 {
		t.Error("a key that is not revoked was refused")
	}
	out := logs.String()
	if !strings.Contains(out, `"auth_error":"revoked API key apikey:ops"`) {
		t.Errorf("access log:\n%s", out)
	}
	if !strings.Contains(out, `"msg":"dovela: revoked API keys updated","revoked":2,"newly_revoked":["nobody","ops"],"restored":[]`) {
		t.Errorf("update log:\n%s", out)
	}
	if strings.Contains(out, keyOps) {
		t.Fatal("a key was logged")
	}

	// Restored.
	logs.Reset()
	src.set(nil, "billing")
	srv.revocations.fetch(context.Background(), time.Second)
	if status(h, keyOps) != 200 || status(h, keyBilling) != 401 {
		t.Fatal("the new list was not applied")
	}
	if !strings.Contains(logs.String(), `"newly_revoked":["billing"],"restored":["nobody","ops"]`) {
		t.Errorf("update log:\n%s", logs.String())
	}

	// A failure keeps the last list, and is logged at most once a minute.
	logs.Reset()
	src.set(errors.New("store down"), "ops")
	srv.revocations.fetch(context.Background(), time.Second)
	srv.revocations.fetch(context.Background(), time.Second)
	if status(h, keyBilling) != 401 || status(h, keyOps) != 200 {
		t.Fatal("a failed fetch changed the list")
	}
	out = logs.String()
	if n := strings.Count(out, "fetching the revoked API keys failed; the last list fetched stays in use"); n != 1 || !strings.Contains(out, "store down") {
		t.Errorf("%d failures logged:\n%s", n, out)
	}

	// An unchanged list logs nothing.
	src.set(nil, "billing")
	srv.revocations.fetch(context.Background(), time.Second)
	logs.Reset()
	srv.revocations.fetch(context.Background(), time.Second)
	if logs.String() != "" {
		t.Errorf("an unchanged list was logged:\n%s", logs.String())
	}

	// A source that panics is a failure, not a crash.
	src.mu.Lock()
	src.panic = true
	src.mu.Unlock()
	srv.revocations.warned.Store(0)
	srv.revocations.fetch(context.Background(), time.Second)
	if !strings.Contains(logs.String(), "panicked: store exploded") || status(h, keyBilling) != 401 {
		t.Errorf("panic:\n%s", logs.String())
	}
}

func TestAPIKeyRevocationsFailOpen(t *testing.T) {
	// The first fetch fails: nothing is revoked until one succeeds.
	src := &revocationSource{names: []string{"ops"}, err: errors.New("store down")}
	var logs syncLog
	srv := revocationServer(t, logs.logger(), src)
	h := srv.Handler()
	if status(h, keyOps) != 200 {
		t.Fatal("a key was revoked without a list")
	}
	if !strings.Contains(logs.String(), "no key is revoked until a fetch succeeds") {
		t.Errorf("log:\n%s", logs.String())
	}
	src.set(nil, "ops")
	srv.revocations.fetch(context.Background(), time.Second)
	if status(h, keyOps) != 401 {
		t.Fatal("the list fetched later was not applied")
	}
}

func TestAPIKeyRevocationsInvoke(t *testing.T) {
	// A server used only through Invoke fetches the list when it is due,
	// in the background.
	src := &revocationSource{}
	srv := revocationServer(t, nil, src)
	call := Call{Operation: "keys.read", Header: http.Header{"X-Api-Key": {keyOps}}}
	invoke := func() int {
		res, err := srv.Invoke(context.Background(), call)
		if err != nil {
			t.Fatal(err)
		}
		return res.Status
	}
	if invoke() != 200 {
		t.Fatal("before the revocation")
	}
	src.set(nil, "ops")
	if invoke() != 200 || src.calls.Load() != 1 {
		t.Fatal("the list was fetched before it was due")
	}
	srv.revocations.next.Store(0)
	invoke()
	deadline := time.Now().Add(5 * time.Second)
	for invoke() != 401 {
		if time.Now().After(deadline) {
			t.Fatal("the list was not fetched once due")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := src.calls.Load(); n != 2 {
		t.Errorf("%d fetches, want 2", n)
	}
}

func TestAPIKeyRevocationsServe(t *testing.T) {
	src := &revocationSource{}
	srv := revocationServer(t, nil, src)
	srv.revocations.every = 10 * time.Millisecond
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	deadline := time.Now().Add(5 * time.Second)
	for src.calls.Load() < 4 {
		if time.Now().After(deadline) {
			t.Fatal("the list is not refreshed while the server runs")
		}
		time.Sleep(5 * time.Millisecond)
	}
	src.set(nil, "ops")
	for status(srv.Handler(), keyOps) != 401 {
		if time.Now().After(deadline) {
			t.Fatal("a revocation was not applied while serving")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Serve has returned: the refresh has stopped with it.
	n := src.calls.Load()
	time.Sleep(100 * time.Millisecond)
	if m := src.calls.Load(); m != n {
		t.Fatalf("the list was fetched %d times after Serve returned", m-n)
	}
}

func TestAPIKeyRevocationsOptions(t *testing.T) {
	app := App{Manifest: []byte(keysManifest), Routes: keysRoutes()}
	for name, c := range map[string]struct {
		opt  Option
		want string
	}{
		"nil source":    {WithAPIKeyRevocations(nil, 0), "requires a source"},
		"short refresh": {WithAPIKeyRevocations(&revocationSource{}, 500*time.Millisecond), "at least 1s"},
		"negative":      {WithAPIKeyRevocations(&revocationSource{}, -time.Second), "at least 1s"},
	} {
		if _, err := New(app, quiet(), withAPIKeys(testKey), c.opt); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	srv := fileServer(t, nil, withAPIKeys(testKey), withNamedAPIKeys(apiKeyEntry{Name: "ops", Key: keyOps}), WithAPIKeyRevocations(&revocationSource{}, 0))
	if srv.revocations.every != 10*time.Second {
		t.Errorf("default refresh %v", srv.revocations.every)
	}

	// Without named keys there is nothing to revoke: a warning says so.
	var logs syncLog
	fileServer(t, logs.logger(), withAPIKeys(testKey), WithAPIKeyRevocations(&revocationSource{}, 0))
	if !strings.Contains(logs.String(), "only named keys (API_KEYS_NAMED) can be revoked") {
		t.Errorf("log:\n%s", logs.String())
	}
}

func TestSomeNames(t *testing.T) {
	var names []string
	for i := range 25 {
		names = append(names, string(rune('y'-i)))
	}
	got := someNames(names)
	if len(got) != 21 || got[0] != "a" || got[19] != "t" || got[20] != "… 5 more" {
		t.Errorf("%v", got)
	}
	if got := someNames([]string{"b", "a"}); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("%v", got)
	}
	// No names logs as [], not null.
	if got := someNames(nil); got == nil || len(got) != 0 {
		t.Errorf("someNames(nil) = %#v", got)
	}
}

// TestNumericKeyName: "1" is already the first key of API_KEYS for the
// idempotency keys, the limits and the audit log.
func TestNumericKeyName(t *testing.T) {
	for name, want := range map[string]bool{"1": false, "0042": false, "123456789": false, "": false, "ops1": true, "1-ops": true, "1.2": true} {
		if got := validKeyName(name); got != want {
			t.Errorf("validKeyName(%q) = %v", name, got)
		}
	}
}
