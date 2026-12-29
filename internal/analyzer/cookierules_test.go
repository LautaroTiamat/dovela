package analyzer_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// handlerCase is one endpoint of a batch (see runHandlers).
type handlerCase struct {
	name string
	// route is the method of the route; the path is made from the position
	// of the case, with suffix after it. directives are the lines after
	// //dovela:route.
	route, suffix, directives string
	// fields are the fields of the input struct, one per line, without
	// their doc comments; "" for a handler without an input.
	fields string
	// out is the result of the handler, "error" when empty, and body its
	// statements, a return of zero values when empty.
	out, body string
	// want says how many diagnostics of each rule the handler gets; a rule
	// that is not named gets none.
	want map[string]int
}

const casesFile = "internal/rest/cases.go"

// runHandlers writes each case as a handler of its own (Case0, Case1...) in
// a new file of the inbound package, with decls after them, runs the
// analyzer once, and checks case by case the diagnostics of rules that
// start at the name of the handler, line and column. No diagnostic may be an
// error, and no diagnostic of rules may lie anywhere else.
func runHandlers(t *testing.T, f testmod.Files, rules []string, cases []handlerCase, decls string, gomodExtra ...string) *analyzer.Result {
	t.Helper()
	src := "package rest\n\nimport (\n\t\"context\"\n\t\"net/http\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n\t\"github.com/LautaroTiamat/dovela/live\"\n)\n\n" +
		"var (\n\t_ context.Context\n\t_ http.Header\n\t_ dovela.File\n\t_ live.Kind\n)\n"
	type place struct{ line, column int }
	places := make([]place, len(cases))
	for i, c := range cases {
		out, body, in := c.out, c.body, ""
		if out == "" {
			out = "error"
		}
		if body == "" {
			body = "return " + zeroReturn(out)
		}
		if c.fields != "" {
			src += fmt.Sprintf("\n// Case%dInput is the input of Case%d.\ntype Case%dInput struct {\n", i, i, i)
			for _, line := range strings.Split(c.fields, "\n") {
				src += "\t// " + strings.Fields(line)[0] + " is a field.\n\t" + line + "\n"
			}
			src += "}\n"
			in = fmt.Sprintf(", in Case%dInput", i)
		}
		src += fmt.Sprintf("\n// Case%d is the case %q.\n//\n//dovela:route %s /cases/%d%s\n%s", i, c.name, c.route, i, c.suffix, c.directives)
		head := "func (h *NoteHandler) "
		places[i] = place{strings.Count(src, "\n") + 1, len(head) + 1}
		src += fmt.Sprintf("%sCase%d(ctx context.Context%s) %s {\n\t%s\n}\n", head, i, in, out, body)
	}
	f[casesFile] = src + decls
	res := run(t, f, gomodExtra...)
	at := map[place]int{}
	for i, p := range places {
		at[p] = i
	}
	got := make([]map[string][]string, len(cases))
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Errorf("unexpected error: %s", d)
		}
		if !contains(rules, d.Rule) {
			continue
		}
		i, ok := at[place{d.Pos.Line, d.Pos.Column}]
		if !ok || d.Pos.Filename != casesFile {
			t.Errorf("a %s diagnostic that is not at the name of a handler of the cases: %s", d.Rule, d)
			continue
		}
		if d.Severity != analyzer.Warning {
			t.Errorf("%s is not a warning: %s", d.Rule, d)
		}
		if !strings.Contains(d.Message, fmt.Sprintf("NoteHandler.Case%d ", i)) && !strings.Contains(d.Message, fmt.Sprintf(" /cases/%d%s ", i, cases[i].suffix)) {
			t.Errorf("the message names neither the handler Case%d nor its route: %s", i, d)
		}
		if got[i] == nil {
			got[i] = map[string][]string{}
		}
		got[i][d.Rule] = append(got[i][d.Rule], d.String())
	}
	for i, c := range cases {
		for _, rule := range rules {
			if len(got[i][rule]) != c.want[rule] {
				t.Errorf("case %q (Case%d): %d %s diagnostics, want %d: %v", c.name, i, len(got[i][rule]), rule, c.want[rule], got[i][rule])
			}
		}
	}
	return res
}

