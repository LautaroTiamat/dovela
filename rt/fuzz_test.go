package rt

import (
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
)

type fuzzBody struct {
	Name  string            `json:"name"`
	Count int8              `json:"count"`
	Price float64           `json:"price"`
	Tags  []string          `json:"tags"`
	Meta  map[string]any    `json:"meta"`
	When  *time.Time        `json:"when"`
	Child *fuzzBody         `json:"child"`
	Attrs map[string]string `json:"attrs"`
}

// FuzzDecodeJSON: any body and content type end in success or in one of the
// documented client errors (400, 413), never a panic or an internal error.
func FuzzDecodeJSON(f *testing.F) {
	for _, s := range []string{`{"name":"a"}`, `{"count":300}`, `{"price":1e400}`, `{"x":1}`, `{} {}`, ``, `[`, `{"child":{"child":{}}}`,
		`{"name":"\ud800"}`, strings.Repeat("[", 5000), `{"when":"2026-13-01T00:00:00Z"}`, "\xff\xfe"} {
		f.Add("application/json", s)
	}
	f.Add("text/plain", `{}`)
	f.Add("application/merge-patch+json; charset=utf-8", `{}`)
	f.Add("application/json; charset=\"", `{}`)
	f.Fuzz(func(t *testing.T, ctype, body string) {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", ctype)
		r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, 1<<10)
		var dst fuzzBody
		err := DecodeJSON(r, &dst)
		if err == nil {
			return
		}
		var fe *fault.Error
		if !errors.As(err, &fe) {
			t.Fatalf("not a client error: %T %v", err, err)
		}
		if k := fe.Kind(); k != fault.KindInvalid && k != fault.KindTooLarge {
			t.Fatalf("unexpected kind %v for %q", k, body)
		}
	})
}

// FuzzParse: query and path parameters never panic, never store a value that
// does not fit, and never store NaN or infinities.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"1", " 1 ", "-129", "1e400", "NaN", "inf", "0x10", "true", "2026-12-13T10:00:00Z", "", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		v := NewViolations(httptest.NewRequest("GET", "/", nil))
		var i8 int8
		ParseInt(v, "a", raw, &i8)
		var u8 uint8
		ParseUint(v, "b", raw, &u8)
		var f32 float32
		if ParseFloat(v, "c", raw, &f32) && (math.IsNaN(float64(f32)) || math.IsInf(float64(f32), 0)) {
			t.Fatalf("ParseFloat[float32](%q) stored %v", raw, f32)
		}
		var f64 float64
		if ParseFloat(v, "d", raw, &f64) && (math.IsNaN(f64) || math.IsInf(f64, 0)) {
			t.Fatalf("ParseFloat(%q) stored %v", raw, f64)
		}
		var b bool
		ParseBool(v, "e", raw, &b)
		var tm time.Time
		ParseTime(v, "f", raw, &tm)
		_ = v.Err()
	})
}
