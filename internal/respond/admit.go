package respond

import (
	"bytes"
	"net/http"
)

// Admission lets the server look at a body before it is written: its size is
// known, and nothing of the response has been sent. The server uses it to
// refuse a body over HTTP_MAX_RESPONSE_BYTES, to count a large body in the
// memory budget while it is written, and to learn that the next write is a
// whole body that it may compress. Nothing here runs until EnableAdmission
// is called: a process whose servers use none of this does one atomic load
// for each body.

// Admitter is implemented by the writer that the server puts on the
// connection. AdmitBody is called with the status, the media type and the
// size of a body before anything of the response is written. An error
// refuses the body: nothing is written, and the error is the one of the
// write. Otherwise release, when it is not nil, is called once the body is
// written or given up.
type Admitter interface {
	AdmitBody(status int, contentType string, size int) (release func(), err error)
}

// Keeper is implemented by a writer that records responses. It receives a
// body that an Admitter refused, with the headers that the handler chose for
// it (nil without any) and that are not in the response yet, so that the
// result of the handler is not lost. The body is the Keeper's from then on:
// it may hold it without a copy, and nobody else uses it again.
type Keeper interface {
	KeepRefused(status int, contentType string, header http.Header, body []byte)
}

// maxUnwrap is how many writers the search for an Admitter goes through.
const maxUnwrap = 8

// EnableAdmission makes Body.Write, Body.Admit and Announce look for an Admitter
// among the writers of a response. dovela.New calls it for a server that
// caps, counts or compresses its responses. It cannot be turned off: a
// server that needs none of it answers the search at once.
func EnableAdmission() { admission.Store(true) }

// Admitting reports whether EnableAdmission was called.
func Admitting() bool { return admission.Load() }

// Admit asks the Admitter of w, if it has one, to take the body before the
// caller changes the headers of the response: header holds the ones that the
// caller is about to add, for a Keeper. A second call does nothing. When the
// body is refused, Admit returns the error and b must not be used again.
// Write calls it by itself for a body that was not admitted.
func (b *Body) Admit(w http.ResponseWriter, status int, contentType string, header http.Header) error {
	if !admission.Load() || b.admitted {
		return nil
	}
	if err := b.admit(w, status, contentType, header); err != nil {
		b.release()
		return err
	}
	return nil
}

func (b *Body) admit(w http.ResponseWriter, status int, contentType string, header http.Header) error {
	free, kept, err := admit(w, status, contentType, header, b.buf.Bytes())
	if err != nil {
		if kept {
			// The Keeper holds the bytes: the buffer is not used again.
			b.buf = bytes.Buffer{}
		}
		return err
	}
	b.admitted, b.free = true, free
	return nil
}

// unadmit gives back what the Admitter took for b.
func (b *Body) unadmit() {
	free := b.free
	b.admitted, b.free = false, nil
	if free != nil {
		free()
	}
}

// admit hands body to the Admitter of w, and to its Keeper when the body is
// refused: kept reports that. Without an Admitter it does nothing.
func admit(w http.ResponseWriter, status int, contentType string, header http.Header, body []byte) (free func(), kept bool, err error) {
	a, k := find(w)
	if a == nil {
		return nil, false, nil
	}
	if free, err = a.AdmitBody(status, contentType, len(body)); err != nil && k != nil {
		k.KeepRefused(status, contentType, header, body)
		kept = true
	}
	return free, kept, err
}

// find returns the Admitter of w and the Keeper that comes before it:
// w itself, or a writer that the Unwrap methods lead to. The Admitter is
// never unwrapped, so what comes after it is not disturbed.
func find(w http.ResponseWriter) (Admitter, Keeper) {
	var keeper Keeper
	for range maxUnwrap {
		if a, ok := w.(Admitter); ok {
			return a, keeper
		}
		if k, ok := w.(Keeper); ok && keeper == nil {
			keeper = k
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = u.Unwrap()
	}
	return nil, nil
}

// Announce hands a body that is already encoded, such as a stored response,
// to the Admitter of w, like Body.Write does for its own. The caller then
// sets its headers and writes the status and the body in one Write, and
// calls free, when it is not nil, once that is done. A refused body returns
// the error, and the caller writes nothing: the headers are as they were.
// The body is not handed to a Keeper, which holds it already. With an empty
// contentType, or before EnableAdmission, Announce does nothing.
func Announce(w http.ResponseWriter, status int, contentType string, body []byte) (free func(), err error) {
	if !admission.Load() || contentType == "" {
		return nil, nil
	}
	a, _ := find(w)
	if a == nil {
		return nil, nil
	}
	return a.AdmitBody(status, contentType, len(body))
}