// contains reports whether list has s.
func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// zeroReturn returns the operands of a return of zero values for the result
// list out.
func zeroReturn(out string) string {
	if out == "error" {
		return "nil"
	}
	first := strings.TrimSuffix(strings.TrimPrefix(out, "("), ", error)")
	if strings.HasPrefix(first, "live.") || strings.HasPrefix(first, "iter.") {
		return "nil, nil"
	}
	return first + "{}, nil"
}

const (
	response    = "(dovela.Response[Note], error)"
	setCookie   = "//dovela:header Set-Cookie The session.\n"
	publicRoute = "//dovela:security none\n"
	session     = "Session string `cookie:\"__Host-session\" validate:\"required\"`"
)

var (
	w704 = map[string]int{"DOV704": 1}
	w705 = map[string]int{"DOV705": 1}
)

// cookieHelpers are functions of the inbound package that the cases call.
const cookieHelpers = `
const cookieHeader = "Set-Cookie"

func setSession(h http.Header) { h.Add("set-cookie", "session=1") }

func setLater(h http.Header) { setSession(h) }

func (h *NoteHandler) withCookie() http.Header { return http.Header{"Set-Cookie": {"session=1"}} }

// unused sets a cookie, and no handler calls it.
func unused(h http.Header) { h.Set("Set-Cookie", "session=1") }

// Tokens is a new access token.
type Tokens struct {
	// AccessToken is the new access token.
	AccessToken string ` + "`json:\"access_token\"`" + ` //dovela:public
	// ExpiresIn is its lifetime, in seconds.
	ExpiresIn int ` + "`json:\"expires_in\"`" + `
}
`

// recipe is the endpoint of "Session renewal with a cookie" in
// docs/AUTHENTICATION.md, with the directives given.
func recipe(directives string) handlerCase {
	return handlerCase{name: "the recipe of AUTHENTICATION.md", route: "POST",
		directives: "//dovela:security none\n//dovela:header Set-Cookie The new refresh token.\n" + directives,
		fields: "Session string `cookie:\"__Host-refresh\" validate:\"required,max=256\"`\n" +
			"RequestedWith string `header:\"X-Requested-With\" validate:\"required,oneof=app\"`\n" +
			"FetchSite string `header:\"Sec-Fetch-Site\" validate:\"oneof=same-origin\"`",
		out: "(dovela.Response[Tokens], error)",
		body: "c := &http.Cookie{Name: \"__Host-refresh\", Value: in.Session, Path: \"/\", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode}\n" +
			"\treturn dovela.Response[Tokens]{Header: http.Header{\"Set-Cookie\": {c.String()}}, Body: Tokens{AccessToken: \"a\", ExpiresIn: 60}}, nil"}
}

