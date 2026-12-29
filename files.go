package dovela

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/respond"
)

// File is a file that a handler answers with, built in memory: a CSV export,
// a PDF, a spreadsheet, an image. The handler declares the media types that
// it may send with //dovela:file:
//
//	// ExportBooks returns the catalog as a spreadsheet.
//	//
//	//dovela:route GET /api/v1/books/export
//	//dovela:file text/csv application/vnd.openxmlformats-officedocument.spreadsheetml.sheet
//	func (h *BookHandler) ExportBooks(ctx context.Context, in ExportInput) (dovela.File, error)
//
// Dovela sends Data as it is, with ContentType, its Content-Length and a
// Content-Disposition made from Name. A file is an attachment, which the
// browser saves, unless Inline is set and its type is one that browsers show
// without running anything in it. Return a dovela.Response[dovela.File] to
// choose the status or to add headers such as ETag or Cache-Control.
//
// Files of other types, such as HTML, SVG, XML or JavaScript, are always
// attachments, with a Content-Security-Policy that sandboxes them and an
// X-Frame-Options of DENY that the handler cannot change: the origin of the
// API never runs a script.
type File struct {
	// Name is the name under which the client saves the file ("report.pdf").
	// Directories are removed, and control characters and the characters
	// that file systems refuse become _. Its extension is not checked
	// against ContentType. Empty, the response names no file.
	Name string
	// ContentType is the media type of Data, optionally with parameters
	// ("text/csv; charset=utf-8"). It must be one of the types that
	// //dovela:file declares.
	ContentType string
	// Data is the content of the file. It may be empty.
	Data []byte
	// Inline asks the browser to show the file instead of saving it. It is
	// honored for PDF, plain text, CSV, and PNG, JPEG, GIF, WebP and AVIF
	// images. Any other type is always sent as an attachment.
	Inline bool
}

// ErrFileOperation is returned by Invoke for an operation that answers with
// a file (Operation.FileTypes), for a call without Call.FileSink: the
// transport does not carry files, so nothing runs.
var ErrFileOperation = errors.New("dovela: the operation answers with a file, which this transport does not carry")

// defaultMaxFileBytes is the default of HTTP_MAX_FILE_BYTES.
const defaultMaxFileBytes = 16 << 20

// The Content-Security-Policy of the files that are not passive, which no
// handler can change: sandbox makes a browser that renders one anyway run it
// in an opaque origin, without scripts. And the one of an inline PDF, whose
// viewer some browsers load as an object of the document.
const (
	activeFilePolicy = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; sandbox"
	inlinePDFPolicy  = "default-src 'none'; object-src 'self'; frame-ancestors 'none'; base-uri 'none'"
)

// fileKey is the context key of the fileServing of a route that answers with
// files (adapt).
type fileKey struct{}

// fileServing is what ServeFile needs from the server of a file route.
type fileServing struct {
	limit int64   // HTTP_MAX_FILE_BYTES
	srv   *Server // the budget of HTTP_BODY_MEMORY
}

