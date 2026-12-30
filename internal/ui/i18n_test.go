package ui

import (
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/trace"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(files, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func templates(t *testing.T) string {
	t.Helper()
	var all strings.Builder
	for _, name := range []string{"templates/layout.html", "templates/pages.html"} {
		all.WriteString(read(t, name))
	}
	return all.String()
}

// Both languages carry exactly the same keys, none of them empty.
func TestCatalogLanguagesMatch(t *testing.T) {
	for _, l := range []string{lang.English, lang.Spanish} {
		if len(catalog[l]) == 0 {
			t.Fatalf("no catalog for %q", l)
		}
	}
	for key, en := range catalog[lang.English] {
		es, ok := catalog[lang.Spanish][key]
		switch {
		case !ok:
			t.Errorf("%q has no Spanish text", key)
		case strings.TrimSpace(en) == "" || strings.TrimSpace(es) == "":
			t.Errorf("%q is empty in one language", key)
		case strings.Count(en, "%") != strings.Count(es, "%"):
			t.Errorf("%q: the languages disagree on format verbs: %q vs %q", key, en, es)
		}
	}
	for key := range catalog[lang.Spanish] {
		if _, ok := catalog[lang.English][key]; !ok {
			t.Errorf("%q exists only in Spanish", key)
		}
	}
}

// Every key the templates and handlers ask for exists; a missing one would
// show up on the page as the raw key.
func TestCatalogCoversEveryKey(t *testing.T) {
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`\.T "([a-zA-Z0-9_.]+)"`).FindAllStringSubmatch(templates(t), -1) {
		used[m[1]] = true
	}
	// Keys built with printf in the templates.
	for _, in := range []string{"path", "query", "header", "cookie"} {
		used["ep.in."+in] = true
		used["ep.loc."+in] = true
	}
	used["arch.ports.inbound"], used["arch.ports.outbound"] = true, true
	// Every kind, up to the first that has no name of its own.
	for k := fault.KindInternal; k == fault.KindInternal || k.String() != "internal"; k++ {
		used["kind."+k.String()] = true
	}
	for _, src := range []string{"render.go", "ui.go", "signin.go", "store.go"} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`"((?:api|login|nav|rule|schema|title|type|kind|ep|err|pref|search|dg|col|try|model|arch|layer|stat|ov|nf|legend|js)\.[a-zA-Z0-9_.]+)"`).FindAllStringSubmatch(string(b), -1) {
			used[m[1]] = true
		}
	}
	if len(used) < 100 {
		t.Fatalf("only %d keys found: the scan is broken", len(used))
	}
	var missing []string
	for key := range used {
		if _, ok := catalog[lang.English][key]; !ok {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("keys used but not in the catalog: %v", missing)
	}
}

// $ returns one element and $$ a list: using one as the other only fails when
// the reader gets there.
func TestScriptSelectors(t *testing.T) {
	re := regexp.MustCompile(`(^|[^$])\$\([^)]*\)\.(forEach|map|filter|some|every|length|slice)\b`)
	if !re.MatchString(`$(".x", el).forEach(f)`) || re.MatchString(`$$(".x", el).forEach(f)`) {
		t.Fatal("the scan is broken")
	}
	for i, line := range strings.Split(read(t, "assets/app.js"), "\n") {
		if re.MatchString(line) {
			t.Errorf("app.js:%d uses one element as a list: %s", i+1, strings.TrimSpace(line))
		}
	}
}

