package grpcdovela

import (
	"net/http"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
)

// An operation that answers with a file is left out of the contract, as a
// stream is: the contract and the .proto are those of the application
// without it.
func TestFileOperationsNotPublished(t *testing.T) {
	const watch = `    {"id": "items.watch",`
	withFile := strings.Replace(shopManifest, watch, `    {"id": "items.export", "method": "GET", "path": "/items/export", "summary": "Exports the items.", "security": "none", "status": 200,
     "file_types": ["text/csv"]},
`+watch, 1)
	if withFile == shopManifest {
		t.Fatal("the fixture changed")
	}
	routes := append(shopRoutes(), dovela.Route{ID: "items.export", Method: "GET", Path: "/items/export", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			return dovela.ServeFile(w, r, 200, 0, nil, dovela.File{ContentType: "text/csv"}, "text/csv")
		}})
	srv, err := dovela.New(dovela.App{Manifest: []byte(withFile), Routes: routes}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	if op, ok := srv.Operation("items.export"); !ok || len(op.FileTypes) != 1 {
		t.Fatalf("the operation: %+v", op)
	}
	got, err := Proto(srv, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	want, err := Proto(shopServer(t), Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if got != want || strings.Contains(got, "ItemsExport") {
		t.Errorf("the contract changed with a file operation:\n%s", got)
	}
}
