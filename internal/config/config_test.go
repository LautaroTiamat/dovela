package config_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/config"
)

const valid = `{
  "version": 1,
  "app": {"name": "Shop"},
  "layers": {
    "domain": ["internal/domain"],
    "ports": ["internal/ports"],
    "application": ["internal/app"],
    "inbound": ["internal/http/..."],
    "outbound": ["internal/store"]
  }
}`

func TestParseAppliesDefaults(t *testing.T) {
	c, err := config.Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.Output != "internal/dovelagen" || c.Security.Default != "apikey" || c.Security.APIKeyHeader != "X-API-Key" {
		t.Errorf("defaults = %q %q %q", c.Output, c.Security.Default, c.Security.APIKeyHeader)
	}
}

func TestParseRejects(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"unknown field":            {`"version": 1,`, `"version": 1, "extra": true,`, "unknown field"},
		"no version":               {`"version": 1,`, ``, `"version" is required`},
		"newer version":            {`"version": 1,`, `"version": 99,`, "newer"},
		"no name":                  {`"name": "Shop"`, `"name": ""`, "app.name"},
		"absolute path":            {`"internal/store"`, `"/etc"`, "relative"},
		"parent path":              {`"internal/store"`, `"../other"`, "inside the module"},
		"empty layer":              {`["internal/store"]`, `[]`, "at least one"},
		"bad security":             {`"version": 1,`, `"version": 1, "security": {"default": "basic"},`, "security.default"},
		"header newline":           {`"version": 1,`, `"version": 1, "security": {"apiKeyHeader": "X-Key\nInjected: 1"},`, "apiKeyHeader"},
		"bad output":               {`"version": 1,`, `"version": 1, "output": "a/../../b",`, "output"},
		"keyword output":           {`"version": 1,`, `"version": 1, "output": "internal/type",`, "Go keyword"},
		"keyword after its digits": {`"version": 1,`, `"version": 1, "output": "internal/1func",`, "Go keyword"},
		"bad resilience":           {`"version": 1,`, `"version": 1, "resilience": {"retries": true},`, "unknown field"},
		"bad http":                 {`"version": 1,`, `"version": 1, "http": {"idempotent": true},`, "unknown field"},
		"http not an object":       {`"version": 1,`, `"version": 1, "http": true,`, "http"},
	} {
		_, err := config.Parse([]byte(strings.Replace(valid, c.old, c.new, 1)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want it to mention %q", name, err, c.want)
		}
	}
}

func TestParseResilience(t *testing.T) {
	c, err := config.Parse([]byte(strings.Replace(valid, `"version": 1,`, `"version": 1, "resilience": {"breakers": true, "overload": true},`, 1)))
	if err != nil || !c.Resilience.Breakers || !c.Resilience.Overload {
		t.Fatalf("%+v %v", c, err)
	}
	if c, _ := config.Parse([]byte(valid)); c.Resilience.Breakers || c.Resilience.Overload {
		t.Error("resilience is on by default")
	}
}

func TestParseHTTP(t *testing.T) {
	c, err := config.Parse([]byte(strings.Replace(valid, `"version": 1,`, `"version": 1, "http": {"idempotency": true},`, 1)))
	if err != nil || !c.HTTP.Idempotency {
		t.Fatalf("%+v %v", c, err)
	}
	if c, _ := config.Parse([]byte(valid)); c.HTTP.Idempotency {
		t.Error("http.idempotency is on by default")
	}
}

func TestParseSchemas(t *testing.T) {
	with := func(group string) string {
		return strings.Replace(valid, `"version": 1,`, `"version": 1, "schemas": `+group+`,`, 1)
	}
	for group, want := range map[string]config.Schemas{
		`{}`:                         {},
		`{"responseRequired": true}`: {ResponseRequired: true},
		`{"responseNullable": true}`: {ResponseNullable: true},
		`{"errorExamples": true}`:    {ErrorExamples: true},
		`{"responseRequired": true, "responseNullable": true, "errorExamples": true}`:    {ResponseRequired: true, ResponseNullable: true, ErrorExamples: true},
		`{"responseRequired": false, "responseNullable": false, "errorExamples": false}`: {},
	} {
		c, err := config.Parse([]byte(with(group)))
		if err != nil || c.Schemas != want {
			t.Errorf("%s: %+v %v", group, c, err)
		}
	}
	// Off by default: the schemas of every release.
	if c, err := config.Parse([]byte(valid)); err != nil || c.Schemas != (config.Schemas{}) {
		t.Errorf("schemas are on by default: %+v %v", c, err)
	}
	for _, group := range []string{
		`{"responseRequired": "yes"}`, `{"responseRequired": 1}`, `{"responseNullable": null, "x": 1}`, `{"required": true}`,
		`{"ResponseRequired ": true}`, `{"errorExamples": "all"}`, `true`, `[]`, `"all"`,
	} {
		if c, err := config.Parse([]byte(with(group))); err == nil {
			t.Errorf("%s is accepted: %+v", group, c.Schemas)
		}
	}
	// A file without the group is written without it.
	c, err := config.Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := json.Marshal(c); err != nil || strings.Contains(string(out), "schemas") {
		t.Errorf("%s %v", out, err)
	}
	// The file that dovela init writes does not turn them on.
	if strings.Contains(string(config.Template("My App", config.Layers{})), "schemas") {
		t.Error("the template has the group")
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, rel string
		want         bool
	}{
		{"internal/http/...", "internal/http", true},
		{"internal/http/...", "internal/http/v1", true},
		{"internal/http/...", "internal/httpx", false},
		{"internal/app", "internal/app", true},
		{"internal/app", "internal/app/sub", false},
	} {
		if got := config.Match(c.pattern, c.rel); got != c.want {
			t.Errorf("Match(%q, %q) = %v", c.pattern, c.rel, got)
		}
	}
}

func TestTemplateParses(t *testing.T) {
	l := config.Layers{Domain: []string{"a"}, Ports: []string{"b"}, Application: []string{"c"}, Inbound: []string{"d"}, Outbound: []string{"e"}}
	if _, err := config.Parse(config.Template("My App", l)); err != nil {
		t.Errorf("the init template does not parse: %v", err)
	}
}

func TestParseSecurityDefault(t *testing.T) {
	for in, want := range map[string]string{"bearer": "bearer", "bearer apikey": "apikey bearer", "none": "none", "apikey": "apikey"} {
		c, err := config.Parse([]byte(strings.Replace(valid, `"version": 1,`, `"version": 1, "security": {"default": "`+in+`"},`, 1)))
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if c.Security.Default != want {
			t.Errorf("%q became %q, want %q", in, c.Security.Default, want)
		}
	}
	for _, in := range []string{"none bearer", "apikey apikey", "jwt"} {
		if _, err := config.Parse([]byte(strings.Replace(valid, `"version": 1,`, `"version": 1, "security": {"default": "`+in+`"},`, 1))); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}
