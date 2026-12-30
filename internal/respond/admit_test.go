package respond

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// admitting sets the switch of EnableAdmission for one test.
func admitting(t *testing.T, on bool) {
	t.Helper()
	old := admission.Load()
	admission.Store(on)
	t.Cleanup(func() { admission.Store(old) })
}

// gate is a writer that admits bodies, as the one of the server does.
type gate struct {
	http.ResponseWriter
	refuse   error
	calls    []string
	released int
}

func (g *gate) AdmitBody(status int, contentType string, size int) (func(), error) {
	g.calls = append(g.calls, fmt.Sprintf("%d %s %d", status, contentType, size))
	if g.refuse != nil {
		return nil, g.refuse
	}
	return func() { g.released++ }, nil
}

// keeper is a writer that records responses, on the way to a gate.
type keeper struct {
	http.ResponseWriter
	kept []string
}

func (k *keeper) Unwrap() http.ResponseWriter { return k.ResponseWriter }

func (k *keeper) KeepRefused(status int, contentType string, header http.Header, body []byte) {
	k.kept = append(k.kept, fmt.Sprintf("%d %s %v %s", status, contentType, header, body))
}

// layer is a writer that does nothing but wrap another one.
type layer struct{ http.ResponseWriter }

func (l *layer) Unwrap() http.ResponseWriter { return l.ResponseWriter }

func layers(w http.ResponseWriter, n int) http.ResponseWriter {
	for range n {
		w = &layer{w}
	}
	return w
}

// failing is a connection that is gone.
type failing struct{ http.ResponseWriter }

func (failing) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

const jsonType = "application/json"

func TestAdmissionIsOffUntilEnabled(t *testing.T) {
	admitting(t, false)
	if Admitting() {
		t.Fatal("on")
	}
	rec := httptest.NewRecorder()
	g := &gate{ResponseWriter: rec, refuse: errors.New("no")}
	if err := JSON(g, 200, jsonType, "v"); err != nil || len(g.calls) != 0 || rec.Body.String() != "\"v\"\n" {
		t.Errorf("JSON: %v, calls %v, body %q", err, g.calls, rec.Body)
	}
	b, err := Encode("v")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Admit(g, 200, jsonType, nil); err != nil || b.admitted {
		t.Errorf("Admit: %v", err)
	}
	if err := b.Write(g, 200, jsonType); err != nil {
		t.Error(err)
	}
	if free, err := Announce(g, 200, jsonType, []byte("x")); free != nil || err != nil || len(g.calls) != 0 {
		t.Errorf("Announce: %v, calls %v", err, g.calls)
	}
	EnableAdmission()
	if !Admitting() {
		t.Error("EnableAdmission did nothing")
	}
}

