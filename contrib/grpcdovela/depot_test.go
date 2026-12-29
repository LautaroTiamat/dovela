package grpcdovela

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

// depotManifest is an application whose first operations are the ones that
// v1.2.0 leaves out of the contract (a file, an upload, a stream of events,
// an upload answered with a file, a JSON body answered with a file), followed
// by unary operations whose named types are called like the messages that
// those operations would get: ReportsExportResponse, ReportsImportRequest,
// ReportsImportRequestBody, ReportsWatchEvent, ReportsExportRequest.
const depotManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Depot", "version": "1.4.0", "description": "Keeps reports.", "module": "example.com/depot"},
  "security": {"api_key_header": "X-API-Key"},
  "schemas": [
    {"name": "Report", "type": "object", "description": "A report.", "properties": [
      {"name": "name", "schema": {"type": "string"}},
      {"name": "type", "schema": {"type": "string"}},
      {"name": "rows", "schema": {"type": "integer", "format": "int64"}},
      {"name": "size", "schema": {"type": "integer", "format": "int64"}},
      {"name": "tenant", "schema": {"type": "string"}},
      {"name": "dry", "schema": {"type": "boolean"}}
    ]},
    {"name": "ReportsExportResponse", "type": "object", "properties": [{"name": "n", "schema": {"type": "integer", "format": "int64"}}]},
    {"name": "ReportsExportRequest", "type": "object", "properties": [{"name": "e", "schema": {"type": "string"}}]},
    {"name": "ReportsImportRequest", "type": "object", "properties": [{"name": "m", "schema": {"type": "string"}}]},
    {"name": "ReportsImportRequestBody", "type": "object", "properties": [{"name": "b", "schema": {"type": "boolean"}}]},
    {"name": "ReportsWatchEvent", "type": "object", "properties": [{"name": "w", "schema": {"type": "number", "format": "double"}}]}
  ],
  "endpoints": [
    {"id": "reports.export", "method": "GET", "path": "/reports/{id}/export", "summary": "Exports a report.", "description": "As a file.", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true},
                {"name": "size", "in": "query", "field": "Size", "schema": {"type": "integer", "format": "int64"}}],
     "file_types": ["text/csv", "application/pdf"],
     "responses": [{"status": 200, "description": "The file.", "headers": [{"name": "ETag"}]}]},
    {"id": "reports.import", "method": "POST", "path": "/reports/import", "summary": "Imports a report.", "security": "apikey", "status": 200,
     "params": [{"name": "dry", "in": "query", "field": "Dry", "schema": {"type": "boolean"}},
                {"name": "X-Tenant", "in": "header", "field": "Tenant", "schema": {"type": "string"}, "description": "The tenant."}],
     "upload_types": ["text/csv", "text/plain"],
     "output": {"name": "Report", "go_type": "depot.Report", "schema": {"ref": "Report"}}},
    {"id": "reports.watch", "method": "GET", "path": "/reports/events", "summary": "Follows the reports.", "security": "none", "status": 200, "stream": true,
     "output": {"name": "Report", "go_type": "depot.Report", "schema": {"ref": "Report"}}},
    {"id": "reports.convert", "method": "POST", "path": "/reports/convert", "summary": "Converts a report.", "security": "none", "status": 200, "deprecated": true,
     "upload_types": ["text/csv"], "file_types": ["application/pdf"]},
    {"id": "reports.render", "method": "POST", "path": "/reports/render", "summary": "Renders a report.", "security": "none", "status": 200,
     "body": {"name": "Report", "go_type": "depot.Report", "schema": {"ref": "Report"}},
     "file_types": ["application/pdf"]},
    {"id": "reports.get", "method": "GET", "path": "/reports/{id}", "summary": "Returns a report.", "security": "none", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}],
     "output": {"name": "ReportsExportResponse", "go_type": "depot.ReportsExportResponse", "schema": {"ref": "ReportsExportResponse"}}},
    {"id": "reports.put", "method": "PUT", "path": "/reports/{id}", "summary": "Replaces a report.", "security": "none", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}],
     "body": {"name": "ReportsImportRequest", "go_type": "depot.ReportsImportRequest", "schema": {"ref": "ReportsImportRequest"}},
     "output": {"name": "ReportsImportRequestBody", "go_type": "depot.ReportsImportRequestBody", "schema": {"ref": "ReportsImportRequestBody"}}},
    {"id": "reports.last", "method": "GET", "path": "/reports/last", "summary": "Returns the last event.", "security": "none", "status": 200,
     "output": {"name": "ReportsWatchEvent", "go_type": "depot.ReportsWatchEvent", "schema": {"ref": "ReportsWatchEvent"}}},
    {"id": "reports.find", "method": "POST", "path": "/reports/find", "summary": "Finds reports.", "security": "none", "status": 200,
     "body": {"name": "ReportsExportRequest", "go_type": "depot.ReportsExportRequest", "schema": {"ref": "ReportsExportRequest"}},
     "output": {"go_type": "[]depot.Report", "schema": {"type": "array", "items": {"ref": "Report"}}}}
  ]
}`

// depot is the application of depotManifest. Its file operations answer what
// file says, and its upload operations tell what they got.
type depot struct {
	// file is what reports.export answers; nil answers a CSV of the size asked.
	file func(r *http.Request) (status int, header http.Header, f dovela.File, err error)
	// runs counts the handlers that ran past their input.
	runs atomic.Int64
}

func (d *depot) routes() []dovela.Route {
	writeJSON := func(w http.ResponseWriter, status int, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, err = w.Write(b)
		return err
	}
	return []dovela.Route{
		{ID: "reports.export", Method: "GET", Path: "/reports/{id}/export", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			d.runs.Add(1)
			if d.file != nil {
				status, header, f, err := d.file(r)
				if err != nil {
					return err
				}
				return dovela.ServeFile(w, r, 200, status, header, f, "text/csv", "application/pdf")
			}
			size, _ := strconv.Atoi(r.URL.Query().Get("size"))
			return dovela.ServeFile(w, r, 200, 0, nil, dovela.File{Name: r.PathValue("id") + ".csv", ContentType: "text/csv; charset=utf-8", Data: pattern(size)},
				"text/csv", "application/pdf")
		}},
		{ID: "reports.import", Method: "POST", Path: "/reports/import", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			var up dovela.Upload
			if err := dovela.ReadUpload(r, &up, "text/csv", "text/plain"); err != nil {
				return err
			}
			d.runs.Add(1)
			if bytes.HasPrefix(up.Data, []byte("refuse")) {
				return fault.Conflict("report_exists", "The report exists.").WithExtension("legacy_code", "17")
			}
			if !bytes.Equal(up.Data, pattern(len(up.Data))) && !bytes.HasPrefix(up.Data, []byte("id")) {
				return fault.Invalid("invalid_input", "The file is not the one that was sent.")
			}
			return writeJSON(w, 200, map[string]any{"name": up.Name, "type": up.ContentType, "rows": bytes.Count(up.Data, []byte("\n")), "size": len(up.Data),
				"tenant": r.Header.Get("X-Tenant"), "dry": r.URL.Query().Get("dry") == "true"})
		}},
		{ID: "reports.watch", Method: "GET", Path: "/reports/events", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return fault.NotImplemented("no_events", "The fixture sends no events.")
		}},
		{ID: "reports.convert", Method: "POST", Path: "/reports/convert", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			var up dovela.Upload
			if err := dovela.ReadUpload(r, &up, "text/csv"); err != nil {
				return err
			}
			d.runs.Add(1)
			return dovela.ServeFile(w, r, 200, 0, nil, dovela.File{Name: strings.TrimSuffix(up.Name, ".csv") + ".pdf", ContentType: "application/pdf", Data: bytes.ToUpper(up.Data)}, "application/pdf")
		}},
		{ID: "reports.render", Method: "POST", Path: "/reports/render", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return err
			}
			var in struct {
				Name string `json:"name"`
				Rows int    `json:"rows"`
			}
			if err := json.Unmarshal(b, &in); err != nil {
				return fault.Invalid("invalid_body", "The body is not JSON.")
			}
			d.runs.Add(1)
			return dovela.ServeFile(w, r, 200, 0, nil, dovela.File{Name: in.Name + ".pdf", ContentType: "application/pdf", Data: pattern(in.Rows)}, "application/pdf")
		}},
		{ID: "reports.get", Method: "GET", Path: "/reports/{id}", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return writeJSON(w, 200, map[string]any{"n": 7})
		}},
		{ID: "reports.put", Method: "PUT", Path: "/reports/{id}", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return writeJSON(w, 200, map[string]any{"b": true})
		}},
		{ID: "reports.last", Method: "GET", Path: "/reports/last", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return writeJSON(w, 200, map[string]any{"w": 1.5})
		}},
		{ID: "reports.find", Method: "POST", Path: "/reports/find", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return writeJSON(w, 200, []map[string]any{{"name": "a"}})
		}},
	}
}

// pattern returns n bytes that tell their position: a part that is lost,
// repeated or out of order changes them.
func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + i>>8 + i>>16)
	}
	return b
}

// depotServer builds the application of depotManifest with settings s.
func depotServer(t testing.TB, d *depot, s dovela.Settings, opts ...dovela.Option) *dovela.Server {
	t.Helper()
	srv, err := dovela.New(dovela.App{Manifest: []byte(depotManifest), Routes: d.routes()},
		append(append(s.Options(), dovela.WithLogger(quiet())), opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}
