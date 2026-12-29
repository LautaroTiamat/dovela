package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The limits of an endpoint survive the manifest, and an endpoint without
// them writes no key: the manifest of an application that declares none is
// the one it always was.
func TestLimitsInManifest(t *testing.T) {
	plain, err := json.Marshal(Endpoint{ID: "books.list"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "limits") {
		t.Errorf("an endpoint without limits writes %s", plain)
	}
	if b, _ := json.Marshal(Limits{}); string(b) != "{}" {
		t.Errorf("empty limits write %s", b)
	}
	if b, _ := json.Marshal(Limits{TimeoutMS: 2000}); string(b) != `{"timeout_ms":2000}` {
		t.Errorf("one limit writes %s", b)
	}

	in := Endpoint{ID: "books.import", Limits: &Limits{
		TimeoutMS: 600_000, ReadTimeoutMS: 300_000, WriteTimeoutMS: 660_000, MaxBodyBytes: 200 << 20,
		RateLimits: []RateLimit{{Requests: 5, WindowSeconds: 60, Burst: 10, By: RateByIP}},
	}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	const want = `"limits":{"timeout_ms":600000,"read_timeout_ms":300000,"write_timeout_ms":660000,"max_body_bytes":209715200,"rate_limits":[{"requests":5,"window_seconds":60,"burst":10,"by":"ip"}]}`
	if !strings.Contains(string(b), want) {
		t.Errorf("the manifest has %s, want %s in it", b, want)
	}
	m, err := Decode([]byte(`{"schema": 1, "endpoints": [` + string(b) + `, {"id": "books.list"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Endpoints[0].Limits; !reflect.DeepEqual(got, in.Limits) {
		t.Errorf("decoded %+v, want %+v", got, in.Limits)
	}
	if m.Endpoints[1].Limits != nil {
		t.Error("an endpoint without the key has limits")
	}
}

func TestShapeOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		ep   Endpoint
		want EndpointShape
		most int64
		kind string
	}{
		{"public GET", Endpoint{Security: SecurityNone}, EndpointShape{}, MaxEndpointJSONBody, "JSON body"},
		{"secured GET", Endpoint{Security: SecurityAPIKey}, EndpointShape{Secured: true}, MaxEndpointJSONBody, "JSON body"},
		{"both schemes", Endpoint{Security: SecurityAPIKey + " " + SecurityBearer}, EndpointShape{Secured: true}, MaxEndpointJSONBody, "JSON body"},
		{"JSON body", Endpoint{Security: SecurityBearer, Body: &TypeRef{Name: "Note"}}, EndpointShape{HasBody: true, Secured: true}, MaxEndpointJSONBody, "JSON body"},
		{"upload", Endpoint{Security: SecurityNone, UploadTypes: []string{"text/csv"}}, EndpointShape{HasBody: true, Upload: true}, MaxEndpointBody, "dovela.Upload"},
		{"stream", Endpoint{Security: SecurityNone, Stream: true}, EndpointShape{Events: true}, MaxEndpointJSONBody, "JSON body"},
		{"stream with a body", Endpoint{Security: SecurityNone, Stream: true, Body: &TypeRef{Name: "Query"}}, EndpointShape{HasBody: true, Events: true}, MaxEndpointJSONBody, "JSON body"},
		{"WebSocket", Endpoint{Security: SecurityAPIKey, Stream: true, Message: &TypeRef{Name: "Msg"}}, EndpointShape{Events: true, Secured: true}, MaxEndpointJSONBody, "JSON body"},
	} {
		got := ShapeOf(&tc.ep)
		if got != tc.want {
			t.Errorf("%s: shape %+v, want %+v", tc.name, got, tc.want)
		}
		if most, kind := got.MaxBody(); most != tc.most || kind != tc.kind {
			t.Errorf("%s: the largest body is %d (%s), want %d (%s)", tc.name, most, kind, tc.most, tc.kind)
		}
	}
}

func TestLimitsValid(t *testing.T) {
	var (
		plain   = EndpointShape{Secured: true}
		body    = EndpointShape{HasBody: true, Secured: true}
		upload  = EndpointShape{HasBody: true, Upload: true, Secured: true}
		public  = EndpointShape{HasBody: true}
		events  = EndpointShape{Events: true, Secured: true}
		posted  = EndpointShape{HasBody: true, Events: true, Secured: true}
		hour    = int64(3_600_000)
		rate    = func(r RateLimit) *Limits { return &Limits{RateLimits: []RateLimit{r}} }
		perMin  = RateLimit{Requests: 5, WindowSeconds: 60, Burst: 5, By: RateByIP}
		perCall = RateLimit{Requests: 10, WindowSeconds: 3600, Burst: 2, By: RateByCaller}
	)
	for _, tc := range []struct {
		name  string
		l     *Limits
		shape EndpointShape
		want  string // part of the error; "" when valid
	}{
		{"none", nil, plain, ""},
		{"empty", &Limits{}, plain, ""},
		{"timeout", &Limits{TimeoutMS: 1}, plain, ""},
		{"an hour", &Limits{TimeoutMS: hour}, plain, ""},
		{"read equal", &Limits{TimeoutMS: 2000, ReadTimeoutMS: 2000}, body, ""},
		{"read and write", &Limits{TimeoutMS: 2000, ReadTimeoutMS: 1000, WriteTimeoutMS: 2001}, body, ""},
		{"write at the bound", &Limits{TimeoutMS: hour - 1, WriteTimeoutMS: hour}, plain, ""},
		{"body", &Limits{MaxBodyBytes: 1}, body, ""},
		{"largest JSON", &Limits{MaxBodyBytes: MaxEndpointJSONBody}, body, ""},
		{"largest upload", &Limits{MaxBodyBytes: MaxEndpointBody}, upload, ""},
		{"body of a stream", &Limits{MaxBodyBytes: 4096}, posted, ""},
		{"rate by address", rate(perMin), public, ""},
		{"both rates", &Limits{RateLimits: []RateLimit{perMin, perCall}}, body, ""},
		{"a day to refill", rate(RateLimit{Requests: 1, WindowSeconds: 3600, Burst: 24, By: RateByIP}), public, ""},

		{"negative timeout", &Limits{TimeoutMS: -1}, plain, "timeout_ms -1 is out of range"},
		{"over an hour", &Limits{TimeoutMS: hour + 1}, plain, "timeout_ms 3600001 is out of range"},
		{"negative read", &Limits{TimeoutMS: 5, ReadTimeoutMS: -1}, body, "read_timeout_ms -1 is out of range"},
		{"write over an hour", &Limits{TimeoutMS: 5, WriteTimeoutMS: hour + 1}, plain, "write_timeout_ms 3600001 is out of range"},
		{"read alone", &Limits{ReadTimeoutMS: 5}, body, "without timeout_ms"},
		{"write alone", &Limits{WriteTimeoutMS: 5}, plain, "without timeout_ms"},
		{"timeout on a stream", &Limits{TimeoutMS: 5}, events, "event stream or a WebSocket"},
		{"read over the timeout", &Limits{TimeoutMS: 5, ReadTimeoutMS: 6}, body, "read_timeout_ms (6) is longer than timeout_ms (5)"},
		{"write equal", &Limits{TimeoutMS: 5, WriteTimeoutMS: 5}, plain, "write_timeout_ms (5) must be longer than timeout_ms (5)"},
		{"read without a body", &Limits{TimeoutMS: 5, ReadTimeoutMS: 5}, plain, "read_timeout_ms on an endpoint that reads no body"},
		{"body without a body", &Limits{MaxBodyBytes: 5}, plain, "max_body_bytes on an endpoint that reads no body"},
		{"negative body", &Limits{MaxBodyBytes: -1}, body, "max_body_bytes -1 is out of range"},
		{"JSON over its bound", &Limits{MaxBodyBytes: MaxEndpointJSONBody + 1}, body, "for a JSON body"},
		{"upload over its bound", &Limits{MaxBodyBytes: MaxEndpointBody + 1}, upload, "for a dovela.Upload"},
		{"unknown by", rate(RateLimit{Requests: 5, WindowSeconds: 60, Burst: 5, By: "tenant"}), body, `by "tenant", which this runtime does not know`},
		{"no by", rate(RateLimit{Requests: 5, WindowSeconds: 60, Burst: 5}), body, "does not know"},
		{"two by address", &Limits{RateLimits: []RateLimit{perMin, perMin}}, body, "two rate limits by ip"},
		{"caller on a public endpoint", rate(perCall), public, "by caller on a public endpoint"},
		{"no requests", rate(RateLimit{WindowSeconds: 60, Burst: 5, By: RateByIP}), body, "0 requests is out of range"},
		{"too many requests", rate(RateLimit{Requests: MaxRateRequests + 1, WindowSeconds: 1, Burst: 5, By: RateByIP}), body, "requests is out of range"},
		{"no burst", rate(RateLimit{Requests: 5, WindowSeconds: 60, By: RateByIP}), body, "burst 0 is out of range"},
		{"too large a burst", rate(RateLimit{Requests: 5, WindowSeconds: 1, Burst: MaxRateRequests + 1, By: RateByIP}), body, "is out of range"},
		{"odd window", rate(RateLimit{Requests: 5, WindowSeconds: 30, Burst: 5, By: RateByIP}), body, "the window is 1, 60 or 3600"},
		{"over a day to refill", rate(RateLimit{Requests: 1, WindowSeconds: 3600, Burst: 25, By: RateByIP}), body, "more than 24h to refill"},
	} {
		err := tc.l.Valid(tc.shape)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && err == nil:
			t.Errorf("%s: valid, want an error with %q", tc.name, tc.want)
		case tc.want != "" && !strings.Contains(err.Error(), tc.want):
			t.Errorf("%s: %q, want %q in it", tc.name, err, tc.want)
		}
	}
}
