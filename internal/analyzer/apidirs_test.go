package analyzer_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// exporting is the test application with a handler Export of GET /export
// that returns a note, with the directives given.
func exporting(directives string) testmod.Files {
	return withRest("", exportHandler(directives, "Note", "return Note{}, nil"))
}

// scopeList is n distinct scopes.
func scopeList(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("s%d", i)
	}
	return strings.Join(out, " ")
}

// //dovela:anyscope travels in the manifest as the alternatives of its
// endpoint, in the order written, and documents the 403.
func TestAnyScopeDirective(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, directives string
		scopes, any      []string
	}{
		{"default security", "//dovela:anyscope orders:read orders:admin\n", nil, []string{"orders:read", "orders:admin"}},
		{"bearer with scopes", "//dovela:security bearer\n//dovela:scope orders\n//dovela:anyscope orders:read orders:admin\n", []string{"orders"}, []string{"orders:read", "orders:admin"}},
		{"before the others", "//dovela:anyscope b a\n//dovela:scope c\n//dovela:security apikey bearer\n", []string{"c"}, []string{"b", "a"}},
		{"sixteen", "//dovela:anyscope " + scopeList(16) + "\n", nil, strings.Fields(scopeList(16))},
		{"spaces", "//dovela:anyscope   a \t b  \n", nil, []string{"a", "b"}},
		{"odd characters", "//dovela:anyscope https://api.example/orders.read a|b * <script>\n", nil, []string{"https://api.example/orders.read", "a|b", "*", "<script>"}},
		{"longest scope", "//dovela:anyscope " + strings.Repeat("a", 128) + " b\n", nil, []string{strings.Repeat("a", 128), "b"}},
		{"case matters", "//dovela:scope orders\n//dovela:anyscope Orders ORDERS\n", []string{"orders"}, []string{"Orders", "ORDERS"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, exporting(c.directives))
			onlyRules(t, res)
			ep := endpoint(res.Manifest, "notes.export")
			if ep == nil {
				t.Fatal("no endpoint notes.export")
			}
			if !slices.Equal(ep.Scopes, c.scopes) || !slices.Equal(ep.AnyScopes, c.any) {
				t.Errorf("scopes %q, any %q; want %q, %q", ep.Scopes, ep.AnyScopes, c.scopes, c.any)
			}
			if !hasCode(ep, "insufficient_scope") {
				t.Errorf("the 403 is not documented: %+v", ep.Responses)
			}
			if !slices.ContainsFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "insufficient_scope" }) {
				t.Error("insufficient_scope is not in the catalog")
			}
			if other := endpoint(res.Manifest, "notes.get"); other == nil || other.AnyScopes != nil || hasCode(other, "insufficient_scope") {
				t.Errorf("an endpoint without the directive: %+v", other)
			}
		})
	}
}

