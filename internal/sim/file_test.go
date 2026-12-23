package sim

import (
	"context"
	"net/http"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The docs show what a file response is, never its bytes: they could run on
// the origin of the docs. Errors of the same endpoint are shown as usual.
func TestTraceFileEndpoint(t *testing.T) {
	ep := &model.Endpoint{ID: "files.get", Method: "GET", Path: "/file", FileTypes: []string{"text/html"}, Simulable: true}
	fail := false
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found"}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "25")
		w.Header().Set("Content-Disposition", `attachment; filename="r_sum_.html"; filename*=UTF-8''r%C3%A9sum%C3%A9.html`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<script>alert(1)</script>"))
	})
	for _, run := range []func() (*Result, error){
		func() (*Result, error) { return Trace(context.Background(), h, ep, Request{}, "192.0.2.1:1") },
		func() (*Result, error) {
			return Run(context.Background(), h, func(ctx context.Context) (context.Context, func() error, error) {
				return ctx, func() error { return nil }, nil
			}, ep, Request{})
		},
	} {
		res, err := run()
		if err != nil {
			t.Fatal(err)
		}
		f := res.File
		if f == nil || f.Name != "résumé.html" || f.ContentType != "text/html" || f.Size != 25 || f.Disposition != "attachment" {
			t.Errorf("file %+v", f)
		}
		if len(res.Body) != 0 || res.BodyJSON != "" || res.BodyText != "" || res.Truncated || res.Headers["Content-Length"] != "25" {
			t.Errorf("the bytes were kept: %+v", res)
		}
	}
	fail = true
	res, err := Trace(context.Background(), h, ep, Request{}, "192.0.2.1:1")
	if err != nil || res.File != nil || res.BodyJSON != `{"code":"not_found"}` {
		t.Errorf("error of a file endpoint: %+v %v", res, err)
	}
}
