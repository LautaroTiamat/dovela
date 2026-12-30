package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// simPages renders the overview and the pages of the endpoints of m, signed
// in with the access key, with simulations offered or not. With roles, only
// readers who hold one may simulate, which a session of the access key never
// does.
func simPages(t *testing.T, m *model.Manifest, language string, simulate bool, roles ...string) map[string]string {
	t.Helper()
	key := strings.Repeat("k", 32)
	cfg := Config{Prefix: "/_dovela", AccessKey: key, Language: language, SimulateRoles: roles}
	if simulate {
		cfg.Simulate = func(ctx context.Context, id string, req sim.Request) (*sim.Result, error) {
			return &sim.Result{}, nil
		}
	}
	h, err := New(cfg, m, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest("POST", "/_dovela/login", strings.NewReader(url.Values{"key": {key}}.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, login)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login: %d", w.Code)
	}
	cookies := w.Result().Cookies()
	pages := map[string]string{}
	get := func(name, path string) {
		r := httptest.NewRequest("GET", path, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, w.Code)
		}
		if csp := w.Header().Get("Content-Security-Policy"); csp == "" {
			t.Errorf("%s: no Content-Security-Policy", path)
		}
		pages[name] = w.Body.String()
	}
	get("overview", "/_dovela/")
	for _, ep := range m.Endpoints {
		get(ep.ID, "/_dovela/endpoints/"+ep.ID)
	}
	return pages
}

// simManifest is an application with two simulable endpoints and one that is
// not. outside are the places of the application; reached, those of the
// first endpoint.
func simManifest(outside, reached []string) *model.Manifest {
	return &model.Manifest{
		App:        model.AppInfo{Name: "Orders"},
		Simulation: model.Simulation{Safe: true, Warnings: outside},
		Endpoints: []model.Endpoint{
			{ID: "orders.sync", Method: "POST", Path: "/sync", Summary: "Syncs.", Security: "none", Status: 204, Simulable: true, SimulationWarnings: reached},
			{ID: "orders.list", Method: "GET", Path: "/orders", Summary: "Lists.", Security: "none", Status: 200, Simulable: true},
			{ID: "orders.export", Method: "GET", Path: "/export", Summary: "Exports.", Security: "none", Status: 200},
		},
	}
}

// The docs console says where a simulation is not covered: the overview
// lists every place, the page of an endpoint that reaches some lists those
// next to the Simulate button, and the page of another simulable endpoint
// says that there are places elsewhere. Both languages.
func TestSimulationNotice(t *testing.T) {
	outside := []string{"internal/app/service.go:20 Sync (DOV501)", "internal/pg/store.go:31 Purge (DOV502)"}
	reached := outside[:1]
	for _, language := range []string{lang.English, lang.Spanish} {
		pages := simPages(t, simManifest(outside, reached), language, true)
		note, other, overview := tr(language, "try.sim.outside"), tr(language, "try.sim.outsideOther"), tr(language, "ov.sim.outside")
		for _, text := range []string{note, other, overview} {
			if text == "" || strings.HasPrefix(text, "try.") || strings.HasPrefix(text, "ov.") {
				t.Fatalf("%s: a text of the notice is not translated: %q", language, text)
			}
		}

		page := pages["overview"]
		if !strings.Contains(page, overview) {
			t.Errorf("%s: the overview does not say that simulations leave code out", language)
		}
		for _, place := range outside {
			if !strings.Contains(page, "<li>"+place+"</li>") {
				t.Errorf("%s: the overview does not list %q", language, place)
			}
		}

		page = pages["orders.sync"]
		if !strings.Contains(page, `id="try-sim-outside"`) || !strings.Contains(page, note) || !strings.Contains(page, "<li>"+reached[0]+"</li>") {
			t.Errorf("%s: the endpoint page lacks the note or its entry", language)
		}
		if strings.Contains(page, outside[1]) {
			t.Errorf("%s: the endpoint page lists a place that the endpoint does not reach", language)
		}
		if !strings.Contains(page, `data-action="simulate" aria-describedby="try-sim-outside"`) {
			t.Errorf("%s: the Simulate button is not described by the note", language)
		}
		if strings.Contains(page, other) {
			t.Errorf("%s: the endpoint page shows both notes", language)
		}
		// The note comes after the buttons and before the result.
		if a, b, c := strings.Index(page, `data-action="simulate"`), strings.Index(page, `id="try-sim-outside"`), strings.Index(page, `id="result"`); a >= b || b >= c {
			t.Errorf("%s: the note is not between the buttons and the result (%d, %d, %d)", language, a, b, c)
		}

		page = pages["orders.list"]
		if !strings.Contains(page, other) || strings.Contains(page, `try-sim-outside`) || strings.Contains(page, "DOV501)") {
			t.Errorf("%s: the page of an endpoint that reaches no such place must show the short note only", language)
		}

		// An endpoint without the Simulate button says nothing.
		page = pages["orders.export"]
		if strings.Contains(page, other) || strings.Contains(page, note) || strings.Contains(page, "try-sim-outside") {
			t.Errorf("%s: an endpoint that cannot be simulated shows the notice", language)
		}
	}
}

