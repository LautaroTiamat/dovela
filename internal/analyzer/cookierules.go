package analyzer

import (
	"go/ast"
	"go/types"
	"net/http"
	"slices"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Cookie rules (DOV704 and DOV705). Dovela never authenticates with cookies,
// but an endpoint can read one (cookie:"name") and set one (a Set-Cookie
// header of its dovela.Response). Two mistakes follow from that, and neither
// shows in the types: a cookie set by an endpoint whose response can be
// replayed without it, and a cookie read by an endpoint that a page of
// another site can call.

// maxCookieWalk bounds the functions that setsCookie reads for one endpoint.
const maxCookieWalk = 200

// checkCookieRules runs the cookie rules on every route.
func (a *analysis) checkCookieRules() {
	for _, r := range a.routes {
		ep := r.Endpoint
		if a.acceptsIdempotencyKey(ep) && a.setsCookie(r) {
			a.d.warnf(r.decl.decl.Name.Pos(), "DOV704", "mark the handler //dovela:noidempotency and write the reason",
				"%s sets a cookie and accepts an Idempotency-Key: a replayed response never carries Set-Cookie, so the client would keep an old cookie", ep.Handler)
		}
		a.checkCrossSite(r)
	}
}

// setsCookie reports whether the endpoint of r sets a cookie: it declares
// the header with //dovela:header Set-Cookie, or it returns a
// dovela.Response and its handler, or a function of the inbound layer that
// the handler reaches, writes a Set-Cookie header.
func (a *analysis) setsCookie(r *Route) bool {
	if slices.ContainsFunc(r.headers, func(h model.Header) bool { return strings.EqualFold(h.Name, "Set-Cookie") }) {
		return true
	}
	if !r.Response {
		return false
	}
	if a.cookieWrites == nil {
		a.cookieWrites = map[*types.Func]bool{}
	}
	seen := map[*types.Func]bool{}
	stack := []*types.Func{r.Method.Origin()}
	for len(stack) > 0 && len(seen) < maxCookieWalk {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[f] {
			continue
		}
		seen[f] = true
		fd := a.funcs[f]
		if fd == nil || fd.decl.Body == nil || a.layer(f) != model.LayerInbound {
			continue
		}
		// Many endpoints share a helper: its body is read once.
		writes, ok := a.cookieWrites[f]
		if !ok {
			writes = writesSetCookie(fd.pkg.TypesInfo, fd.decl.Body)
			a.cookieWrites[f] = writes
		}
		if writes {
			return true
		}
		if _, ok := a.calleesMemo[f]; !ok {
			a.direct(f)
		}
		for _, c := range a.calleesMemo[f] {
			if c = c.Origin(); !seen[c] {
				stack = append(stack, c)
			}
		}
	}
	return false
}

// writesSetCookie reports whether body names the header Set-Cookie, with a
// constant and in any letter case, where a header is written: as a key of a
// composite literal of type http.Header or map[string][]string, as the first
// argument of Set or Add of an http.Header, or as the index of an assignment
// to an http.Header.
func writesSetCookie(info *types.Info, body ast.Node) bool {
	named := func(e ast.Expr) bool {
		s, ok := constString(info, e)
		return ok && strings.EqualFold(strings.TrimSpace(s), "Set-Cookie")
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.CompositeLit:
			if !isHeaderMap(info.TypeOf(x)) {
				return true
			}
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok && named(kv.Key) {
					found = true
				}
			}
		case *ast.CallExpr:
			sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Set" && sel.Sel.Name != "Add" {
				return true
			}
			// A method expression has no argument left for the name when a
			// call gives all of them: http.Header.Set(f()).
			if fn, ok := info.Uses[sel.Sel].(*types.Func); ok && isHTTPHeaderMethod(fn) {
				if args := paramArgs(info, x); len(args) > 0 && named(args[0]) {
					found = true
				}
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if ix, ok := ast.Unparen(l).(*ast.IndexExpr); ok && isHeaderMap(info.TypeOf(ix.X)) && named(ix.Index) {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// isHeaderMap reports whether t is http.Header or a map[string][]string.
func isHeaderMap(t types.Type) bool {
	if t == nil {
		return false
	}
	m, ok := types.Unalias(t).Underlying().(*types.Map)
	if !ok || !isString(m.Key()) {
		return false
	}
	s, ok := types.Unalias(m.Elem()).Underlying().(*types.Slice)
	return ok && isString(s.Elem())
}

// isHTTPHeaderMethod reports whether fn is a method of http.Header.
func isHTTPHeaderMethod(fn *types.Func) bool {
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return false
	}
	n := namedOf(recv.Type())
	return n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "net/http" && n.Obj().Name() == "Header"
}

// noOriginProof lists the request headers that prove nothing about where a
// request comes from when an endpoint requires them, in lower case: a page
// of another site may set them without a preflight, the browser sets them by
// itself, or a proxy in front of the application adds them. Any other
// required header forces a preflight on a page of another site, which Dovela
// refuses for origins that the CORS settings do not allow.
var noOriginProof = map[string]bool{
	// A page may set them without a preflight (the CORS safelist).
	"accept": true, "accept-language": true, "content-language": true, "content-type": true, "range": true,
	// The browser sets them, and a page cannot.
	"accept-charset": true, "accept-encoding": true, "connection": true, "content-length": true,
	"cookie": true, "cookie2": true, "date": true, "dnt": true, "expect": true, "host": true,
	"keep-alive": true, "origin": true, "referer": true, "set-cookie": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true, "via": true,
	// The browser adds them by itself to a form post, a navigation or a ping.
	"user-agent": true, "upgrade-insecure-requests": true, "cache-control": true, "pragma": true,
	"priority": true, "save-data": true, "dpr": true, "width": true, "viewport-width": true,
	"device-memory": true, "downlink": true, "ect": true, "rtt": true, "if-modified-since": true,
	"if-none-match": true, "if-match": true, "if-unmodified-since": true, "if-range": true,
	"authorization": true, "last-event-id": true, "ping-from": true, "ping-to": true,
	// Proxies add them.
	"forwarded": true, "x-real-ip": true, "x-request-id": true, "x-correlation-id": true,
	"true-client-ip": true, "cdn-loop": true, "traceparent": true, "tracestate": true, "baggage": true,
	"b3": true, "x-cloud-trace-context": true,
}

// noOriginProofPrefixes are the prefixes of the header names that prove
// nothing either, in lower case: those that only the browser sets, and those
// of proxies and CDNs.
var noOriginProofPrefixes = []string{"sec-", "proxy-", "access-control-", "x-forwarded-", "x-b3-", "x-amz", "cf-"}

// fetchSiteOrigins are the values of Sec-Fetch-Site that a page of another
// site never gets: the request comes from the same origin, or from the user
// (the address bar, a bookmark).
var fetchSiteOrigins = map[string]bool{"same-origin": true, "none": true}

// provesOrigin reports whether the header field f proves that a request does
// not come from a page of another site. Two things prove it: a required
// header, without a default, that is not one of noOriginProof; and a
// required Sec-Fetch-Site, without a default, limited with oneof to
// same-origin and none. Generated code skips every rule except required for
// an absent parameter, so an optional header proves nothing: a browser that
// does not send it passes.
func provesOrigin(f *InputField) bool {
	if f.Source != InHeader || f.Default != "" || !hasRule(f.Rules, "required") {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(f.Param))
	if name == "sec-fetch-site" {
		for _, r := range f.Rules {
			if r.Name != "oneof" {
				continue
			}
			values := strings.Fields(r.Arg)
			return len(values) > 0 && !slices.ContainsFunc(values, func(v string) bool { return !fetchSiteOrigins[v] })
		}
		return false
	}
	if name == "" || noOriginProof[name] {
		return false
	}
	return !slices.ContainsFunc(noOriginProofPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// checkCrossSite (DOV705) warns about a public POST endpoint that reads a
// cookie, takes no body and requires no header that proves where the request
// comes from. A page of another site can send such a request without a
// preflight (a form post), and the browser adds the user's cookies unless
// their SameSite attribute stops it, which it does not for a sibling
// subdomain. The other methods need a preflight, and so does every body that
// Dovela reads: a JSON body needs Content-Type: application/json, and an
// upload needs one of its declared types, of which only text/plain can be
// sent without one (DOV117 reports that case).
func (a *analysis) checkCrossSite(r *Route) {
	ep := r.Endpoint
	if ep.Method != http.MethodPost || ep.Security != model.SecurityNone || !ep.ReadsCookies() || r.Input == nil {
		return
	}
	for _, f := range r.Input.Fields {
		if f.Source == InBody || provesOrigin(f) {
			return
		}
	}
	if hasDirective(r.decl.decl.Doc, "csrfsafe") {
		return
	}
	a.d.warnf(r.decl.decl.Name.Pos(), "DOV705",
		"require a header that a page of another site cannot send (header:\"X-Requested-With\" validate:\"required\"), as in docs/AUTHENTICATION.md; mark the handler //dovela:csrfsafe if such requests are acceptable",
		"%s reads a cookie, takes no body and requires no header that proves where the request comes from: a page of another site can send this request with the user's cookies", ep.Handler)
}
