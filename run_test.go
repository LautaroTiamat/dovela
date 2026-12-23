package dovela

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	runAPIKey  = "api-key-for-run-tests-0123456789"
	runDocsKey = "docs-key-for-run-tests-0123456789abcdef"
)

func envOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func noFiles(string) ([]byte, error) { return nil, errors.New("no files") }

// runWith runs run with the given environment, a stub server and captured output.
func runWith(t *testing.T, vars map[string]string, cfg any, start func(*Service) (*Server, error)) (code int, stdout, stderr string, served string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(context.Background(), nil, cfg, start, runIO{
		lookup: envOf(vars), readFile: noFiles, stdout: &out, stderr: &errOut,
		serve: func(_ context.Context, _ *Server, addr string) error { served = addr; return nil },
	})
	return code, out.String(), errOut.String(), served
}

func testServer(svc *Service) (*Server, error) {
	return New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, svc.Options()...)
}

func TestSettingsDefaults(t *testing.T) {
	var s Settings
	code, _, stderr, addr := runWith(t, map[string]string{"API_KEYS": runAPIKey, "DOCS_ACCESS_KEY": runDocsKey}, &s, testServer)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	h := s.HTTP
	if addr != ":8080" || s.Env != "development" || s.Language != "en" || s.Version != "dev" || s.Log.Level != "info" || s.Log.Format != "json" {
		t.Errorf("defaults: %s %+v", addr, s)
	}
	d := defaultSettings()
	if h.ReadHeaderTimeout != d.timeouts.ReadHeader || h.WriteTimeout != d.timeouts.Write || h.RequestTimeout != d.timeouts.Handler ||
		h.ShutdownTimeout != d.timeouts.Shutdown || h.MaxBodyBytes != d.maxBodyBytes || h.MaxFileBytes != d.maxFileBytes || h.RateLimitRPS != d.rateLimit || h.RateLimitBurst != d.rateBurst {
		t.Errorf("the defaults of Settings must be Dovela's own: %+v", h)
	}
	if !s.DocsEnabled() || !s.SimulationEnabled() {
		t.Error("docs and simulations are on outside production")
	}

	// DefaultSettings are those of a service with no variable set.
	def := DefaultSettings()
	s.APIKeys, s.Docs.AccessKey = nil, ""
	if !reflect.DeepEqual(def, s) {
		t.Errorf("DefaultSettings() = %+v\nwant the loaded defaults %+v", def, s)
	}
}

func TestSettingsProduction(t *testing.T) {
	var s Settings
	code, _, stderr, _ := runWith(t, map[string]string{"APP_ENV": "production", "API_KEYS": runAPIKey}, &s, testServer)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if s.DocsEnabled() || s.SimulationEnabled() {
		t.Error("docs are off in production unless DOCS_ENABLED says otherwise")
	}
	code, _, stderr, _ = runWith(t, map[string]string{
		"APP_ENV": "production", "APP_LANGUAGE": "es", "API_KEYS": runAPIKey, "DOCS_ENABLED": "true", "DOCS_ACCESS_KEY": runDocsKey,
		"DOCS_SIMULATION": "true", "DOCS_INSECURE_COOKIE": "true", "LOG_LEVEL": "debug", "HTTP_CORS_ORIGINS": "*", "HTTP_REQUEST_TIMEOUT": "40s",
	}, &Settings{}, testServer)
	if code != 1 {
		t.Fatalf("unsafe production settings must be refused, exit %d", code)
	}
	for _, want := range []string{"configuración inválida:", "HTTP_REQUEST_TIMEOUT (40s) debe ser menor que HTTP_WRITE_TIMEOUT (35s)",
		"DOCS_SIMULATION debe ser false", "DOCS_INSECURE_COOKIE debe ser false", "LOG_LEVEL no puede ser debug", "HTTP_CORS_ORIGINS no admite *"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("missing %q in:\n%s", want, stderr)
		}
	}
}

