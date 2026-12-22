package dovela

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/env"
	"github.com/LautaroTiamat/dovela/internal/lang"
)

// Checker is implemented by configuration structs whose rules depend on the
// service settings, such as stricter rules in production. Run calls Check on
// every struct of the configuration that implements it.
type Checker interface {
	Check(Settings) error
}

// Service is what Run hands to the start function: the loaded settings, the
// logger and the options of the server, which integrations such as gormdovela
// extend with Use.
type Service struct {
	// Settings are the loaded and checked settings.
	Settings Settings
	// Logger is the service logger (LOG_LEVEL, LOG_FORMAT); Run also makes it
	// the slog default.
	Logger *slog.Logger

	ctx   context.Context
	opts  []Option
	stops []func() error
}

// NewService returns a Service for settings that were loaded elsewhere, for
// tests and for applications that do not use Run. A nil logger writes to
// standard output as the settings say.
func NewService(ctx context.Context, s Settings, log *slog.Logger) *Service {
	if log == nil {
		log = s.Logger(os.Stdout)
	}
	return &Service{Settings: s, Logger: log, ctx: ctx}
}

// Context is the context of the service start.
func (s *Service) Context() context.Context { return s.ctx }

// Use adds options to the ones Options returns.
func (s *Service) Use(opts ...Option) { s.opts = append(s.opts, opts...) }

// Options returns the options of the server: the logger, the options of the
// settings, the options added with Use and extra, in that order.
func (s *Service) Options(extra ...Option) []Option {
	opts := append([]Option{WithLogger(s.Logger)}, s.Settings.Options()...)
	opts = append(opts, s.opts...)
	return append(opts, extra...)
}

// OnStop registers f to run when the service stops, after the server has
// finished its requests. Functions run in reverse order of registration.
func (s *Service) OnStop(f func() error) { s.stops = append(s.stops, f) }

// Stop runs the functions registered with OnStop and returns their errors.
// Run calls it.
func (s *Service) Stop() error {
	var errs []error
	for i := len(s.stops) - 1; i >= 0; i-- {
		if err := s.stops[i](); err != nil {
			errs = append(errs, err)
		}
	}
	s.stops = nil
	return errors.Join(errs...)
}

// Run is a complete main function. It
//
//   - answers "healthcheck" as the first argument by probing /healthz of the
//     running service (for container health checks without curl or a shell),
//     on the port of HTTP_PORT or, without it, the one set in code on cfg;
//   - loads cfg from the environment (see package env) and checks it: cfg
//     points to Settings or to a struct that contains Settings, and the
//     application adds its own variables there; nil loads Settings alone;
//   - builds the logger and calls start, which returns the server (usually
//     dovelagen.New(deps, svc.Options()...));
//   - serves until SIGINT or SIGTERM, lets requests in flight finish, runs
//     the OnStop functions and exits.
//
// Configuration errors are printed all at once and end the process with
// status 1, as does a failing start or server.
//
//	func main() {
//		var cfg Config // struct { dovela.Settings; DB sqlserver.Settings; Pool gormdovela.Settings }
//		dovela.Run(&cfg, func(svc *dovela.Service) (*dovela.Server, error) {
//			db, err := gormdovela.Setup(svc, cfg.DB.Dialector(cfg.Name), cfg.Pool)
//			if err != nil {
//				return nil, err
//			}
//			return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
//		})
//	}
func Run(cfg any, start func(svc *Service) (*Server, error)) {
	os.Exit(run(context.Background(), os.Args[1:], cfg, start, runIO{
		lookup: os.LookupEnv, readFile: os.ReadFile, stdout: os.Stdout, stderr: os.Stderr,
	}))
}

type runIO struct {
	lookup   func(string) (string, bool)
	readFile func(string) ([]byte, error)
	stdout   io.Writer
	stderr   io.Writer
	// serve replaces ListenAndServe in tests.
	serve func(ctx context.Context, srv *Server, addr string) error
}

