package ui

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/LautaroTiamat/dovela/internal/asyncapi"
	"github.com/LautaroTiamat/dovela/internal/model"
)

// generateAsyncAPI builds the AsyncAPI document; tests replace it.
var generateAsyncAPI = asyncapi.Generate

// buildAsyncAPI returns the AsyncAPI document of the event streams and the
// WebSockets of m, or nil when m has none or the document could not be
// built. The document is documentation, built at startup from a manifest
// that may be of any generation or written by hand: nothing that goes wrong
// with it, a panic included, may stop the service, so it is logged and the
// docs go without the document.
func buildAsyncAPI(m *model.Manifest, log *slog.Logger) (doc []byte) {
	if !asyncapi.Has(m) {
		return nil
	}
	const failed = "dovela: the AsyncAPI document could not be built; it is not served"
	defer func() {
		if v := recover(); v != nil {
			log.Warn(failed, "error", fmt.Sprint(v))
			doc = nil
		}
	}()
	doc, err := generateAsyncAPI(m)
	if err != nil {
		log.Warn(failed, "error", err)
		return nil
	}
	return doc
}

// asyncAPI serves the AsyncAPI document as openAPI serves the OpenAPI one.
// Without a document the path does not exist, as before there was one.
func (d *docs) asyncAPI(w http.ResponseWriter, r *http.Request, _ *session) {
	if d.asyncapi == nil {
		d.notFound(w, r)
		return
	}
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", `attachment; filename="asyncapi.json"`)
	}
	d.write(w, r, http.StatusOK, "application/json; charset=utf-8", d.asyncapi)
}
