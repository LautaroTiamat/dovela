package sim

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

var cookieEndpoint = &model.Endpoint{ID: "session.renew", Method: http.MethodPost, Path: "/renew", Security: "none", Simulable: true, Params: []model.Param{
	{Name: "sid", In: "cookie"},
	{Name: "theme", In: "cookie"},
	{Name: "__Host-refresh", In: "cookie"},
	{Name: "X-Token", In: "header"},
	{Name: "id", In: "query"},
	{Name: "a=b", In: "cookie"}, // not a token: never sent
	{Name: "a;b", In: "cookie"},
	{Name: "", In: "cookie"},
}}

// The Cookie header holds only declared cookies with values that a cookie
// can hold, in name order. Anything else is refused, never repaired.
func TestCookieHeader(t *testing.T) {
	many := func(n int) map[string]string {
		m := map[string]string{}
		for i := range n {
			m[fmt.Sprintf("c%d", i)] = "v"
		}
		return m
	}
	cases := []struct {
		name    string
		cookies map[string]string
		want    string
		reason  string
	}{
		{"none", nil, "", ""},
		{"one", map[string]string{"sid": "abc123"}, "sid=abc123", ""},
		{"name order", map[string]string{"theme": "dark", "sid": "abc", "__Host-refresh": "r"}, "__Host-refresh=r; sid=abc; theme=dark", ""},
		{"an empty value is not sent", map[string]string{"sid": "", "theme": "dark"}, "theme=dark", ""},
		{"only empty values", map[string]string{"sid": ""}, "", ""},
		{"every cookie-octet", map[string]string{"sid": "!#$%&'()*+-./09:<=>?@AZ[]^_`az{|}~"}, "sid=!#$%&'()*+-./09:<=>?@AZ[]^_`az{|}~", ""},
		{"4096 bytes", map[string]string{"sid": strings.Repeat("a", MaxCookieValue)}, "sid=" + strings.Repeat("a", MaxCookieValue), ""},
		{"4097 bytes", map[string]string{"sid": strings.Repeat("a", MaxCookieValue+1)}, "", ReasonCookieSize},
		{"over 8 KiB together", map[string]string{"sid": strings.Repeat("a", 4096), "theme": strings.Repeat("b", 4096)}, "", ReasonCookieSize},
		{"an undeclared name", map[string]string{"other": "x"}, "", ReasonCookieName},
		{"an undeclared name with an empty value", map[string]string{"other": ""}, "", ReasonCookieName},
		{"another letter case", map[string]string{"SID": "x"}, "", ReasonCookieName},
		{"a header parameter", map[string]string{"X-Token": "x"}, "", ReasonCookieName},
		{"a query parameter", map[string]string{"id": "x"}, "", ReasonCookieName},
		{"the Cookie header itself", map[string]string{"Cookie": "x"}, "", ReasonCookieName},
		{"a declared name that is not a token", map[string]string{"a=b": "x"}, "", ReasonCookieName},
		{"a declared name with a semicolon", map[string]string{"a;b": "x"}, "", ReasonCookieName},
		{"a declared empty name", map[string]string{"": "x"}, "", ReasonCookieName},
		{"a second cookie in the value", map[string]string{"sid": "a=b; c=d"}, "", ReasonCookieValue},
		{"a semicolon", map[string]string{"sid": "a;b"}, "", ReasonCookieValue},
		{"a space", map[string]string{"sid": "a b"}, "", ReasonCookieValue},
		{"a comma", map[string]string{"sid": "a,b"}, "", ReasonCookieValue},
		{"a double quote", map[string]string{"sid": `"a"`}, "", ReasonCookieValue},
		{"a backslash", map[string]string{"sid": `a\b`}, "", ReasonCookieValue},
		{"a line break", map[string]string{"sid": "a\r\nX-Injected: 1"}, "", ReasonCookieValue},
		{"a line feed", map[string]string{"sid": "a\nb"}, "", ReasonCookieValue},
		{"a tab", map[string]string{"sid": "a\tb"}, "", ReasonCookieValue},
		{"a NUL", map[string]string{"sid": "a\x00"}, "", ReasonCookieValue},
		{"a DEL", map[string]string{"sid": "a\x7f"}, "", ReasonCookieValue},
		{"not ASCII", map[string]string{"sid": "ñ"}, "", ReasonCookieValue},
		{"33 cookies", many(MaxCookies + 1), "", ReasonCookieSize},
	}
	for _, c := range cases {
		got, err := cookieHeader(cookieEndpoint, c.cookies)
		if got != c.want || reasonOf(err) != c.reason {
			t.Errorf("%s: %.60q, refused for %q; want %.60q, %q", c.name, got, reasonOf(err), c.want, c.reason)
		}
	}
	// 32 declared cookies are sent.
	ep := &model.Endpoint{}
	for i := range MaxCookies {
		ep.Params = append(ep.Params, model.Param{Name: fmt.Sprintf("c%d", i), In: "cookie"})
	}
	if got, err := cookieHeader(ep, many(MaxCookies)); err != nil || strings.Count(got, "=") != MaxCookies {
		t.Errorf("32 cookies: %v %q", err, got)
	}
}

