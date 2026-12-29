package analyzer

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Limits of one endpoint: //dovela:timeout and //dovela:maxbody replace, for
// the endpoint, the timeouts and the body size of the server (DOV118), and
// //dovela:ratelimit adds a rate limit to the server's (DOV119). They travel
// in the manifest (model.Limits), and the runtime applies them.

// Above these, a limit on a public endpoint is reported: any client can make
// the server hold a connection that long, or that much memory.
const (
	publicDeadlineWarn = time.Minute
	publicBodyWarn     = 1 << 20 // the default of HTTP_MAX_BODY_BYTES
)

const (
	rateHint    = "write requests per window, then burst= and by= if needed: //dovela:ratelimit 5/m burst=10 by=ip (windows: s, m, h)"
	timeoutHint = "write a duration, then read= and write= if needed: //dovela:timeout 2m read=1m write=3m"
	maxBodyHint = "write whole bytes, or KiB, MiB or GiB: //dovela:maxbody 10MiB"
)

// limitDirectives reads //dovela:timeout, //dovela:maxbody and
// //dovela:ratelimit into the endpoint's Limits. It gets every directive of
// the handler and takes its own. A directive with an error sets nothing.
func (a *analysis) limitDirectives(r *Route, ds []directive) {
	ep := r.Endpoint
	shape := model.ShapeOf(ep)
	var l model.Limits
	// First: a rate limit bounds what any client can hold, and the warnings
	// about public endpoints ask for one.
	l.RateLimits = a.rateDirectives(ep, shape, ds)
	set := len(l.RateLimits) > 0
	if d, ok := a.oneLimit(ep, ds, "timeout"); ok && a.timeoutDirective(r, shape, d, &l) {
		set = true
	}
	if d, ok := a.oneLimit(ep, ds, "maxbody"); ok && a.maxBodyDirective(r, shape, d, &l) {
		set = true
	}
	if !set {
		return
	}
	// The check that the runtime repeats on the manifest: whatever passes
	// here must pass there.
	if err := l.Valid(shape); err != nil {
		a.d.errorf(r.decl.decl.Name.Pos(), "DOV118", "see docs/RESILIENCE.md, Limits of one endpoint", "%s: %v", ep.Handler, err)
		return
	}
	ep.Limits = &l
}

// oneLimit returns the directive called name, when the handler has exactly
// one. Two are an error, and neither counts.
func (a *analysis) oneLimit(ep *model.Endpoint, ds []directive, name string) (directive, bool) {
	var found []directive
	for _, d := range ds {
		if d.name == name {
			found = append(found, d)
		}
	}
	if len(found) > 1 {
		a.d.errorf(found[1].pos, "DOV118", "keep one", "%s declares //dovela:%s twice", ep.Handler, name)
	}
	if len(found) != 1 {
		return directive{}, false
	}
	return found[0], true
}

// timeoutDirective reads //dovela:timeout D [read=R] [write=W] into l and
// reports whether it is valid.
func (a *analysis) timeoutDirective(r *Route, shape model.EndpointShape, d directive, l *model.Limits) bool {
	ep := r.Endpoint
	t, bad, ok := parseTimeout(d.args)
	switch {
	case !ok && bad != "":
		a.d.errorf(d.pos, "DOV118", "use whole milliseconds from 1ms to 1h", "//dovela:timeout: %s is out of range", bad)
		return false
	case !ok:
		a.d.errorf(d.pos, "DOV118", timeoutHint, "invalid //dovela:timeout %q", d.args)
		return false
	case shape.Events:
		a.d.errorf(d.pos, "DOV118", "HTTP_STREAM_MAX_DURATION bounds a stream, and each WebSocket message is handled within HTTP_REQUEST_TIMEOUT", "%s: //dovela:timeout on an event stream or a WebSocket", ep.Handler)
		return false
	case t.read > t.handler:
		a.d.errorf(d.pos, "DOV118", "the body is read within the time of the handler: raise the timeout or lower read=", "read=%s is longer than the timeout of the endpoint (%s)", formatLimitDuration(t.read), formatLimitDuration(t.handler))
		return false
	case t.write != 0 && t.write <= t.handler:
		a.d.errorf(d.pos, "DOV118", "the response, or the 503 of a timeout, is written after the handler: leave a margin", "write=%s must be longer than the timeout of the endpoint (%s)", formatLimitDuration(t.write), formatLimitDuration(t.handler))
		return false
	case t.read != 0 && !shape.HasBody:
		if r.uploadField() == nil { // else DOV117 says what the upload lacks
			a.d.errorf(d.pos, "DOV118", "remove read=, or bind a body", "%s: read= on an endpoint that reads no body", ep.Handler)
		}
		return false
	}
	l.TimeoutMS, l.ReadTimeoutMS, l.WriteTimeoutMS = t.handler.Milliseconds(), t.read.Milliseconds(), t.write.Milliseconds()
	if longest := max(t.handler, t.read, t.write); !shape.Secured && len(l.RateLimits) == 0 && longest > publicDeadlineWarn {
		a.d.warnf(d.pos, "DOV118", "require authentication or add //dovela:ratelimit: any client can hold a connection that long", "%s is public and gives the client up to %s to send or receive", ep.Handler, formatLimitDuration(longest))
	}
	return true
}