// DOV142 reports every wrong use of //dovela:anyscope as an error, and the
// endpoint then has no alternatives at all.
func TestAnyScopeRules(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, directives string
		want             []string
		hint             string
	}{
		{"public", "//dovela:security none\n//dovela:anyscope a b\n", []string{"NoteHandler.Export: //dovela:anyscope on a public endpoint"}, "add //dovela:security apikey, bearer or apikey bearer"},
		{"no scope", "//dovela:anyscope\n", []string{"//dovela:anyscope needs at least two scopes"}, "with a single scope, use //dovela:scope"},
		{"one scope", "//dovela:anyscope orders:read\n", []string{"//dovela:anyscope needs at least two scopes"}, "with a single scope, use //dovela:scope"},
		{"seventeen", "//dovela:anyscope " + scopeList(17) + "\n", []string{"//dovela:anyscope lists 17 scopes; the limit is 16"}, "require a broader scope"},
		{"quote", "//dovela:anyscope a\"b c\n", []string{`invalid scope "a\"b" in //dovela:anyscope`}, "printable ASCII without spaces, quotes or backslashes"},
		{"backslash", "//dovela:anyscope a b\\c\n", []string{`invalid scope "b\\c" in //dovela:anyscope`}, "printable ASCII"},
		{"not ASCII", "//dovela:anyscope órdenes a\n", []string{`invalid scope "órdenes" in //dovela:anyscope`}, "printable ASCII"},
		{"too long", "//dovela:anyscope a " + strings.Repeat("b", 129) + "\n", []string{`invalid scope "` + strings.Repeat("b", 129) + `" in //dovela:anyscope`}, "printable ASCII"},
		{"twice in the list", "//dovela:anyscope a b a\n", []string{`scope "a" is listed twice in //dovela:anyscope`}, "list each alternative once"},
		{"the same two", "//dovela:anyscope a a\n", []string{`scope "a" is listed twice in //dovela:anyscope`}, "list each alternative once"},
		{"also required", "//dovela:scope orders\n//dovela:anyscope orders orders:admin\n", []string{`scope "orders" is already required by //dovela:scope, so //dovela:anyscope is always met`}, "remove it from one of the two directives"},
		{"also required, declared after", "//dovela:anyscope x orders\n//dovela:scope orders\n", []string{`scope "orders" is already required by //dovela:scope, so //dovela:anyscope is always met`}, "remove it"},
		{"directive twice", "//dovela:anyscope a b\n//dovela:anyscope c d\n", []string{"//dovela:anyscope is declared twice on NoteHandler.Export"}, "list the alternatives on one line"},
		{"several at once", "//dovela:scope a\n//dovela:anyscope a b\"c d d\n", []string{`invalid scope "b\"c" in //dovela:anyscope`, `scope "a" is already required by //dovela:scope, so //dovela:anyscope is always met`, `scope "d" is listed twice in //dovela:anyscope`}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, exporting(c.directives))
			onlyRules(t, res, "DOV142")
			var got []string
			for _, d := range diagnosticsOf(res, "DOV142") {
				if d.Severity != analyzer.Error {
					t.Errorf("not an error: %s", d)
				}
				if !strings.Contains(d.Hint, c.hint) {
					t.Errorf("hint %q, want %q", d.Hint, c.hint)
				}
				if d.Pos.Filename != "internal/rest/extra.go" || d.Pos.Line == 0 {
					t.Errorf("position %s", d.Pos)
				}
				got = append(got, d.Message)
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("DOV142: %q, want %q", got, c.want)
			}
			if res.Manifest != nil {
				if ep := endpoint(res.Manifest, "notes.export"); ep != nil && ep.AnyScopes != nil {
					t.Errorf("a refused directive left alternatives: %q", ep.AnyScopes)
				}
			}
		})
	}
}

// The diagnostics of //dovela:scope keep the rule they had.
func TestScopeDirectiveKeepsItsRule(t *testing.T) {
	t.Parallel()
	for directives, want := range map[string]string{
		"//dovela:security none\n//dovela:scope a\n": "NoteHandler.Export: //dovela:scope on a public endpoint",
		"//dovela:scope\n":                           "empty //dovela:scope",
		"//dovela:scope a\"b\n":                      `invalid scope "a\"b"`,
	} {
		res := run(t, exporting(directives))
		onlyRules(t, res, "DOV100")
		if got := diagnostics(res, "DOV100"); !slices.Equal(got, []string{"error: " + want}) {
			t.Errorf("%q: %q, want %q", directives, got, want)
		}
	}
}

