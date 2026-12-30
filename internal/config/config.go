// Package config loads and validates dovela.json, the project file that tells
// Dovela where each architectural layer lives.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// FileName is the project file name, at the module root.
const FileName = "dovela.json"

// CurrentVersion is the newest dovela.json format this Dovela understands.
const CurrentVersion = 1

// Config is the content of dovela.json.
type Config struct {
	Version    int        `json:"version"`
	App        App        `json:"app"`
	Output     string     `json:"output"`
	Layers     Layers     `json:"layers"`
	Security   Security   `json:"security"`
	Rules      Rules      `json:"rules"`
	Simulation Simulation `json:"simulation"`
	Database   Database   `json:"database,omitzero"`
	Resilience Resilience `json:"resilience,omitzero"`
	HTTP       HTTP       `json:"http,omitzero"`
	Schemas    Schemas    `json:"schemas,omitzero"`
}

// Schemas tunes the schemas of the documentation. It never changes what the
// service sends.
type Schemas struct {
	// ResponseRequired lists as required, in the struct types that are only
	// sent in responses, every property that encoding/json always writes.
	ResponseRequired bool `json:"responseRequired,omitempty"`
	// ResponseNullable says, in the same types, exactly which properties
	// can be null: a nil slice or map is sent as null.
	ResponseNullable bool `json:"responseNullable,omitempty"`
	// ErrorExamples writes, in the OpenAPI document, an example of every
	// error code of each problem response, and lists in the error catalog
	// the names of the extension members that the code sets on each error.
	// The values of the members are never recorded.
	ErrorExamples bool `json:"errorExamples,omitempty"`
}

// HTTP tunes what the docs say about the HTTP settings of the deployment.
type HTTP struct {
	// Idempotency documents the Idempotency-Key header, the
	// Idempotent-Replayed response header and their errors on every POST and
	// PATCH endpoint that accepts the header: not //dovela:noidempotency, not
	// an event stream and not a WebSocket. Set it when the service runs with
	// HTTP_IDEMPOTENCY on. It changes only the docs.
	Idempotency bool `json:"idempotency,omitempty"`
}

// App identifies the application in the docs and the OpenAPI document.
type App struct {
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
}

// Layers lists package patterns per layer, relative to the module root.
// A trailing "/..." includes subpackages.
type Layers struct {
	Domain      []string `json:"domain"`
	Ports       []string `json:"ports"`
	Application []string `json:"application"`
	Inbound     []string `json:"inbound"`
	Outbound    []string `json:"outbound"`
}

// Security sets endpoint authentication defaults.
type Security struct {
	// Default is the security of endpoints without //dovela:security: "apikey",
	// "bearer", "apikey bearer" (either) or "none".
	Default string `json:"default,omitempty"`
	// APIKeyHeader is the header that carries API keys. Default "X-API-Key".
	APIKeyHeader string `json:"apiKeyHeader,omitempty"`
}

// Rules tunes the checks. Every rule is on by default.
type Rules struct {
	// AllowUndocumented turns missing doc comments on endpoints and ports into warnings.
	AllowUndocumented bool `json:"allowUndocumented,omitempty"`
}

// Database tunes what the docs say about the database integration.
type Database struct {
	// Outages documents the 503 database_unavailable that a database opened
	// with gormdovela.Open or gormdovela.Setup answers while it cannot be
	// reached, on every endpoint that reaches the database.
	Outages bool `json:"outages,omitempty"`
	// Conflicts documents the 503 transaction_conflict that a database opened
	// with gormdovela or sqldovela answers when the server aborts a
	// transaction for a conflict with another one (a deadlock or a
	// serialization failure), on every endpoint that reaches the database.
	Conflicts bool `json:"conflicts,omitempty"`
}

// Resilience opts into the resilience features that change generated code.
type Resilience struct {
	// Breakers wraps the calls to every outbound port in a circuit breaker
	// (see dovela.BreakerSettings). A port whose calls keep failing then
	// fails fast with 503 dependency_unavailable, which the docs list on
	// every endpoint that calls an outbound port.
	Breakers bool `json:"breakers,omitempty"`
	// Overload documents the 503 overloaded that the server answers on every
	// endpoint while it runs at its concurrency limit (HTTP_MAX_IN_FLIGHT).
	// It changes only the docs.
	Overload bool `json:"overload,omitempty"`
}

