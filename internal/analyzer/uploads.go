package analyzer

import (
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// Uploads: an input field of type dovela.Upload, bound with body:"", takes
// the whole request body as a file instead of JSON, and the handler declares
// the media types that it accepts with //dovela:accepts (DOV117).

// isUpload reports whether t is dovela.Upload.
func isUpload(t types.Type) bool {
	n, _ := types.Unalias(t).(*types.Named)
	return n != nil && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == dovelaPkg && n.Obj().Name() == "Upload" && n.TypeArgs().Len() == 0
}

// isUploadPointer reports whether t is *dovela.Upload.
func isUploadPointer(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	return ok && isUpload(p.Elem())
}

// uploadField returns the input field of r that binds a dovela.Upload, or
// nil.
func (r *Route) uploadField() *InputField {
	if r.Input == nil {
		return nil
	}
	for _, f := range r.Input.Fields {
		if f.Upload {
			return f
		}
	}
	return nil
}

// formTypes are the media types of browser forms. Dovela does not read
// forms, and a page of another site can send them without asking first.
var formTypes = []string{"multipart/form-data", "application/x-www-form-urlencoded"}

// uploadDirectives reads //dovela:accepts into the endpoint's UploadTypes,
// and checks that the directive and the input agree (DOV117).
func (a *analysis) uploadDirectives(r *Route, ds []directive) {
	ep := r.Endpoint
	up := r.uploadField()
	if up == nil {
		for _, d := range ds {
			a.d.errorf(d.pos, "DOV117", "bind a field of type dovela.Upload with body:\"\", or remove the directive", "//dovela:accepts on %s, whose input has no dovela.Upload body", ep.Handler)
		}
		return
	}
	if len(ds) == 0 {
		a.d.errorf(r.decl.decl.Name.Pos(), "DOV117", "declare the types it accepts: //dovela:accepts text/csv", "%s takes a dovela.Upload but declares no media type", ep.Handler)
	}
	for _, d := range ds {
		fields := strings.Fields(d.args)
		if len(fields) == 0 {
			a.d.errorf(d.pos, "DOV117", "list one or more media types: //dovela:accepts text/csv", "empty //dovela:accepts")
			continue
		}
		for _, f := range fields {
			mt := strings.ToLower(f)
			switch {
			case !mediaTypeRe.MatchString(mt) || !plainMediaType(mt):
				a.d.errorf(d.pos, "DOV117", "write exact types without parameters or wildcards, such as text/csv or application/pdf; the client may add a charset", "invalid media type %q in //dovela:accepts", f)
			case strings.HasPrefix(mt, "multipart/") || slices.Contains(formTypes, mt):
				a.d.errorf(d.pos, "DOV117", "the client sends the file itself as the body, with its own media type", "%s cannot be accepted: Dovela does not read forms", mt)
			case slices.Contains(ep.UploadTypes, mt):
				a.d.errorf(d.pos, "DOV117", "declare each type once", "media type %s is declared twice", mt)
			default:
				ep.UploadTypes = append(ep.UploadTypes, mt)
			}
		}
	}
	// A page of another site can send text/plain without a preflight, with
	// the user's cookies: on an endpoint that trusts a cookie, that is a
	// forged request (CSRF).
	if slices.Contains(ep.UploadTypes, "text/plain") && ep.ReadsCookies() {
		a.d.warnf(r.decl.decl.Name.Pos(), "DOV117", "accept a type that browsers do not send across sites without a preflight, such as text/csv, or do not read cookies on this endpoint", "%s accepts text/plain and reads a cookie: a page of another site can send it a file with the user's cookies", ep.Handler)
	}
}

// checkUploadField checks an input field of type dovela.Upload or
// *dovela.Upload, bound with body:"". It reports whether the field binds an
// upload.
func (a *analysis) checkUploadField(f *types.Var, owner string, rules []ValidationRule) bool {
	if isUploadPointer(f.Type()) {
		a.d.errorf(f.Pos(), "DOV117", "bind dovela.Upload by value: an upload is always required", "body field %s.%s is *dovela.Upload", owner, f.Name())
		return false
	}
	if len(rules) > 0 {
		a.d.errorf(f.Pos(), "DOV117", "remove the validate tag; check the size or the content in the handler", "body field %s.%s is a dovela.Upload, which takes no validation rules", owner, f.Name())
		return false
	}
	return true
}

// uploadInJSON warns about a dovela.Upload inside a JSON body, which is
// decoded from JSON with Data in base64 and never gets a name or a media type
// from the request (DOV117).
func (a *analysis) uploadInJSON(pos token.Pos, owner, field string, t types.Type) {
	at, ok := findInJSON(t, func(t types.Type) bool { return isUpload(t) || isUploadPointer(t) }, "", map[types.Type]bool{})
	if !ok {
		return
	}
	a.d.warnf(pos, "DOV117", "bind dovela.Upload itself with body:\"\" and //dovela:accepts to take a file", "body field %s.%s contains dovela.Upload (at %s), which is decoded from JSON with Data in base64", owner, field, at)
}
