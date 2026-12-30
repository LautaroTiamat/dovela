package dovela

import (
	"context"
	"fmt"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// What a directive on a handler changes around its route reaches the server
// through the manifest: the generated registration carries only the endpoint
// ID, and New joins route and manifest by that ID, once per route, into the
// options of the route. A new option is a field of model.Endpoint, a named
// field of routeOptions with the function that fills it, and the code that
// reads it.

// routeOptions is what the manifest says about one route, resolved once in
// New. Each feature owns a named field; a feature never reads another's.
type routeOptions struct {
	ep        *model.Endpoint // nil when the manifest does not list the route
	lifecycle routeLifecycle  // //dovela:deprecation, //dovela:sunset
	limits    routeLimits
}

// routeLimits are the limits of one route (//dovela:timeout,
// //dovela:maxbody, //dovela:ratelimit). The zero value is the settings of the server.
type routeLimits struct {
	handler time.Duration // 0: HTTP_REQUEST_TIMEOUT
	read    time.Duration // 0: the read deadline of the server is kept
	write   time.Duration // 0: the write deadline of the server is kept
	body    int64         // 0: HTTP_MAX_BODY_BYTES
	// extended reports that a request of the route may hold room of the body
	// budget for longer, or take more of it, than the settings of the server
	// allow: body over HTTP_MAX_BODY_BYTES, read over HTTP_READ_TIMEOUT, or
	// write over HTTP_WRITE_TIMEOUT.
	extended bool
	rates    routeRates // //dovela:ratelimit
}

// noRouteOptions are the options of a request that no route took.
var noRouteOptions = &routeOptions{}

// routeOptions resolves the options of r: the endpoint of the manifest with
// its ID, and then what each feature reads from it, one function per feature
// in the file of the feature. The value is never nil without an error, also
// when the manifest does not list the route. An error stops New.
func (s *Server) routeOptions(r Route) (*routeOptions, error) {
	o := &routeOptions{}
	if ep, ok := s.manifest.Endpoint(r.ID); ok {
		o.ep = ep
	}
	if err := s.lifecycleOptions(o); err != nil {
		return nil, err
	}
	if err := s.limitOptions(o); err != nil {
		return nil, err
	}
	return o, nil
}

// routeOptionsOf returns the options of the route that handles the request
// of ctx. It is never nil.
func routeOptionsOf(ctx context.Context) *routeOptions {
	if ri := info(ctx); ri != nil && ri.opts != nil {
		return ri.opts
	}
	return noRouteOptions
}

// runtimeOptions names what ep declares that the server applies around its
// route, or returns "". Such an endpoint must have a route: an option that
// no route receives would be dropped without notice.
func runtimeOptions(ep *model.Endpoint) string {
	if ep.Limits != nil {
		return "limits"
	}
	if ep.Deprecation != "" || ep.Sunset != "" {
		return "dates"
	}
	return ""
}

// checkUnrouted refuses a manifest in which an endpoint declares runtime
// options and no route has its ID; routed holds the IDs of the routes.
func (s *Server) checkUnrouted(routed map[string]bool) error {
	for i := range s.manifest.Endpoints {
		ep := &s.manifest.Endpoints[i]
		if what := runtimeOptions(ep); what != "" && !routed[ep.ID] {
			return fmt.Errorf("dovela: endpoint %s declares %s in the manifest but has no route: the routes and the manifest do not come from the same generation; regenerate the code", ep.ID, what)
		}
	}
	return nil
}
