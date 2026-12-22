package respond

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type item struct {
	ID      int64             `json:"id"`
	Name    string            `json:"name"`
	Tags    []string          `json:"tags,omitempty"`
	Attrs   map[string]any    `json:"attrs"`
	When    time.Time         `json:"when"`
	Raw     json.RawMessage   `json:"raw,omitempty"`
	Price   float64           `json:"price"`
	Nested  *item             `json:"nested,omitempty"`
	Headers map[string]string `json:"-"`
}

// TestSameAsMarshal pins the promise of the package: the body is byte for
// byte what json.Marshal and a newline produced before.
func TestSameAsMarshal(t *testing.T) {
	for i, v := range []any{
		item{ID: 7, Name: "<b>&'\"</b>", Tags: []string{"a", "\u2028"}, Attrs: map[string]any{"z": 1, "a": []any{nil, true, 1.5}},
			When: time.Date(2026, 12, 15, 1, 2, 3, 4, time.UTC), Raw: json.RawMessage(`{"x" : 1}`), Price: 1e21, Nested: &item{Name: "\xff"}},
		map[string]int{"b": 2, "a": 1},
		[]float64{0.1, 1e-7, 123456789, math.MaxFloat64},
		nil, "", strings.Repeat("x", 100<<10),
	} {
		want, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		if err := JSON(w, http.StatusCreated, "application/json; charset=utf-8", v); err != nil {
			t.Fatal(err)
		}
		if got := w.Body.String(); got != string(want)+"\n" {
			t.Errorf("%d: body %.200q, want %.200q", i, got, want)
		}
		h := w.Result().Header
		length := strconv.Itoa(len(want) + 1)
		if len(want)+1 <= autoLength {
			length = "" // net/http sets it on the wire; see TestLengthOnTheWire
		}
		if w.Code != http.StatusCreated || h.Get("Content-Type") != "application/json; charset=utf-8" || h.Get("Content-Length") != length {
			t.Errorf("%d: status %d, header %v", i, w.Code, h)
		}
	}
}

func TestEncodingError(t *testing.T) {
	w := httptest.NewRecorder()
	err := JSON(w, http.StatusOK, "application/json", map[string]any{"f": func() {}})
	var unsupported *json.UnsupportedTypeError
	if !errors.As(err, &unsupported) || !strings.HasPrefix(err.Error(), "dovela: encoding response: ") {
		t.Fatalf("error %v", err)
	}
	if w.Body.Len() != 0 || len(w.Header()) != 0 {
		t.Fatalf("wrote %q, %v", w.Body, w.Header())
	}
	// The buffer of a failed or large response is still usable afterwards.
	w = httptest.NewRecorder()
	if err := JSON(w, http.StatusOK, "application/json", 1); err != nil || w.Body.String() != "1\n" {
		t.Fatalf("after: %q, %v", w.Body, err)
	}
}

// TestLengthOnTheWire checks the promise behind leaving Content-Length out of
// small responses: clients receive the same Content-Length as before, for
// GET and HEAD, on both sides of autoLength, and never a chunked body.
func TestLengthOnTheWire(t *testing.T) {
	for _, size := range []int{0, 1, autoLength - 3, autoLength - 2, autoLength - 1, autoLength, 10 << 10} {
		// A JSON string of n characters encodes as n+2 bytes plus the newline.
		v := strings.Repeat("x", max(size-3, 0))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = JSON(w, http.StatusOK, "application/json", v)
		}))
		want, _ := json.Marshal(v)
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			req, _ := http.NewRequest(method, srv.URL, nil)
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.ContentLength != int64(len(want)+1) || len(res.TransferEncoding) > 0 {
				t.Errorf("%s of %d bytes: Content-Length %d, Transfer-Encoding %v; want %d", method, len(want)+1, res.ContentLength, res.TransferEncoding, len(want)+1)
			}
		}
		srv.Close()
	}
}

func TestLength(t *testing.T) {
	for _, c := range []struct {
		status, size int
		set, want    string
	}{
		{200, 10, "", "10"},
		{201, 0, "", "0"},
		{200, autoLength, "", strconv.Itoa(autoLength)},
		{200, autoLength + 1, "", ""}, // sent chunked
		{200, 10, "7", "7"},           // already set
		{204, 0, "", ""},
		{304, 0, "", ""},
	} {
		h := http.Header{}
		if c.set != "" {
			h.Set("Content-Length", c.set)
		}
		Length(h, c.status, c.size)
		if got := h.Get("Content-Length"); got != c.want {
			t.Errorf("%d with %d bytes: %q, want %q", c.status, c.size, got, c.want)
		}
	}
}