// //dovela:deprecation and //dovela:sunset travel in the manifest as RFC 3339
// in UTC. A deprecation date marks the endpoint deprecated; a sunset date
// alone does not.
func TestLifecycleDirectives(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, directives    string
		deprecated          bool
		deprecation, sunset string
	}{
		{"day", "//dovela:deprecation 2026-06-01\n", true, "2026-06-01T00:00:00Z", ""},
		{"time in UTC", "//dovela:deprecation 2026-06-01T08:30:00Z\n", true, "2026-06-01T08:30:00Z", ""},
		{"offset", "//dovela:deprecation 2027-01-01T09:00:00-03:00\n", true, "2027-01-01T12:00:00Z", ""},
		{"offset over midnight", "//dovela:sunset 2027-01-01T00:30:00+05:30\n", false, "", "2026-12-31T19:00:00Z"},
		{"sunset alone", "//dovela:sunset 2027-01-01\n", false, "", "2027-01-01T00:00:00Z"},
		{"both", "//dovela:deprecation 2026-06-01\n//dovela:sunset 2027-01-01\n", true, "2026-06-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"sunset written first", "//dovela:sunset 2027-01-01\n//dovela:deprecation 2026-06-01\n", true, "2026-06-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"the same instant", "//dovela:deprecation 2026-06-01\n//dovela:sunset 2026-05-31T21:00:00-03:00\n", true, "2026-06-01T00:00:00Z", "2026-06-01T00:00:00Z"},
		{"with deprecated", "//dovela:deprecated\n//dovela:deprecation 2026-06-01\n", true, "2026-06-01T00:00:00Z", ""},
		{"deprecated and sunset", "//dovela:deprecated\n//dovela:sunset 2027-01-01\n", true, "", "2027-01-01T00:00:00Z"},
		{"first second", "//dovela:deprecation 1970-01-01\n", true, "1970-01-01T00:00:00Z", ""},
		{"last second", "//dovela:sunset 9999-12-31T23:59:59Z\n", false, "", "9999-12-31T23:59:59Z"},
		{"leap day", "//dovela:sunset 2028-02-29\n", false, "", "2028-02-29T00:00:00Z"},
		{"spaces", "//dovela:sunset   2028-02-29 \t\n", false, "", "2028-02-29T00:00:00Z"},
		// The arguments of //dovela:deprecated were ignored, and still are.
		{"arguments of deprecated", "//dovela:deprecated since=2026-01-01 use v2\n", true, "", ""},
		{"none", "", false, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, exporting(c.directives))
			onlyRules(t, res)
			ep := endpoint(res.Manifest, "notes.export")
			if ep == nil {
				t.Fatal("no endpoint notes.export")
			}
			if ep.Deprecated != c.deprecated || ep.Deprecation != c.deprecation || ep.Sunset != c.sunset {
				t.Errorf("deprecated %t, %q, %q; want %t, %q, %q", ep.Deprecated, ep.Deprecation, ep.Sunset, c.deprecated, c.deprecation, c.sunset)
			}
			if other := endpoint(res.Manifest, "notes.get"); other.Deprecated || other.Deprecation != "" || other.Sunset != "" {
				t.Errorf("an endpoint without the directives: %+v", other)
			}
		})
	}
}

