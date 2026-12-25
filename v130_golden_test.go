package dovela

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

// goldenV120 holds what v1.2.0 answered and logged for the requests of
// TestV130GoldenResponses. It was recorded with the code of the v1.2.0 tag
// (this file uses only names of that release) and is never recorded again:
// a difference means that an application with the settings of v1.2.0 sees a
// change.
const goldenV120 = "testdata/v130/golden_v120.txt"

// TestV130GoldenResponses replays requests through the middleware of servers
// that set nothing new, and compares every status, header, body and log
// line with what v1.2.0 gave.
func TestV130GoldenResponses(t *testing.T) {
	// Each server answers the groups of requests that its options can
	// change, each group on a server of its own: few enough requests to
	// stay under the rate limit of the defaults.
	const basic, origins, forwarding = "basic", "origins", "forwarding"
	servers := []struct {
		name   string
		opts   []Option
		groups []string
	}{
		{"default", nil, []string{basic, origins, forwarding}},
		{"cors", []Option{withCORS("https://app.example.com", "https://admin.example.com:8443")}, []string{origins}},
		{"cors any", []Option{withCORS("*")}, []string{origins}},
		{"proxy", []Option{withTrustedProxies("192.0.2.0/24")}, []string{forwarding}},
		{"other proxy", []Option{withTrustedProxies("10.0.0.0/8")}, []string{forwarding}},
		{"spanish", []Option{withLanguage("es")}, []string{basic}},
	}
	key := map[string]string{"X-API-Key": testKey}
	with := func(base map[string]string, more ...string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i+1 < len(more); i += 2 {
			out[more[i]] = more[i+1]
		}
		return out
	}
	preflight := func(origin string, more ...string) map[string]string {
		return with(map[string]string{"Origin": origin, "Access-Control-Request-Method": "GET", "Access-Control-Request-Headers": "x-api-key"}, more...)
	}
	type request struct {
		method, target string
		header         map[string]string
	}
	requests := map[string][]request{basic: {
		{"GET", "/items", nil},
		{"HEAD", "/items", nil},
		{"GET", "/items/1", key},
		{"GET", "/items/json", key},
		{"GET", "/items/1", nil},
		{"GET", "/items/1", map[string]string{"X-API-Key": "wrong"}},
		{"GET", "/items/1", map[string]string{"Authorization": "Bearer nothing"}},
		{"GET", "/items/9", key},
		{"GET", "/items/9", with(key, "Accept-Language", "es")},
		{"GET", "/items/boom", key},
		{"GET", "/items/panic", key},
		{"GET", "/nowhere", nil},
		{"POST", "/items", nil},
		{"DELETE", "/items/1", key},
		{"GET", "/healthz", nil},
		{"GET", "/readyz", nil},
		{"GET", "/openapi.json", nil},
		{"GET", "/docs", nil},
	}, origins: {
		{"GET", "/items", map[string]string{"Origin": "https://app.example.com"}},
		{"GET", "/items", map[string]string{"Origin": "https://admin.example.com:8443"}},
		{"GET", "/items", map[string]string{"Origin": "https://admin.example.com"}},
		{"GET", "/items", map[string]string{"Origin": "https://shop.app.example.com"}},
		{"GET", "/items", map[string]string{"Origin": "https://APP.example.com"}},
		{"GET", "/items", map[string]string{"Origin": "http://app.example.com"}},
		{"GET", "/items", map[string]string{"Origin": "https://app.example.com.evil.test"}},
		{"GET", "/items", map[string]string{"Origin": "null"}},
		{"GET", "/items/1", with(key, "Origin", "https://app.example.com")},
		{"GET", "/items/9", with(key, "Origin", "https://evil.test")},
		{"OPTIONS", "/items", preflight("https://app.example.com")},
		{"OPTIONS", "/items/1", preflight("https://admin.example.com:8443")},
		{"OPTIONS", "/items", preflight("https://evil.test")},
		{"OPTIONS", "/items", preflight("https://shop.app.example.com")},
		{"OPTIONS", "/items", preflight("https://app.example.com", "Access-Control-Request-Private-Network", "true")},
		{"OPTIONS", "/items", preflight("https://evil.test", "Access-Control-Request-Private-Network", "true")},
		{"OPTIONS", "/nowhere", preflight("https://app.example.com")},
		{"OPTIONS", "/items", nil},
	}, forwarding: {
		// The peer of every request is 192.0.2.1.
		{"GET", "/items", map[string]string{"X-Forwarded-For": "203.0.113.7"}},
		{"GET", "/items", map[string]string{"X-Forwarded-For": "198.51.100.1, 203.0.113.7, 192.0.2.9"}},
		{"GET", "/items", map[string]string{"X-Forwarded-For": "not an address"}},
		{"GET", "/items", map[string]string{"X-Real-IP": "203.0.113.8"}},
		{"GET", "/items", map[string]string{"Forwarded": "for=203.0.113.9;proto=https"}},
		{"GET", "/items", map[string]string{"X-Forwarded-For": "203.0.113.7", "X-Real-IP": "203.0.113.8", "Forwarded": "for=203.0.113.9", "X-Forwarded-Proto": "https"}},
		{"GET", "/items/1", with(key, "X-Forwarded-For", "203.0.113.7", "X-Forwarded-Proto", "https")},
		{"GET", "/docs", map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-For": "203.0.113.7"}},
	}}

	var out strings.Builder
	for _, sv := range servers {
		for _, group := range sv.groups {
			var logs strings.Builder
			h := newServer(t, append([]Option{WithLogger(jsonLogger(&logs))}, sv.opts...)...)
			fmt.Fprintf(&out, "=== server: %s, requests: %s\n", sv.name, group)
			goldenLogs(&out, &logs)
			for i, rq := range requests[group] {
				header := with(rq.header, "X-Request-Id", fmt.Sprintf("golden-%d", i))
				names := make([]string, 0, len(header))
				for k := range header {
					names = append(names, k)
				}
				sort.Strings(names)
				fmt.Fprintf(&out, "--- %s %s\n", rq.method, rq.target)
				for _, k := range names {
					v := header[k]
					if v == testKey {
						v = "(the key of the tests)"
					}
					fmt.Fprintf(&out, "> %s: %s\n", k, v)
				}
				w := do(h, rq.method, rq.target, header)
				fmt.Fprintf(&out, "< %d\n", w.Code)
				names = names[:0]
				for k := range w.Header() {
					names = append(names, k)
				}
				sort.Strings(names)
				for _, k := range names {
					for _, v := range w.Header()[k] {
						fmt.Fprintf(&out, "< %s: %s\n", k, v)
					}
				}
				body := w.Body.String()
				if len(body) > 600 {
					// The pages of the docs and the OpenAPI document: their
					// size and their start are enough here.
					body = fmt.Sprintf("%s... (%d bytes)", body[:200], len(body))
				}
				fmt.Fprintf(&out, "%s\n", strings.TrimRight(body, "\n"))
				if w.Code == 429 {
					t.Fatalf("%s %s: stopped by the rate limit", rq.method, rq.target)
				}
				goldenLogs(&out, &logs)
			}
		}
	}

	got := out.String()
	if os.Getenv("DOVELA_RECORD_V120") != "" {
		if err := os.MkdirAll("testdata/v130", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenV120, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	file, err := os.ReadFile(goldenV120)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(string(file), "\r\n", "\n")
	if got == want {
		return
	}
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range g {
		if i >= len(w) || g[i] != w[i] {
			from := max(0, i-12)
			was := "(nothing)"
			if i < len(w) {
				was = w[i]
			}
			t.Fatalf("line %d differs from v1.2.0\n got: %s\nwant: %s\ncontext:\n%s", i+1, g[i], was, strings.Join(g[from:i+1], "\n"))
		}
	}
	t.Fatalf("%d lines, v1.2.0 gave %d", len(g), len(w))
}

// goldenLogs moves the log lines written so far into out, without the
// values that differ between two runs.
func goldenLogs(out, logs *strings.Builder) {
	for _, line := range strings.Split(logs.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		for _, volatile := range []string{"time", "duration_ms", "stack"} {
			if _, ok := m[volatile]; ok {
				m[volatile] = "..."
			}
		}
		text, _ := json.Marshal(m)
		fmt.Fprintf(out, "log %s\n", text)
	}
	logs.Reset()
}
