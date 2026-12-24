package ui

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// "Copy as cURL" reads cookie values from $COOKIE_<NAME>. A cookie name is a
// token, which may hold ` $ ! and ': the shell must read it as text, never
// run or expand it.
func TestCurlCookies(t *testing.T) {
	const odd = "a`id`$HOME'b!"
	ep := &model.Endpoint{Params: []model.Param{
		{Name: "id", In: "path"},
		{Name: "sid", In: "cookie"},
		{Name: "X-Requested-With", In: "header"},
		{Name: odd, In: "cookie"},
		{Name: "__Host-refresh", In: "cookie"},
		{Name: "a-b", In: "cookie"},
		{Name: "a.b", In: "cookie"},
	}}
	got := curlCookies(ep)
	want := []string{
		`'sid='"$COOKIE_SID"`,
		`'a` + "`id`" + `$HOME'\''b!='"$COOKIE_A_ID__HOME_B_"`,
		`'__Host-refresh='"$COOKIE___HOST_REFRESH"`,
		`'a-b='"$COOKIE_A_B"`,
		`'a.b='"$COOKIE_A_B_2"`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if curlCookies(&model.Endpoint{}) != nil {
		t.Error("arguments without cookies")
	}
	// curl drops every -b once a Cookie header is given, so an endpoint that
	// also reads the whole header (in any letter case) gets no -b: $COOKIE
	// carries the named cookies too. A header named Cookies is another one.
	for _, name := range []string{"Cookie", "cookie", " cOOKIE "} {
		both := &model.Endpoint{Params: []model.Param{{Name: "sid", In: "cookie"}, {Name: name, In: "header"}}}
		if got := curlCookies(both); got != nil {
			t.Errorf("header %q: got -b %q next to the Cookie header", name, got)
		}
	}
	other := &model.Endpoint{Params: []model.Param{{Name: "sid", In: "cookie"}, {Name: "Cookies", In: "header"}}}
	if got := curlCookies(other); !slices.Equal(got, []string{`'sid='"$COOKIE_SID"`}) {
		t.Errorf("with a header named Cookies: got %q", got)
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	dir := t.TempDir()
	env := append(os.Environ(), "HOME=/home/someone", "COOKIE_SID=v 1", "COOKIE_A_ID__HOME_B_=$(id)", "COOKIE___HOST_REFRESH=r", "COOKIE_A_B=x", "COOKIE_A_B_2=y")
	names := []string{"sid", odd, "__Host-refresh", "a-b", "a.b"}
	values := []string{"v 1", "$(id)", "r", "x", "y"}
	for i, arg := range got {
		cmd := exec.Command(sh, "-c", "printf '%s\\n' "+arg)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", arg, err)
		}
		if line := strings.TrimSuffix(string(out), "\n"); line != names[i]+"="+values[i] {
			t.Errorf("the shell reads %s as %q, want %q", arg, line, names[i]+"="+values[i])
		}
	}
}