// FuzzCookieHeader: whatever the name and the value of a field, the header
// is refused or it holds exactly that cookie: a server reads back the same
// name and value, and nothing else.
func FuzzCookieHeader(f *testing.F) {
	for _, v := range []string{"abc", "a=b; c=d", "a\r\nSet-Cookie: x=1", `"q"`, "ñ", "", " ", "a,b", strings.Repeat("a", 5000)} {
		f.Add("sid", v, "dark")
		f.Add(v, "x", v)
	}
	f.Fuzz(func(t *testing.T, name, value, other string) {
		ep := &model.Endpoint{Params: []model.Param{{Name: name, In: "cookie"}, {Name: "theme", In: "cookie"}}}
		fields := map[string]string{name: value, "theme": other}
		h, err := cookieHeader(ep, fields)
		if err != nil {
			return
		}
		if strings.ContainsAny(h, "\r\n\x00") || len(h) > MaxCookieHeader {
			t.Fatalf("header %q", h)
		}
		r, _ := http.NewRequest(http.MethodGet, "http://x/", nil)
		if h != "" {
			r.Header.Set("Cookie", h)
		}
		want := 0
		for n, v := range fields {
			if v == "" {
				continue
			}
			want++
			c, err := r.Cookie(n)
			if err != nil || c.Value != v {
				t.Fatalf("field %q=%q arrives as %v (%v) in %q", n, v, c, err, h)
			}
		}
		if got := len(r.Cookies()); got != want {
			t.Fatalf("%d cookies in %q, want %d", got, h, want)
		}
	})
}

// A request of the console carries the cookies of its fields and no other:
// a Cookie header among the free headers is still dropped. The result does
// not show a sent value back.
func TestCookieFields(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-session-value"
	var got []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Cookie")
		// A session that is renewed with the same value, a short value set
		// again, another cookie with that short value, and a short echo.
		w.Header().Add("Set-Cookie", "sid="+secret+"; Path=/; HttpOnly")
		w.Header().Add("Set-Cookie", "theme=dark; Path=/")
		w.Header().Add("Set-Cookie", "mode=dark")
		w.Header().Set("X-Theme", "is-dark-or-light")
		w.WriteHeader(http.StatusNoContent)
	})
	req := Request{
		Headers: map[string]string{"Cookie": "sid=typed-in-a-header; admin=1", "cookie": "x=1", "X-Token": "t"},
		Cookies: map[string]string{"sid": secret, "theme": "dark"},
	}
	for _, mode := range []string{"simulate", "send"} {
		got = nil
		var res *Result
		var err error
		if mode == "simulate" {
			res, err = Run(context.Background(), handler, okBegin, cookieEndpoint, req)
		} else {
			res, err = Trace(context.Background(), handler, cookieEndpoint, req, "192.0.2.1:0")
		}
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if len(got) != 1 || got[0] != "sid="+secret+"; theme=dark" {
			t.Errorf("%s: the handler saw the Cookie header %q", mode, got)
		}
		// A short value is hidden in the Set-Cookie of its own cookie, and
		// only there.
		if h := res.Headers["Set-Cookie"]; strings.Contains(h, secret) || h != "sid="+trace.Redacted+"; Path=/; HttpOnly, theme="+trace.Redacted+"; Path=/, mode=dark" {
			t.Errorf("%s: the result shows Set-Cookie as %q", mode, h)
		}
		// Text that only contains a value as short as "dark" stays as it is.
		if h := res.Headers["X-Theme"]; h != "is-dark-or-light" {
			t.Errorf("%s: X-Theme = %q", mode, h)
		}
	}

	// Without fields the request has no Cookie header at all, as before.
	got = []string{"unset"}
	if _, err := Trace(context.Background(), handler, cookieEndpoint, Request{Headers: req.Headers}, "192.0.2.1:0"); err != nil || len(got) != 0 {
		t.Errorf("without fields the handler saw %q (%v)", got, err)
	}
	// A refused field never reaches the handler, nor begins the transaction.
	got = []string{"unset"}
	began := false
	begin := func(ctx context.Context) (context.Context, func() error, error) {
		began = true
		return okBegin(ctx)
	}
	for _, bad := range []map[string]string{{"admin": "1"}, {"sid": "a; admin=1"}, {"sid": "a\r\nX: 1"}, {"sid": strings.Repeat("a", MaxCookieValue+1)}} {
		if _, err := Run(context.Background(), handler, begin, cookieEndpoint, Request{Cookies: bad}); reasonOf(err) == "" {
			t.Errorf("%.40v was accepted", bad)
		}
		if _, err := Trace(context.Background(), handler, cookieEndpoint, Request{Cookies: bad}, "192.0.2.1:0"); reasonOf(err) == "" {
			t.Errorf("send: %.40v was accepted", bad)
		}
	}
	if began || len(got) != 1 || got[0] != "unset" {
		t.Errorf("a refused cookie ran the handler (%q) or began the transaction (%v)", got, began)
	}
}

