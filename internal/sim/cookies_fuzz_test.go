package sim

import (
	"net/http"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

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
