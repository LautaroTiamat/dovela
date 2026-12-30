package dovela

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/live"
)

// streamed are settings for a server with streams, changed by f.
func streamed(f func(h *HTTPSettings)) []Option {
	s := plainSettings()
	f(&s.HTTP)
	return s.Options()
}

func TestStreamSettings(t *testing.T) {
	for name, c := range map[string]struct {
		change func(h *HTTPSettings)
		want   streamSettings // of the three values
		err    string
	}{
		"none":    {func(*HTTPSettings) {}, streamSettings{recheck: 30 * time.Second, writeTimeout: 15 * time.Second, pending: 65536}, ""},
		"by hand": {func(h *HTTPSettings) { h.StreamRecheck, h.StreamWriteTimeout, h.StreamPendingBytes = 0, 0, 0 }, streamSettings{recheck: 30 * time.Second, writeTimeout: 15 * time.Second, pending: 65536}, ""},
		"lowest": {func(h *HTTPSettings) {
			h.StreamRecheck, h.StreamWriteTimeout, h.StreamPendingBytes = time.Second, time.Second, 4096
		}, streamSettings{recheck: time.Second, writeTimeout: time.Second, pending: 4096}, ""},
		"highest": {func(h *HTTPSettings) {
			h.StreamRecheck, h.StreamWriteTimeout, h.StreamPendingBytes = 5*time.Minute, 2*time.Minute, 1<<20
		}, streamSettings{recheck: 5 * time.Minute, writeTimeout: 2 * time.Minute, pending: 1 << 20}, ""},
		"recheck 6m":      {func(h *HTTPSettings) { h.StreamRecheck = 6 * time.Minute }, streamSettings{}, "HTTP_STREAM_RECHECK"},
		"recheck 1ms":     {func(h *HTTPSettings) { h.StreamRecheck = time.Millisecond }, streamSettings{}, "HTTP_STREAM_RECHECK"},
		"recheck -1s":     {func(h *HTTPSettings) { h.StreamRecheck = -time.Second }, streamSettings{}, "HTTP_STREAM_RECHECK"},
		"write 3m":        {func(h *HTTPSettings) { h.StreamWriteTimeout = 3 * time.Minute }, streamSettings{}, "HTTP_STREAM_WRITE_TIMEOUT"},
		"write -1s":       {func(h *HTTPSettings) { h.StreamWriteTimeout = -time.Second }, streamSettings{}, "HTTP_STREAM_WRITE_TIMEOUT"},
		"pending 4095":    {func(h *HTTPSettings) { h.StreamPendingBytes = 4095 }, streamSettings{}, "HTTP_STREAM_PENDING_BYTES"},
		"pending 1048577": {func(h *HTTPSettings) { h.StreamPendingBytes = 1<<20 + 1 }, streamSettings{}, "HTTP_STREAM_PENDING_BYTES"},
	} {
		s := plainSettings()
		c.change(&s.HTTP)
		st, err := resolve(s)
		if c.err != "" {
			if !containsLine(err, c.err) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil || st.streams.recheck != c.want.recheck || st.streams.writeTimeout != c.want.writeTimeout || st.streams.pending != c.want.pending {
			t.Errorf("%s: %+v %v", name, st.streams, err)
		}
	}
	for name, value := range map[string]string{"HTTP_STREAM_RECHECK": "6m", "HTTP_STREAM_WRITE_TIMEOUT": "3m", "HTTP_STREAM_PENDING_BYTES": "4095"} {
		t.Setenv(name, value)
		if _, err := LoadSettings(); !containsLine(err, name) {
			t.Errorf("%s=%s: %v", name, value, err)
		}
		t.Setenv(name, "")
	}
	t.Setenv("HTTP_STREAM_RECHECK", "10s")
	t.Setenv("HTTP_STREAM_WRITE_TIMEOUT", "1m")
	t.Setenv("HTTP_STREAM_PENDING_BYTES", "8192")
	if s, err := LoadSettings(); err != nil || s.HTTP.StreamRecheck != 10*time.Second || s.HTTP.StreamWriteTimeout != time.Minute || s.HTTP.StreamPendingBytes != 8192 {
		t.Errorf("%+v %v", s.HTTP, err)
	}
}

// A revoked credential ends its stream after the interval of the settings.
func TestStreamRecheckSetting(t *testing.T) {
	var revoked atomic.Bool
	srv, rec := streamServer(t, forever(1), append(streamed(func(h *HTTPSettings) { h.StreamRecheck = time.Second }),
		WithBearer(func(context.Context, string) (Principal, error) {
			if revoked.Load() {
				return Principal{}, errors.New("revoked")
			}
			return Principal{Subject: "ana"}, nil
		}))...)
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	_, r := open(t, ts.URL+"/items/secret", "Authorization", "Bearer x")
	block(t, r)
	revoked.Store(true)
	start := time.Now()
	if e := rec.reason(t); e.Reason != "credentials" || time.Since(start) > 5*time.Second {
		t.Errorf("%+v after %s", e, time.Since(start))
	}
}

// A client that does not read ends as slow after the time of the settings,
// and what waits for it stays within the bytes of the settings.
func TestStreamPendingSetting(t *testing.T) {
	const size = 1 << 10
	for name, pending := range map[string]int{"less": 8 << 10, "more": 256 << 10} {
		t.Run(name, func(t *testing.T) {
			var sent atomic.Int64
			srv, rec := streamServer(t, func(context.Context) (live.Events[item], error) {
				return func(yield func(live.Event[item], error) bool) {
					for yield(live.Event[item]{Data: item{Text: strings.Repeat("x", size)}}, nil) {
						sent.Add(1)
					}
				}, nil
			}, streamed(func(h *HTTPSettings) { h.StreamWriteTimeout, h.StreamPendingBytes = time.Second, pending })...)
			start := time.Now()
			// A sink that takes nothing: not even a buffer of the system.
			res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.watch"}, EventSink{
				Event: func(ctx context.Context, _ live.Event[json.RawMessage]) error { <-ctx.Done(); return ctx.Err() },
			})
			if err != nil || res.StreamEnd != "slow" {
				t.Fatalf("%+v %v", res, err)
			}
			if d := time.Since(start); d < 900*time.Millisecond || d > 10*time.Second {
				t.Errorf("slow after %s", d)
			}
			if e := rec.reason(t); e.Reason != "slow" {
				t.Errorf("%+v", e)
			}
			// What is being written, and what waits behind it.
			n := sent.Load() * (size + 20)
			if n > int64(2*(pending+2*size)) || n < int64(pending)-2*size {
				t.Errorf("%d bytes were taken, with %d that may wait", n, pending)
			}
		})
	}
}