// Every string app.js asks for is shipped to it.
func TestClientTextCoversScript(t *testing.T) {
	js := read(t, "assets/app.js")
	client := clientText(lang.English)
	for _, m := range regexp.MustCompile(`\bt\("([a-zA-Z.]+)"[,)]`).FindAllStringSubmatch(js, -1) {
		if _, ok := client[m[1]]; !ok {
			t.Errorf("app.js asks for %q, which is not in the catalog as js.%s", m[1], m[1])
		}
	}
	// tn("rows", n) needs both forms: "rows" and "rows1".
	counts := regexp.MustCompile(`\btn\("([a-zA-Z.]+)", `).FindAllStringSubmatch(js, -1)
	if len(counts) == 0 {
		t.Error("app.js uses no tn(): the scan is broken")
	}
	for _, m := range counts {
		for _, k := range []string{m[1], m[1] + "1"} {
			if _, ok := client[k]; !ok {
				t.Errorf("app.js counts with %q, but js.%s is not in the catalog", m[1], k)
			}
		}
	}
	for _, kind := range []string{"page", "endpoint", "table", "error", "usecase"} {
		if _, ok := client["kind."+kind]; !ok {
			t.Errorf("search results of kind %q have no label", kind)
		}
	}
	// The executed flow labels each step by its layer: t("role." + layer).
	for _, layer := range []trace.Layer{trace.LayerInbound, trace.LayerApplication, trace.LayerDomain, trace.LayerOutbound, trace.LayerDatabase} {
		if _, ok := client["role."+string(layer)]; !ok {
			t.Errorf("steps of layer %q have no label", layer)
		}
		if !strings.Contains(js, string(layer)+`: "`) {
			t.Errorf("ROLE_ICON has no icon for layer %q", layer)
		}
	}
	// The executed flow lays the run over the endpoint's flow: every step
	// kind needs a label, t("step." + kind), and an icon in STEP_ICON.
	for _, kind := range []string{model.StepHandler, model.StepUseCase, model.StepCall, model.StepDomain, model.StepGuard, model.StepTxBegin, model.StepTxCommit} {
		if _, ok := client["step."+kind]; !ok {
			t.Errorf("flow steps of kind %q have no label", kind)
		}
		if !regexp.MustCompile(`STEP_ICON = \{[^}]*\b` + kind + `: "`).MatchString(js) {
			t.Errorf("STEP_ICON has no icon for step kind %q", kind)
		}
	}
	if es := clientText(lang.Spanish); es["copied"] == client["copied"] {
		t.Error("the Spanish client text is not translated")
	}
}

// Every icon the templates and app.js use is in the sprite.
func TestIconsExist(t *testing.T) {
	sprite := map[string]bool{}
	for _, m := range regexp.MustCompile(`<symbol id="([a-z-]+)"`).FindAllStringSubmatch(read(t, "assets/icons.svg"), -1) {
		sprite[m[1]] = true
	}
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`\.Icon "([a-z-]+)"`).FindAllStringSubmatch(templates(t), -1) {
		used[m[1]] = true
	}
	js := read(t, "assets/app.js")
	for _, name := range []string{"KIND_ICON", "ROLE_ICON", "STEP_ICON"} {
		m := regexp.MustCompile(name + ` = \{([^}]*)\}`).FindStringSubmatch(js)
		if m == nil {
			t.Fatalf("app.js has no %s map", name)
		}
		js += "\n" + strings.ReplaceAll(m[1], ": ", "\nicon(") // one icon("x"), per entry
	}
	for _, re := range []string{
		`icon\("([a-z-]+)"`, // icon("copy")
		`icon\([a-z]+ === "[a-z]+" \? "([a-z-]+)" : "([a-z-]+)"`, // icon(kind === "err" ? "alert" : "check")
		`setIcon\([a-z]+, [a-z]+ \? "([a-z-]+)" : "([a-z-]+)"\)`, // setIcon(b, on ? "shrink" : "expand")
		`(?:meta|section)\([^;{]*?, "([a-z-]+)"\)`,               // meta(text, "clock"), section(title, "alert")
		`(?:KIND|ROLE|STEP)_ICON\[[^\]]+\] \|\| "([a-z-]+)"`,     // icon(KIND_ICON[k] || "hash")
		`tabLabel\(t\("[a-z]+"\), "([a-z-]+)"`,                   // tabLabel(t("sql"), "database", n)
		`dhead\([^;{]*?, "([a-z-]+)"\)\);`,                       // dhead(kick, layer, title, badge, "arrow-left"));
		`navButton\([^;{]*?, "([a-z-]+)", (?:true|false)\)`,      // navButton(cls, label, "arrow-left", false)
	} {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(js, -1) {
			for _, name := range m[1:] {
				used[name] = true
			}
		}
	}
	for name := range used {
		if !sprite[name] {
			t.Errorf("icon %q is used but not in icons.svg", name)
		}
	}
	if len(used) < 30 {
		t.Errorf("only %d icons found: the scan is broken", len(used))
	}
}