// cookieSetters are endpoints that set a cookie, or look as if they did.
// With http.idempotency, those of want get DOV704.
func cookieSetters() []handlerCase {
	literal := "return dovela.Response[Note]{Header: http.Header{\"Set-Cookie\": {\"session=1\"}}}, nil"
	return []handlerCase{
		// Reported with http.idempotency.
		{name: "declared header", route: "POST", directives: setCookie, out: response, want: w704},
		{name: "declared header, another case", route: "POST", directives: "//dovela:header set-cookie The session.\n", out: response, want: w704},
		{name: "declared on a PATCH", route: "PATCH", directives: setCookie, out: response, want: w704},
		{name: "header literal", route: "POST", out: response, body: literal, want: w704},
		{name: "map literal", route: "POST", out: response, body: "hd := map[string][]string{\"Set-Cookie\": {\"session=1\"}}\n\treturn dovela.Response[Note]{Header: hd}, nil", want: w704},
		{name: "Add in a helper", route: "POST", out: response, body: "hd := http.Header{}\n\tsetSession(hd)\n\treturn dovela.Response[Note]{Header: hd}, nil", want: w704},
		{name: "Add two helpers away", route: "POST", out: response, body: "hd := http.Header{}\n\tsetLater(hd)\n\treturn dovela.Response[Note]{Header: hd}, nil", want: w704},
		{name: "Set with a named constant", route: "POST", out: response, body: "hd := http.Header{}\n\thd.Set(cookieHeader, \"session=1\")\n\treturn dovela.Response[Note]{Header: hd}, nil", want: w704},
		{name: "assigned by index", route: "POST", out: response, body: "hd := http.Header{}\n\thd[\"Set-Cookie\"] = []string{\"session=1\"}\n\treturn dovela.Response[Note]{Header: hd}, nil", want: w704},
		{name: "method of the handler", route: "POST", out: response, body: "return dovela.Response[Note]{Header: h.withCookie()}, nil", want: w704},
		{name: "in a closure", route: "POST", out: response, body: "hd := http.Header{}\n\tfunc() { hd.Add(\"Set-Cookie\", \"session=1\") }()\n\treturn dovela.Response[Note]{Header: hd}, nil", want: w704},

		// Not reported: the endpoint takes no Idempotency-Key.
		{name: "noidempotency, declared", route: "POST", directives: setCookie + "//dovela:noidempotency a replay would not carry the cookie\n", out: response},
		{name: "noidempotency, literal", route: "POST", directives: "//dovela:noidempotency a replay would not carry the cookie\n", out: response, body: literal},
		{name: "PUT", route: "PUT", directives: setCookie, out: response, body: literal},
		{name: "DELETE", route: "DELETE", directives: setCookie, out: response, body: literal},
		{name: "GET", route: "GET", directives: setCookie, out: response, body: literal},
		{name: "event stream", route: "POST", out: "(live.Events[Note], error)", body: "_ = http.Header{\"Set-Cookie\": {\"session=1\"}}\n\treturn nil, nil"},
		recipe("//dovela:noidempotency a replay would not carry the new cookie\n//dovela:nosimulate the rotation revokes tokens\n"),
		// Not reported: no cookie is set.
		{name: "no response headers", route: "POST", out: "(Note, error)", body: "_ = http.Header{\"Set-Cookie\": {\"session=1\"}}\n\treturn Note{}, nil"},
		{name: "another header", route: "POST", out: response, body: "return dovela.Response[Note]{Header: http.Header{\"ETag\": {\"1\"}}}, nil"},
		{name: "a name that only ends like it", route: "POST", out: response, body: "hd := http.Header{}\n\thd.Set(\"X-Set-Cookie\", \"1\")\n\treturn dovela.Response[Note]{Header: hd}, nil"},
		{name: "read, not written", route: "POST", out: response, body: "hd := http.Header{}\n\t_ = hd.Get(\"Set-Cookie\")\n\t_ = hd.Values(\"Set-Cookie\")\n\treturn dovela.Response[Note]{Header: hd}, nil"},
		{name: "deleted", route: "POST", out: response, body: "hd := http.Header{}\n\thd.Del(\"Set-Cookie\")\n\treturn dovela.Response[Note]{Header: hd}, nil"},
		{name: "a map of another type", route: "POST", out: response, body: "_ = map[string]string{\"Set-Cookie\": \"session=1\"}\n\treturn dovela.Response[Note]{}, nil"},
		{name: "a text that names the header", route: "POST", out: response, body: "_ = \"Set-Cookie\"\n\treturn dovela.Response[Note]{}, nil"},
		{name: "no result but the error", route: "POST"},
		{name: "a declared header that is not a cookie", route: "POST", directives: "//dovela:header ETag The version.\n", out: response},
	}
}