// DOV142 reports every date that cannot be sent, as an error, and the
// endpoint then has no date.
func TestLifecycleRules(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, directives string
		want             []string
		hint             string
	}{
		{"words", "//dovela:deprecation soon\n", []string{`invalid date "soon" in //dovela:deprecation`}, "write a day, as 2027-01-01 (midnight UTC), or an RFC 3339 time with its zone"},
		{"empty", "//dovela:sunset\n", []string{`invalid date "" in //dovela:sunset`}, "write a day"},
		{"no zone", "//dovela:sunset 2027-01-01T09:00:00\n", []string{`invalid date "2027-01-01T09:00:00" in //dovela:sunset`}, "with its zone"},
		{"no seconds", "//dovela:sunset 2027-01-01T09:00Z\n", []string{`invalid date "2027-01-01T09:00Z" in //dovela:sunset`}, ""},
		{"fraction", "//dovela:sunset 2027-01-01T09:00:00.5Z\n", []string{`invalid date "2027-01-01T09:00:00.5Z" in //dovela:sunset`}, ""},
		{"fraction with a comma", "//dovela:sunset 2027-01-01T09:00:00,5Z\n", []string{`invalid date "2027-01-01T09:00:00,5Z" in //dovela:sunset`}, ""},
		{"space for T", "//dovela:sunset 2027-01-01 09:00:00Z\n", []string{`invalid date "2027-01-01 09:00:00Z" in //dovela:sunset`}, ""},
		{"lower case", "//dovela:sunset 2027-01-01t09:00:00z\n", []string{`invalid date "2027-01-01t09:00:00z" in //dovela:sunset`}, ""},
		{"day that does not exist", "//dovela:sunset 2027-02-30\n", []string{`invalid date "2027-02-30" in //dovela:sunset`}, ""},
		{"month and year", "//dovela:sunset 2027-01\n", []string{`invalid date "2027-01" in //dovela:sunset`}, ""},
		{"other order", "//dovela:sunset 01/02/2027\n", []string{`invalid date "01/02/2027" in //dovela:sunset`}, ""},
		{"Unix seconds", "//dovela:deprecation @1780272000\n", []string{`invalid date "@1780272000" in //dovela:deprecation`}, ""},
		{"HTTP date", "//dovela:sunset Fri, 01 Jan 2027 00:00:00 GMT\n", []string{`invalid date "Fri, 01 Jan 2027 00:00:00 GMT" in //dovela:sunset`}, ""},
		{"before 1970", "//dovela:deprecation 1969-12-31\n", []string{`invalid date "1969-12-31" in //dovela:deprecation`}, ""},
		{"before 1970 with an offset", "//dovela:deprecation 1970-01-01T00:00:00+01:00\n", []string{`invalid date "1970-01-01T00:00:00+01:00" in //dovela:deprecation`}, ""},
		{"after 9999 with an offset", "//dovela:sunset 9999-12-31T23:59:59-01:00\n", []string{`invalid date "9999-12-31T23:59:59-01:00" in //dovela:sunset`}, ""},
		{"five digits", "//dovela:sunset 10000-01-01\n", []string{`invalid date "10000-01-01" in //dovela:sunset`}, ""},
		{"two dates", "//dovela:sunset 2027-01-01 2028-01-01\n", []string{`invalid date "2027-01-01 2028-01-01" in //dovela:sunset`}, ""},
		{"date and text", "//dovela:deprecation 2026-06-01 use v2\n", []string{`invalid date "2026-06-01 use v2" in //dovela:deprecation`}, ""},
		{"twice", "//dovela:deprecation 2026-06-01\n//dovela:deprecation 2026-06-01\n", []string{"//dovela:deprecation is declared twice on NoteHandler.Export"}, "declare one date"},
		{"sunset twice", "//dovela:sunset 2027-01-01\n//dovela:sunset 2028-01-01\n", []string{"//dovela:sunset is declared twice on NoteHandler.Export"}, "declare one date"},
		{"sunset first", "//dovela:deprecation 2027-01-01\n//dovela:sunset 2026-12-31\n", []string{"the sunset date of NoteHandler.Export (2026-12-31T00:00:00Z) is before its deprecation date (2027-01-01T00:00:00Z)"}, "deprecated first and stops working later (RFC 9745)"},
		{"sunset first by an offset", "//dovela:deprecation 2027-01-01T00:00:00Z\n//dovela:sunset 2027-01-01T00:59:59+01:00\n", []string{"the sunset date of NoteHandler.Export (2026-12-31T23:59:59Z) is before its deprecation date (2027-01-01T00:00:00Z)"}, ""},
		{"both wrong", "//dovela:deprecation soon\n//dovela:sunset later\n", []string{`invalid date "later" in //dovela:sunset`, `invalid date "soon" in //dovela:deprecation`}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, exporting(c.directives))
			onlyRules(t, res, "DOV142")
			var got []string
			for _, d := range diagnosticsOf(res, "DOV142") {
				if d.Severity != analyzer.Error {
					t.Errorf("not an error: %s", d)
				}
				if !strings.Contains(d.Hint, c.hint) {
					t.Errorf("hint %q, want %q", d.Hint, c.hint)
				}
				got = append(got, d.Message)
			}
			slices.Sort(got)
			if !slices.Equal(got, c.want) {
				t.Errorf("DOV142: %q, want %q", got, c.want)
			}
			if res.Manifest != nil {
				if ep := endpoint(res.Manifest, "notes.export"); ep != nil && (ep.Deprecation != "" && len(c.want) > 1 || ep.Sunset != "" && c.name != "twice") {
					t.Errorf("a refused directive left a date: %q %q", ep.Deprecation, ep.Sunset)
				}
			}
		})
	}
}

// A date that is refused leaves the other one alone, and marks nothing.
func TestLifecycleRuleKeepsTheOtherDate(t *testing.T) {
	t.Parallel()
	res := run(t, exporting("//dovela:deprecation soon\n//dovela:sunset 2027-01-01\n"))
	if got := diagnostics(res, "DOV142"); len(got) != 1 {
		t.Errorf("DOV142: %q", got)
	}
	if ep := endpoint(res.Manifest, "notes.export"); ep == nil || ep.Deprecated || ep.Deprecation != "" || ep.Sunset != "2027-01-01T00:00:00Z" {
		t.Errorf("the dates: %+v", ep)
	}
}