// The script is one strict-mode function and nothing else: a statement
// outside it runs before anything it needs is defined.
func TestScriptIsOneFunction(t *testing.T) {
	js := strings.TrimSpace(strings.ReplaceAll(read(t, "assets/app.js"), "\r\n", "\n"))
	lines := strings.Split(js, "\n")
	i := 0
	for i < len(lines) && strings.HasPrefix(lines[i], "//") {
		i++
	}
	if i == 0 || i+1 >= len(lines) || lines[i] != "(function () {" || strings.TrimSpace(lines[i+1]) != `"use strict";` {
		t.Fatalf("app.js must be a header comment followed by (function () { \"use strict\"; …; got line %d: %.80q", i+1, lines[min(i, len(lines)-1)])
	}
	if !strings.HasSuffix(js, "\n})();") {
		t.Error("app.js must end with the close of its function: })();")
	}
}

// A skipped view transition rejects its promises: every transition the script
// starts goes through settle(), and so do those of full page loads, which the
// stylesheet opts into.
func TestViewTransitionsSettled(t *testing.T) {
	js := read(t, "assets/app.js")
	all := strings.Count(js, "startViewTransition(")
	settled := strings.Count(js, "settle(doc.startViewTransition(")
	if all == 0 || settled != all {
		t.Errorf("%d of %d view transitions are settled", settled, all)
	}
	if strings.Contains(read(t, "assets/app.css"), "@view-transition") {
		for _, ev := range []string{`addEventListener("pageswap", function (e) { settle(e.viewTransition); });`, `addEventListener("pagereveal", function (e) { settle(e.viewTransition); });`} {
			if !strings.Contains(js, ev) {
				t.Errorf("app.css opts into cross-document view transitions, but app.js lacks %s", ev)
			}
		}
		if !strings.Contains(templates(t), `defer blocking="render"`) {
			t.Error(`app.js must block rendering (blocking="render") so its pagereveal handler runs before the first frame`)
		}
	}
}

// The script never turns strings into markup or code.
func TestScriptIsSafe(t *testing.T) {
	js := read(t, "assets/app.js")
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "localStorage", "sessionStorage", "setTimeout(\"", "setInterval("} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
	// The console calls only the docs server (simulate, send), never the API
	// directly or another origin; the session cookie stays same-origin.
	if strings.Contains(js, `credentials: "include"`) {
		t.Error("app.js sends credentials to other origins")
	}
	fetches := regexp.MustCompile(`fetch\(([^,)]+)`).FindAllStringSubmatch(js, -1)
	if len(fetches) == 0 {
		t.Fatal("app.js makes no requests: the scan is broken")
	}
	for _, m := range fetches {
		if !strings.Contains(m[1], "PREFIX") && !strings.Contains(m[1], "ep.prefix") && m[1] != "url" { // url: the router, which only loads routable (docs) links
			t.Errorf("app.js fetches %s, which is not under the docs prefix", m[1])
		}
	}
}

// The stylesheet must not need anything the CSP forbids.
func TestStylesheetIsSelfContained(t *testing.T) {
	css := read(t, "assets/app.css")
	for _, bad := range []string{"@import", "url(http", "url(//", "@font-face"} {
		if strings.Contains(css, bad) {
			t.Errorf("app.css uses %s", bad)
		}
	}
	for _, want := range []string{"light-dark(", `[data-theme="dark"]`, "prefers-reduced-motion: reduce", "@media print", "scripting: none"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %s", want)
		}
	}
}