func TestSettingsOptions(t *testing.T) {
	s := Settings{Name: "Items", Language: "es", APIKeys: []string{runAPIKey}, Env: "development",
		HTTP: HTTPSettings{WriteTimeout: 9 * time.Second, RequestTimeout: 7 * time.Second, MaxBodyBytes: 10, RateLimitRPS: 1, RateLimitBurst: 2,
			TrustedProxies: []string{"10.0.0.0/8"}, CORSOrigins: []string{"https://app.example.com"}},
		Docs: DocsSettings{AccessKey: runDocsKey}}
	st := defaultSettings()
	for _, o := range s.Options() {
		o(&st)
	}
	if len(st.errs) > 0 {
		t.Fatal(st.errs)
	}
	if st.timeouts.Handler != 7*time.Second || st.maxBodyBytes != 10 || st.rateLimit != 1 || st.rateBurst != 2 || st.language != "es" ||
		len(st.apiKeys) != 1 || len(st.corsOrigins) != 1 || len(st.trustedProxies) != 1 || st.docs == nil || st.docs.Title != "Items" || st.docs.Language != "es" {
		t.Errorf("options not applied: %+v", st)
	}
	off := false
	s.Docs.Enabled = &off
	st = defaultSettings()
	for _, o := range s.Options() {
		o(&st)
	}
	if st.docs != nil {
		t.Error("DOCS_ENABLED=false must not add the docs")
	}
}

// appConfig is an application configuration: Settings plus its own variables
// and a group with production rules.
type appConfig struct {
	Settings
	Feature bool `env:"FEATURE"`
	DB      dbGroup
}

type dbGroup struct {
	TLS bool `env:"DB_TLS" default:"true"`
}

func (d dbGroup) Check(s Settings) error {
	if s.Production() && !d.TLS {
		return errors.New("DB_TLS must be true in production")
	}
	return nil
}

func TestRunWithApplicationConfig(t *testing.T) {
	cfg := appConfig{Settings: Settings{Name: "from-code", Language: "es"}}
	var order []string
	var gotSvc *Service
	code, stdout, stderr, _ := runWith(t, map[string]string{"FEATURE": "true", "API_KEYS": runAPIKey, "DOCS_ACCESS_KEY": runDocsKey, "LOG_FORMAT": "text"}, &cfg,
		func(svc *Service) (*Server, error) {
			gotSvc = svc
			svc.OnStop(func() error { order = append(order, "first"); return nil })
			svc.OnStop(func() error { order = append(order, "second"); return errors.New("close failed") })
			svc.Logger.Info("starting")
			return testServer(svc)
		})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !cfg.Feature || cfg.Name != "from-code" || cfg.Language != "es" || gotSvc.Settings.Name != "from-code" {
		t.Errorf("application variables and defaults from code: %+v", cfg)
	}
	if strings.Join(order, ",") != "second,first" {
		t.Errorf("OnStop order %v", order)
	}
	if !strings.Contains(stdout, "service=from-code") || !strings.Contains(stdout, "env=development") || !strings.Contains(stdout, "close failed") {
		t.Errorf("logger attributes and stop errors:\n%s", stdout)
	}

	code, _, stderr, _ = runWith(t, map[string]string{"APP_ENV": "production", "DB_TLS": "false", "API_KEYS": runAPIKey}, &appConfig{}, testServer)
	if code != 1 || !strings.Contains(stderr, "DB_TLS must be true in production") || !strings.Contains(stderr, "configuration is invalid:") {
		t.Errorf("Checker of an application group: %d\n%s", code, stderr)
	}
}

