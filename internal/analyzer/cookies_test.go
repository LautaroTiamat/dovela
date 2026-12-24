package analyzer_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// withInput adds fields (with their doc comments) to the input of GetNote,
// and decls after the handler.
func withInput(t *testing.T, fields, decls string) testmod.Files {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, rest, "\t// ID of the note.\n\tID int64 `path:", fields+"\n\t// ID of the note.\n\tID int64 `path:")
	f[rest] += decls
	return f
}

func cookieParam(ep *model.Endpoint, name string) *model.Param {
	for i, p := range ep.Params {
		if p.In == analyzer.InCookie && p.Name == name {
			return &ep.Params[i]
		}
	}
	return nil
}

// A field whose only binding tag is cookie binds that cookie, with the types,
// defaults and rules of a header.
func TestCookieInput(t *testing.T) {
	t.Parallel()
	res := run(t, withInput(t, "\t// Session is the session.\n\tSession string `cookie:\"__Host-session\" validate:\"required,max=200\"`\n"+
		"\t// Theme is the theme.\n\tTheme string `cookie:\"theme\" default:\"light\" validate:\"oneof=light dark\"`\n"+
		"\t// Visits counts visits.\n\tVisits *int `cookie:\"visits\"`", ""))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	if p := cookieParam(ep, "__Host-session"); p == nil || !p.Required || p.Field != "Session" || p.Description != "Session is the session." {
		t.Errorf("session %+v", p)
	}
	if p := cookieParam(ep, "theme"); p == nil || p.Required || p.Schema.Default == nil {
		t.Errorf("theme %+v", p)
	}
	if p := cookieParam(ep, "visits"); p == nil || p.Required {
		t.Errorf("visits %+v", p)
	}
}

// Invalid cookie names and types are errors: such a field had no binding
// tag before v1.1.0, which was an error already.
func TestCookieInputErrors(t *testing.T) {
	t.Parallel()
	for _, field := range []string{
		"S string `cookie:\"\"`",
		"S string `cookie:\"a b\"`",
		"S string `cookie:\"a;b\"`",
		"S []string `cookie:\"s\"`",
		"S *string `cookie:\"s\" default:\"x\"`",
		"S string `cookie:\"s\"`\n\t// T is documented.\n\tT string `cookie:\"s\"`",
	} {
		res := run(t, withInput(t, "\t// S is documented.\n\t"+field, ""))
		if ds := diagnosticsOf(res, "DOV106"); len(ds) != 1 || ds[0].Severity != analyzer.Error {
			t.Errorf("%s: %v", field, ds)
		}
	}
}

// Before v1.1.0, the cookie tag bound nothing. Where it still binds nothing,
// code that built keeps its meaning, with a warning.
func TestCookieTagKeepsOldMeaning(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fields, decls, why string
		param              string // bound instead, if any
	}{
		"another tag": {"\t// S is documented.\n\tS string `header:\"X-S\" cookie:\"s\"`", "", "another binding tag", "X-S"},
		"unexported":  {"\t// s is documented.\n\ts string `cookie:\"s\"`", "", "unexported", ""},
		"embedded":    {"\tPaging `cookie:\"p\"`", "\n// Paging selects a page.\ntype Paging struct {\n\t// Page is the page.\n\tPage int `query:\"page\"`\n}\n", "embedded struct", "page"},
		"shadowed": {"\tfirst\n\tsecond", "\n// first is embedded.\ntype first struct {\n\t// X is shadowed.\n\tX string `cookie:\"x\"`\n}\n\n// second is embedded.\ntype second struct {\n\t// X is shadowed.\n\tX string `cookie:\"y\"`\n}\n",
			"shadowed", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withInput(t, c.fields, c.decls))
			ds := diagnosticsOf(res, "DOV106")
			for _, d := range res.Diagnostics {
				if d.Severity == analyzer.Error {
					t.Errorf("error: %s", d)
				}
			}
			if len(ds) == 0 || ds[0].Severity != analyzer.Warning || !strings.Contains(ds[0].Message, "cookie tag") || !strings.Contains(ds[0].Message, c.why) {
				t.Errorf("warnings %v", ds)
			}
			ep := endpoint(res.Manifest, "notes.get")
			for _, p := range ep.Params {
				if p.In == analyzer.InCookie {
					t.Errorf("bound as a cookie: %+v", p)
				}
			}
			if c.param != "" && !strings.Contains(paramNames(ep), c.param) {
				t.Errorf("%s is not bound: %s", c.param, paramNames(ep))
			}
		})
	}
}

func paramNames(ep *model.Endpoint) string {
	var names []string
	for _, p := range ep.Params {
		names = append(names, p.In+":"+p.Name)
	}
	return strings.Join(names, " ")
}