// maxBodyDirective reads //dovela:maxbody <size> into l and reports whether
// it is valid.
func (a *analysis) maxBodyDirective(r *Route, shape model.EndpointShape, d directive, l *model.Limits) bool {
	ep := r.Endpoint
	n, ok := parseSize(d.args)
	most, kind := shape.MaxBody()
	switch {
	case !ok:
		a.d.errorf(d.pos, "DOV118", maxBodyHint, "invalid //dovela:maxbody %q", d.args)
		return false
	case !shape.HasBody:
		if r.uploadField() == nil { // else DOV117 says what the upload lacks
			a.d.errorf(d.pos, "DOV118", "remove it, or bind a body or a dovela.Upload", "%s: //dovela:maxbody on an endpoint that reads no body", ep.Handler)
		}
		return false
	case n > most:
		a.d.errorf(d.pos, "DOV118", "a JSON body takes up to 32MiB and a dovela.Upload up to 1GiB", "//dovela:maxbody %s is more than a %s may take (%s)", formatSize(n), kind, formatSize(most))
		return false
	}
	l.MaxBodyBytes = n
	if !shape.Secured && len(l.RateLimits) == 0 && n > publicBodyWarn {
		a.d.warnf(d.pos, "DOV118", "require authentication or add //dovela:ratelimit: any client can make the server hold that much memory per request", "%s is public and takes bodies of up to %s", ep.Handler, formatSize(n))
	}
	return true
}

// rateDirectives reads the //dovela:ratelimit of the handler, at most one by
// address and one by caller. One with an error is left out, and so are two
// that count the same.
func (a *analysis) rateDirectives(ep *model.Endpoint, shape model.EndpointShape, ds []directive) []model.RateLimit {
	var out []model.RateLimit
	seen := map[string]int{}
	for _, d := range ds {
		if d.name != "ratelimit" {
			continue
		}
		rl, ok := a.rateDirective(ep, shape, d)
		if !ok {
			continue
		}
		if seen[rl.By]++; seen[rl.By] == 2 {
			a.d.errorf(d.pos, "DOV119", "keep one limit by address and one by caller at most", "%s declares two rate limits by %s", ep.Handler, rl.By)
		}
		out = append(out, rl)
	}
	out = slices.DeleteFunc(out, func(rl model.RateLimit) bool { return seen[rl.By] > 1 })
	// The order in the source means nothing.
	slices.SortFunc(out, func(x, y model.RateLimit) int { return -strings.Compare(x.By, y.By) })
	return out
}

// rateDirective reads one //dovela:ratelimit, with its defaults written out:
// the burst is the number of requests, and an endpoint that requires
// authentication counts its callers.
func (a *analysis) rateDirective(ep *model.Endpoint, shape model.EndpointShape, d directive) (model.RateLimit, bool) {
	none := model.RateLimit{}
	rl, ok := parseRate(d.args)
	if !ok {
		a.d.errorf(d.pos, "DOV119", rateHint, "invalid //dovela:ratelimit %q", d.args)
		return none, false
	}
	for _, n := range []int{rl.Requests, rl.Burst} {
		if n < 1 || n > model.MaxRateRequests {
			a.d.errorf(d.pos, "DOV119", "use a value from 1 to 1000000", "//dovela:ratelimit: %d is out of range", n)
			return none, false
		}
	}
	if int64(rl.Burst)*int64(rl.WindowSeconds) > int64(model.MaxRateRefill/time.Second)*int64(rl.Requests) {
		rate, _, _ := strings.Cut(strings.TrimSpace(d.args), " ")
		a.d.errorf(d.pos, "DOV119", "lower the burst or raise the rate", "//dovela:ratelimit %s with burst %d takes more than 24h to refill", rate, rl.Burst)
		return none, false
	}
	switch {
	case rl.By == "" && shape.Secured:
		rl.By = model.RateByCaller
	case rl.By == "":
		rl.By = model.RateByIP
	case rl.By == model.RateByCaller && !shape.Secured:
		a.d.errorf(d.pos, "DOV119", "a public endpoint has no caller: use by=ip, or require authentication", "%s: by=caller on a public endpoint", ep.Handler)
		return none, false
	}
	return rl, true
}

// rateWindows are the windows of a rate, in seconds.
var rateWindows = map[string]int{"s": 1, "m": 60, "h": 3600}