// Without the Simulate button there is nothing to warn about: the notice is
// not shown when the application does not offer simulations.
func TestSimulationNoticeNeedsSimulations(t *testing.T) {
	outside := []string{"internal/app/service.go:20 Sync (DOV501)"}
	pages := simPages(t, simManifest(outside, outside), lang.English, false)
	for name, page := range pages {
		for _, text := range []string{tr(lang.English, "try.sim.outside"), tr(lang.English, "try.sim.outsideOther"), tr(lang.English, "ov.sim.outside"), "try-sim-outside", "DOV501)"} {
			if strings.Contains(page, text) {
				t.Errorf("%s shows %q although simulations are not offered", name, text)
			}
		}
	}
}

// An application without such places gets the pages it got before: the same
// bytes as for a manifest that has never heard of the fields.
func TestSimulationNoticeAbsent(t *testing.T) {
	for _, language := range []string{lang.English, lang.Spanish} {
		with := simPages(t, simManifest(nil, nil), language, true)
		for name, page := range with {
			for _, text := range []string{tr(language, "try.sim.outside"), tr(language, "try.sim.outsideOther"), tr(language, "ov.sim.outside"), "try-sim-outside"} {
				if strings.Contains(page, text) {
					t.Errorf("%s, %s: %q is shown without any place", language, name, text)
				}
			}
			if name != "overview" && name != "orders.export" && !strings.Contains(page, `data-action="simulate">`) {
				t.Errorf("%s, %s: the Simulate button changed", language, name)
			}
		}
	}
}

// A reader who may not simulate keeps the reason of the disabled button, and
// the button is described by both notes.
func TestSimulationNoticeDeniedButton(t *testing.T) {
	outside := []string{"internal/app/service.go:20 Sync (DOV501)"}
	pages := simPages(t, simManifest(outside, outside), lang.English, true, "operator")
	page := pages["orders.sync"]
	if !strings.Contains(page, `data-action="simulate" disabled data-denied aria-describedby="try-denied-sim try-sim-outside"`) {
		t.Errorf("the disabled Simulate button is not described by both notes")
	}
	if !strings.Contains(page, `id="try-denied-sim"`) || !strings.Contains(page, `id="try-sim-outside"`) {
		t.Errorf("a note that the button names is missing")
	}
	if page = pages["orders.list"]; !strings.Contains(page, `data-action="simulate" disabled data-denied aria-describedby="try-denied-sim"`) {
		t.Errorf("the disabled button of an endpoint without places changed")
	}
}

// The warning of a simulation is translated like the others.
func TestSimulationWarningPhrase(t *testing.T) {
	es := phrase(lang.Spanish, sim.WarnOutsideUnitOfWork)
	if es == sim.WarnOutsideUnitOfWork || es == "" {
		t.Errorf("the warning has no Spanish text")
	}
	if en := phrase(lang.English, sim.WarnOutsideUnitOfWork); en != sim.WarnOutsideUnitOfWork {
		t.Errorf("phrase(en) = %q", en)
	}
}