func TestStreamCover(t *testing.T) {
	keepGoLimit(t)
	fakeCgroup(t, "", nil)
	set := func(pending, streams, conns int) func(h *HTTPSettings) {
		return func(h *HTTPSettings) { h.StreamPendingBytes, h.MaxStreams, h.MaxConnections = pending, streams, conns }
	}
	const none = `{"schema":1,"generator":"dovela test","app":{"name":"Items","version":"1.0.0","module":"example.com/items"},"endpoints":[]}`
	const events = `{"schema":1,"generator":"dovela test","app":{"name":"Items","version":"1.0.0","module":"example.com/items"},"endpoints":[
	  {"id":"items.watch","method":"GET","path":"/items/events","security":"none","status":200,"stream":true}]}`
	app := func(manifest string, limit int64, f func(h *HTTPSettings)) error {
		s := plainSettings()
		s.Memory.Limit = limit
		f(&s.HTTP)
		var routes []Route
		if manifest == events {
			routes = []Route{{ID: "items.watch", Method: "GET", Path: "/items/events", Security: "none", Handle: testRoutes()[0].Handle}}
		}
		_, err := New(App{Manifest: []byte(manifest), Routes: routes}, append(s.Options(), quiet())...)
		return err
	}
	// With the default, and with less, nothing is computed or refused.
	for _, pending := range []int{0, 4096, 65536} {
		if err := app(events, 16*mib, set(pending, 0, 100_000)); err != nil {
			t.Errorf("%d: %v", pending, err)
		}
	}
	// 4 × (131072 - 65536) = 262144 bytes for each stream; an eighth of
	// 256 MiB covers 128 of them.
	for name, c := range map[string]struct {
		limit                   int64
		pending, streams, conns int
		want                    []string
	}{
		"covered":            {256 * mib, 131072, 128, 500, nil},
		"one more":           {256 * mib, 131072, 129, 500, []string{"HTTP_STREAM_PENDING_BYTES (131072)", "129 event streams", "262144 bytes more", "HTTP_STREAM_PENDING_BYTES to 130563 or less", "HTTP_MAX_STREAMS to 128 or less", "raise the limit to 270532608 or more"}},
		"its first way":      {256 * mib, 130563, 129, 500, nil},
		"its third way":      {270532608, 131072, 129, 500, nil},
		"no cap":             {256 * mib, 65537, 0, 500, []string{"needs a cap on event streams: set HTTP_MAX_STREAMS"}},
		"no cap, no limit":   {0, 65537, 0, 0, []string{"needs a cap on event streams"}},
		"no limit":           {0, 1 << 20, 1000, 0, nil},
		"automatic cap (96)": {256 * mib, 131072, 1000, 0, nil},
		"automatic, 1 MiB":   {256 * mib, 1 << 20, 1000, 0, []string{"96 event streams", "HTTP_STREAM_PENDING_BYTES to 152917 or less", "HTTP_MAX_STREAMS to 8 or less"}},
		"8 streams, 1 MiB":   {256 * mib, 1 << 20, 8, 0, nil},
		"tiny":               {16 * mib, 1 << 20, 1, 10, []string{"HTTP_STREAM_PENDING_BYTES to 589824 or less, or raise"}},
	} {
		err := app(events, c.limit, set(c.pending, c.streams, c.conns))
		if c.want == nil {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		for _, w := range c.want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q is not in: %v", name, w, err)
			}
		}
		if strings.HasPrefix(name, "automatic") && strings.Contains(err.Error(), "raise the limit") {
			t.Errorf("%s: a larger limit brings more streams: %v", name, err)
		}
	}
	// An application without streams does not read the setting.
	if err := app(none, 16*mib, set(1<<20, 0, 100_000)); err != nil {
		t.Errorf("no streams: %v", err)
	}
}