// TestCookieOnIdempotentEndpoint: with http.idempotency, a POST or PATCH
// that sets a cookie is reported at its name (DOV704), and
// //dovela:noidempotency is the fix.
func TestCookieOnIdempotentEndpoint(t *testing.T) {
	t.Parallel()
	cases := cookieSetters()
	res := runHandlers(t, withIdempotencyDocs(t, testmod.Base()), []string{"DOV704"}, cases, cookieHelpers)
	for _, d := range diagnosticsOf(res, "DOV704") {
		if want := "sets a cookie and accepts an Idempotency-Key: a replayed response never carries Set-Cookie, so the client would keep an old cookie"; !strings.HasSuffix(d.Message, want) {
			t.Errorf("message %q", d.Message)
		}
		if d.Hint != "mark the handler //dovela:noidempotency and write the reason" {
			t.Errorf("hint %q", d.Hint)
		}
	}
}

// Without http.idempotency in dovela.json no endpoint takes the key, so the
// same endpoints are not reported: a login that sets a cookie is fine.
func TestCookieWithoutIdempotency(t *testing.T) {
	t.Parallel()
	cases := cookieSetters()
	for i := range cases {
		cases[i].want = nil
	}
	runHandlers(t, testmod.Base(), []string{"DOV704"}, cases, cookieHelpers)
}

