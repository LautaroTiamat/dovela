package asyncapi

import (
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The scopes of //dovela:anyscope are in the operation, apart from the ones
// that the endpoint requires, and only when it has them.
func TestOperationAnyScopes(t *testing.T) {
	o := newObj()
	operationSecurity(o, &model.Endpoint{Security: "bearer", Scopes: []string{"orders"}, AnyScopes: []string{"orders:read", "orders:admin"}})
	b, err := o.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"security":[{"$ref":"#/components/securitySchemes/bearer"}],"x-dovela-scopes":["orders"],"x-dovela-any-scopes":["orders:read","orders:admin"]}`; string(b) != want {
		t.Errorf("%s, want %s", b, want)
	}
}