// A Set-Cookie line that sets a cookie of the request to the value that the
// request carried loses the value, whatever its length; every other line is
// untouched.
func TestMaskSetCookies(t *testing.T) {
	sent := map[string]string{"sid": "4831297", "theme": "dark", "empty": "", "long": "longvalue-0001"}
	in := []string{
		"sid=4831297", "sid=4831297; Path=/; HttpOnly", `sid="4831297"; Secure`, " sid = 4831297 ;Path=/",
		"sid=48312970", "sid=other", "SID=4831297", "other=4831297", "theme=dark;", "empty=", "empty=; Max-Age=0",
		"sid", "", "=4831297", "long=longvalue-0001; Path=/", "x=1; sid=4831297",
	}
	want := []string{
		"sid=" + trace.Redacted, "sid=" + trace.Redacted + "; Path=/; HttpOnly", "sid=" + trace.Redacted + "; Secure", "sid=" + trace.Redacted + ";Path=/",
		"sid=48312970", "sid=other", "SID=4831297", "other=4831297", "theme=" + trace.Redacted + ";", "empty=", "empty=; Max-Age=0",
		"sid", "", "=4831297", "long=" + trace.Redacted + "; Path=/", "x=1; sid=4831297",
	}
	kept := slices.Clone(in)
	if got := maskSetCookies(in, sent); !slices.Equal(got, want) {
		for i := range want {
			if i >= len(got) || got[i] != want[i] {
				t.Errorf("line %d (%q): got %q, want %q", i, in[i], got, want[i])
			}
		}
	}
	if !slices.Equal(in, kept) {
		t.Error("the lines of the response were changed in place")
	}
	// Nothing to hide: the same lines, and none without cookies.
	if got := maskSetCookies(in, nil); !slices.Equal(got, in) {
		t.Errorf("without cookies: %q", got)
	}
	if got := maskSetCookies(nil, sent); got != nil {
		t.Errorf("without lines: %q", got)
	}
}

// A value that holds another one is hidden whole.
func TestMaskCookies(t *testing.T) {
	h := map[string]string{"Set-Cookie": "a=longvalue-0001-suffix, b=longvalue-0001", "X-Other": "nothing"}
	maskCookies(h, map[string]string{"b": "longvalue-0001", "a": "longvalue-0001-suffix", "c": "short"})
	if h["Set-Cookie"] != "a="+trace.Redacted+", b="+trace.Redacted || h["X-Other"] != "nothing" {
		t.Errorf("%q", h)
	}
}

// FuzzMaskSetCookies: whatever a response sets, the masking does not panic,
// keeps every line in its place, changes no line of another cookie, and
// leaves no line that sets a sent cookie to the value that was sent.
func FuzzMaskSetCookies(f *testing.F) {
	for _, line := range []string{"sid=4831297; Path=/", `sid="4831297"`, " sid = 4831297 ;x", "sid", "=", ";", "sid=;", "theme=dark", "sid=4831297=", `"`, `sid="`, "sid=4831297;", ""} {
		f.Add(line, "4831297")
	}
	f.Fuzz(func(t *testing.T, line, sent string) {
		if sent == "" || !cookieOctets(sent) {
			t.Skip() // not a value that the console sends
		}
		in := []string{line, "other=" + sent, line}
		got := maskSetCookies(in, map[string]string{"sid": sent})
		if len(got) != 3 || got[1] != in[1] || got[0] != got[2] || in[0] != line || in[2] != line {
			t.Fatalf("%q with %q: %q", line, sent, got)
		}
		pair, _, _ := strings.Cut(got[0], ";")
		name, value, ok := strings.Cut(pair, "=")
		value = strings.TrimSpace(value)
		if got[0] != line {
			if name != "sid" || value != trace.Redacted {
				t.Fatalf("%q with %q was changed into %q", line, sent, got[0])
			}
		} else if ok && strings.TrimSpace(name) == "sid" && (value == sent || value == `"`+sent+`"`) {
			t.Fatalf("%q still shows %q", line, sent)
		}
	})
}