// DOV116: header:"Cookie" reads the whole header, in any case.
func TestDOV116(t *testing.T) {
	t.Parallel()
	expectRule(t, withInput(t, "\t// Raw is documented.\n\tRaw string `header:\"cookie\"`", ""), "DOV116", 1)
	expectRule(t, withInput(t, "\t// Raw is documented.\n\tRaw string `header:\"Cookie\"`", ""), "DOV116", 1)
	expectRule(t, withInput(t, "\t// Raw is documented.\n\tRaw string `header:\"X-Cookie\"`", ""), "DOV116", 0)
}

const renew = `
// Renew renews the session.
//
//dovela:route POST /renew
//dovela:noidempotency a replay would not carry the new cookie
func (h *NoteHandler) Renew(ctx context.Context) error { return nil }
`

// //dovela:noidempotency marks a POST or PATCH; elsewhere it is a warning.
func TestNoIdempotency(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[rest] += renew
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	if ep := endpoint(res.Manifest, "notes.renew"); ep == nil || !ep.NoIdempotency {
		t.Errorf("renew %+v", ep)
	}
	if ep := endpoint(res.Manifest, "notes.get"); ep.NoIdempotency {
		t.Error("get is marked")
	}
	f = testmod.Base()
	f.Replace(t, rest, "//dovela:route GET /notes/{id}", "//dovela:route GET /notes/{id}\n//dovela:noidempotency")
	expectRule(t, f, "DOV100", 1)
	if ep := endpoint(run(t, f).Manifest, "notes.get"); ep.NoIdempotency {
		t.Error("a GET is marked")
	}
}

// DOV703 reports a logged cookie input, whatever its name, once.
func TestLogCookieInput(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		field, log string
		want       int
	}{
		"cookie":         {"Session string `cookie:\"sid\"`", `slog.Info("renew", "s", in.Session)`, 1},
		"named a cookie": {"Session string `cookie:\"sid\"`", `slog.Info("renew", "s", string(in.Session))`, 1},
		"also a word":    {"SessionCookie string `cookie:\"sid\"`", `slog.Info("renew", "s", in.SessionCookie)`, 1},
		"logsafe":        {"Session string `cookie:\"sid\"`", "//dovela:logsafe it is a public preference\n\tslog.Info(\"renew\", \"s\", in.Session)", 0},
		"a header":       {"Session string `header:\"X-Session\"`", `slog.Info("renew", "s", in.Session)`, 0},
		"Cookie header":  {"Raw string `header:\"Cookie\"`", `slog.Info("renew", "raw", in.Raw)`, 1},
		"cookie header":  {"Raw string `header:\"cookie\"`", `slog.Info("renew", "raw", in.Raw)`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := withInput(t, "\t// The session.\n\t"+c.field, "")
			f.Replace(t, rest, "\t\"context\"\n", "\t\"context\"\n\t\"log/slog\"\n")
			f.Replace(t, rest, "\tn, err := h.notes.Note(ctx, in.ID)", "\t"+c.log+"\n\tn, err := h.notes.Note(ctx, in.ID)")
			expectRule(t, f, "DOV703", c.want)
		})
	}
	// The whole Cookie header is named as such, not as a cookie.
	f := withInput(t, "\t// The cookies.\n\tRaw string `header:\"Cookie\"`", "")
	f.Replace(t, rest, "\t\"context\"\n", "\t\"context\"\n\t\"log/slog\"\n")
	f.Replace(t, rest, "\tn, err := h.notes.Note(ctx, in.ID)", "\tslog.Info(\"renew\", \"raw\", in.Raw)\n\tn, err := h.notes.Note(ctx, in.ID)")
	got := diagsOf(run(t, f), "DOV703")
	if want := "a value that looks like a secret (the whole Cookie header) is written to the log"; len(got) != 1 || got[0].Message != want {
		t.Errorf("DOV703: %v, want %q", got, want)
	}
	f = withInput(t, "\t// The session.\n\tSession string `cookie:\"sid\"`", "")
	f.Replace(t, rest, "\t\"context\"\n", "\t\"context\"\n\t\"log/slog\"\n")
	f.Replace(t, rest, "\tn, err := h.notes.Note(ctx, in.ID)", "\tslog.Info(\"renew\", \"s\", in.Session)\n\tn, err := h.notes.Note(ctx, in.ID)")
	got = diagsOf(run(t, f), "DOV703")
	if want := "a value that looks like a secret (the cookie sid) is written to the log"; len(got) != 1 || got[0].Message != want {
		t.Errorf("DOV703: %v, want %q", got, want)
	}
}
