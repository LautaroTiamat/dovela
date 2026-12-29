package dovela

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The dates of an endpoint: //dovela:deprecation and //dovela:sunset reach
// the server in the manifest, and every response that the route writes
// carries them in the Deprecation (RFC 9745) and Sunset (RFC 8594) headers.
// The server only announces the dates: an endpoint keeps answering after
// them.

// routeLifecycle holds the Deprecation and Sunset header values of a route.
// An empty string means that the header is not sent.
type routeLifecycle struct {
	deprecation string // "@1780272000": a Structured Field date
	sunset      string // "Fri, 01 Jan 2027 00:00:00 GMT": an HTTP date
}

// lifecycleOptions fills the dates of the route of o.
func (s *Server) lifecycleOptions(o *routeOptions) error {
	l, err := resolveLifecycle(o.ep)
	if err != nil {
		return fmt.Errorf("dovela: endpoint %s: %w; regenerate the code", o.ep.ID, err)
	}
	o.lifecycle = l
	return nil
}

// resolveLifecycle reads the dates of ep (nil: none) and writes them once as
// the header values. A date that the generator would not have written is an
// error: the server never sends a header that it could not read back.
func resolveLifecycle(ep *model.Endpoint) (routeLifecycle, error) {
	var l routeLifecycle
	if ep == nil {
		return l, nil
	}
	var deprecation time.Time
	if ep.Deprecation != "" {
		t, ok := manifestDate(ep.Deprecation)
		if !ok {
			return routeLifecycle{}, errors.New("invalid deprecation date in the manifest")
		}
		deprecation, l.deprecation = t, "@"+strconv.FormatInt(t.Unix(), 10)
	}
	if ep.Sunset != "" {
		t, ok := manifestDate(ep.Sunset)
		if !ok || ep.Deprecation != "" && t.Before(deprecation) {
			return routeLifecycle{}, errors.New("invalid sunset date in the manifest")
		}
		l.sunset = t.Format(http.TimeFormat)
	}
	return l, nil
}

// manifestDate reads a date as the generator writes it: RFC 3339 in UTC, in
// whole seconds, from 1970 to 9999.
func manifestDate(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	t = t.UTC()
	if t.Format(time.RFC3339) != s || t.Unix() < 0 || t.Year() > 9999 {
		return time.Time{}, false
	}
	return t, true
}

// set writes the headers of l into h. Each call gives h values of its own:
// nothing is shared between two responses.
func (l routeLifecycle) set(h http.Header) {
	if l.deprecation != "" {
		h.Set("Deprecation", l.deprecation)
	}
	if l.sunset != "" {
		h.Set("Sunset", l.sunset)
	}
}