// //dovela:produces travels in the manifest as the media type of the JSON
// responses of its endpoint.
func TestProducesDirective(t *testing.T) {
	t.Parallel()
	const fresh = "// Fresh returns a note.\n//\n//dovela:route GET /fresh\n"
	response := func(directives string) testmod.Files {
		return withRest("", fresh+directives+"func (h *NoteHandler) Fresh(ctx context.Context) (dovela.Response[Note], error) {\n\treturn dovela.Response[Note]{}, nil\n}\n")
	}
	for name, c := range map[string]struct {
		files testmod.Files
		id    string
		want  string
	}{
		"plain output":      {exporting("//dovela:produces application/vnd.acme.note.v2+json\n"), "notes.export", "application/vnd.acme.note.v2+json"},
		"shortest":          {exporting("//dovela:produces application/x+json\n"), "notes.export", "application/x+json"},
		"every character":   {exporting("//dovela:produces application/a0!#$&^_.+-z+json\n"), "notes.export", "application/a0!#$&^_.+-z+json"},
		"response":          {response("//dovela:produces application/vnd.acme.note+json\n"), "notes.fresh", "application/vnd.acme.note+json"},
		"another status":    {exporting("//dovela:status 201\n//dovela:produces application/vnd.acme.note+json\n"), "notes.export", "application/vnd.acme.note+json"},
		"body on a reply":   {response("//dovela:status 204\n//dovela:response 200 The note.\n//dovela:produces application/vnd.acme.note+json\n"), "notes.fresh", "application/vnd.acme.note+json"},
		"without directive": {exporting(""), "notes.export", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, c.files)
			onlyRules(t, res)
			ep := endpoint(res.Manifest, c.id)
			if ep == nil {
				t.Fatalf("no endpoint %s", c.id)
			}
			if ep.Produces != c.want {
				t.Errorf("produces %q, want %q", ep.Produces, c.want)
			}
			if other := endpoint(res.Manifest, "notes.get"); other.Produces != "" {
				t.Errorf("an endpoint without the directive: %q", other.Produces)
			}
		})
	}
}

