package analyzer

import (
	"strings"
	"testing"
)

// required is a header input with the rule required, as the tag
// header:"name" validate:"required" gives it.
func required(name string, more ...ValidationRule) *InputField {
	return &InputField{Source: InHeader, Param: name, Rules: append([]ValidationRule{{Name: "required"}}, more...)}
}

// TestNoOriginProof: a required header proves where a request comes from
// only when a browser never sends it by itself, a page cannot set it without
// a preflight and no proxy adds it. Every name and prefix that the analyzer
// refuses is checked here, in the letter case of the specifications and in
// lower case.
func TestNoOriginProof(t *testing.T) {
	t.Parallel()
	refused := []string{
		// A page may set them without a preflight.
		"Accept", "Accept-Language", "Content-Language", "Content-Type", "Range",
		// The browser sets them, and a page cannot.
		"Accept-Charset", "Accept-Encoding", "Connection", "Content-Length", "Cookie", "Cookie2", "Date", "DNT",
		"Expect", "Host", "Keep-Alive", "Origin", "Referer", "Set-Cookie", "TE", "Trailer", "Transfer-Encoding",
		"Upgrade", "Via",
		"Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User", "Sec-CH-UA", "Sec-GPC", "Sec-Purpose", "Sec-WebSocket-Key",
		"Proxy-Authorization", "Proxy-Connection",
		"Access-Control-Request-Method", "Access-Control-Request-Headers",
		// The browser adds them by itself to a form post, a navigation or a ping.
		"User-Agent", "Upgrade-Insecure-Requests", "Cache-Control", "Pragma", "Priority", "Save-Data", "DPR", "Width",
		"Viewport-Width", "Device-Memory", "Downlink", "ECT", "RTT", "If-Modified-Since", "If-None-Match", "If-Match",
		"If-Unmodified-Since", "If-Range", "Authorization", "Last-Event-ID", "Ping-From", "Ping-To",
		// Proxies add them.
		"Forwarded", "X-Real-IP", "X-Request-ID", "X-Correlation-ID", "True-Client-IP", "CDN-Loop", "Traceparent",
		"Tracestate", "Baggage", "B3", "X-Cloud-Trace-Context",
		"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-B3-TraceId", "X-B3-Sampled",
		"X-Amzn-Trace-Id", "X-Amz-Cf-Id", "X-Amz-Date", "CF-Connecting-IP", "CF-Ray", "CF-IPCountry",
	}
	if len(refused) < len(noOriginProof)+len(noOriginProofPrefixes) {
		t.Errorf("%d names are checked, and the tables hold %d names and %d prefixes", len(refused), len(noOriginProof), len(noOriginProofPrefixes))
	}
	covered := map[string]bool{}
	for _, name := range refused {
		for _, n := range []string{name, strings.ToLower(name), strings.ToUpper(name), " " + name + " "} {
			if provesOrigin(required(n)) {
				t.Errorf("a required %q counts as proof of the origin", n)
			}
		}
		lower := strings.ToLower(name)
		covered[lower] = true
		for _, p := range noOriginProofPrefixes {
			if strings.HasPrefix(lower, p) {
				covered[p] = true
			}
		}
	}
	for name := range noOriginProof {
		if !covered[name] {
			t.Errorf("the name %q of noOriginProof is not checked", name)
		}
		if name != strings.ToLower(name) {
			t.Errorf("the name %q of noOriginProof is not in lower case, so it never matches", name)
		}
	}
	for _, p := range noOriginProofPrefixes {
		if !covered[p] {
			t.Errorf("the prefix %q is not checked", p)
		}
	}

	// Headers of the application, which a page of another site cannot send
	// without a preflight.
	for _, name := range []string{"X-Requested-With", "x-requested-with", "X-CSRF-Token", "X-XSRF-Token", "App-Token", "X-App", "Secure-Token",
		"Acceptable", "Via-App", "Hosted", "X-Forwarded", "CFO-Token", "Second-Factor", "Proxy", "X-Api-Client", "Idempotency-Key"} {
		if !provesOrigin(required(name)) {
			t.Errorf("a required %q does not count as proof of the origin", name)
		}
	}
}

// TestProvesOrigin: what makes a header input a proof, field by field.
func TestProvesOrigin(t *testing.T) {
	t.Parallel()
	oneof := func(values string) ValidationRule { return ValidationRule{Name: "oneof", Arg: values} }
	for name, c := range map[string]struct {
		field *InputField
		want  bool
	}{
		"required custom header":            {required("X-Requested-With"), true},
		"with more rules":                   {required("X-Requested-With", oneof("app")), true},
		"optional":                          {&InputField{Source: InHeader, Param: "X-Requested-With", Rules: []ValidationRule{oneof("app")}}, false},
		"no rules":                          {&InputField{Source: InHeader, Param: "X-Requested-With"}, false},
		"with a default":                    {&InputField{Source: InHeader, Param: "X-Requested-With", Default: "app", Rules: []ValidationRule{{Name: "required"}}}, false},
		"a cookie of that name":             {&InputField{Source: InCookie, Param: "X-Requested-With", Rules: []ValidationRule{{Name: "required"}}}, false},
		"a query parameter of that name":    {&InputField{Source: InQuery, Param: "X-Requested-With", Rules: []ValidationRule{{Name: "required"}}}, false},
		"no name":                           {required(""), false},
		"fetch site, same-origin":           {required("Sec-Fetch-Site", oneof("same-origin")), true},
		"fetch site, lower case":            {required("sec-fetch-site", oneof("same-origin")), true},
		"fetch site, same-origin and none":  {required("Sec-Fetch-Site", oneof("same-origin none")), true},
		"fetch site, none":                  {required("Sec-Fetch-Site", oneof("none")), true},
		"fetch site, same-site":             {required("Sec-Fetch-Site", oneof("same-origin same-site")), false},
		"fetch site, cross-site":            {required("Sec-Fetch-Site", oneof("cross-site same-origin")), false},
		"fetch site, upper-case value":      {required("Sec-Fetch-Site", oneof("Same-Origin")), false},
		"fetch site, any value":             {required("Sec-Fetch-Site"), false},
		"fetch site, another rule":          {required("Sec-Fetch-Site", ValidationRule{Name: "max", Arg: "20"}), false},
		"fetch site, empty oneof":           {required("Sec-Fetch-Site", oneof("")), false},
		"fetch site, optional":              {&InputField{Source: InHeader, Param: "Sec-Fetch-Site", Rules: []ValidationRule{oneof("same-origin")}}, false},
		"fetch site, with a default":        {&InputField{Source: InHeader, Param: "Sec-Fetch-Site", Default: "same-origin", Rules: []ValidationRule{{Name: "required"}, oneof("same-origin")}}, false},
		"another Sec- header, same-origin":  {required("Sec-Fetch-Mode", oneof("same-origin")), false},
		"a header that ends in the name":    {required("X-Sec-Fetch-Site", oneof("cross-site")), true},
		"a header of a proxy, by its start": {required("X-Amzn-Trace-Id"), false},
	} {
		if got := provesOrigin(c.field); got != c.want {
			t.Errorf("%s: provesOrigin = %v, want %v", name, got, c.want)
		}
	}
}
