package openapi

import "testing"

// A 501 without a description of its own says what it means, unlike the
// other server errors.
func TestStatusText(t *testing.T) {
	for code, want := range map[int]string{200: "Success.", 304: "Not Modified.", 404: "Client error.", 500: "Server error.", 501: "Not implemented.", 503: "Server error."} {
		if got := statusText(code); got != want {
			t.Errorf("statusText(%d) = %q, want %q", code, got, want)
		}
	}
}
