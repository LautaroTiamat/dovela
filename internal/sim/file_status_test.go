package sim_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// A file is described, never kept, whatever the status ServeFile sends it
// with: the docs console must not get the bytes of an HTML file because the
// handler answered it with 409.
func TestTraceFileAnyStatus(t *testing.T) {
	ep := &model.Endpoint{ID: "files.get", Method: "GET", Path: "/file", FileTypes: []string{"text/html"}, Simulable: true}
	const data = "<script>secret</script>"
	for _, status := range []int{http.StatusOK, http.StatusMultipleChoices, http.StatusConflict, http.StatusInternalServerError} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f := dovela.File{Name: "page.html", ContentType: "text/html", Data: []byte(data)}
			if err := dovela.ServeFile(w, r, http.StatusOK, status, nil, f, "text/html"); err != nil {
				t.Errorf("%d: %v", status, err)
			}
		})
		for name, run := range map[string]func() (*sim.Result, error){
			"trace": func() (*sim.Result, error) {
				return sim.Trace(context.Background(), h, ep, sim.Request{}, "192.0.2.1:1")
			},
			"simulate": func() (*sim.Result, error) {
				return sim.Run(context.Background(), h, func(ctx context.Context) (context.Context, func() error, error) {
					return ctx, func() error { return nil }, nil
				}, ep, sim.Request{})
			},
		} {
			res, err := run()
			if err != nil {
				t.Fatalf("%s %d: %v", name, status, err)
			}
			if res.Status != status {
				t.Errorf("%s: status %d, want %d", name, res.Status, status)
			}
			if f := res.File; f == nil || f.Name != "page.html" || f.ContentType != "text/html" || f.Size != int64(len(data)) {
				t.Errorf("%s %d: file %+v", name, status, res.File)
			}
			if len(res.Body) != 0 || res.BodyJSON != "" || res.BodyText != "" {
				t.Errorf("%s %d: the bytes were kept: %+v", name, status, res)
			}
		}
	}
}

// An error of a file endpoint is a problem document, which has no
// Content-Disposition: it is shown as before, whatever its status.
func TestTraceFileEndpointProblem(t *testing.T) {
	ep := &model.Endpoint{ID: "files.get", Method: "GET", Path: "/file", FileTypes: []string{"text/csv"}, Simulable: true}
	for _, status := range []int{http.StatusNotFound, http.StatusConflict, http.StatusInternalServerError} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"code":"x"}`))
		})
		res, err := sim.Trace(context.Background(), h, ep, sim.Request{}, "192.0.2.1:1")
		if err != nil || res.File != nil || res.BodyJSON != `{"code":"x"}` {
			t.Errorf("%d: %+v %v", status, res, err)
		}
	}
}
