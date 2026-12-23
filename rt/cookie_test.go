package rt_test

import (
	"net/http/httptest"
	"testing"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/rt"
)

func TestCookie(t *testing.T) {
	for _, c := range []struct {
		header []string
		want   string
		ok     bool
		bad    bool
	}{
		{nil, "", false, false},
		{[]string{"s=abc; o=1"}, "abc", true, false},
		{[]string{`s="abc"`}, "abc", true, false},
		{[]string{"s=abc; s=abc"}, "abc", true, false},
		{[]string{`s=abc; s="abc"`}, "abc", true, false},
		{[]string{"s=abc; s=evil"}, "", false, true},
		{[]string{"s=abc", "s=evil"}, "", false, true}, // two Cookie lines
		{[]string{"s=", "o=1"}, "", false, false},      // empty means missing
		{[]string{"S=abc"}, "", false, false},          // names are case-sensitive
		{[]string{`s=a\b`}, "", false, false},          // an invalid value is skipped
	} {
		r := httptest.NewRequest("POST", "/", nil)
		for _, h := range c.header {
			r.Header.Add("Cookie", h)
		}
		v := rt.NewViolations(r)
		got, ok := rt.Cookie(v, r, "s")
		if got != c.want || ok != c.ok || (v.Len() > 0) != c.bad {
			t.Errorf("%q: %q %v, %d violations", c.header, got, ok, v.Len())
		}
		if !c.bad {
			continue
		}
		fe, _ := fault.As(v.Err())
		if f := fe.Fields(); len(f) != 1 || f[0].Field != "s" || f[0].Rule != "duplicate" || f[0].Message != "is sent more than once with different values" {
			t.Errorf("%q: fields %+v", c.header, f)
		}
	}
}