// parseRate reads the arguments of //dovela:ratelimit: requests per window,
// then burst= and by= in any order, each at most once. It only reads the
// text: the numbers may be out of range, and By is empty when the directive
// does not say who is counted.
func parseRate(args string) (rl model.RateLimit, ok bool) {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return model.RateLimit{}, false
	}
	n, window, _ := strings.Cut(fields[0], "/")
	if rl.Requests, ok = parseCount(n); !ok || rateWindows[window] == 0 {
		return model.RateLimit{}, false
	}
	rl.WindowSeconds, rl.Burst = rateWindows[window], rl.Requests
	burst := false
	for _, f := range fields[1:] {
		switch name, value, _ := strings.Cut(f, "="); {
		case name == "burst" && !burst:
			if rl.Burst, burst = parseCount(value); !burst {
				return model.RateLimit{}, false
			}
		case name == "by" && rl.By == "" && (value == model.RateByIP || value == model.RateByCaller):
			rl.By = value
		default:
			return model.RateLimit{}, false
		}
	}
	return rl, true
}

// parseCount reads a whole number of up to nine digits, without a sign.
func parseCount(s string) (int, bool) {
	if s == "" || len(s) > 9 || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// timeouts are the durations of one //dovela:timeout; read and write are 0
// when the directive does not give them.
type timeouts struct {
	handler, read, write time.Duration
}

// parseTimeout reads the arguments of //dovela:timeout: a duration, then
// read= and write= in any order, each at most once. ok is false when they
// cannot be read; outOfRange then holds the duration that is not a whole
// number of milliseconds from 1ms to 1h, as it was written, if that is why.
func parseTimeout(args string) (t timeouts, outOfRange string, ok bool) {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return timeouts{}, "", false
	}
	var seenRead, seenWrite bool
	for i, f := range fields {
		dst, text := &t.handler, f
		switch name, value, option := strings.Cut(f, "="); {
		case i == 0 && option, i > 0 && !option:
			return timeouts{}, "", false // the duration comes first, and only once
		case i == 0:
		case name == "read" && !seenRead:
			dst, text, seenRead = &t.read, value, true
		case name == "write" && !seenWrite:
			dst, text, seenWrite = &t.write, value, true
		default:
			return timeouts{}, "", false
		}
		d, parsed, inRange := parseLimitDuration(text)
		switch {
		case !parsed:
			return timeouts{}, "", false
		case !inRange:
			return timeouts{}, text, false
		}
		*dst = d
	}
	return t, "", true
}

// parseLimitDuration reads one duration of //dovela:timeout, a Go duration.
// ok is false when s is not one, and inRange when it is not a whole number of
// milliseconds from 1ms to 1h.
func parseLimitDuration(s string) (d time.Duration, ok, inRange bool) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, false, false
	}
	return d, true, d >= time.Millisecond && d <= model.MaxEndpointTimeout && d%time.Millisecond == 0
}

// formatLimitDuration writes d as a Go duration without its zero units:
// 5m, 1m30s, 1h, 500ms.
func formatLimitDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// formatTimeout writes the timeouts of l as the arguments of
// //dovela:timeout.
func formatTimeout(l *model.Limits) string {
	s := formatLimitDuration(time.Duration(l.TimeoutMS) * time.Millisecond)
	if l.ReadTimeoutMS != 0 {
		s += " read=" + formatLimitDuration(time.Duration(l.ReadTimeoutMS)*time.Millisecond)
	}
	if l.WriteTimeoutMS != 0 {
		s += " write=" + formatLimitDuration(time.Duration(l.WriteTimeoutMS)*time.Millisecond)
	}
	return s
}

// sizeUnits are the units of a size, powers of 1024. KB, MB and decimals are
// not read, so that a size never means two things.
var sizeUnits = []struct {
	name  string
	shift uint
}{{"GiB", 30}, {"MiB", 20}, {"KiB", 10}}

// maxSize bounds what parseSize reads; the bound of each kind of endpoint is
// model.EndpointShape.MaxBody.
const maxSize = 1 << 50

// parseSize reads a size: a positive whole number of bytes, or one followed
// by KiB, MiB or GiB without a space. It only reads the text: any size under
// 1 << 50 is one.
func parseSize(s string) (int64, bool) {
	digits, shift := s, uint(0)
	for _, u := range sizeUnits {
		if d, ok := strings.CutSuffix(s, u.name); ok {
			digits, shift = d, u.shift
			break
		}
	}
	if digits == "" || len(digits) > 18 {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 || n > (maxSize-1)>>shift {
		return 0, false
	}
	return n << shift, true
}

// formatSize writes n in the largest unit that holds it exactly: 5MiB, 4KiB,
// 1500.
func formatSize(n int64) string {
	for _, u := range sizeUnits {
		if n > 0 && n%(1<<u.shift) == 0 {
			return strconv.FormatInt(n>>u.shift, 10) + u.name
		}
	}
	return strconv.FormatInt(n, 10)
}
