package dovela

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"mime"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/membody"
	"github.com/LautaroTiamat/dovela/internal/respond"
	"github.com/LautaroTiamat/dovela/rt"
)

// Upload is a file that a request carries as its whole body: a CSV to
// import, a PDF, an image. An input binds it with body:"", and the handler
// declares the media types that it accepts with //dovela:accepts:
//
//	type ImportBooksInput struct {
//		File dovela.Upload `body:""`
//	}
//
//	// ImportBooks adds the books of a CSV file to the catalog.
//	//
//	//dovela:route POST /api/v1/books/import
//	//dovela:accepts text/csv
//	func (h *BookHandler) ImportBooks(ctx context.Context, in ImportBooksInput) (ImportResult, error)
//
// The client sends the bytes of the file as the body, with the media type of
// the file as Content-Type and, optionally, its name in Content-Disposition:
//
//	curl -X POST --data-binary @books.csv -H 'Content-Type: text/csv' \
//	  -H 'Content-Disposition: attachment; filename="books.csv"' ...
//
// A request whose Content-Type is not one of the declared types gets 415
// unsupported_upload_type before its body is read. The body is read in
// memory, within HTTP_MAX_BODY_BYTES (413 body_too_large) and the memory
// budget of bodies (HTTP_BODY_MEMORY), as a JSON body is. An empty body gets
// 400 body_required. Forms (multipart/form-data) are not read: send the file
// itself as the body.
//
// Dovela checks the media type that the client declares, not the bytes:
// check the content before trusting it (parse the CSV, decode the image), and
// never serve it back as it came, since a file can hold HTML or a script.
type Upload struct {
	// Name is the name of the file as the client sent it, in the filename
	// parameter of Content-Disposition, reduced as File.Name is: only the
	// last element, without control characters or the characters that file
	// systems refuse. It is only a label. Never use it as a path, and never
	// trust its extension. Empty when the client sent no name.
	Name string
	// ContentType is the media type of the body, one of the types that
	// //dovela:accepts declares, with the parameters that the client sent
	// ("text/csv; charset=utf-8"), in a normalized form.
	ContentType string
	// Data is the content of the file. It is never empty.
	Data []byte
}

// ErrUploadOperation is returned by Invoke for an operation that takes a file
// as its body (Operation.UploadTypes), for a call without Call.Upload: the
// transport does not carry uploads, so nothing runs.
var ErrUploadOperation = errors.New("dovela: the operation takes a file as its body, which this transport does not carry")

// errUnsupportedUpload is the error of a body whose type is not one that
// //dovela:accepts declares. It is not unsupported_media_type, which is the
// error of a JSON body and keeps its status 400.
var errUnsupportedUpload = &statusError{status: http.StatusUnsupportedMediaType, code: "unsupported_upload_type", message: "The request body must be a file of a type that this operation accepts."}

// uploadTypeError is errUnsupportedUpload with the types that the operation
// accepts: the problem names them, and the response lists them in Accept
// (RFC 9110, section 15.5.16).
type uploadTypeError struct{ types []string }

func (e *uploadTypeError) Error() string {
	return errUnsupportedUpload.Error() + " (" + strings.Join(e.types, ", ") + ")"
}

func (e *uploadTypeError) Unwrap() error { return errUnsupportedUpload }

// ReadUpload reads the body of r into dst. Generated code calls it for an
// input field of type Upload, with the media types that //dovela:accepts
// declares. The errors are those that a client gets: 415
// unsupported_upload_type for a missing, malformed or undeclared
// Content-Type, or one sent twice; 400 body_required for an empty body; 413
// body_too_large over HTTP_MAX_BODY_BYTES; 400 body_timeout for a body that
// arrives too slowly; 503 overloaded when the memory budget of bodies has no
// room in time; and the context's error when the client leaves (logged as
// 499) or the request's time is up (503 timeout) while the body waits for
// room. Any other failure to read the body, such as a body shorter than its
// Content-Length, is 400 invalid_input: the handler never gets part of a
// file.
func ReadUpload(r *http.Request, dst *Upload, types ...string) error {
	ct, err := uploadType(r.Header, types)
	if err != nil {
		return err
	}
	if r.Body == nil || r.Body == http.NoBody {
		return rt.ErrBodyRequired
	}
	b, ok, err := membody.Of(r.Body)
	if err == nil && !ok {
		b, err = membody.ReadAll(r.Body, r.ContentLength, nil)
	}
	if err != nil {
		return uploadReadError(err)
	}
	if len(b) == 0 {
		return rt.ErrBodyRequired
	}
	*dst = Upload{Name: uploadName(r.Header), ContentType: ct, Data: b}
	return nil
}

// uploadType checks the Content-Type of an upload against the declared types
// and returns it normalized.
func uploadType(h http.Header, types []string) (string, error) {
	refuse := &uploadTypeError{types: types}
	vs := h.Values("Content-Type")
	if len(vs) != 1 {
		// None, or two that parsers could read differently.
		return "", refuse
	}
	mt, params, err := mime.ParseMediaType(vs[0])
	if err != nil || !slices.ContainsFunc(types, func(t string) bool { return strings.EqualFold(t, mt) }) {
		return "", refuse
	}
	ct := mime.FormatMediaType(mt, params)
	if ct == "" {
		return "", refuse
	}
	return ct, nil
}

// uploadName returns the cleaned name of the file in the request's
// Content-Disposition, or "" when there is none or it cannot be read.
func uploadName(h http.Header) string {
	vs := h.Values("Content-Disposition")
	if len(vs) != 1 {
		return ""
	}
	_, params, err := mime.ParseMediaType(vs[0])
	if err != nil {
		return ""
	}
	return respond.FileName(params["filename"])
}

// uploadReadError is the error that a client gets for a body that could not
// be read, as for a JSON body (see rt.DecodeJSON).
func uploadReadError(err error) error {
	// The server stopped the read: the body was over its memory.
	if fe, ok := fault.As(err); ok {
		return fe
	}
	// The request's context ended while the body waited for room in the
	// memory budget: answered as the context says (499, 503 timeout).
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var mbe *http.MaxBytesError
	var ne net.Error
	switch {
	case errors.As(err, &mbe):
		return rt.ErrBodyTooLarge
	case errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return rt.ErrBodyTimeout
	default:
		return rt.ErrInvalidInput
	}
}

// uploadFingerprint is the fingerprint of an idempotent upload: the one of a
// JSON request, with the media type and the name of the file, which change
// what the handler gets. JSON endpoints keep their fingerprints.
func uploadFingerprint(req *http.Request, body []byte, contentType string) string {
	h := sha256.New()
	h.Write([]byte(req.URL.EscapedPath()))
	h.Write([]byte{0})
	h.Write([]byte(req.URL.RawQuery))
	h.Write([]byte{0})
	// Each part with its length first, so that no two requests hash alike.
	for _, part := range [][]byte{[]byte(contentType), []byte(uploadName(req.Header)), body} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}
