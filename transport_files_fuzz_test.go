package dovela

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/respond"
)

// FuzzInvokeUpload gives Invoke an upload with any name and media type, as a
// gRPC client or a message can: nothing panics, the handler gets the name
// cleaned and bounded, and a type that is not a declared one is refused.
func FuzzInvokeUpload(f *testing.F) {
	for _, s := range []string{"a.csv", "", "../../etc/passwd", `C:\x\y.csv`, "informe año.csv", "a\r\nX-Api-Key: k", strings.Repeat("n", 3000) + ".csv",
		`"; filename="b`, "a%00b", "\xff\xfe", " . ", "text/csv", "text/csv; charset=utf-8", "text/plain;a=\"b\"", "TEXT/CSV", "text/html", ";", "a/b; c"} {
		f.Add(s, s)
	}
	fuzzUploadOnce.Do(func() { fuzzUploadOnce.app = transferApp(f) })
	a := fuzzUploadOnce.app
	f.Fuzz(func(t *testing.T, name, contentType string) {
		res := a.put(context.Background(), Call{Upload: &Upload{Name: name, ContentType: contentType, Data: []byte("x")}})
		switch res.Status {
		case 200:
			var u uploaded
			if err := json.Unmarshal(res.Body, &u); err != nil {
				t.Fatalf("%q: %s", name, res.Body)
			}
			tail := name
			if len(tail) > maxInvokedUploadName {
				tail = tail[len(tail)-maxInvokedUploadName:]
			}
			if want := respond.FileName(tail); u.Name != want || len(u.Name) > 255 {
				t.Fatalf("name %q reached the handler as %q, want %q", name, u.Name, want)
			}
			if !strings.HasPrefix(strings.ToLower(u.Type), "text/csv") && !strings.HasPrefix(strings.ToLower(u.Type), "text/plain") {
				t.Fatalf("type %q accepted as %q", contentType, u.Type)
			}
		case 415:
		default:
			t.Fatalf("name %q, type %q: %d %s", name, contentType, res.Status, res.Body)
		}
	})
}
