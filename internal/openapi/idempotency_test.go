package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// An endpoint that accepts Idempotency-Key gets the header once, even when
// it binds or documents the same headers itself, in any letter case.
func TestOpenAPIIdempotencyKeyOnce(t *testing.T) {
	m := &model.Manifest{App: model.AppInfo{Name: "Keys", Version: "1"}, Endpoints: []model.Endpoint{{
		ID: "orders.create", Method: "POST", Path: "/orders", Summary: "Creates.", Tag: "Orders", Security: "none", Status: 201,
		IdempotencyKey: true,
		Params:         []model.Param{{Name: "idempotency-key", In: "header", Field: "Key", Schema: model.Schema{Type: "string"}}},
		Responses: []model.Reply{
			{Status: 201, Description: "Created.", Headers: []model.Header{{Name: "idempotent-replayed", Description: "Own."}}},
			{Status: 409, Description: "Conflict.", Problem: true, Codes: []string{"idempotency_in_progress", "order_locked"}},
			{Status: 422, Description: "Reused.", Problem: true, Codes: []string{"idempotency_key_reused"}},
			{Status: 503, Description: "Unavailable.", Problem: true, Codes: []string{"dependency_unavailable"}},
		},
	}}}
	raw, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct{ Name string }
			Responses  map[string]struct {
				Headers map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	op := doc.Paths["/orders"]["post"]
	if len(op.Parameters) != 1 || op.Parameters[0].Name != "idempotency-key" {
		t.Errorf("parameters %+v", op.Parameters)
	}
	if h := op.Responses["201"].Headers; len(h) != 1 {
		t.Errorf("201 headers %v", h)
	}
	if h := op.Responses["409"].Headers; len(h) != 2 || h["Retry-After"] == nil || h["Idempotent-Replayed"] == nil {
		t.Errorf("409 headers %v", h)
	}
	// A response of errors answered before the key is claimed is never a
	// replay.
	if h := op.Responses["422"].Headers; len(h) != 0 {
		t.Errorf("422 headers %v", h)
	}
	if h := op.Responses["503"].Headers; len(h) != 0 {
		t.Errorf("503 headers %v", h)
	}
}
