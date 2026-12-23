package codegen_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// cookieE2E sends GetNote, whose input binds the cookie sid, required, with
// the cookies of each case.
const cookieE2E = `package e2e_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestCookie(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cookie   []string
		status   int
		contains string
	}{
		{[]string{"sid=abc"}, 200, ` + "`" + `"text":"abc"` + "`" + `},
		{[]string{"other=1; sid=\"abc\""}, 200, ` + "`" + `"text":"abc"` + "`" + `},
		{nil, 400, ` + "`" + `"field":"sid","rule":"required"` + "`" + `},
		{[]string{"sid="}, 400, ` + "`" + `"rule":"required"` + "`" + `},
		{[]string{"sid=a; sid=b"}, 400, ` + "`" + `"field":"sid","rule":"duplicate"` + "`" + `},
		{[]string{"sid=a", "sid=b"}, 400, ` + "`" + `"rule":"duplicate"` + "`" + `},
		{[]string{"sid=a; sid=a"}, 200, ` + "`" + `"text":"a"` + "`" + `},
		{[]string{"SID=abc"}, 400, ` + "`" + `"rule":"required"` + "`" + `},
	} {
		r := httptest.NewRequest("GET", "/notes/1", nil)
		r.Header.Set("X-API-Key", key)
		for _, v := range c.cookie {
			r.Header.Add("Cookie", v)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("%q: %d %s", c.cookie, w.Code, w.Body)
		}
	}
	if doc := strings.Join(strings.Fields(string(dovelagen.OpenAPI())), ""); !strings.Contains(doc, ` + "`" + `"in":"cookie"` + "`" + `) {
		t.Errorf("OpenAPI: %s", dovelagen.OpenAPI())
	}
}
`

// Generated code binds a cookie input with rt.Cookie, and refuses a cookie
// sent twice with different values.
func TestGeneratedCookieRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, "internal/rest/notes.go", "\tID int64 `path:", "\t// Session is the session.\n\tSession string `cookie:\"sid\" validate:\"required\"`\n\tID int64 `path:")
	f.Replace(t, "internal/rest/notes.go", "Text: n.Text}", "Text: in.Session}")
	f["internal/e2e/e2e_test.go"] = cookieE2E
	dir := testmod.Write(t, f)
	out := generate(t, dir)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	routes, err := os.ReadFile(dir + "/internal/dovelagen/zz_dovela_routes.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(routes), `rt.Cookie(v, r, "sid")`) {
		t.Errorf("the routes do not call rt.Cookie:\n%s", routes)
	}
	cmd := exec.Command(gobin, "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test in the generated module failed: %v\n%s", err, b)
	}
}
