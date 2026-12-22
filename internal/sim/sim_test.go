package sim

import (
	"reflect"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

func TestWarnings(t *testing.T) {
	withTables := &model.Endpoint{Flow: []model.Step{{Tables: []model.TableAccess{{Table: "products"}}}}}
	noTables := &model.Endpoint{}
	rejected := []trace.SpanData{{Layer: trace.LayerInbound}}
	reachedStore := []trace.SpanData{{Layer: trace.LayerInbound}, {Layer: trace.LayerApplication}, {Layer: trace.LayerOutbound}}

	cases := []struct {
		name      string
		ep        *model.Endpoint
		spans     []trace.SpanData
		queries   int
		truncated bool
		want      []string
	}{
		{"rejected before the database", withTables, rejected, 0, false, nil},
		{"reached the store without SQL", withTables, reachedStore, 0, false, []string{WarnNoSQL}},
		{"reached the store with SQL", withTables, reachedStore, 2, false, nil},
		{"endpoint without tables", noTables, reachedStore, 0, false, nil},
		{"truncated", withTables, reachedStore, 3, true, []string{WarnTruncated}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := warnings(c.ep, c.spans, c.queries, c.truncated); !reflect.DeepEqual(got, c.want) {
				t.Errorf("warnings = %q, want %q", got, c.want)
			}
		})
	}
}

// Executed requests cannot smuggle connection headers, cookies, or a client
// address of their choosing.
func TestAllowedHeader(t *testing.T) {
	for _, h := range []string{"Host", "cookie", "X-Forwarded-For", "x-real-ip", "Forwarded", "Transfer-Encoding"} {
		if allowedHeader(h) {
			t.Errorf("%s is allowed", h)
		}
	}
	for _, h := range []string{"X-API-Key", "Accept-Language", "If-None-Match"} {
		if !allowedHeader(h) {
			t.Errorf("%s is refused", h)
		}
	}
}

func TestBuildURLExactSlash(t *testing.T) {
	u, err := buildURL(&model.Endpoint{Path: "/books/{$}"}, Request{})
	if err != nil || u != "http://dovela.simulation/books/" {
		t.Errorf("%s %v", u, err)
	}
}