// Simulation tunes simulation checks.
type Simulation struct {
	// Disabled turns off simulations and the checks that keep them safe.
	Disabled bool `json:"disabled,omitempty"`
}

// ValidName reports whether name can be the name of an application.
func ValidName(name string) bool { return nameRe.MatchString(name) }

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$`)

// Load reads and validates dovela.json from dir.
func Load(dir string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s not found in %s; run `dovela init` to create it", FileName, dir)
	}
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse decodes and validates a dovela.json document.
func Parse(data []byte) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", FileName, err)
	}
	c.applyDefaults()
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	if c.Output == "" {
		c.Output = "internal/dovelagen"
	}
	if c.Security.Default == "" {
		c.Security.Default = "apikey"
	}
	if c.Security.APIKeyHeader == "" {
		c.Security.APIKeyHeader = "X-API-Key"
	}
}

func (c *Config) validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(FileName+": "+format, a...)) }
	switch {
	case c.Version == 0:
		add(`"version" is required (use %d)`, CurrentVersion)
	case c.Version > CurrentVersion:
		add(`version %d is newer than this Dovela supports (%d); upgrade Dovela`, c.Version, CurrentVersion)
	}
	if !nameRe.MatchString(c.App.Name) {
		add(`"app.name" is required (letters, digits, spaces, . _ -; up to 64 characters)`)
	}
	if err := checkRel(c.Output); err != nil {
		add(`"output": %v`, err)
	} else if base := path.Base(c.Output); token.IsKeyword(model.PackageName(base)) {
		add(`"output": the last directory, %q, would name the generated package after a Go keyword; choose another name`, base)
	}
	for layer, pats := range c.Layers.Map() {
		if len(pats) == 0 {
			add(`"layers.%s" needs at least one package pattern`, layer)
		}
		for _, p := range pats {
			if err := checkRel(strings.TrimSuffix(p, "/...")); err != nil {
				add(`"layers.%s": %q: %v`, layer, p, err)
			}
		}
	}
	if sec, ok := model.ParseSecurity(c.Security.Default); !ok {
		add(`"security.default" must be "apikey", "bearer", "apikey bearer" or "none"`)
	} else {
		c.Security.Default = sec
	}
	if !regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`).MatchString(c.Security.APIKeyHeader) {
		add(`"security.apiKeyHeader" is not a valid header name`)
	}
	return errors.Join(errs...)
}

func checkRel(p string) error {
	if p == "" || p == "." {
		return errors.New("must be a non-empty relative path")
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, `\`) || filepath.IsAbs(p) {
		return errors.New("must be relative to the module root and use forward slashes")
	}
	clean := path.Clean(p)
	if clean != p || strings.HasPrefix(clean, "..") {
		return errors.New("must be a clean path inside the module")
	}
	return nil
}

// Map returns the layers keyed by their manifest names.
func (l Layers) Map() map[string][]string {
	return map[string][]string{
		"domain":      l.Domain,
		"ports":       l.Ports,
		"application": l.Application,
		"inbound":     l.Inbound,
		"outbound":    l.Outbound,
	}
}

// Order is the canonical order of layers, from the inside out.
var Order = []string{"domain", "ports", "application", "inbound", "outbound"}

// Match reports whether the package at rel (path relative to the module root)
// matches pattern.
func Match(pattern, rel string) bool {
	if strings.HasSuffix(pattern, "/...") {
		base := strings.TrimSuffix(pattern, "/...")
		return rel == base || strings.HasPrefix(rel, base+"/")
	}
	return rel == pattern
}

// Template returns a starter dovela.json for the given app name and layers.
func Template(name string, l Layers) []byte {
	c := Config{
		Version: CurrentVersion,
		App:     App{Name: name, Version: "0.1.0", Description: "Describe your application here."},
		Output:  "internal/dovelagen",
		Layers:  l,
		Security: Security{
			Default:      "apikey",
			APIKeyHeader: "X-API-Key",
		},
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return append(b, '\n')
}
