package codegen_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The limits of an endpoint travel in the manifest alone: the generated Go
// code of an application is the same with and without them, and what
// differs in the manifest and in the OpenAPI document is the key of the
// limits (and the digest of the source, which the directive is part of).
func TestLimitsLeaveOutputAlone(t *testing.T) {
	t.Parallel()
	files := func(f testmod.Files) map[string][]byte {
		out := map[string][]byte{}
		for _, file := range generate(t, testmod.Write(t, f)).Files {
			out[file.Name] = file.Data
		}
		return out
	}
	// The directive takes the place of a line of the comment, so that the
	// lines of the source, which the manifest records, stay where they were.
	limited := testmod.Base()
	limited.Replace(t, "internal/rest/notes.go", "//\n//dovela:route GET /notes/{id}", "//dovela:timeout 2s write=3s\n//dovela:route GET /notes/{id}")
	plain, with := files(testmod.Base()), files(limited)
	if len(plain) != len(with) || len(plain) == 0 {
		t.Fatalf("%d files without limits and %d with them", len(plain), len(with))
	}
	const manifestFile, openAPIFile = "dovela.manifest.json", "dovela.openapi.json"
	for name, data := range plain {
		if name == manifestFile || name == openAPIFile {
			continue
		}
		if string(with[name]) != string(data) {
			t.Errorf("%s differs with a limit:\n%s\n\nwithout it:\n%s", name, with[name], data)
		}
	}
	decode := func(data []byte) map[string]any {
		t.Helper()
		var v map[string]any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	// The manifest: the limits of the endpoint, and the digest.
	a, b := decode(plain[manifestFile]), decode(with[manifestFile])
	ep := b["endpoints"].([]any)[0].(map[string]any)
	if got, want := ep["limits"], map[string]any{"timeout_ms": 2000.0, "write_timeout_ms": 3000.0}; !reflect.DeepEqual(got, want) {
		t.Errorf("the limits of the manifest are %v, want %v", got, want)
	}
	if _, ok := a["endpoints"].([]any)[0].(map[string]any)["limits"]; ok {
		t.Error("the manifest of an application without limits has the key")
	}
	if a["source_digest"] == b["source_digest"] || a["source_digest"] == nil {
		t.Errorf("the digests are %v and %v", a["source_digest"], b["source_digest"])
	}
	delete(ep, "limits")
	delete(a, "source_digest")
	delete(b, "source_digest")
	if !reflect.DeepEqual(a, b) {
		t.Errorf("the manifests differ in more than the limits: %s", differences("", a, b))
	}

	// The OpenAPI document: the extension of the operation.
	a, b = decode(plain[openAPIFile]), decode(with[openAPIFile])
	op := b["paths"].(map[string]any)["/notes/{id}"].(map[string]any)["get"].(map[string]any)
	if got, want := op["x-dovela-limits"], map[string]any{"timeout_ms": 2000.0, "write_timeout_ms": 3000.0}; !reflect.DeepEqual(got, want) {
		t.Errorf("x-dovela-limits is %v, want %v", got, want)
	}
	delete(op, "x-dovela-limits")
	if !reflect.DeepEqual(a, b) {
		t.Errorf("the OpenAPI documents differ in more than x-dovela-limits: %s", differences("", a, b))
	}
}

// differences lists where two decoded JSON values differ, by path.
func differences(path string, a, b any) []string {
	if reflect.DeepEqual(a, b) {
		return nil
	}
	var out []string
	switch x := a.(type) {
	case map[string]any:
		if y, ok := b.(map[string]any); ok {
			keys := map[string]bool{}
			for k := range x {
				keys[k] = true
			}
			for k := range y {
				keys[k] = true
			}
			for _, k := range slices.Sorted(maps.Keys(keys)) {
				out = append(out, differences(path+"/"+k, x[k], y[k])...)
			}
			return out
		}
	case []any:
		if y, ok := b.([]any); ok && len(x) == len(y) {
			for i := range x {
				out = append(out, differences(fmt.Sprintf("%s/%d", path, i), x[i], y[i])...)
			}
			return out
		}
	}
	return []string{fmt.Sprintf("%s: %v and %v", path, a, b)}
}