func run(ctx context.Context, args []string, cfg any, start func(*Service) (*Server, error), o runIO) int {
	if cfg == nil {
		cfg = &Settings{}
	}
	settings := findSettings(cfg)
	if len(args) > 0 && args[0] == "healthcheck" {
		return healthcheck(o.lookup, settings)
	}
	if settings == nil {
		fmt.Fprintln(o.stderr, "dovela: Run needs a pointer to Settings or to a struct that contains Settings")
		return 2
	}
	language := settings.Language
	if v, ok := o.lookup("APP_LANGUAGE"); ok && lang.Supported(strings.TrimSpace(v)) {
		language = strings.TrimSpace(v)
	}
	err := env.Load(cfg, env.WithLookup(o.lookup), env.WithReadFile(o.readFile), env.WithLanguage(language))
	// Load joins the problems it finds in the environment; a lone error is a
	// malformed tag. Report every configuration problem in one go, so a
	// deployment is fixed in one round instead of one error per restart.
	if _, joined := err.(interface{ Unwrap() []error }); err == nil || joined {
		err = errors.Join(err, settings.check(), checkAll(reflect.ValueOf(cfg).Elem(), *settings))
	}
	if err != nil {
		title := "configuration is invalid:"
		if language == lang.Spanish {
			title = "configuración inválida:"
		}
		fmt.Fprintf(o.stderr, "%s\n%v\n", title, err)
		return 1
	}

	log := settings.Logger(o.stdout)
	slog.SetDefault(log)
	svc := NewService(ctx, *settings, log)
	defer func() {
		if err := svc.Stop(); err != nil {
			log.Warn("dovela: stopping the service", "error", err.Error())
		}
	}()
	srv, err := start(svc)
	if err != nil {
		log.Error("dovela: the service did not start", "error", err.Error())
		return 1
	}
	serve := o.serve
	if serve == nil {
		serve = func(ctx context.Context, srv *Server, addr string) error { return srv.ListenAndServe(ctx, addr) }
	}
	if err := serve(ctx, srv, settings.Addr()); err != nil {
		log.Error("dovela: the server stopped with an error", "error", err.Error())
		return 1
	}
	return 0
}

// findSettings returns the Settings that cfg points to or contains.
func findSettings(cfg any) *Settings {
	v := reflect.ValueOf(cfg)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return nil
	}
	return searchSettings(v.Elem())
}

func searchSettings(v reflect.Value) *Settings {
	if v.CanInterface() {
		if s, ok := v.Addr().Interface().(*Settings); ok {
			return s
		}
	}
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if sf := v.Type().Field(i); (sf.IsExported() || sf.Anonymous) && f.Kind() == reflect.Struct {
			if s := searchSettings(f); s != nil {
				return s
			}
		}
	}
	return nil
}

// checkAll calls Check on every struct inside v that implements Checker. A
// promoted Check can be reached twice: each message is reported once.
func checkAll(v reflect.Value, s Settings) error {
	seen := map[string]bool{}
	var errs []error
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		for i := 0; i < v.NumField(); i++ {
			f, sf := v.Field(i), v.Type().Field(i)
			if (sf.IsExported() || sf.Anonymous) && f.Kind() == reflect.Struct {
				walk(f)
			}
		}
		if !v.CanInterface() {
			return // embedded, of an unexported type: its Check is also the one of its parent
		}
		c, ok := v.Addr().Interface().(Checker)
		if !ok {
			return
		}
		err := c.Check(s)
		if err == nil {
			return
		}
		list := []error{err}
		if j, ok := err.(interface{ Unwrap() []error }); ok {
			list = j.Unwrap()
		}
		for _, e := range list {
			if !seen[e.Error()] {
				seen[e.Error()] = true
				errs = append(errs, e)
			}
		}
	}
	walk(v)
	return errors.Join(errs...)
}

// healthcheck returns 0 when /healthz of the service on this machine answers
// 200. It probes the port of HTTP_PORT, else the one set in code on s, else
// 8080, and uses HTTPS when HTTP_TLS_CERT_FILE, or a certificate set in code,
// is set. It reads those two values only, not the whole configuration: the
// probe must not fail because of a problem the service itself reports.
func healthcheck(lookup func(string) (string, bool), s *Settings) int {
	port, certFile := "8080", ""
	if s != nil {
		if s.HTTP.Port != 0 {
			port = strconv.Itoa(s.HTTP.Port)
		}
		certFile = s.HTTP.TLSCertFile
	}
	if p, ok := lookup("HTTP_PORT"); ok && strings.TrimSpace(p) != "" {
		port = strings.TrimSpace(p)
	}
	if f, ok := lookup("HTTP_TLS_CERT_FILE"); ok && strings.TrimSpace(f) != "" {
		certFile = f
	}
	c := http.Client{Timeout: 3 * time.Second}
	scheme := "http"
	if strings.TrimSpace(certFile) != "" {
		scheme = "https"
		// The probe asks the service on this machine whether it is alive and
		// sends nothing secret; the certificate names the public host, not
		// 127.0.0.1, so it is not verified.
		c.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} // #nosec G402
	}
	resp, err := c.Get(scheme + "://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
