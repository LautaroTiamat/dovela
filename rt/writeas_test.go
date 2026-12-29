package rt

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The declared type costs no allocation over WriteResponse.
func TestWriteResponseAsAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are meaningless with -race")
	}
	body := map[string]int{"id": 1}
	count := func(f func(w http.ResponseWriter)) float64 {
		return testing.AllocsPerRun(200, func() { f(httptest.NewRecorder()) })
	}
	plain := count(func(w http.ResponseWriter) { _ = WriteResponse(w, 200, 0, nil, body) })
	as := count(func(w http.ResponseWriter) {
		_ = WriteResponseAs(w, "application/vnd.acme.book+json", 200, 0, nil, body)
	})
	if as > plain {
		t.Errorf("WriteResponseAs allocates %v times, WriteResponse %v", as, plain)
	}
}

func BenchmarkWriteResponseAs(b *testing.B) {
	body := map[string]int{"id": 1}
	b.Run("WriteResponse", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = WriteResponse(httptest.NewRecorder(), 200, 0, nil, body)
		}
	})
	b.Run("WriteResponseAs", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = WriteResponseAs(httptest.NewRecorder(), "application/vnd.acme.book+json", 200, 0, nil, body)
		}
	})
}
