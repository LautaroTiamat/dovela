package analyzer_test

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// TestBearerSecurity: //dovela:security accepts bearer and apikey bearer,
// //dovela:scope lists the scopes a token must grant, and the manifest,
// OpenAPI and generated routes say so.
func TestBearerSecurity(t *testing.T) {
	t.Parallel()
	f := fresh(t, "//dovela:security bearer\n//dovela:scope notes:read notes:write\n//dovela:scope notes:read\n//dovela:shared\n")
	f[restFile] += "\n// Either accepts an API key or a token.\n//\n//dovela:route GET /either/{id}\n//dovela:security bearer apikey\n//dovela:shared\n" +
		"func (h *NoteHandler) Either(ctx context.Context, in GetNoteInput) (Note, error) {\n\treturn Note{}, nil\n}\n"
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Fatalf("unexpected diagnostic: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.fresh")
	if ep.Security != "bearer" || !slices.Equal(ep.Scopes, []string{"notes:read", "notes:write"}) {
		t.Fatalf("security %q scopes %v", ep.Security, ep.Scopes)
	}
	codes := replyCodes(ep)
	for _, c := range []string{"invalid_token", "insufficient_scope", "auth_unavailable"} {
		if !slices.Contains(codes, c) {
			t.Errorf("%s is not among the responses %v", c, codes)
		}
	}
	if slices.Contains(codes, "invalid_api_key") {
		t.Error("a bearer endpoint lists invalid_api_key")
	}
	if g := ep.Flow[0].Errors; !slices.Contains(g, "invalid_token") || !slices.Contains(g, "insufficient_scope") {
		t.Errorf("flow gate %v", g)
	}
	either := endpoint(res.Manifest, "notes.either")
	if either.Security != "apikey bearer" || len(either.Scopes) != 0 {
		t.Errorf("either: %q %v", either.Security, either.Scopes)
	}
	if c := replyCodes(either); slices.Contains(c, "insufficient_scope") || !slices.Contains(c, "invalid_api_key") {
		t.Errorf("either responses %v", c)
	}
	if !slices.ContainsFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "invalid_token" && e.Status == 401 && e.Builtin }) {
		t.Error("the error catalog lacks invalid_token")
	}

	doc, err := openapi.Generate(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Paths      map[string]map[string]struct{ Security []map[string][]string }
		Components struct{ SecuritySchemes map[string]map[string]string }
	}
	if err := json.Unmarshal(doc, &o); err != nil {
		t.Fatal(err)
	}
	if s := o.Components.SecuritySchemes; s["bearer"]["type"] != "http" || s["bearer"]["scheme"] != "bearer" || s["apiKey"]["in"] != "header" {
		t.Errorf("security schemes %v", s)
	}
	if s := o.Paths["/fresh/{id}"]["get"].Security; len(s) != 1 || !slices.Equal(s[0]["bearer"], []string{"notes:read", "notes:write"}) {
		t.Errorf("fresh security %v", s)
	}
	if s := o.Paths["/either/{id}"]["get"].Security; len(s) != 2 || s[0]["apiKey"] == nil || s[1]["bearer"] == nil {
		t.Errorf("either security %v", s)
	}

	out, err := codegen.Generate(res)
	if err != nil {
		t.Fatal(err)
	}
	var routes string
	for _, file := range out.Files {
		routes += string(file.Data)
	}
	if !regexp.MustCompile(`Scopes:\s+\[\]string\{"notes:read", "notes:write"\},`).MatchString(routes) || !regexp.MustCompile(`Security:\s+"apikey bearer",`).MatchString(routes) {
		t.Error("the generated routes lack the security or scopes")
	}
}

// TestNoBearerNoTokenErrors: applications without bearer endpoints keep
// their manifest and OpenAPI unchanged.
func TestNoBearerNoTokenErrors(t *testing.T) {
	t.Parallel()
	res := run(t, testmod.Base())
	for _, e := range res.Manifest.Errors {
		if e.Code == "invalid_token" || e.Code == "insufficient_scope" || e.Code == "auth_unavailable" {
			t.Errorf("%s listed without bearer endpoints", e.Code)
		}
	}
	doc, _ := openapi.Generate(res.Manifest)
	if strings.Contains(string(doc), `"bearer"`) {
		t.Error("OpenAPI mentions bearer without bearer endpoints")
	}
}