func TestStreamTuningWarnings(t *testing.T) {
	const recheck, write = "HTTP_STREAM_RECHECK is over 30s", "HTTP_STREAM_WRITE_TIMEOUT is not shorter than HTTP_SHUTDOWN_TIMEOUT"
	for name, c := range map[string]struct {
		env    string
		change func(h *HTTPSettings)
		want   string
	}{
		"defaults":         {"production", func(*HTTPSettings) {}, ""},
		"31s":              {"production", func(h *HTTPSettings) { h.StreamRecheck = 31 * time.Second }, recheck},
		"31s, development": {"development", func(h *HTTPSettings) { h.StreamRecheck = 31 * time.Second }, ""},
		"10s":              {"production", func(h *HTTPSettings) { h.StreamRecheck = 10 * time.Second }, ""},
		"write 20s":        {"development", func(h *HTTPSettings) { h.StreamWriteTimeout = 20 * time.Second }, write},
		"write 19s":        {"development", func(h *HTTPSettings) { h.StreamWriteTimeout = 19 * time.Second }, ""},
		"as in v1.2.0":     {"development", func(h *HTTPSettings) { h.ShutdownTimeout = 5 * time.Second }, ""},
	} {
		s := plainSettings()
		s.Env = c.env
		c.change(&s.HTTP)
		_, rec := streamServer(t, forever(1), s.Options()...)
		for _, w := range []string{recheck, write} {
			if got := strings.Contains(rec.logged(), w); got != (w == c.want) {
				t.Errorf("%s: %q logged: %t\n%s", name, w, got, rec.logged())
			}
		}
	}
}