// crossSiteCases are endpoints that read a cookie, or look as if they did.
// Those of want get DOV705.
func crossSiteCases() []handlerCase {
	header := func(tag string) string { return session + "\nProof string " + tag }
	site := func(rules string) string {
		return header("`header:\"Sec-Fetch-Site\" validate:\"" + rules + "\"`")
	}
	return []handlerCase{
		// Reported.
		{name: "cookie and nothing else", route: "POST", directives: publicRoute, fields: session, want: w705},
		{name: "optional cookie", route: "POST", directives: publicRoute, fields: "Theme string `cookie:\"theme\"`", want: w705},
		{name: "query parameter", route: "POST", directives: publicRoute, fields: session + "\nNext string `query:\"next\"`", want: w705},
		{name: "optional custom header", route: "POST", directives: publicRoute, fields: header("`header:\"X-Requested-With\"`"), want: w705},
		{name: "custom header with a rule that is not required", route: "POST", directives: publicRoute, fields: header("`header:\"X-Requested-With\" validate:\"oneof=app\"`"), want: w705},
		{name: "required header with a default", route: "POST", directives: publicRoute, fields: header("`header:\"X-Requested-With\" default:\"app\" validate:\"required\"`"), want: w705},
		{name: "the whole Cookie header", route: "POST", directives: publicRoute, fields: "Raw string `header:\"Cookie\" validate:\"required\"`", want: w705},
		{name: "event stream", route: "POST", directives: publicRoute, fields: session, out: "(live.Events[Note], error)", want: w705},
		{name: "Sec-Fetch-Site, optional", route: "POST", directives: publicRoute, fields: site("oneof=same-origin"), want: w705},
		{name: "Sec-Fetch-Site, same-site", route: "POST", directives: publicRoute, fields: site("required,oneof=same-origin same-site"), want: w705},
		{name: "Sec-Fetch-Site, cross-site", route: "POST", directives: publicRoute, fields: site("required,oneof=same-origin cross-site"), want: w705},
		{name: "Sec-Fetch-Site, any value", route: "POST", directives: publicRoute, fields: site("required"), want: w705},
		{name: "Sec-Fetch-Site, with a default", route: "POST", directives: publicRoute, fields: header("`header:\"Sec-Fetch-Site\" default:\"same-origin\" validate:\"required,oneof=same-origin\"`"), want: w705},
		{name: "a header that the browser sets", route: "POST", directives: publicRoute, fields: header("`header:\"Accept-Language\" validate:\"required\"`"), want: w705},
		{name: "a header of a navigation", route: "POST", directives: publicRoute, fields: header("`header:\"Upgrade-Insecure-Requests\" validate:\"required\"`"), want: w705},
		{name: "Cache-Control", route: "POST", directives: publicRoute, fields: header("`header:\"Cache-Control\" validate:\"required\"`"), want: w705},
		{name: "Priority", route: "POST", directives: publicRoute, fields: header("`header:\"priority\" validate:\"required\"`"), want: w705},
		{name: "If-None-Match", route: "POST", directives: publicRoute, fields: header("`header:\"If-None-Match\" validate:\"required\"`"), want: w705},
		{name: "a header of a proxy", route: "POST", directives: publicRoute, fields: header("`header:\"X-Forwarded-For\" validate:\"required\"`"), want: w705},
		{name: "Traceparent", route: "POST", directives: publicRoute, fields: header("`header:\"traceparent\" validate:\"required\"`"), want: w705},
		{name: "Sec-Fetch-Mode", route: "POST", directives: publicRoute, fields: header("`header:\"Sec-Fetch-Mode\" validate:\"required\"`"), want: w705},

		// Not reported: a request of another site needs a preflight.
		{name: "JSON body", route: "POST", directives: publicRoute, fields: session + "\nBody Note `body:\"\"`"},
		{name: "upload", route: "POST", directives: publicRoute + "//dovela:accepts text/csv\n", fields: session + "\nFile dovela.Upload `body:\"\"`"},
		{name: "required custom header", route: "POST", directives: publicRoute, fields: header("`header:\"X-Requested-With\" validate:\"required\"`")},
		{name: "required custom header with more rules", route: "POST", directives: publicRoute, fields: header("`header:\"X-Requested-With\" validate:\"required,oneof=app\"`")},
		{name: "X-CSRF-Token", route: "POST", directives: publicRoute, fields: header("`header:\"X-CSRF-Token\" validate:\"required,min=32\"`")},
		{name: "App-Token", route: "POST", directives: publicRoute, fields: header("`header:\"App-Token\" validate:\"required\"`")},
		{name: "Sec-Fetch-Site, same-origin", route: "POST", directives: publicRoute, fields: site("required,oneof=same-origin")},
		{name: "Sec-Fetch-Site, same-origin or none", route: "POST", directives: publicRoute, fields: site("required,oneof=same-origin none")},
		{name: "PUT", route: "PUT", directives: publicRoute, fields: session},
		{name: "PATCH", route: "PATCH", directives: publicRoute, fields: session},
		{name: "DELETE", route: "DELETE", directives: publicRoute, fields: session},
		recipe("//dovela:noidempotency a replay would not carry the new cookie\n"),
		// Not reported: the endpoint asks for a credential that forces one.
		{name: "bearer", route: "POST", directives: "//dovela:security bearer\n//dovela:shared the session is the caller's\n", fields: session},
		{name: "API key, the default", route: "POST", fields: session},
		{name: "either scheme", route: "POST", directives: "//dovela:security apikey bearer\n//dovela:shared the session is the caller's\n", fields: session},
		// Not reported: GET should not change anything, and no cookie.
		{name: "GET", route: "GET", directives: publicRoute, fields: session},
		{name: "no cookie", route: "POST", directives: publicRoute, fields: "Next string `query:\"next\"`"},
		{name: "a header named like a cookie", route: "POST", directives: publicRoute, fields: "Raw string `header:\"X-Cookie\"`"},
		{name: "no input", route: "POST", directives: publicRoute},
		// Not reported: a person decided.
		{name: "csrfsafe", route: "POST", directives: publicRoute + "//dovela:csrfsafe a forced sign-out is harmless\n", fields: session},
		{name: "csrfsafe without a reason", route: "POST", directives: publicRoute + "//dovela:csrfsafe\n", fields: session},
		{name: "csrfsafe without cookies", route: "POST", directives: publicRoute + "//dovela:csrfsafe nothing to protect\n"},
	}
}

