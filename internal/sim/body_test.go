package sim

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// TestResultBody: the docs console shows the body as the API sent it, so
// integers above 2^53 keep every digit, and the headers include the
// Content-Length a client would receive.
func TestResultBody(t *testing.T) {
	const body = `{"id":9007199254740993}`
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body+"\n")
	})
	ep := &model.Endpoint{ID: "items.get", Method: "GET", Path: "/items"}
	res, err := Trace(context.Background(), h, ep, Request{}, "192.0.2.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if res.BodyJSON != body || string(res.Body) != body || res.BodyText != "" {
		t.Fatalf("body %q, json %q, text %q", res.Body, res.BodyJSON, res.BodyText)
	}
	if res.Headers["Content-Length"] != "24" {
		t.Fatalf("headers %v", res.Headers)
	}
}