// ServeFile writes the file that a handler returned. Generated code calls it
// with the endpoint's default status, the status and headers of a
// dovela.Response (0 and nil for a handler that returns a File), and the
// media types that //dovela:file declares.
//
// Status 204, 205 and 304 are sent without a body, and so is a redirect (3xx)
// whose File is the zero value; such a response is sent without the
// handler's Content-Length, except a 304. A status under 200 or over 999 is
// an error, and nothing is written. Otherwise the file must have one of the
// declared types and at most HTTP_MAX_FILE_BYTES bytes, and header must not
// set Content-Type, Content-Length or Content-Disposition, which Dovela
// writes from the File; nor Content-Security-Policy or X-Frame-Options for a
// type that is not passive (see File). When one of these fails, nothing is
// written and the error says why. When the memory guard bounds request
// bodies (HTTP_BODY_MEMORY), the file takes room in that budget while it is
// written, counting the room that the request's own body holds; with no room
// within HTTP_QUEUE_TIMEOUT, nothing is written and ServeFile returns
// ErrOverloaded (503 overloaded, with Retry-After). When the request's
// context ends while the file waits for room, it returns the context's
// error instead: the client left (logged as 499) or the request's time is
// up (503 timeout). The handler has run by then. An error of the connection
// while the bytes are written is not returned: the client went away.
func ServeFile(w http.ResponseWriter, r *http.Request, defaultStatus, status int, header http.Header, f File, types ...string) error {
	if status == 0 {
		status = defaultStatus
	}
	if status < 200 || status > 999 {
		// net/http would panic on a status over 999, after the logs had
		// recorded it as written: the client would get a broken 200.
		return fmt.Errorf("dovela: status %d is not a final response", status)
	}
	if status == http.StatusNoContent || status == http.StatusResetContent || status == http.StatusNotModified ||
		status >= 300 && status < 400 && f.Name == "" && f.ContentType == "" && len(f.Data) == 0 && !f.Inline {
		h := w.Header()
		mergeHeader(h, header)
		// No body follows: a length from the handler would make the client
		// wait for bytes that never come (net/http drops it only on 204
		// and 304).
		if status != http.StatusNotModified {
			delete(h, "Content-Length")
		}
		w.WriteHeader(status)
		return nil
	}
	mt, params, err := mime.ParseMediaType(f.ContentType)
	if err != nil {
		return fmt.Errorf("dovela: the file's content type %q is not a media type: %w", f.ContentType, err)
	}
	if !slices.ContainsFunc(types, func(t string) bool { return strings.EqualFold(t, mt) }) {
		return fmt.Errorf("dovela: the file's content type %s is not one that //dovela:file declares (%s)", mt, strings.Join(types, " "))
	}
	// FormatMediaType quotes or encodes every parameter, so no byte that the
	// handler chose can end the header.
	ct := mime.FormatMediaType(mt, params)
	if ct == "" {
		return fmt.Errorf("dovela: the file's content type %q cannot be sent", f.ContentType)
	}
	serving, _ := r.Context().Value(fileKey{}).(*fileServing)
	limit := int64(defaultMaxFileBytes)
	if serving != nil && serving.limit > 0 {
		limit = serving.limit
	}
	if int64(len(f.Data)) > limit {
		return fmt.Errorf("dovela: the file %q has %d bytes, over HTTP_MAX_FILE_BYTES (%d)", f.Name, len(f.Data), limit)
	}
	passive := respond.Passive(mt)
	ownPolicy := false
	for k := range header {
		switch ck := textproto.CanonicalMIMEHeaderKey(k); ck {
		case "Content-Type", "Content-Length", "Content-Disposition":
			return fmt.Errorf("dovela: the handler sets %s, which Dovela writes from the File: set File.ContentType and File.Name instead", ck)
		case "Content-Security-Policy", "X-Frame-Options":
			if !passive {
				return fmt.Errorf("dovela: the handler sets %s on a file of type %s, which Dovela always sandboxes: only PDF, text, CSV and images may change it", ck, mt)
			}
			ownPolicy = ownPolicy || ck == "Content-Security-Policy"
		}
	}
	inline := f.Inline && passive
	disposition := respond.Disposition(respond.FileName(f.Name), inline)
	if serving != nil && r.Method != http.MethodHead {
		release, err := serving.srv.reserveFile(r.Context(), int64(len(f.Data)))
		if err != nil {
			return err
		}
		defer release()
	}
	h := w.Header()
	mergeHeader(h, header)
	h["Content-Type"] = []string{ct}
	h["Content-Length"] = []string{strconv.Itoa(len(f.Data))}
	h["Content-Disposition"] = []string{disposition}
	h["X-Content-Type-Options"] = []string{"nosniff"}
	switch {
	case !passive:
		h["Content-Security-Policy"] = []string{activeFilePolicy}
		h["X-Frame-Options"] = []string{"DENY"}
	case inline && mt == "application/pdf" && !ownPolicy:
		h["Content-Security-Policy"] = []string{inlinePDFPolicy}
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return nil
	}
	// As http.ServeContent: a failed write means the client went away, and
	// nothing else can be sent. The access log records the bytes written.
	_, _ = w.Write(f.Data)
	return nil
}

// mergeHeader adds the headers a handler set to h: each replaces the one
// Dovela set before it, except Vary, whose values are added.
func mergeHeader(h, header http.Header) {
	for k := range header {
		if ck := textproto.CanonicalMIMEHeaderKey(k); ck != "Vary" {
			delete(h, ck)
		}
	}
	for k, vs := range header {
		ck := textproto.CanonicalMIMEHeaderKey(k)
		h[ck] = append(h[ck], vs...)
	}
}

// withFileServing marks ctx as the one of a route that answers with files.
func withFileServing(ctx context.Context, f *fileServing) context.Context {
	return context.WithValue(ctx, fileKey{}, f)
}

// fileWarnings warns when HTTP_MAX_FILE_BYTES is large for the memory of the
// process: files are built in memory, and a few of them at once can take
// what the process has.
func (s *Server) fileWarnings() {
	if s.mem.limit <= 0 || s.settings.maxFileBytes <= s.mem.limit/8 {
		return
	}
	for _, ep := range s.manifest.Endpoints {
		if len(ep.FileTypes) > 0 {
			s.settings.logger.Warn("dovela: HTTP_MAX_FILE_BYTES is over an eighth of the memory limit: a few large files at once can use it up",
				"max_file_bytes", s.settings.maxFileBytes, "memory_limit", s.mem.limit)
			return
		}
	}
}