// TestCrossSiteCookieEndpoint: a public POST that reads a cookie, takes no
// body and requires no header that proves where the request comes from is
// reported at its name (DOV705).
func TestCrossSiteCookieEndpoint(t *testing.T) {
	t.Parallel()
	res := runHandlers(t, testmod.Base(), []string{"DOV705", "DOV100"}, crossSiteCases(), cookieHelpers)
	for _, d := range diagnosticsOf(res, "DOV705") {
		if want := "reads a cookie, takes no body and requires no header that proves where the request comes from: a page of another site can send this request with the user's cookies"; !strings.HasSuffix(d.Message, want) {
			t.Errorf("message %q", d.Message)
		}
		if !strings.Contains(d.Hint, `header:"X-Requested-With" validate:"required"`) || !strings.Contains(d.Hint, "//dovela:csrfsafe") {
			t.Errorf("hint %q", d.Hint)
		}
	}
	// The whole Cookie header keeps its own warning, as before.
	if got := diagnosticsOf(res, "DOV116"); len(got) != 1 {
		t.Errorf("DOV116: %v, want 1", got)
	}
}

// An upload of text/plain to a cookie endpoint is the case of DOV117, as in
// v1.2.0, and not of DOV705: it has a body.
func TestCrossSiteUploadKeepsDOV117(t *testing.T) {
	t.Parallel()
	cases := []handlerCase{{name: "text/plain upload", route: "POST", directives: publicRoute + "//dovela:accepts text/plain\n", fields: session + "\nFile dovela.Upload `body:\"\"`"}}
	res := runHandlers(t, testmod.Base(), []string{"DOV705"}, cases, "")
	got := diagnosticsOf(res, "DOV117")
	if len(got) != 1 || got[0].Severity != analyzer.Warning {
		t.Errorf("DOV117: %v, want one warning", got)
	}
}

// Both cookie rules on one application: the recipe is clean with
// http.idempotency on, and a sign-out that clears the cookie gets both.
func TestCookieRulesTogether(t *testing.T) {
	t.Parallel()
	cases := []handlerCase{
		recipe("//dovela:noidempotency a replay would not carry the new cookie\n//dovela:nosimulate the rotation revokes tokens\n"),
		{name: "sign-out", route: "POST", directives: publicRoute + setCookie, fields: "Session string `cookie:\"__Host-refresh\"`", out: response,
			want: map[string]int{"DOV704": 1, "DOV705": 1}},
		{name: "sign-out, decided", route: "POST", directives: publicRoute + setCookie + "//dovela:noidempotency the deletion must reach the client\n//dovela:csrfsafe a forced sign-out is harmless\n",
			fields: "Session string `cookie:\"__Host-refresh\"`", out: response},
	}
	res := runHandlers(t, withIdempotencyDocs(t, testmod.Base()), []string{"DOV704", "DOV705", "DOV100"}, cases, cookieHelpers)
	if got := len(res.Diagnostics); got != 2 {
		t.Errorf("%d diagnostics, want the two of the sign-out: %v", got, res.Diagnostics)
	}
}

// A call can give a method expression all its arguments, as in
// http.Header.Set(three()), so no argument is left to name the header. The
// rule reads such a call as one that names no cookie.
func TestHeaderCallsWithTupleArguments(t *testing.T) {
	t.Parallel()
	const decls = `
func three() (http.Header, string, string) { return http.Header{}, "Set-Cookie", "session=1" }

func two() (string, string) { return "Set-Cookie", "session=1" }
`
	cases := []handlerCase{
		{name: "method expression with every argument from one call", route: "POST", out: response,
			body: "http.Header.Set(three())\n\treturn dovela.Response[Note]{}, nil"},
		{name: "method with both arguments from one call", route: "POST", out: response,
			body: "hd, _, _ := three()\n\thd.Add(two())\n\treturn dovela.Response[Note]{Header: hd}, nil"},
		{name: "method expression that names the header", route: "POST", out: response,
			body: "hd, _, _ := three()\n\thttp.Header.Set(hd, \"Set-Cookie\", \"session=1\")\n\treturn dovela.Response[Note]{Header: hd}, nil", want: w704},
	}
	runHandlers(t, withIdempotencyDocs(t, testmod.Base()), []string{"DOV704"}, cases, decls)
}