// The Spanish texts are neutral Spanish: no voseo ("seleccioná", "podés")
// and no regional words ("acá").
func TestSpanishIsNeutral(t *testing.T) {
	word := regexp.MustCompile(`\p{L}+`)
	// Words that end in a stressed vowel, or in one and an s, without being
	// voseo: adverbs, the third person of "estar" and futures (-rá, -rán).
	fine := regexp.MustCompile(`^(?i:está|están|más|aquí|allí|así|ahí|sí|qué|después|través|además|atrás|detrás|jamás|demás|país|inglés|interés|caché|.+rán?)$`)
	voseo := regexp.MustCompile(`^\p{L}+(?:á|é|í)s?$`)
	check := func(where string, texts map[string]string) {
		for key, text := range texts {
			for _, w := range word.FindAllString(text, -1) {
				if strings.EqualFold(w, "acá") || strings.EqualFold(w, "vos") || (voseo.MatchString(w) && !fine.MatchString(w)) {
					t.Errorf("%s %q: %q is not neutral Spanish: %s", where, key, w, text)
				}
			}
		}
	}
	check("catalog", catalog[lang.Spanish])
	check("phrase", phrases[lang.Spanish])
}

func TestPhrases(t *testing.T) {
	cases := map[string]string{
		"Created.":                       "Creado.",
		sim.WarnNoSQL:                    "No se capturó SQL. Registra la instrumentación de la base de datos (con GORM: gormdovela.Instrument).",
		"Success: Returns a book.":       "Éxito: Returns a book.",
		"domain imports no other layer.": "El dominio no importa ninguna otra capa.",
	}
	for in, want := range cases {
		if got := phrase(lang.Spanish, in); got != want {
			t.Errorf("phrase(es, %q) = %q, want %q", in, got, want)
		}
		if got := phrase(lang.English, in); got != in {
			t.Errorf("phrase(en, %q) = %q, want it unchanged", in, got)
		}
	}
}

// Every built-in error message is translated when it is the description of a
// response, including the ones added after the docs UI (415 uploads, 421 and
// compressed bodies).
func TestPhrasesBuiltinErrors(t *testing.T) {
	for _, en := range lang.BuiltinEnglish() {
		want, _ := lang.BuiltinMessage(lang.Spanish, en)
		if got := phrase(lang.Spanish, en); got != want || got == en {
			t.Errorf("phrase(es, %q) = %q, want %q", en, got, want)
		}
	}
	for code, en := range map[string]string{
		"unsupported_upload_type":      "The request body must be a file of a type that this operation accepts.",
		"headers_too_large":            "The headers and the parameters of the request are too large.",
		"misdirected_request":          "This server does not answer requests for this host.",
		"unsupported_content_encoding": "Compressed request bodies are not accepted: send the body without Content-Encoding.",
	} {
		if got := phrase(lang.Spanish, en); got != lang.Builtin(lang.Spanish, code, en) || got == en {
			t.Errorf("%s: phrase(es) = %q", code, got)
		}
	}
}

// TestRedactedMatchesTrace keeps the script's marker for hidden result values
// equal to the one the trace writes.
func TestRedactedMatchesTrace(t *testing.T) {
	if !strings.Contains(read(t, "assets/app.js"), `var REDACTED = "`+trace.Redacted+`";`) {
		t.Errorf("app.js REDACTED differs from trace.Redacted %q", trace.Redacted)
	}
}

// TestLoginFailuresAreBounded: an attacker with many addresses cannot grow
// the memory of failed sign-ins without limit.
func TestLoginFailuresAreBounded(t *testing.T) {
	d := &docs{failures: map[string][]time.Time{}, sessions: map[[32]byte]*session{}, starts: map[string][]time.Time{}}
	now := time.Now()
	for i := range maxFailureKeys + 500 {
		d.mu.Lock()
		d.countLocked(failureKey(fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255)), now)
		d.mu.Unlock()
	}
	if len(d.failures) > maxFailureKeys || len(d.recent) > globalFailures {
		t.Fatalf("%d clients and %d attempts remembered, more than %d and %d", len(d.failures), len(d.recent), maxFailureKeys, globalFailures)
	}
	for i := range maxFailureKeys + 500 {
		if !d.startSSO(fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255)) {
			t.Fatalf("start %d refused", i)
		}
	}
	if len(d.starts) > maxFailureKeys {
		t.Fatalf("%d clients with sign-ons remembered, more than %d", len(d.starts), maxFailureKeys)
	}
}

