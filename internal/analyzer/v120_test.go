package analyzer_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The diagnostics of v1.2.0.
//
// testdata/v120/diagnostics.json holds what the analyzer of v1.2.0 reports
// for the applications of these tests: every application that a test
// analyzes with run, by a digest of its files. Each time a test analyzes one
// of them, keptFromV120 compares: every diagnostic of v1.2.0 must still be
// there, with the same rule, severity, position, message and hint, and every
// diagnostic that v1.2.0 did not report must be a warning. So a rule of a
// later version cannot take a diagnostic away, change one, or turn code that
// passed dovela check into code that fails it.
//
// An application that changes (a new line in a test, in a stub) has another
// digest and is no longer compared, and neither is a new one. To record the
// file again, analyze the applications with the analyzer of v1.2.0:
//
//	git archive v1.2.0 | tar -x -C /tmp/v120
//	rm /tmp/v120/internal/analyzer/*_test.go
//	cp internal/analyzer/*_test.go /tmp/v120/internal/analyzer/   (not *_internal_test.go)
//	cp -r internal/testmod internal/model /tmp/v120/internal/     (the helpers and the manifest types of the tests)
//	cd /tmp/v120 && DOVELA_RECORD_DIAGNOSTICS=/tmp/diagnostics.json go test -count=1 ./internal/analyzer/
//	cp /tmp/diagnostics.json internal/analyzer/testdata/v120/diagnostics.json
//
// The tests fail there, since they expect the rules of this version; the
// file is written all the same. Only the analyzer of v1.2.0 may write it.

// v120Diagnostic is one diagnostic of the file.
type v120Diagnostic struct {
	Severity string `json:"severity"`
	Rule     string `json:"rule"`
	Pos      string `json:"pos"` // file:line:column
	Message  string `json:"message"`
	// Hint is a digest of the hint: the file compares it and does not
	// need its text.
	Hint string `json:"hint,omitempty"`
}

// v120App is what v1.2.0 reports for one application.
type v120App struct {
	// Test names a test that analyzes the application, for the reader.
	Test        string           `json:"test"`
	Diagnostics []v120Diagnostic `json:"diagnostics"`
}

const v120File = "testdata/v120/diagnostics.json"

var v120 struct {
	once sync.Once
	apps map[string]v120App
	err  error

	mu       sync.Mutex
	recorded map[string]v120App
	compared map[string]bool
}

// v120Record is the file that a run with the analyzer of v1.2.0 writes.
var v120Record = os.Getenv("DOVELA_RECORD_DIAGNOSTICS")