func TestAdmission(t *testing.T) {
	admitting(t, true)

	// The gate is asked once, before anything is written, with the size of
	// the body, and gets its room back once the body is written.
	for depth := range maxUnwrap {
		rec := httptest.NewRecorder()
		g := &gate{ResponseWriter: rec}
		if err := JSON(layers(g, depth), 201, jsonType, map[string]int{"n": 1}); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(g.calls) != "[201 application/json 8]" || g.released != 1 || rec.Code != 201 || rec.Body.String() != "{\"n\":1}\n" {
			t.Errorf("behind %d writers: calls %v, released %d, %d %q", depth, g.calls, g.released, rec.Code, rec.Body)
		}
	}
	// The search stops after maxUnwrap writers, and at a writer that does
	// not unwrap.
	g := &gate{ResponseWriter: httptest.NewRecorder(), refuse: errors.New("no")}
	if err := JSON(layers(g, maxUnwrap), 200, jsonType, 1); err != nil || len(g.calls) != 0 {
		t.Errorf("behind %d writers: %v, calls %v", maxUnwrap, err, g.calls)
	}
	if err := JSON(struct{ http.ResponseWriter }{g}, 200, jsonType, 1); err != nil || len(g.calls) != 0 {
		t.Errorf("behind a writer that does not unwrap: %v, calls %v", err, g.calls)
	}
	if err := JSON(httptest.NewRecorder(), 200, jsonType, 1); err != nil {
		t.Errorf("without a gate: %v", err)
	}

	// A refusal: nothing is written, the error is the one of the gate, and
	// the first recorder on the way keeps the body.
	no := errors.New("too large")
	rec := httptest.NewRecorder()
	g = &gate{ResponseWriter: rec, refuse: no}
	behind := &keeper{ResponseWriter: rec}
	g.ResponseWriter = behind // a recorder after the gate is not reached
	inner := &keeper{ResponseWriter: g}
	outer := &keeper{ResponseWriter: layers(inner, 2)}
	if err := JSON(outer, 201, jsonType, "v"); !errors.Is(err, no) {
		t.Fatalf("error %v", err)
	}
	if len(rec.Header()) != 0 || rec.Body.Len() != 0 || rec.Flushed {
		t.Errorf("written: %v %q", rec.Header(), rec.Body)
	}
	if fmt.Sprint(outer.kept) != "[201 application/json map[] \"v\"\n]" || len(inner.kept) != 0 || len(behind.kept) != 0 || g.released != 0 {
		t.Errorf("kept %q, %q, %q", outer.kept, inner.kept, behind.kept)
	}

	// Admit asks before the caller touches the headers, hands the headers
	// to come to the recorder, and Write does not ask again.
	g = &gate{ResponseWriter: httptest.NewRecorder()}
	b, err := Encode("v")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Admit(g, 200, jsonType, nil); err != nil || !b.admitted {
		t.Fatal(err)
	}
	if err := b.Admit(g, 200, jsonType, nil); err != nil {
		t.Fatal(err)
	}
	if g.released != 0 {
		t.Error("released before the write")
	}
	if err := b.Write(g, 200, jsonType); err != nil || len(g.calls) != 1 || g.released != 1 {
		t.Errorf("write: %v, calls %v, released %d", err, g.calls, g.released)
	}
	g = &gate{ResponseWriter: httptest.NewRecorder(), refuse: no}
	k := &keeper{ResponseWriter: g}
	if b, err = Encode("w"); err != nil {
		t.Fatal(err)
	}
	if err := b.Admit(k, 202, jsonType, http.Header{"Location": {"/x"}}); !errors.Is(err, no) || fmt.Sprint(k.kept) != "[202 application/json map[Location:[/x]] \"w\"\n]" {
		t.Errorf("refused Admit: %v, kept %q", err, k.kept)
	}

	// The room comes back when the write fails too, and once.
	g = &gate{ResponseWriter: failing{httptest.NewRecorder()}}
	if err := JSON(g, 200, jsonType, "v"); err == nil || g.released != 1 {
		t.Errorf("failed write: %v, released %d", err, g.released)
	}
	// A body goes back to the pool without what it was admitted with.
	for range 100 {
		b, err := Encode("v")
		if err != nil {
			t.Fatal(err)
		}
		if b.admitted || b.free != nil {
			t.Fatal("a body from the pool is admitted")
		}
		b.release()
	}
	if g.released != 1 {
		t.Errorf("released %d times", g.released)
	}
}

func TestAnnounce(t *testing.T) {
	admitting(t, true)
	g := &gate{ResponseWriter: httptest.NewRecorder()}
	k := &keeper{ResponseWriter: g}
	free, err := Announce(k, 201, jsonType, []byte("12345"))
	if err != nil || free == nil || fmt.Sprint(g.calls) != "[201 application/json 5]" {
		t.Fatalf("%v, calls %v", err, g.calls)
	}
	free()
	if g.released != 1 {
		t.Errorf("released %d", g.released)
	}
	// Without a media type nothing is announced: a file.
	if free, err := Announce(k, 200, "", []byte("12345")); free != nil || err != nil || len(g.calls) != 1 {
		t.Errorf("no type: %v, calls %v", err, g.calls)
	}
	// A refused body is not handed to the recorder, which holds it already.
	g.refuse = errors.New("no room")
	if free, err := Announce(k, 200, jsonType, []byte("12345")); free != nil || !errors.Is(err, g.refuse) || len(k.kept) != 0 {
		t.Errorf("refused: %v, kept %v", err, k.kept)
	}
	if free, err := Announce(httptest.NewRecorder(), 200, jsonType, nil); free != nil || err != nil {
		t.Errorf("without a gate: %v", err)
	}
}

