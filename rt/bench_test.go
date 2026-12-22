package rt

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/membody"
)

// orderBody is a realistic request body of about 1 KiB: nested objects, a
// list of objects, a map, numbers, booleans and non-ASCII text.
type orderBody struct {
	Customer struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Email   string `json:"email"`
		Address struct {
			Street  string `json:"street"`
			City    string `json:"city"`
			Country string `json:"country"`
			Zip     string `json:"zip"`
		} `json:"address"`
	} `json:"customer"`
	Items []struct {
		SKU      string  `json:"sku"`
		Title    string  `json:"title"`
		Quantity int     `json:"quantity"`
		Price    float64 `json:"price"`
		Gift     bool    `json:"gift"`
	} `json:"items"`
	Notes    string            `json:"notes"`
	Metadata map[string]string `json:"metadata"`
	Coupon   *string           `json:"coupon"`
}

var orderJSON = []byte(`{
  "customer": {
    "id": "c_01HZX4N8Q2W5E7R9T1Y3U5I7O9",
    "name": "María José Fernández",
    "email": "maria.fernandez@example.com",
    "address": {"street": "Avenida Siempre Viva 742, piso 3", "city": "Córdoba", "country": "AR", "zip": "X5000"}
  },
  "items": [
    {"sku": "BK-0001", "title": "The Go Programming Language", "quantity": 1, "price": 39.99, "gift": false},
    {"sku": "BK-0002", "title": "Designing Data-Intensive Applications", "quantity": 2, "price": 45.5, "gift": true},
    {"sku": "BK-0003", "title": "Cien años de soledad", "quantity": 1, "price": 18.75, "gift": false},
    {"sku": "BK-0004", "title": "Structure and Interpretation of Computer Programs", "quantity": 1, "price": 52.0, "gift": false}
  ],
  "notes": "Leave the parcel with the doorman. Ring twice, please: the bell is weak.",
  "metadata": {"channel": "web", "campaign": "spring-sale", "referrer": "newsletter", "ab_test": "checkout-v2", "locale": "es-AR"},
  "coupon": "SPRING-2026"
}`)

// BenchmarkDecodeJSON measures DecodeJSON on a ~1 KiB body, the strict
// checks (duplicate keys, UTF-8) included.
func BenchmarkDecodeJSON(b *testing.B) {
	b.ReportAllocs()
	b.SetBytes(int64(len(orderJSON)))
	rd := bytes.NewReader(orderJSON)
	r := httptest.NewRequest("POST", "/orders", nil)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	for b.Loop() {
		rd.Reset(orderJSON)
		r.Body = http.MaxBytesReader(w, nopCloser{rd}, 1<<20)
		var dst orderBody
		if err := DecodeJSON(r, &dst); err != nil {
			b.Fatal(err)
		}
	}
}

type nopCloser struct{ *bytes.Reader }

func (nopCloser) Close() error { return nil }

// BenchmarkCheckJSON measures the strict checks alone on the same body.
func BenchmarkCheckJSON(b *testing.B) {
	b.SetBytes(int64(len(orderJSON)))
	b.ReportAllocs()
	for b.Loop() {
		if p, _ := checkJSON(orderJSON, false); p != jsonOK {
			b.Fatal(p)
		}
	}
}

// BenchmarkDecodeJSONStdlib is the baseline of BenchmarkDecodeJSON: what
// DecodeJSON did before the strict checks, encoding/json reading the body.
func BenchmarkDecodeJSONStdlib(b *testing.B) {
	b.ReportAllocs()
	b.SetBytes(int64(len(orderJSON)))
	rd := bytes.NewReader(orderJSON)
	w := httptest.NewRecorder()
	for b.Loop() {
		rd.Reset(orderJSON)
		dec := json.NewDecoder(http.MaxBytesReader(w, nopCloser{rd}, 1<<20))
		dec.DisallowUnknownFields()
		var dst orderBody
		if err := dec.Decode(&dst); err != nil {
			b.Fatal(err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			b.Fatal(err)
		}
	}
}

// largeJSON is a body near the default limit of 1 MiB, most of it one string.
var largeJSON = []byte(`{"customer":"` + strings.Repeat("a", 1000000) + `","items":[{"sku":"A-1","quantity":1}]}`)

// chunks hands out at most 32 KiB per Read, as a network connection does.
type chunks struct{ *bytes.Reader }

func (c chunks) Read(p []byte) (int, error) { return c.Reader.Read(p[:min(len(p), 32<<10)]) }

func (chunks) Close() error { return nil }

// BenchmarkDecodeJSONLarge measures the memory DecodeJSON takes for a body of
// 1 MB: read from the network with and without a Content-Length, and already
// in memory (Server.Invoke, idempotency keys). B/op is what to watch.
func BenchmarkDecodeJSONLarge(b *testing.B) {
	b.Run("in-memory", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(largeJSON)))
		r := httptest.NewRequest("POST", "/orders", nil)
		r.Header.Set("Content-Type", "application/json")
		for b.Loop() {
			r.Body = membody.New(largeJSON)
			var dst struct {
				Customer string `json:"customer"`
				Items    []struct {
					SKU      string `json:"sku"`
					Quantity int    `json:"quantity"`
				} `json:"items"`
			}
			if err := DecodeJSON(r, &dst); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, known := range []bool{true, false} {
		b.Run(map[bool]string{true: "length", false: "chunked"}[known], func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(largeJSON)))
			rd := bytes.NewReader(largeJSON)
			r := httptest.NewRequest("POST", "/orders", nil)
			r.Header.Set("Content-Type", "application/json")
			r.ContentLength = -1
			if known {
				r.ContentLength = int64(len(largeJSON))
			}
			w := httptest.NewRecorder()
			for b.Loop() {
				rd.Reset(largeJSON)
				r.Body = http.MaxBytesReader(w, chunks{rd}, 2<<20)
				var dst struct {
					Customer string `json:"customer"`
					Items    []struct {
						SKU      string `json:"sku"`
						Quantity int    `json:"quantity"`
					} `json:"items"`
				}
				if err := DecodeJSON(r, &dst); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
