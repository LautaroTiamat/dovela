package model

import (
	"errors"
	"fmt"
	"time"
)

// Bounds of the limits that an endpoint may declare. The analyzer reports
// them where the directive is written, and the runtime checks them again
// when it reads the manifest.
const (
	// MaxEndpointTimeout is the longest //dovela:timeout, read= or write=.
	MaxEndpointTimeout = time.Hour
	// MaxEndpointJSONBody is the largest //dovela:maxbody of a JSON body:
	// the value that it is decoded into is not counted by the memory guard.
	MaxEndpointJSONBody = 32 << 20
	// MaxEndpointBody is the largest //dovela:maxbody of a dovela.Upload,
	// which is held in memory as it arrived.
	MaxEndpointBody = 1 << 30
	// MaxRateRequests is the most requests, and the largest burst, of a
	// //dovela:ratelimit.
	MaxRateRequests = 1_000_000
	// MaxRateRefill is the longest that a full burst of a //dovela:ratelimit
	// may take to refill.
	MaxRateRefill = 24 * time.Hour
)

// Who a rate limit counts (RateLimit.By).
const (
	RateByIP     = "ip"     // the client address
	RateByCaller = "caller" // the authenticated caller
)

// Limits holds the limits of one endpoint. A zero field means that the
// setting of the server applies.
type Limits struct {
	TimeoutMS      int64 `json:"timeout_ms,omitempty"`       // //dovela:timeout D
	ReadTimeoutMS  int64 `json:"read_timeout_ms,omitempty"`  // read=
	WriteTimeoutMS int64 `json:"write_timeout_ms,omitempty"` // write=
	MaxBodyBytes   int64 `json:"max_body_bytes,omitempty"`   // //dovela:maxbody
	// RateLimits are the //dovela:ratelimit of the endpoint: at most one
	// per By.
	RateLimits []RateLimit `json:"rate_limits,omitempty"`
}

// RateLimit is one //dovela:ratelimit: Requests per WindowSeconds, refilled
// continuously, with at most Burst requests at once.
type RateLimit struct {
	Requests      int    `json:"requests"`
	WindowSeconds int    `json:"window_seconds"`
	Burst         int    `json:"burst"`
	By            string `json:"by"` // "ip" or "caller"
}

// EndpointShape is what the limits of an endpoint depend on. New kinds of
// endpoint add a field; call sites do not change.
type EndpointShape struct {
	HasBody bool // the endpoint reads a request body
	Upload  bool // the body is a dovela.Upload (held in memory)
	Events  bool // the response is an event stream, or the endpoint is a WebSocket
	Secured bool // the endpoint requires authentication
}

// ShapeOf returns the shape of ep.
func ShapeOf(ep *Endpoint) EndpointShape {
	return EndpointShape{
		HasBody: ep.Body != nil || len(ep.UploadTypes) > 0,
		Upload:  len(ep.UploadTypes) > 0,
		Events:  ep.Stream,
		Secured: ep.Security != SecurityNone,
	}
}

// MaxBody is the largest //dovela:maxbody that an endpoint of this shape
// may declare, and what holds it ("JSON body", "dovela.Upload").
func (s EndpointShape) MaxBody() (bytes int64, kind string) {
	if s.Upload {
		return MaxEndpointBody, "dovela.Upload"
	}
	return MaxEndpointJSONBody, "JSON body"
}

// Valid reports why the limits cannot belong to an endpoint of that shape.
// It is the one check that the analyzer and the runtime share: a manifest
// whose limits are not valid was not written by this generator, and the
// runtime refuses it instead of dropping a limit.
func (l *Limits) Valid(shape EndpointShape) error {
	if l == nil {
		return nil
	}
	const maxMS = int64(MaxEndpointTimeout / time.Millisecond)
	for _, t := range []struct {
		name string
		ms   int64
	}{{"timeout_ms", l.TimeoutMS}, {"read_timeout_ms", l.ReadTimeoutMS}, {"write_timeout_ms", l.WriteTimeoutMS}} {
		if t.ms < 0 || t.ms > maxMS {
			return fmt.Errorf("%s %d is out of range (1 to %d)", t.name, t.ms, maxMS)
		}
	}
	switch {
	case l.TimeoutMS == 0 && (l.ReadTimeoutMS != 0 || l.WriteTimeoutMS != 0):
		return errors.New("read_timeout_ms or write_timeout_ms without timeout_ms")
	case l.TimeoutMS != 0 && shape.Events:
		return errors.New("timeout_ms on an event stream or a WebSocket")
	case l.ReadTimeoutMS > l.TimeoutMS:
		return fmt.Errorf("read_timeout_ms (%d) is longer than timeout_ms (%d)", l.ReadTimeoutMS, l.TimeoutMS)
	case l.WriteTimeoutMS != 0 && l.WriteTimeoutMS <= l.TimeoutMS:
		return fmt.Errorf("write_timeout_ms (%d) must be longer than timeout_ms (%d)", l.WriteTimeoutMS, l.TimeoutMS)
	case l.ReadTimeoutMS != 0 && !shape.HasBody:
		return errors.New("read_timeout_ms on an endpoint that reads no body")
	}
	if l.MaxBodyBytes != 0 {
		most, kind := shape.MaxBody()
		switch {
		case !shape.HasBody:
			return errors.New("max_body_bytes on an endpoint that reads no body")
		case l.MaxBodyBytes < 0 || l.MaxBodyBytes > most:
			return fmt.Errorf("max_body_bytes %d is out of range (1 to %d for a %s)", l.MaxBodyBytes, most, kind)
		}
	}
	by := map[string]bool{}
	for _, r := range l.RateLimits {
		switch {
		case r.By != RateByIP && r.By != RateByCaller:
			return fmt.Errorf("a rate limit by %q, which this runtime does not know", r.By)
		case by[r.By]:
			return fmt.Errorf("two rate limits by %s", r.By)
		case r.By == RateByCaller && !shape.Secured:
			return errors.New("a rate limit by caller on a public endpoint")
		case r.Requests < 1 || r.Requests > MaxRateRequests:
			return fmt.Errorf("a rate limit of %d requests is out of range (1 to %d)", r.Requests, MaxRateRequests)
		case r.Burst < 1 || r.Burst > MaxRateRequests:
			return fmt.Errorf("a rate limit with burst %d is out of range (1 to %d)", r.Burst, MaxRateRequests)
		case r.WindowSeconds != 1 && r.WindowSeconds != 60 && r.WindowSeconds != 3600:
			return fmt.Errorf("a rate limit per %d seconds: the window is 1, 60 or 3600", r.WindowSeconds)
		case int64(r.Burst)*int64(r.WindowSeconds) > int64(MaxRateRefill/time.Second)*int64(r.Requests):
			return fmt.Errorf("a rate limit of %d requests per %d seconds with burst %d takes more than 24h to refill", r.Requests, r.WindowSeconds, r.Burst)
		}
		by[r.By] = true
	}
	return nil
}