// TestLoginUnderPressure: past globalFailures attempts of all clients
// together, nobody is locked out, but each client may try only once per
// window until the pressure ends.
func TestLoginUnderPressure(t *testing.T) {
	d := &docs{failures: map[string][]time.Time{}, sessions: map[[32]byte]*session{}}
	// 1,000 attempts from one IPv6 /48: 100 /56 clients, 10 each.
	for i := range globalFailures {
		if v := d.attempt(fmt.Sprintf("2001:db8:0:%x00::1", i/loginFailures)); v != admitted {
			t.Fatalf("attempt %d: %v", i, v)
		}
	}
	// A new client still gets one attempt; its second is refused.
	if v := d.attempt("198.51.100.7"); v != admitted {
		t.Fatalf("the first attempt of a new client under pressure: %v", v)
	}
	if v := d.attempt("198.51.100.7"); v != pressured {
		t.Fatalf("the second attempt under pressure: %v", v)
	}
	// A correct key takes its attempt back, so the operator keeps it.
	d.succeeded("198.51.100.7")
	if v := d.attempt("198.51.100.7"); v != admitted {
		t.Fatalf("after a successful sign-in: %v", v)
	}
	// A client that used its ten attempts stays limited.
	if v := d.attempt("2001:db8:0:100::9"); v != limited {
		t.Fatalf("a client past its own limit: %v", v)
	}
	if len(d.recent) > globalFailures {
		t.Fatalf("%d attempts remembered under pressure, more than %d", len(d.recent), globalFailures)
	}
	// When the window passes, the pressure ends.
	old := time.Now().Add(-loginWindow)
	for i := range d.recent {
		d.recent[i] = old
	}
	for k := range d.failures {
		delete(d.failures, k)
	}
	for range loginFailures {
		if v := d.attempt("203.0.113.1"); v != admitted {
			t.Fatalf("after the pressure: %v", v)
		}
	}
}

// TestSSOStartsAreLimited: one client may start ssoStarts single sign-ons
// per window; other clients are not affected.
func TestSSOStartsAreLimited(t *testing.T) {
	d := &docs{failures: map[string][]time.Time{}, sessions: map[[32]byte]*session{}, starts: map[string][]time.Time{}}
	for i := range ssoStarts {
		if !d.startSSO(fmt.Sprintf("2001:db8:0:%x::1", i)) {
			t.Fatalf("start %d refused", i)
		}
	}
	if d.startSSO("2001:db8:0:ff::1") {
		t.Fatal("a client started more than ssoStarts sign-ins from one /56")
	}
	if !d.startSSO("192.0.2.1") {
		t.Fatal("another client was limited")
	}
}

// TestLoginAttemptsAreCountedFirst: concurrent attempts of one client cannot
// all pass the check before any of them is counted, and a correct key takes
// its attempt back.
func TestLoginAttemptsAreCountedFirst(t *testing.T) {
	d := &docs{failures: map[string][]time.Time{}, sessions: map[[32]byte]*session{}}
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if d.attempt("2001:db8:0:1::7") == admitted {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if allowed.Load() != loginFailures {
		t.Fatalf("%d attempts allowed, want %d", allowed.Load(), loginFailures)
	}
	// Another /64 of the same /56 shares the count.
	if d.attempt("2001:db8:0:2::9") != limited {
		t.Fatal("a neighbouring /64 was not limited")
	}
	e := &docs{failures: map[string][]time.Time{}, sessions: map[[32]byte]*session{}}
	for range 3 * loginFailures {
		if e.attempt("192.0.2.1") != admitted {
			t.Fatal("successful sign-ins were counted as failures")
		}
		e.succeeded("192.0.2.1")
	}
}
