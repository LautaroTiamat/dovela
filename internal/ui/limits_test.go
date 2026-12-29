package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Durations are written as in the directive, without their zero units, and
// sizes in the largest unit that holds them exactly.
func TestLimitFormats(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Minute: "5m", 90 * time.Second: "1m30s", time.Hour: "1h", 90 * time.Minute: "1h30m", 2 * time.Second: "2s",
		500 * time.Millisecond: "500ms", 1500 * time.Millisecond: "1.5s", time.Hour + 5*time.Second: "1h0m5s", time.Millisecond: "1ms",
	} {
		if got := limitDuration(d); got != want {
			t.Errorf("limitDuration(%d) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{
		5 << 20: "5 MiB", 4 << 10: "4 KiB", 1 << 30: "1 GiB", 2048 << 20: "2 GiB", 1536 << 10: "1536 KiB", 1500: "1500 bytes", 1: "1 byte", 1<<20 + 1: "1048577 bytes",
	} {
		if got := limitSize(n); got != want {
			t.Errorf("limitSize(%d) = %q, want %q", n, got, want)
		}
	}
}

// One chip per limit that the endpoint declares, in the language of the
// page; none without limits.
func TestLimitChips(t *testing.T) {
	texts := func(l string, lim *model.Limits) string {
		var out []string
		for _, c := range limitChips(l, &model.Endpoint{Limits: lim}) {
			kind := "time"
			if c.Size {
				kind = "size"
			}
			out = append(out, kind+" "+c.Text)
		}
		return strings.Join(out, "; ")
	}
	for _, c := range []struct {
		name   string
		limits *model.Limits
		en, es string
	}{
		{"none", nil, "", ""},
		{"empty", &model.Limits{}, "", ""},
		{"timeout", &model.Limits{TimeoutMS: 2000}, "time Timeout 2s", "time Tiempo máximo 2s"},
		{"read", &model.Limits{TimeoutMS: 300_000, ReadTimeoutMS: 300_000}, "time Timeout 5m; time Body within 5m", "time Tiempo máximo 5m; time Cuerpo en 5m"},
		{"write", &model.Limits{TimeoutMS: 120_000, WriteTimeoutMS: 180_000}, "time Timeout 2m; time Response within 3m", "time Tiempo máximo 2m; time Respuesta en 3m"},
		{"body", &model.Limits{MaxBodyBytes: 5 << 20}, "size Body up to 5 MiB", "size Cuerpo de hasta 5 MiB"},
		{"rates", &model.Limits{RateLimits: []model.RateLimit{{Requests: 5, WindowSeconds: 60, Burst: 5, By: "ip"}, {Requests: 10, WindowSeconds: 3600, Burst: 2, By: "caller"}}},
			"time 5/m per address; time 10/h burst 2 per caller", "time 5/m por dirección; time 10/h burst 2 por llamador"},
		{"a rate per second", &model.Limits{RateLimits: []model.RateLimit{{Requests: 100, WindowSeconds: 1, Burst: 100, By: "caller"}}}, "time 100/s per caller", "time 100/s por llamador"},
		{"all", &model.Limits{TimeoutMS: 90_000, ReadTimeoutMS: 60_000, WriteTimeoutMS: 100_000, MaxBodyBytes: 1500},
			"time Timeout 1m30s; time Body within 1m; time Response within 1m40s; size Body up to 1500 bytes",
			"time Tiempo máximo 1m30s; time Cuerpo en 1m; time Respuesta en 1m40s; size Cuerpo de hasta 1500 bytes"},
	} {
		if got := texts("en", c.limits); got != c.en {
			t.Errorf("%s in English: %q, want %q", c.name, got, c.en)
		}
		if got := texts("es", c.limits); got != c.es {
			t.Errorf("%s in Spanish: %q, want %q", c.name, got, c.es)
		}
	}
}

// The page of an endpoint shows its limits as chips, and the page of an
// endpoint without limits is the one it always was.
func TestEndpointPageLimits(t *testing.T) {
	key := strings.Repeat("k", 32)
	for _, lang := range []string{"en", "es"} {
		for _, limited := range []bool{true, false} {
			ep := model.Endpoint{ID: "books.import", Method: "POST", Path: "/import", Summary: "Imports.", Security: "none", Status: 200,
				UploadTypes: []string{"text/csv"}, Responses: []model.Reply{{Status: 200, Description: "Imported."}}}
			if limited {
				ep.Limits = &model.Limits{TimeoutMS: 300_000, ReadTimeoutMS: 240_000, WriteTimeoutMS: 330_000, MaxBodyBytes: 10 << 20}
			}
			m := &model.Manifest{App: model.AppInfo{Name: "Imports"}, Endpoints: []model.Endpoint{ep}}
			h, err := New(Config{Prefix: "/_dovela", AccessKey: key, Language: lang}, m, []byte("{}"))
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
			r := httptest.NewRequest("GET", "/_dovela/endpoints/books.import", nil)
			for _, c := range w.Result().Cookies() {
				r.AddCookie(c)
			}
			w = httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: page %d", lang, w.Code)
			}
			body := w.Body.String()
			for _, want := range []string{
				"<span>" + tr(lang, "ep.limit.timeout", "5m") + "</span>", "<span>" + tr(lang, "ep.limit.read", "4m") + "</span>",
				"<span>" + tr(lang, "ep.limit.write", "5m30s") + "</span>", "<span>" + tr(lang, "ep.limit.body", "10 MiB") + "</span>",
			} {
				if strings.Contains(body, want) != limited {
					t.Errorf("%s, limits %v: %q shown %v", lang, limited, want, !limited)
				}
			}
		}
	}
	// The texts are the ones of the two languages.
	if got := tr("en", "ep.limit.body", "10 MiB") + "|" + tr("es", "ep.limit.body", "10 MiB"); got != "Body up to 10 MiB|Cuerpo de hasta 10 MiB" {
		t.Errorf("the chip of the body size: %s", got)
	}
}