func TestSecurityDirectiveErrors(t *testing.T) {
	t.Parallel()
	for name, ds := range map[string]string{
		"unknown scheme":        "//dovela:security token\n",
		"repeated scheme":       "//dovela:security bearer bearer\n",
		"none and a scheme":     "//dovela:security none apikey\n",
		"scope on public route": "//dovela:security none\n//dovela:scope notes:read\n",
		"invalid scope":         "//dovela:security bearer\n//dovela:scope notes\"read\n",
		"empty scope":           "//dovela:security bearer\n//dovela:scope\n",
	} {
		res := run(t, fresh(t, ds))
		if !slices.ContainsFunc(res.Diagnostics, func(d analyzer.Diagnostic) bool { return d.Rule == "DOV100" }) {
			t.Errorf("%s: no DOV100 (%v)", name, res.Diagnostics)
		}
	}
}

func replyCodes(ep *model.Endpoint) []string {
	var out []string
	for _, r := range ep.Responses {
		out = append(out, r.Codes...)
	}
	return out
}

// TestScopesOnAPIKeyEndpoints: //dovela:scope on an endpoint that takes API
// keys alone is accepted (named keys with scopes must hold them): the
// manifest lists insufficient_scope, and OpenAPI lists the scopes as the
// roles of apiKey (OpenAPI 3.1 §4.8.30).
func TestScopesOnAPIKeyEndpoints(t *testing.T) {
	t.Parallel()
	res := run(t, fresh(t, "//dovela:security apikey\n//dovela:scope notes:read\n//dovela:shared\n"))
	for _, d := range res.Diagnostics {
		t.Fatalf("unexpected diagnostic: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.fresh")
	if ep.Security != "apikey" || !slices.Equal(ep.Scopes, []string{"notes:read"}) {
		t.Fatalf("security %q scopes %v", ep.Security, ep.Scopes)
	}
	if c := replyCodes(ep); !slices.Contains(c, "insufficient_scope") || slices.Contains(c, "invalid_token") {
		t.Errorf("responses %v", c)
	}
	if g := ep.Flow[0].Errors; !slices.Contains(g, "insufficient_scope") {
		t.Errorf("flow gate %v", g)
	}
	var catalog []string
	for _, e := range res.Manifest.Errors {
		catalog = append(catalog, e.Code)
	}
	if !slices.Contains(catalog, "insufficient_scope") || slices.Contains(catalog, "invalid_token") {
		t.Errorf("error catalog %v", catalog)
	}
	doc, err := openapi.Generate(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Paths map[string]map[string]struct{ Security []map[string][]string }
	}
	if err := json.Unmarshal(doc, &o); err != nil {
		t.Fatal(err)
	}
	if s := o.Paths["/fresh/{id}"]["get"].Security; len(s) != 1 || !slices.Equal(s[0]["apiKey"], []string{"notes:read"}) {
		t.Errorf("fresh security %v", s)
	}
	if strings.Contains(string(doc), `"bearer"`) {
		t.Error("OpenAPI mentions bearer without bearer endpoints")
	}
}

// A check passed on as a method value, such as uow.WithinTx(ctx, s.check),
// counts as a check of the caller, and so does one in a generic type.
func TestCallerCheckedInAMethodValue(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, rest, "//dovela:route GET", "//dovela:security bearer\n//dovela:route GET")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)\n}", "\tif err := run(ctx, s.check); err != nil {\n\t\treturn nil, err\n\t}\n\treturn s.store.Find(ctx, id)\n}\n\nfunc run(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }\n\nfunc (s *Service) check(ctx context.Context) error {\n\tif _, ok := dovela.PrincipalFrom(ctx); !ok {\n\t\treturn domain.ErrNoteNotFound\n\t}\n\treturn nil\n}")
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n")
	if res := run(t, f); slices.Contains(rules(res), "DOV700") {
		t.Errorf("the caller is checked: %v", res.Diagnostics)
	}
}

// Two adapters with the same type name in two packages are two components.
func TestComponentsOfTwoPackages(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, "dovela.json", `["internal/memory"]`, `["internal/memory", "internal/other"]`)
	f.Replace(t, ports, "// NoteStore stores notes.", "// Clock tells the time.\ntype Clock interface {\n\t// Now is the hour.\n\tNow() int\n}\n\n// NoteStore stores notes.")
	f["internal/other/s.go"] = "// Package other has a clock.\npackage other\n\n// Store is a clock.\ntype Store struct{}\n\n// NewStore returns it.\nfunc NewStore() *Store { return nil }\n\n// Now is the hour.\nfunc (*Store) Now() int { return 1 }\n"
	n := 0
	for _, l := range run(t, f).Manifest.Architecture.Layers {
		for _, c := range l.Components {
			if c.Name == "Store" {
				n++
			}
		}
	}
	if n != 2 {
		t.Errorf("%d components named Store, want 2", n)
	}
}