func TestRunFailures(t *testing.T) {
	code, _, stderr, _ := runWith(t, map[string]string{"HTTP_PORT": "x"}, nil, testServer)
	if code != 1 || !strings.Contains(stderr, `HTTP_PORT: "x" is not a valid integer`) {
		t.Errorf("bad variable: %d %s", code, stderr)
	}
	code, _, stderr, _ = runWith(t, map[string]string{"HTTP_PORT": "x", "APP_ENV": "production", "LOG_LEVEL": "debug"}, nil, testServer)
	if code != 1 || !strings.Contains(stderr, "HTTP_PORT") || !strings.Contains(stderr, "LOG_LEVEL cannot be debug in production") {
		t.Errorf("every problem is reported at once: %d %s", code, stderr)
	}
	if code, _, _, _ = runWith(t, nil, &struct{ A int }{}, testServer); code != 2 {
		t.Errorf("a configuration without Settings: %d", code)
	}
	stopped := false
	code, stdout, _, _ := runWith(t, map[string]string{"API_KEYS": runAPIKey}, nil, func(svc *Service) (*Server, error) {
		svc.OnStop(func() error { stopped = true; return nil })
		return nil, errors.New("database unreachable")
	})
	if code != 1 || !stopped || !strings.Contains(stdout, "database unreachable") {
		t.Errorf("a failing start logs, runs OnStop and exits 1: %d %v %s", code, stopped, stdout)
	}
	var out bytes.Buffer
	code = run(context.Background(), nil, nil, testServer, runIO{lookup: envOf(map[string]string{"API_KEYS": runAPIKey, "DOCS_ACCESS_KEY": runDocsKey}), readFile: noFiles, stdout: &out, stderr: &out,
		serve: func(context.Context, *Server, string) error { return errors.New("address in use") }})
	if code != 1 || !strings.Contains(out.String(), "address in use") {
		t.Errorf("a failing server: %d %s", code, out.String())
	}
}

func TestRunHealthcheck(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ok.Close()
	_, port, _ := net.SplitHostPort(ok.Listener.Addr().String())
	io := runIO{lookup: envOf(map[string]string{"HTTP_PORT": port}), readFile: noFiles, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	if code := run(context.Background(), []string{"healthcheck"}, nil, nil, io); code != 0 {
		t.Errorf("healthy service: %d", code)
	}
	// Without HTTP_PORT, the port set in code counts; the variable wins over it.
	n, _ := strconv.Atoi(port)
	coded := &Settings{HTTP: HTTPSettings{Port: n}}
	noEnv := runIO{lookup: envOf(nil), readFile: noFiles, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	if code := run(context.Background(), []string{"healthcheck"}, coded, nil, noEnv); code != 0 {
		t.Errorf("port set in code: %d", code)
	}
	other := &Settings{HTTP: HTTPSettings{Port: 1}}
	if code := run(context.Background(), []string{"healthcheck"}, other, nil, io); code != 0 {
		t.Errorf("HTTP_PORT over the port set in code: %d", code)
	}
	// An empty variable counts as unset.
	if code := healthcheck(envOf(map[string]string{"HTTP_PORT": port, "HTTP_TLS_CERT_FILE": ""}), nil); code != 0 {
		t.Errorf("empty HTTP_TLS_CERT_FILE: %d", code)
	}
	ok.Close()
	if code := run(context.Background(), []string{"healthcheck"}, nil, nil, io); code != 1 {
		t.Errorf("stopped service: %d", code)
	}
}

// The service attributes must not collide with the keys Dovela's own records
// use ("app" names the API title in "dovela: listening").
func TestSettingsLogger(t *testing.T) {
	var buf bytes.Buffer
	s := Settings{Name: "shop", Version: "1.2.3", Env: "test", Log: LogSettings{Level: "info", Format: "json"}}
	s.Logger(&buf).Info("dovela: listening", "app", "Shop API")
	line := buf.String()
	for _, want := range []string{`"service":"shop"`, `"version":"1.2.3"`, `"env":"test"`, `"app":"Shop API"`} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %s in %s", want, line)
		}
	}
	if strings.Count(line, `"app":`) != 1 {
		t.Errorf("duplicate key: %s", line)
	}
}

type embeddedSettings struct {
	Settings
	Region string `env:"REGION" required:"true"`
}

func (embeddedSettings) Check(s Settings) error { return errors.New("checked " + s.Name) }

// TestSettingsInEmbeddedStruct: the fields of an embedded struct belong to
// the one around it, also when its type is not exported.
func TestSettingsInEmbeddedStruct(t *testing.T) {
	cfg := &struct{ embeddedSettings }{}
	s := findSettings(cfg)
	if s != &cfg.Settings {
		t.Fatal("the settings were not found")
	}
	s.Name = "shop"
	if err := checkAll(reflect.ValueOf(cfg).Elem(), *s); err == nil || err.Error() != "checked shop" {
		t.Errorf("check: %v", err)
	}
}