// DOV142 reports every media type that is not a JSON type of the
// application, and every handler that sends no JSON, as an error.
func TestProducesRules(t *testing.T) {
	t.Parallel()
	const typeHint = "declare one JSON type of your own, in lower case and without parameters, as application/vnd.acme.book+json; application/json is the default and application/problem+json is the type of errors"
	invalid := func(mt string) string { return fmt.Sprintf("invalid media type %q in //dovela:produces", mt) }
	const noBody = "//dovela:produces on NoteHandler.Export, which does not answer with a JSON body"
	plain := func(directives, out, body string) testmod.Files {
		return withRest("", exportHandler(directives, out, body))
	}
	noOutput := withRest("", "// Export exports the notes.\n//\n//dovela:route POST /export\n//dovela:produces application/vnd.acme+json\nfunc (h *NoteHandler) Export(ctx context.Context) error { return nil }\n")
	stream := watching(t, "//dovela:route GET /watch\n//dovela:produces application/vnd.acme+json\n", "live.Events[Note]")
	socket := conversing(t, "//dovela:route GET /desk\n//dovela:produces application/vnd.acme+json\n", "live.Socket[Order, Note]",
		"live.Socket[Order, Note]{Receive: func(ctx context.Context, o Order) error { _, err := h.notes.Note(ctx, o.ID); return err }}", "")
	for _, c := range []struct {
		name  string
		files testmod.Files
		want  string
		hint  string
	}{
		{"empty", exporting("//dovela:produces\n"), invalid(""), typeHint},
		{"the default", exporting("//dovela:produces application/json\n"), invalid("application/json"), typeHint},
		{"the type of errors", exporting("//dovela:produces application/problem+json\n"), invalid("application/problem+json"), typeHint},
		{"not JSON", exporting("//dovela:produces application/xml\n"), invalid("application/xml"), typeHint},
		{"text", exporting("//dovela:produces text/html\n"), invalid("text/html"), typeHint},
		{"image", exporting("//dovela:produces image/svg+xml\n"), invalid("image/svg+xml"), typeHint},
		{"parameter", exporting("//dovela:produces application/vnd.x+json;charset=utf-8\n"), invalid("application/vnd.x+json;charset=utf-8"), typeHint},
		{"hidden type", exporting("//dovela:produces application/xhtml+xml;a=+json\n"), invalid("application/xhtml+xml;a=+json"), typeHint},
		{"upper case", exporting("//dovela:produces application/vnd.Acme+json\n"), invalid("application/vnd.Acme+json"), typeHint},
		{"upper case type", exporting("//dovela:produces Application/vnd.acme+json\n"), invalid("Application/vnd.acme+json"), typeHint},
		{"no subtype", exporting("//dovela:produces application/+json\n"), invalid("application/+json"), typeHint},
		{"another tree", exporting("//dovela:produces text/vnd.acme+json\n"), invalid("text/vnd.acme+json"), typeHint},
		{"too long", exporting("//dovela:produces application/" + strings.Repeat("a", 82) + "+json\n"), invalid("application/" + strings.Repeat("a", 82) + "+json"), typeHint},
		{"two types", exporting("//dovela:produces application/vnd.a+json application/vnd.b+json\n"), "//dovela:produces declares more than one media type on NoteHandler.Export", "an endpoint answers with one type: Dovela does not negotiate"},
		{"parameter after a space", exporting("//dovela:produces application/vnd.a+json; charset=utf-8\n"), "//dovela:produces declares more than one media type on NoteHandler.Export", "does not negotiate"},
		{"twice", exporting("//dovela:produces application/vnd.a+json\n//dovela:produces application/vnd.a+json\n"), "//dovela:produces declares more than one media type on NoteHandler.Export", "does not negotiate"},
		{"file", plain("//dovela:file text/csv\n//dovela:produces application/vnd.acme+json\n", "dovela.File", "return dovela.File{}, nil"), noBody, "for a file use //dovela:file"},
		{"no output", noOutput, noBody, "the directive names the media type of the JSON that the handler returns"},
		{"no content", exporting("//dovela:status 204\n//dovela:produces application/vnd.acme+json\n"), noBody, ""},
		{"event stream", stream, "//dovela:produces on NoteHandler.Watch, which does not answer with a JSON body", ""},
		{"WebSocket", socket, "//dovela:produces on NoteHandler.Desk, which does not answer with a JSON body", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, c.files)
			var got []string
			for _, d := range diagnosticsOf(res, "DOV142") {
				if d.Severity != analyzer.Error {
					t.Errorf("not an error: %s", d)
				}
				if !strings.Contains(d.Hint, c.hint) {
					t.Errorf("hint %q, want %q", d.Hint, c.hint)
				}
				got = append(got, d.Message)
			}
			if !slices.Equal(got, []string{c.want}) {
				t.Errorf("DOV142: %q, want %q", got, c.want)
				for _, d := range res.Diagnostics {
					t.Log(d)
				}
			}
			if res.Manifest != nil {
				for _, ep := range res.Manifest.Endpoints {
					if ep.Produces != "" {
						t.Errorf("a refused directive left a type on %s: %q", ep.ID, ep.Produces)
					}
				}
			}
		})
	}
}

// The hint of DOV115 names the directive.
func TestContentTypeHintNamesProduces(t *testing.T) {
	t.Parallel()
	res := run(t, withRest("", "// Fresh returns a note.\n//\n//dovela:route GET /fresh\n//dovela:header Content-Type The type.\n"+
		"func (h *NoteHandler) Fresh(ctx context.Context) (dovela.Response[Note], error) {\n\treturn dovela.Response[Note]{}, nil\n}\n"))
	found := diagnosticsOf(res, "DOV115")
	if len(found) == 0 {
		t.Fatalf("no DOV115: %v", res.Diagnostics)
	}
	if !strings.Contains(found[0].Hint, "or declare a JSON type of your own with //dovela:produces") {
		t.Errorf("hint %q", found[0].Hint)
	}
}