// appDigest identifies an application by its files and the lines added to
// its go.mod.
func appDigest(f testmod.Files, gomodExtra []string) string {
	paths := make([]string, 0, len(f))
	for p := range f {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "%d %s\n%d\n%s\n", len(p), p, len(f[p]), f[p])
	}
	for _, l := range gomodExtra {
		fmt.Fprintf(h, "+%s\n", l)
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// v120Of writes a diagnostic as the file holds it. The hint of an unknown
// directive lists the directives of the version, so only its start counts.
func v120Of(d analyzer.Diagnostic) v120Diagnostic {
	hint := d.Hint
	if strings.HasPrefix(hint, "known directives: ") {
		hint = "known directives: ..."
	}
	if old, ok := v120Hints[hint]; ok {
		hint = old
	}
	if hint != "" {
		sum := sha256.Sum256([]byte(hint))
		hint = hex.EncodeToString(sum[:6])
	}
	return v120Diagnostic{Severity: d.Severity.String(), Rule: d.Rule, Pos: fmt.Sprintf("%s:%d:%d", d.Pos.Filename, d.Pos.Line, d.Pos.Column), Message: d.Message, Hint: hint}
}

// v120Hints are the hints that name something new in v1.3.0, with the text
// that they had in v1.2.0. A hint is advice: the diagnostic is the same.
var v120Hints = map[string]string{
	"parameters support strings, booleans, numbers, time.Time and types with UnmarshalText (query and header also slices of them; path no pointers)":     "parameters support strings, booleans, numbers and time.Time (query also pointers and slices of them; path no pointers)",
	"remove the directive; to send another media type, return dovela.File with //dovela:file, or declare a JSON type of your own with //dovela:produces": "remove the directive; to send another media type, return dovela.File with //dovela:file",
}

// v120Dropped are the diagnostics of v1.2.0 that this version does not
// report, on purpose: false reports that v1.3.0 and v1.3.1 fix. Each one is a
// decision recorded in the changelog, and each is named here by its test (or
// its subtest), its severity and its place, so that no other diagnostic can
// go the same way unseen.
var v120Dropped = []struct{ test, severity, rule, pos, why string }{
	{"TestSQLTextBuilders", "warning", "DOV701", "internal/memory/store.go:277:21",
		"the name of a pgx prepared statement is not SQL text; the SQL argument of Prepare is checked instead"},
	{"TestSQLRunnerIsFollowed", "warning", "DOV701", "internal/memory/store.go:387:32",
		"text joined with an unexported package-level variable that only holds constants is not built from values"},
	{"TestSQLRunnerIsFollowed", "warning", "DOV701", "internal/memory/store.go:83:32", "only the received text is not constant (limited): it is checked at the calls"},
	{"TestSQLRunnerIsFollowed", "warning", "DOV701", "internal/memory/store.go:87:32", "only the received text is not constant (paged): it is checked at the calls"},
	// A GORM hook of a model of the outbound layer that queries its own
	// parameter: GORM passes it the handle of the statement that runs the
	// hook, and that statement is checked where it starts.
	{"TestGormHooksInAnAdapter/hook_on_its_parameter", "error", "DOV500", "internal/memory/store.go:46:2", "a query of a hook on its parameter"},
	{"TestGormHooksInAnAdapter/every_hook", "error", "DOV500", "internal/memory/store.go:46:2", "a query of a hook on its parameter"},
	{"TestGormHooksInAnAdapter/every_hook", "error", "DOV500", "internal/memory/store.go:51:2", "a query of a hook on its parameter"},
	{"TestGormHooksInAnAdapter/hook_that_hands_its_handle_on", "error", "DOV500", "internal/memory/store.go:45:63",
		"the hook passes its parameter on; the method that gets it is still reported"},
	{"TestGormHooksInAnAdapter/hook_called_with_a_raw_handle", "error", "DOV500", "internal/memory/store.go:46:2",
		"a query of a hook on its parameter; the call that passes the raw handle is still reported"},
	{"TestRules/DOV107", "error", "DOV105", "internal/rest/notes.go:36:1",
		"the field of the parameter exists, and its own error (DOV107) says what is wrong with it"},
}

// v120Gone reports whether the diagnostic d of v1.2.0, of the application
// that test analyzes, may be missing now.
func v120Gone(test string, d v120Diagnostic) bool {
	// //dovela:csrfsafe is a directive of v1.3.0: v1.2.0 rejects the name,
	// so no application that passes its check uses it.
	if d.Rule == "DOV100" && strings.Contains(d.Message, "csrfsafe") {
		return true
	}
	for _, g := range v120Dropped {
		if (g.test == test || strings.HasPrefix(test, g.test+"/")) && g.rule == d.Rule && g.pos == d.Pos && g.severity == d.Severity {
			return true
		}
	}
	return false
}

// keptFromV120 compares the diagnostics of an application with those of
// v1.2.0, when the file has the application. With DOVELA_RECORD_DIAGNOSTICS
// it records them instead.
func keptFromV120(t *testing.T, f testmod.Files, gomodExtra []string, res *analyzer.Result) {
	t.Helper()
	key := appDigest(f, gomodExtra)
	if v120Record != "" {
		app := v120App{Test: t.Name(), Diagnostics: []v120Diagnostic{}}
		for _, d := range res.Diagnostics {
			app.Diagnostics = append(app.Diagnostics, v120Of(d))
		}
		v120.mu.Lock()
		if v120.recorded == nil {
			v120.recorded = map[string]v120App{}
		}
		if _, ok := v120.recorded[key]; !ok {
			v120.recorded[key] = app
		}
		v120.mu.Unlock()
		return
	}
	v120.once.Do(func() {
		data, err := os.ReadFile(filepath.Join(testmod.Root(), "internal", "analyzer", filepath.FromSlash(v120File)))
		if err == nil {
			err = json.Unmarshal(data, &v120.apps)
		}
		v120.err = err
	})
	if v120.err != nil {
		t.Errorf("the diagnostics of v1.2.0 cannot be read: %v", v120.err)
		return
	}
	want, ok := v120.apps[key]
	if !ok {
		return
	}
	v120.mu.Lock()
	if v120.compared == nil {
		v120.compared = map[string]bool{}
	}
	v120.compared[key] = true
	v120.mu.Unlock()
	// The test that runs names the application, with its subtest if it has
	// one: the name in the file is that of the first test that recorded it,
	// and several tests can share one.
	for _, problem := range v120Compare(t.Name(), want.Diagnostics, res.Diagnostics) {
		t.Errorf("against v1.2.0: %s", problem)
	}
}

// v120Compare returns what breaks the promise: a diagnostic of v1.2.0 that
// is gone or changed, and a new diagnostic that is an error.
func v120Compare(test string, want []v120Diagnostic, got []analyzer.Diagnostic) []string {
	have := map[v120Diagnostic]int{}
	for _, d := range got {
		have[v120Of(d)]++
	}
	var problems []string
	for _, w := range want {
		if have[w] > 0 {
			have[w]--
			continue
		}
		if !v120Gone(test, w) {
			// What the line gets now tells a change from a loss.
			var now []string
			for _, d := range got {
				if line, _, _ := strings.Cut(strings.TrimPrefix(w.Pos, d.Pos.Filename+":"), ":"); strings.HasPrefix(w.Pos, d.Pos.Filename+":") && line == fmt.Sprint(d.Pos.Line) {
					now = append(now, fmt.Sprintf("%s (hint digest %s)", d, v120Of(d).Hint))
				}
			}
			problems = append(problems, fmt.Sprintf("v1.2.0 reported this, and now it is gone or it changed (its hint too is compared, by the digest %s): %s: %s %s: %s\n\tthe line now gets: %q", w.Hint, w.Pos, w.Severity, w.Rule, w.Message, now))
		}
	}
	for d, n := range have {
		if n > 0 && d.Severity != analyzer.Warning.String() {
			problems = append(problems, fmt.Sprintf("a diagnostic that v1.2.0 did not report is not a warning: %s: %s %s: %s", d.Pos, d.Severity, d.Rule, d.Message))
		}
	}
	sort.Strings(problems)
	return problems
}

// TestMain writes the file when the analyzer of v1.2.0 runs these tests,
// and otherwise checks, after a full run, that the file is still in use.
func TestMain(m *testing.M) {
	code := m.Run()
	if v120Record != "" {
		// One application a line, sorted, so that a new recording shows
		// in a diff what changed.
		keys := make([]string, 0, len(v120.recorded))
		for k := range v120.recorded {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		var err error
		b.WriteString("{\n")
		for i, k := range keys {
			var line []byte
			if line, err = json.Marshal(v120.recorded[k]); err != nil {
				break
			}
			fmt.Fprintf(&b, "%q: %s", k, line)
			if i < len(keys)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString("}\n")
		if err == nil {
			err = os.WriteFile(v120Record, []byte(b.String()), 0o644)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "recording the diagnostics:", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "recorded the diagnostics of %d applications in %s\n", len(v120.recorded), v120Record)
		os.Exit(code)
	}
	// After a run of every test, most of the file must have been compared.
	// Otherwise the applications changed and the file proves little: it
	// has to be recorded again.
	if run := flag.Lookup("test.run"); code == 0 && run != nil && run.Value.String() == "" && !testing.Short() && len(v120.apps) > 0 {
		if n := len(v120.compared); n*3 < len(v120.apps) {
			fmt.Fprintf(os.Stderr, "FAIL: only %d of the %d applications of %s were compared; record the file again (see v120_test.go)\n", n, len(v120.apps), v120File)
			code = 1
		}
	}
	os.Exit(code)
}

// TestV120Compare: the comparison itself, on made-up diagnostics.
func TestV120Compare(t *testing.T) {
	t.Parallel()
	diag := func(sev analyzer.Severity, rule, file string, line, col int, msg, hint string) analyzer.Diagnostic {
		d := analyzer.Diagnostic{Severity: sev, Rule: rule, Message: msg, Hint: hint}
		d.Pos.Filename, d.Pos.Line, d.Pos.Column = file, line, col
		return d
	}
	old := diag(analyzer.Error, "DOV500", "a.go", 3, 2, "queries the database", "start with Conn")
	warn := diag(analyzer.Warning, "DOV700", "b.go", 9, 1, "never checks", "load by the caller")
	want := []v120Diagnostic{v120Of(old), v120Of(warn)}
	for name, c := range map[string]struct {
		got      []analyzer.Diagnostic
		problems int
	}{
		"the same":              {[]analyzer.Diagnostic{old, warn}, 0},
		"another order":         {[]analyzer.Diagnostic{warn, old}, 0},
		"a new warning":         {[]analyzer.Diagnostic{old, warn, diag(analyzer.Warning, "DOV706", "a.go", 5, 1, "text", "")}, 0},
		"a new error":           {[]analyzer.Diagnostic{old, warn, diag(analyzer.Error, "DOV999", "a.go", 5, 1, "text", "")}, 1},
		"one is gone":           {[]analyzer.Diagnostic{old}, 1},
		"all are gone":          {nil, 2},
		"an error is a warning": {[]analyzer.Diagnostic{diag(analyzer.Warning, "DOV500", "a.go", 3, 2, "queries the database", "start with Conn"), warn}, 1},
		"a warning is an error": {[]analyzer.Diagnostic{old, diag(analyzer.Error, "DOV700", "b.go", 9, 1, "never checks", "load by the caller")}, 2},
		"another rule":          {[]analyzer.Diagnostic{diag(analyzer.Error, "DOV501", "a.go", 3, 2, "queries the database", "start with Conn"), warn}, 2},
		"another line":          {[]analyzer.Diagnostic{diag(analyzer.Error, "DOV500", "a.go", 4, 2, "queries the database", "start with Conn"), warn}, 2},
		"another column":        {[]analyzer.Diagnostic{old, diag(analyzer.Warning, "DOV700", "b.go", 9, 2, "never checks", "load by the caller")}, 1},
		"another file":          {[]analyzer.Diagnostic{old, diag(analyzer.Warning, "DOV700", "c.go", 9, 1, "never checks", "load by the caller")}, 1},
		"another message":       {[]analyzer.Diagnostic{old, diag(analyzer.Warning, "DOV700", "b.go", 9, 1, "never checks the caller", "load by the caller")}, 1},
		"another hint":          {[]analyzer.Diagnostic{old, diag(analyzer.Warning, "DOV700", "b.go", 9, 1, "never checks", "load it")}, 1},
		"reported once of two":  {[]analyzer.Diagnostic{old, old, warn}, 1},
	} {
		if got := v120Compare("TestV120Compare", want, c.got); len(got) != c.problems {
			t.Errorf("%s: %d problems, want %d: %q", name, len(got), c.problems, got)
		}
	}
	// The list of directives in a hint changes with every new directive.
	a := diag(analyzer.Error, "DOV100", "a.go", 1, 1, "unknown directive", "known directives: accepts, file")
	b := diag(analyzer.Error, "DOV100", "a.go", 1, 1, "unknown directive", "known directives: accepts, csrfsafe, file")
	if got := v120Compare("TestV120Compare", []v120Diagnostic{v120Of(a)}, []analyzer.Diagnostic{b}); len(got) != 0 {
		t.Errorf("the list of known directives counts as a change: %q", got)
	}
	// A directive of this version was an unknown name in v1.2.0.
	gone := diag(analyzer.Error, "DOV100", "a.go", 1, 1, `unknown directive //dovela:csrfsafe`, "")
	if got := v120Compare("TestV120Compare", []v120Diagnostic{v120Of(gone)}, nil); len(got) != 0 {
		t.Errorf("the unknown-directive error of csrfsafe must be allowed to go: %q", got)
	}
	// A false report that this version fixes may go, where it is named and
	// nowhere else: in its test or its subtest, with its severity. A
	// warning that is named does not let an error go, and a subtest that is
	// named does not let the diagnostic of another subtest go.
	for _, g := range v120Dropped {
		d := v120Diagnostic{Severity: g.severity, Rule: g.rule, Pos: g.pos, Message: "m"}
		if got := v120Compare(g.test, []v120Diagnostic{d}, nil); len(got) != 0 || g.why == "" {
			t.Errorf("%s at %s is not allowed to go: %q", g.rule, g.pos, got)
		}
		if got := v120Compare(g.test+"/a_subtest", []v120Diagnostic{d}, nil); len(got) != 0 {
			t.Errorf("%s at %s is not allowed to go in a subtest: %q", g.rule, g.pos, got)
		}
		if got := v120Compare("TestOther", []v120Diagnostic{d}, nil); len(got) != 1 {
			t.Errorf("%s at %s may go in another test", g.rule, g.pos)
		}
		if top, _, sub := strings.Cut(g.test, "/"); sub {
			if got := v120Compare(top+"/another_subtest", []v120Diagnostic{d}, nil); len(got) != 1 {
				t.Errorf("%s at %s may go in another subtest of %s", g.rule, g.pos, top)
			}
		}
		if d.Severity = "error"; g.severity == "error" {
			d.Severity = "warning"
		}
		if got := v120Compare(g.test, []v120Diagnostic{d}, nil); len(got) != 1 {
			t.Errorf("a diagnostic of another severity at %s may go", g.pos)
		}
	}
}

// TestV120FileIsSound: the file is there, it has the applications that the
// rules of v1.3.0 were written against, and v1.2.0 accepted the applications
// of TestV12ApplicationsKeepTheirErrors.
func TestV120FileIsSound(t *testing.T) {
	if v120Record != "" {
		t.Skip("recording")
	}
	data, err := os.ReadFile(filepath.FromSlash(v120File))
	if err != nil {
		t.Fatal(err)
	}
	var apps map[string]v120App
	if err := json.Unmarshal(data, &apps); err != nil {
		t.Fatal(err)
	}
	if len(apps) < 300 {
		t.Errorf("the file has %d applications, want the hundreds of these tests", len(apps))
	}
	rules, withDiagnostics := map[string]bool{}, 0
	for key, app := range apps {
		if len(key) != 24 || app.Test == "" || app.Diagnostics == nil {
			t.Errorf("malformed entry %q: %+v", key, app)
		}
		if len(app.Diagnostics) > 0 {
			withDiagnostics++
		}
		for _, d := range app.Diagnostics {
			rules[d.Rule] = true
			if d.Severity != "error" && d.Severity != "warning" || d.Message == "" || d.Rule == "" {
				t.Errorf("malformed diagnostic in %s: %+v", app.Test, d)
			}
			// No rule of v1.3.0 is in a file that v1.2.0 wrote.
			if slices.Contains([]string{"DOV501", "DOV502", "DOV704", "DOV705", "DOV706"}, d.Rule) {
				t.Errorf("%s: the file has a diagnostic of %s, which v1.2.0 does not have", app.Test, d.Rule)
			}
		}
	}
	if withDiagnostics < 100 {
		t.Errorf("%d applications have diagnostics in v1.2.0, want at least 100", withDiagnostics)
	}
	for _, rule := range []string{"DOV100", "DOV500", "DOV700", "DOV701", "DOV702", "DOV703", "DOV117", "DOV400"} {
		if !rules[rule] {
			t.Errorf("no application of the file has a %s diagnostic", rule)
		}
	}
}

// TestExamplesAreClean: the two example applications of the repository get
// no diagnostic at all, as with v1.2.0. It needs their dependencies in the
// module cache, as their own tests do, and is skipped without them.
func TestExamplesAreClean(t *testing.T) {
	if testing.Short() {
		t.Skip("loads the example applications")
	}
	t.Parallel()
	for _, name := range []string{"bookstore", "bookstore-sql"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(testmod.Root(), "examples", name)
			if _, err := os.Stat(filepath.Join(dir, "dovela.json")); err != nil {
				t.Skipf("no example: %v", err)
			}
			res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
			if err != nil {
				t.Skipf("the example cannot be loaded: %v", err)
			}
			for _, d := range res.Diagnostics {
				if d.Rule == "DOV002" {
					t.Skipf("the dependencies of the example are not in the module cache: %s", d)
				}
			}
			for _, d := range res.Diagnostics {
				t.Errorf("unexpected diagnostic: %s", d)
			}
			if res.Manifest == nil {
				t.Fatal("no manifest")
			}
			data, err := json.Marshal(res.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if !res.Manifest.Simulation.Safe || strings.Contains(string(data), `"simulation_warnings"`) || strings.Contains(string(data), `"warnings"`) {
				t.Errorf("the simulation part of the manifest changed: %+v", res.Manifest.Simulation)
			}
		})
	}
}