// quietWriter is a writer that allocates nothing.
type quietWriter struct{ h http.Header }

func (w *quietWriter) Header() http.Header         { return w.h }
func (w *quietWriter) WriteHeader(int)             {}
func (w *quietWriter) Write(b []byte) (int, error) { return len(b), nil }

// openGate admits everything and takes nothing.
type openGate struct{ quietWriter }

func (*openGate) AdmitBody(int, string, int) (func(), error) { return nil, nil }

// A response costs the same allocations with admission off, with it on and
// no gate, and with a gate that has nothing to do: the case of every server
// that sets none of the response settings.
func TestAdmissionAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts mean nothing with -race")
	}
	v := item{ID: 1, Name: "first"}
	small, large := v, v
	large.Name = string(make([]byte, 4000))
	for name, v := range map[string]item{"small": small, "large": large} {
		plain := &quietWriter{h: http.Header{}}
		open := &openGate{quietWriter{h: http.Header{}}}
		wrapped := layers(layers(open, 3), 0)
		run := func(w http.ResponseWriter) float64 {
			return testing.AllocsPerRun(200, func() {
				if err := JSON(w, 200, jsonType, v); err != nil {
					t.Fatal(err)
				}
			})
		}
		admitting(t, false)
		off := run(plain)
		admitting(t, true)
		if on := run(plain); on != off {
			t.Errorf("%s: %v allocations with admission on and no gate, %v with it off", name, on, off)
		}
		if on := run(open); on != off {
			t.Errorf("%s: %v allocations with a gate, %v with admission off", name, on, off)
		}
		if on := run(wrapped); on != off {
			t.Errorf("%s: %v allocations with a gate behind three writers, %v with admission off", name, on, off)
		}
	}
}

// holder is a recorder that keeps a refused body without a copy.
type holder struct {
	http.ResponseWriter
	body []byte
}

func (h *holder) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func (h *holder) KeepRefused(_ int, _ string, _ http.Header, body []byte) { h.body = body }

// A refused body is the Keeper's from then on: the buffer that held it is
// not used for the next response. Without a Keeper the buffer is used again.
func TestRefusedBodyIsHandedOver(t *testing.T) {
	admitting(t, true)
	no := errors.New("no room")
	for _, write := range []bool{false, true} {
		h := &holder{ResponseWriter: &gate{ResponseWriter: httptest.NewRecorder(), refuse: no}}
		b, err := Encode("the result of the operation")
		if err != nil {
			t.Fatal(err)
		}
		if write {
			err = b.Write(h, 201, jsonType)
		} else {
			err = b.Admit(h, 201, jsonType, nil)
		}
		if !errors.Is(err, no) || string(h.body) != "\"the result of the operation\"\n" {
			t.Fatalf("error %v, kept %q", err, h.body)
		}
		// b is free for the next response by now: whatever is encoded
		// into it must not reach the bytes that the Keeper holds.
		b.buf.Reset()
		b.buf.WriteString("another response, of somebody else")
		if string(h.body) != "\"the result of the operation\"\n" {
			t.Errorf("the kept body changed: %q", h.body)
		}
	}
	// Without a Keeper nobody holds the bytes, and the buffer stays.
	b, err := Encode("the result of the operation")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Admit(&gate{ResponseWriter: httptest.NewRecorder(), refuse: no}, 201, jsonType, nil); !errors.Is(err, no) || b.buf.Cap() == 0 {
		t.Errorf("error %v, a buffer of %d bytes", err, b.buf.Cap())
	}
}