// A handler directive of release v1.3.0 that no handler reads is reported,
// with the severity that an unknown directive had in the same place: a
// warning outside the doc comment of a function, an error on a function that
// is not a handler. A directive that restricts access is never dropped in
// silence.
func TestHandlerDirectivesOutOfPlace(t *testing.T) {
	t.Parallel()
	const hintOutside = "write it in the doc comment of the handler method, with //dovela:route and without a blank line: a handler type does not pass it on to its methods"
	const hintOther = "it describes an endpoint: write it on a handler method of the inbound layer that has //dovela:route"
	for _, args := range []string{"anyscope orders:read orders:admin", "deprecation 2026-06-01", "sunset 2027-01-01", "produces application/vnd.acme+json",
		"timeout 10s", "maxbody 1KiB", "ratelimit 5/m", "csrfsafe a forced export is harmless"} {
		name, _, _ := strings.Cut(args, " ")
		line := "//dovela:" + args + "\n"
		secured := exportHandler("//dovela:security apikey\n", "Note", "return Note{}, nil")

		onType := withRest("", secured)
		onType.Replace(t, rest, "type NoteHandler struct", line+"type NoteHandler struct")
		inApp := withRest("", secured)
		inApp[app] += "\n// extra is not a handler.\n//\n" + line + "func extra() {}\n\nvar _ = extra\n"
		routed := withRest("", secured)
		routed[app] += "\n// Extra is not in the inbound layer.\ntype Extra struct{}\n\n// Get is no endpoint here.\n//\n//dovela:route GET /extra\n" + line + "func (Extra) Get() {}\n"

		for _, c := range []struct {
			name     string
			files    testmod.Files
			severity analyzer.Severity
			want     string
		}{
			{"a blank line before the doc comment", withRest("", line+"\n"+secured), analyzer.Warning, ""},
			{"the handler type", onType, analyzer.Warning, ""},
			{"a field", withRest("", "// Opts are options.\ntype Opts struct {\n\t"+line+"\tA int\n}\n\n"+secured), analyzer.Warning, ""},
			{"a statement", withRest("", exportHandler("//dovela:security apikey\n", "Note", line+"\treturn Note{}, nil")), analyzer.Warning, ""},
			{"a function", withRest("", "// helper helps.\n//\n"+line+"func helper() {}\n\nvar _ = helper\n\n"+secured), analyzer.Error, "helper"},
			{"a function with a route", withRest("", "// helper helps.\n//\n//dovela:route GET /helper\n"+line+"func helper() {}\n\nvar _ = helper\n\n"+secured), analyzer.Error, "helper"},
			{"a method without a route", withRest("", "// Skip is not an endpoint.\n//\n//dovela:ignore\n"+line+"func (h *NoteHandler) Skip(ctx context.Context) error { return nil }\n\n"+secured), analyzer.Error, "Skip"},
			{"a function of another layer", inApp, analyzer.Error, "extra"},
			{"a route outside the inbound layer", routed, analyzer.Error, "Get"},
		} {
			t.Run(name+" on "+c.name, func(t *testing.T) {
				t.Parallel()
				res := run(t, c.files)
				got := diagnosticsOf(res, "DOV142")
				want, hint := "//dovela:"+name+" does nothing here, so no endpoint gets what it declares", hintOutside
				if c.severity == analyzer.Error {
					want, hint = "//dovela:"+name+" on "+c.want+", which is not a handler", hintOther
				}
				if len(got) != 1 || got[0].Severity != c.severity || got[0].Message != want || got[0].Hint != hint {
					t.Fatalf("%v, want %s: %s", got, c.severity, want)
				}
				if len(diagnostics(res, "DOV100")) != 0 {
					t.Errorf("also an unknown directive: %q", diagnostics(res, "DOV100"))
				}
				// And the endpoint has nothing of it.
				if ep := endpoint(res.Manifest, "notes.export"); res.Manifest != nil && ep != nil &&
					(len(ep.AnyScopes) != 0 || ep.Deprecation != "" || ep.Sunset != "" || ep.Produces != "" || ep.Deprecated || ep.Limits != nil) {
					t.Errorf("%+v", ep)
				}
			})
		}
		if name == "timeout" || name == "maxbody" || name == "ratelimit" || name == "csrfsafe" {
			continue // their own tests cover them in place
		}
		// In its place it is read, and nothing is reported.
		t.Run(name+" in place", func(t *testing.T) {
			t.Parallel()
			res := run(t, withRest("", exportHandler("//dovela:security apikey\n"+line, "Note", "return Note{}, nil")))
			onlyRules(t, res)
			ep := endpoint(res.Manifest, "notes.export")
			if ep == nil || len(ep.AnyScopes) == 0 && ep.Deprecation == "" && ep.Sunset == "" && ep.Produces == "" {
				t.Errorf("%+v", ep)
			}
		})
	}
}
