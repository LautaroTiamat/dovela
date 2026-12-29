package dovela

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// compressing is a shelf with HTTP_COMPRESSION and the default minimum.
func compressing(t *testing.T, opts ...Option) *shelf {
	t.Helper()
	return newShelf(t, append([]Option{withCompression(0)}, opts...)...)
}

// gunzip reads b with the gzip reader of the standard library, and returns
// what it holds and the comment of its header.
func gunzip(t *testing.T, b []byte) (plain []byte, comment string) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not gzip: %v (%d bytes, %.40q)", err, len(b), b)
	}
	zr.Multistream(false)
	plain, err = io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	return plain, zr.Comment
}

// wantGzip fails unless w is a compressed response whose body holds size
// bytes; it returns them.
func wantGzip(t *testing.T, name string, w *httptest.ResponseRecorder, size int) []byte {
	t.Helper()
	h := w.Header()
	if h.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%s: not compressed: %d %v", name, w.Code, h)
	}
	if got := h.Get("Content-Length"); got != strconv.Itoa(w.Body.Len()) || w.Body.Len() >= size {
		t.Errorf("%s: Content-Length %s, %d bytes sent for a body of %d", name, got, w.Body.Len(), size)
	}
	if vary := strings.ToLower(strings.Join(h.Values("Vary"), ",")); !strings.Contains(vary, "accept-encoding") && vary != "*" {
		t.Errorf("%s: Vary %q", name, h.Values("Vary"))
	}
	plain, _ := gunzip(t, w.Body.Bytes())
	if len(plain) != size {
		t.Errorf("%s: %d bytes after decompression, want %d", name, len(plain), size)
	}
	return plain
}

// wantPlain fails unless w is a response of size bytes sent as it is. A
// small body, and a replay, leave their length to net/http.
func wantPlain(t *testing.T, name string, w *httptest.ResponseRecorder, size int, vary string) {
	t.Helper()
	h := w.Header()
	if cl := h.Get("Content-Length"); h.Get("Content-Encoding") != "" || w.Body.Len() != size || cl != "" && cl != strconv.Itoa(size) {
		t.Errorf("%s: Content-Encoding %q, Content-Length %s, %d bytes, want %d as they are", name, h.Get("Content-Encoding"), h.Get("Content-Length"), w.Body.Len(), size)
	}
	if got := strings.Join(h.Values("Vary"), ","); got != vary {
		t.Errorf("%s: Vary %q, want %q", name, got, vary)
	}
}

func TestCompression(t *testing.T) {
	s := compressing(t)
	const size = 5000
	plain := s.get("/shelf?" + sized(size))
	wantPlain(t, "no Accept-Encoding", plain, size, "Accept-Encoding")

	w := s.get("/shelf?"+sized(size), "Accept-Encoding", "gzip")
	if got := wantGzip(t, "gzip", w, size); !bytes.Equal(got, plain.Body.Bytes()) {
		t.Errorf("the body changed: %.60q", got)
	}
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" || len(w.Header().Values("Vary")) != 1 {
		t.Errorf("%d %v", w.Code, w.Header())
	}

	// The minimum: one byte under it the body is sent as it is, and nothing
	// says that the response depends on Accept-Encoding, because it does not.
	wantPlain(t, "under the minimum", s.get("/shelf?"+sized(1023), "Accept-Encoding", "gzip"), 1023, "")
	wantGzip(t, "at the minimum", s.get("/shelf?"+sized(1024), "Accept-Encoding", "gzip"), 1024)
	other := newShelf(t, withCompression(4096))
	wantPlain(t, "under a minimum of 4096", other.get("/shelf?"+sized(4095), "Accept-Encoding", "gzip"), 4095, "")
	wantGzip(t, "at a minimum of 4096", other.get("/shelf?"+sized(4096), "Accept-Encoding", "gzip"), 4096)

	// Every JSON body that the server writes: another status, a vendor
	// type, an error.
	wantGzip(t, "202", s.get("/shelf?status=202&"+sized(size), "Accept-Encoding", "gzip"), size)
	if w := s.get("/shelf?as=vendor&"+sized(size), "Accept-Encoding", "gzip"); w.Header().Get("Content-Type") != "application/vnd.shelf.v2+json; charset=utf-8" {
		t.Errorf("vendor type: %v", w.Header())
	} else {
		wantGzip(t, "vendor type", w, size)
	}
	w = s.get("/shelf?as=problem&n=5000", "Accept-Encoding", "gzip")
	if w.Code != 404 || w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("problem document: %d %v", w.Code, w.Header())
	}
	var p problem
	body, _ := gunzip(t, w.Body.Bytes())
	if err := json.Unmarshal(body, &p); err != nil || p.Code != "item_not_found" || len(body) < 5000 {
		t.Errorf("problem document: %v %+v, %d bytes", err, p.Code, len(body))
	}

	// What the handler says in Vary stays.
	for vary, want := range map[string]string{"Origin": "Origin,Accept-Encoding", "accept-encoding": "accept-encoding", "Origin, Accept-Encoding": "Origin, Accept-Encoding", "*": "*"} {
		w := s.get("/shelf?"+sized(size)+"&vary="+strings.ReplaceAll(vary, " ", "+"), "Accept-Encoding", "gzip")
		wantGzip(t, "Vary "+vary, w, size)
		if got := strings.Join(w.Header().Values("Vary"), ","); got != want {
			t.Errorf("Vary %q became %q, want %q", vary, got, want)
		}
	}
}

// What Accept-Encoding asks for, through a request.
func TestCompressionAcceptEncoding(t *testing.T) {
	s := compressing(t)
	const size = 3000
	for value, gz := range map[string]bool{
		"gzip": true, "GZip": true, "gzip, deflate, br, zstd": true, "br;q=1.0, gzip;q=0.5": true, "*": true, "identity;q=0, gzip": true,
		"gzip;q=0": false, "identity": false, "br": false, "x-gzip": false, "*;q=0": false, "gzip;q=0, *": false, "gzip;q=7": false, "": false,
	} {
		w := s.get("/shelf?"+sized(size), "Accept-Encoding", value)
		if gz {
			wantGzip(t, value, w, size)
		} else {
			wantPlain(t, value, w, size, "Accept-Encoding")
		}
	}
	// Two header lines are one list.
	wantGzip(t, "two lines", s.get("/shelf?"+sized(size), "Accept-Encoding", "br", "Accept-Encoding", "gzip"), size)
	wantPlain(t, "two lines that disagree", s.get("/shelf?"+sized(size), "Accept-Encoding", "gzip", "Accept-Encoding", "gzip;q=0"), size, "Accept-Encoding")
}

func TestAcceptsGzip(t *testing.T) {
	many := func(n int, last string) string { return strings.Repeat("br,", n-1) + last }
	for _, c := range []struct {
		values []string
		want   bool
	}{
		{[]string{"gzip"}, true}, {[]string{"GZIP"}, true}, {[]string{" gzip\t"}, true}, {[]string{"gzip, deflate, br"}, true},
		{[]string{"deflate, gzip;q=1.0"}, true}, {[]string{"gzip;q=0.001"}, true}, {[]string{"gzip; q=0.5"}, true}, {[]string{"gzip ;q=1"}, true},
		{[]string{"gzip;Q=1"}, true}, {[]string{"gzip;q=1.000"}, true}, {[]string{"gzip;q=1."}, true}, {[]string{"gzip;q=0.5,"}, true},
		{[]string{",, gzip"}, true}, {[]string{"*"}, true}, {[]string{"*;q=0.1"}, true}, {[]string{"br;q=1.0, *;q=0.5"}, true},
		{[]string{"identity;q=0, gzip"}, true}, {[]string{"br", "gzip"}, true}, {[]string{"*;q=0, gzip"}, true}, {[]string{many(32, "gzip")}, true},
		{[]string{"x-gzip, gzip"}, true},

		{nil, false}, {[]string{""}, false}, {[]string{"identity"}, false}, {[]string{"deflate, br"}, false}, {[]string{"gzip;q=0"}, false},
		{[]string{"gzip;q=0.0"}, false}, {[]string{"gzip;q=0.000"}, false}, {[]string{"gzip;q=0."}, false}, {[]string{"*;q=0"}, false},
		{[]string{"gzip;q=0, *"}, false}, {[]string{"*;q=0.5, gzip;q=0"}, false}, {[]string{"gzip, gzip;q=0"}, false}, {[]string{"gzip;q=0, gzip"}, false},
		{[]string{"gzip", "gzip;q=0"}, false}, {[]string{"x-gzip"}, false}, {[]string{"gzipp"}, false}, {[]string{"gzi"}, false}, {[]string{"gzip q=1"}, false},
		{[]string{"gzip;q=2"}, false}, {[]string{"gzip;q=1.5"}, false}, {[]string{"gzip;q=1.0001"}, false}, {[]string{"gzip;q=0.0001"}, false},
		{[]string{"gzip;q=0.5000"}, false}, {[]string{"gzip;q=abc"}, false}, {[]string{"gzip;level=9"}, false}, {[]string{"gzip;q"}, false},
		{[]string{"gzip;q="}, false}, {[]string{"gzip;q=-1"}, false}, {[]string{"gzip;q=+1"}, false}, {[]string{"gzip;q=1e0"}, false},
		{[]string{"gzip;q=.5"}, false}, {[]string{"gzip;q=0.5;x=1"}, false}, {[]string{"gzip;"}, false}, {[]string{"gzip;q=0x1"}, false},
		{[]string{"gzip;q=1.5, *"}, false}, {[]string{"*;q=x"}, false}, {[]string{"identity;q=0"}, false}, {[]string{many(33, "gzip")}, false},
		{[]string{many(20, "br"), many(13, "gzip")}, false},
	} {
		if got := acceptsGzip(c.values); got != c.want {
			t.Errorf("%q: %t, want %t", c.values, got, c.want)
		}
		if got := acceptsGzipByTheBook(c.values); got != c.want {
			t.Errorf("%q: the reference says %t, want %t", c.values, got, c.want)
		}
	}
}

var weightByTheBook = regexp.MustCompile(`^[ \t]*[qQ]=(0(\.[0-9]{0,3})?|1(\.0{0,3})?)[ \t]*$`)

// acceptsGzipByTheBook answers as acceptsGzip must, written another way: the
// lines are one list; gzip decides when it is listed, "*" otherwise; any
// element of the one that decides with no weight over 0 says no.
func acceptsGzipByTheBook(values []string) bool {
	type answers struct{ yes, no bool }
	var gz, star answers
	codings := 0
	for _, el := range strings.Split(strings.Join(values, ","), ",") {
		name, weight, weighted := strings.Cut(el, ";")
		name = strings.Trim(name, " \t")
		if name == "" && !weighted {
			continue
		}
		if codings++; codings > 32 {
			return false
		}
		positive := true
		if weighted {
			positive = false
			if m := weightByTheBook.FindStringSubmatch(weight); m != nil {
				q, _ := strconv.ParseFloat(strings.TrimSuffix(m[1], "."), 64)
				positive = q > 0
			}
		}
		var which *answers
		switch {
		case strings.ToLower(name) == "gzip":
			which = &gz
		case name == "*":
			which = &star
		default:
			continue
		}
		if positive {
			which.yes = true
		} else {
			which.no = true
		}
	}
	if gz.yes || gz.no {
		return !gz.no
	}
	return star.yes && !star.no
}

func FuzzAcceptsGzip(f *testing.F) {
	for _, seed := range [][2]string{
		{"gzip", ""}, {"gzip;q=0", ""}, {"br, gzip;q=0.5, *;q=0", "identity"}, {"*", "gzip;q=0.000"}, {"gzip;q=1.000", "GZIP ; q=0.1"},
		{"x-gzip, deflate", "*;q=0.001"}, {";q=1,,gzip;", "gzip;q=1;q=0"}, {strings.Repeat("a,", 40) + "gzip", "\tgzip\t;\tq=1\t"},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		for _, values := range [][]string{{a}, {a, b}, {b, a}, {a + "," + b}} {
			got := acceptsGzip(values)
			if want := acceptsGzipByTheBook(values); got != want {
				t.Fatalf("%q: %t, the reference says %t", values, got, want)
			}
			all := strings.ToLower(strings.Join(values, ","))
			if got && !strings.Contains(all, "gzip") && !strings.Contains(all, "*") {
				t.Fatalf("%q accepts gzip without naming it", values)
			}
			// A refusal anywhere in the list is final.
			if acceptsGzip(append([]string{"gzip;q=0"}, values...)) || acceptsGzip(append(values[:len(values):len(values)], "gzip;q=0")) {
				t.Fatalf("%q with gzip;q=0 accepts gzip", values)
			}
		}
		// The two lines are one list.
		if acceptsGzip([]string{a, b}) != acceptsGzip([]string{a + "," + b}) {
			t.Fatalf("%q and %q are read differently on one line", a, b)
		}
	})
}

// The responses that are never compressed, each for its own reason.
func TestCompressionRules(t *testing.T) {
	s := compressing(t)
	const size = 5000
	target := "/shelf?" + sized(size)
	gz := []string{"Accept-Encoding", "gzip"}
	with := func(more ...string) []string { return append(append([]string{}, gz...), more...) }
	for name, c := range map[string]struct {
		target string
		header []string
		gzip   bool
		vary   string
	}{
		"plain request":                            {target, gz, true, ""},
		"bearer token":                             {target, with("Authorization", "Bearer abc.def"), true, ""},
		"bearer token, lower case":                 {target, with("Authorization", "bearer abc"), true, ""},
		"encoded by the handler":                   {target + "&ce=br", gz, false, ""},
		"identity by the handler":                  {target + "&ce=identity", gz, false, ""},
		"a range of the handler":                   {target + "&status=206&cr=bytes+0-4999/9000", gz, false, ""},
		"206 alone":                                {target + "&status=206", gz, false, ""},
		"Content-Range with 200":                   {target + "&cr=bytes+0-4999/9000", gz, false, ""},
		"request for a range":                      {target, with("Range", "bytes=0-99"), false, ""},
		"request for an odd range":                 {target, with("Range", "pages=1"), false, ""},
		"basic credentials":                        {target, with("Authorization", "Basic dXNlcjpwYXNz"), false, ""},
		"digest credentials":                       {target, with("Authorization", `Digest username="u"`), false, ""},
		"negotiate":                                {target, with("Authorization", "Negotiate YII="), false, ""},
		"scheme alone":                             {target, with("Authorization", "Bearer"), true, ""},
		"something before a bearer":                {target, with("Authorization", "Basic x, Bearer y"), false, ""},
		"no scheme":                                {target, with("Authorization", ""), false, ""},
		"two credentials":                          {target, with("Authorization", "Bearer abc", "Authorization", "Basic dXNlcjpwYXNz"), false, ""},
		"endpoint that reads a cookie, with it":    {"/session?" + sized(size), with("Cookie", "sid=abc"), false, ""},
		"endpoint that reads a cookie, without it": {"/session?" + sized(size), gz, false, ""},
		"another cookie on another endpoint":       {target, with("Cookie", "theme=dark"), true, ""},
		"a strong ETag":                            {target + "&etag=%22v1%22", gz, false, ""},
		"a weak ETag":                              {target + "&etag=W/%22v1%22", gz, true, ""},
		"Content-Digest":                           {target + "&cd=sha-256%3D:abc%3D:", gz, false, ""},
		"Repr-Digest":                              {target + "&rd=sha-256%3D:abc%3D:", gz, false, ""},
		"Digest":                                   {target + "&dg=sha-256%3Dabc%3D", gz, false, ""},
		"Content-MD5":                              {target + "&md5=abc%3D%3D", gz, false, ""},
		"no-transform":                             {target + "&cc=public,+no-transform", gz, false, ""},
		"another Cache-Control":                    {target + "&cc=public,+max-age%3D60", gz, true, ""},
	} {
		w := s.get(c.target, c.header...)
		if c.gzip {
			wantGzip(t, name, w, size)
			continue
		}
		if enc := w.Header().Get("Content-Encoding"); enc == "gzip" || w.Body.Len() != size {
			t.Errorf("%s: Content-Encoding %q, %d bytes", name, enc, w.Body.Len())
		}
		if got := strings.Join(w.Header().Values("Vary"), ","); got != c.vary {
			t.Errorf("%s: Vary %q, want %q", name, got, c.vary)
		}
	}

	// A client certificate, whoever asked for it; TLS alone changes nothing.
	r := s.request("GET", target, gz...)
	r.TLS = &tls.ConnectionState{}
	w := httptest.NewRecorder()
	s.srv.Handler().ServeHTTP(w, r)
	wantGzip(t, "TLS", w, size)
	r = s.request("GET", target, gz...)
	r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}
	w = httptest.NewRecorder()
	s.srv.Handler().ServeHTTP(w, r)
	wantPlain(t, "client certificate", w, size, "")

	// HEAD, a file, what the handler writes by itself, and every request
	// that no HTTP client sent.
	if w := s.do("HEAD", target, gz...); w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" || w.Header().Get("Content-Length") != strconv.Itoa(size) {
		t.Errorf("HEAD: %v", w.Header())
	}
	if w := s.get("/file?n=5000", gz...); w.Code != 200 || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" || w.Body.Len() < 5000 {
		t.Errorf("file: %d %v", w.Code, w.Header())
	}
	if w := s.get(target+"&as=raw", gz...); w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" || w.Body.Len() != size {
		t.Errorf("written by the handler: %v", w.Header())
	}
	if w := s.get(target+"&as=other", gz...); w.Header().Get("Content-Encoding") != "" || w.Body.String() != otherBody {
		t.Errorf("another body than the one announced: %v %.40q", w.Header(), w.Body)
	}
	if w := s.get(target+"&as=nobody", gz...); w.Code != 304 || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" {
		t.Errorf("a status that carries no body: %d %v", w.Code, w.Header())
	}
	if w := s.get(target+"&as=otherstatus", gz...); w.Code != 202 || w.Header().Get("Content-Encoding") != "" || w.Body.String() != strings.Repeat("y", size) {
		t.Errorf("another status than the one announced: %d %v %.40q", w.Code, w.Header(), w.Body)
	}
	if w := s.get(target+"&as=flushheld", gz...); w.Code != 202 || !w.Flushed || w.Header().Get("Content-Encoding") != "" || w.Body.Len() != size || !strings.HasPrefix(w.Body.String(), `{"text":"xxx`) {
		t.Errorf("a flush between the status and the body: %d %v %.40q", w.Code, w.Header(), w.Body)
	}
	if w := s.get(target+"&as=status", gz...); w.Code != 202 || w.Header().Get("Content-Encoding") != "" || w.Body.Len() != 0 {
		t.Errorf("a status alone after a body was announced: %d %v", w.Code, w.Header())
	}
	wantGzip(t, "a body announced twice", s.get(target+"&as=twice", gz...), size)
	if w := s.get(target+"&as=abandon", gz...); w.Code != 404 || w.Header().Get("Content-Encoding") != "" || problemOf(t, w).Code != "item_not_found" {
		t.Errorf("an error after a body was announced: %d %v", w.Code, w.Header())
	}
	if w := s.get(target+"&as=panic", gz...); w.Code != 500 || w.Header().Get("Content-Encoding") != "" || problemOf(t, w).Code != "internal_error" {
		t.Errorf("a panic after a body was announced: %d %v", w.Code, w.Header())
	}
	s.inner(t, size)
}

// A strong ETag names the bytes of the body, and the client sends it back in
// If-Match: a response that has one is never compressed. One with a weak
// ETag is, and the 304 that answers in its place has the same Vary.
func TestCompressionETag(t *testing.T) {
	s := compressing(t)
	const size = 5000
	gz := []string{"Accept-Encoding", "gzip"}
	strong, weak := "/shelf?"+sized(size)+"&etag=%22v1%22", "/shelf?"+sized(size)+"&etag=W/%22v1%22"
	for name, header := range map[string][]string{"gzip": gz, "no Accept-Encoding": nil, "gzip refused": {"Accept-Encoding", "gzip;q=0"}} {
		w := s.get(strong, header...)
		wantPlain(t, "strong, "+name, w, size, "")
		if w.Header().Get("ETag") != `"v1"` {
			t.Errorf("strong, %s: ETag %s", name, w.Header().Get("ETag"))
		}
	}
	if w := s.get("/shelf?"+sized(size)+"&etag=+%22v1%22", gz...); w.Header().Get("Content-Encoding") != "" {
		t.Errorf("a strong ETag after a space: %v", w.Header())
	}
	if w := s.get(weak, gz...); w.Header().Get("ETag") != `W/"v1"` {
		t.Errorf("weak: ETag %s", w.Header().Get("ETag"))
	} else {
		wantGzip(t, "weak", w, size)
	}
	wantPlain(t, "weak, no Accept-Encoding", s.get(weak), size, "Accept-Encoding")

	// The 304 of a response that depends on Accept-Encoding says so, like
	// its 200, whatever the request accepts; nothing else of it changes.
	for _, sent := range []string{`"v1"`, `W/"v1"`, `"v0", W/"v1"`, `*`} {
		for _, header := range [][]string{{"Accept-Encoding", "gzip"}, nil} {
			w := s.get(weak, append([]string{"If-None-Match", sent}, header...)...)
			if w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("ETag") != `W/"v1"` || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Content-Length") != "" ||
				w.Header().Get("Vary") != "Accept-Encoding" {
				t.Errorf("weak, If-None-Match %s, %v: %d, %d bytes, %v", sent, header, w.Code, w.Body.Len(), w.Header())
			}
		}
		// A response with a strong ETag is the same for every client.
		w := s.get(strong, "Accept-Encoding", "gzip", "If-None-Match", sent)
		if w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("ETag") != `"v1"` || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" {
			t.Errorf("strong, If-None-Match %s: %d, %d bytes, %v", sent, w.Code, w.Body.Len(), w.Header())
		}
	}
	if w := s.get(weak, "Accept-Encoding", "gzip", "If-None-Match", `"v2"`); w.Code != 200 || w.Header().Get("ETag") != `W/"v1"` || w.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("If-None-Match of another version: %d %v", w.Code, w.Header())
	}
	// A Vary that the handler set stays, and is not repeated.
	if w := s.get(weak+"&vary=Accept-Encoding,+Origin", "If-None-Match", `W/"v1"`); w.Code != 304 || strings.Join(w.Header().Values("Vary"), "|") != "Accept-Encoding, Origin" {
		t.Errorf("a 304 with its own Vary: %d %v", w.Code, w.Header().Values("Vary"))
	}
	// Under the minimum nothing is compressed for anybody: no Vary.
	if w := s.get("/shelf?"+sized(1000)+"&etag=W/%22v1%22", "Accept-Encoding", "gzip", "If-None-Match", `W/"v1"`); w.Code != 304 || w.Header().Get("Vary") != "" {
		t.Errorf("a 304 under the minimum: %d %v", w.Code, w.Header())
	}
}

func TestSentAsItIs(t *testing.T) {
	for _, c := range []struct {
		h    http.Header
		want bool
	}{
		{http.Header{}, false},
		{http.Header{"Etag": {`W/"a"`}}, false},
		{http.Header{"Etag": {`"a"`}}, true},
		{http.Header{"Etag": {`W/"a"`, `"b"`}}, true},
		{http.Header{"Etag": {`w/"a"`}}, true}, // not a weak tag: the prefix is W/
		{http.Header{"Etag": {""}}, true},
		{http.Header{"Content-Encoding": {"identity"}}, true},
		{http.Header{"Content-Range": {"bytes 0-1/2"}}, true},
		{http.Header{"Content-Digest": {"sha-256=:abc=:"}}, true},
		{http.Header{"Repr-Digest": {"sha-256=:abc=:"}}, true},
		{http.Header{"Digest": {"sha-256=abc="}}, true},
		{http.Header{"Content-Md5": {"abc=="}}, true},
		{http.Header{"Cache-Control": {"no-transform"}}, true},
		{http.Header{"Cache-Control": {"public, No-Transform"}}, true},
		{http.Header{"Cache-Control": {"public"}, "X": {"no-transform"}}, false},
		{http.Header{"Cache-Control": {"public", "max-age=3,no-transform "}}, true},
		{http.Header{"Cache-Control": {"no-transformer"}}, false},
	} {
		if got := sentAsItIs(c.h); got != c.want {
			t.Errorf("%v: %t", c.h, got)
		}
	}
}

// Two responses with the same body differ in length, by less than 64 bytes,
// and both are plain gzip: the length does not tell the exact size of the
// compressed body.
func TestCompressionPadding(t *testing.T) {
	s := compressing(t)
	const size = 5000
	lengths := map[int]bool{}
	low, high := 1<<30, 0
	for range 60 {
		w := s.get("/shelf?"+sized(size), "Accept-Encoding", "gzip")
		wantGzip(t, "padded", w, size)
		_, comment := gunzip(t, w.Body.Bytes())
		if len(comment) < 1 || len(comment) > 64 || strings.Trim(comment, "x") != "" {
			t.Fatalf("comment %q", comment)
		}
		n := w.Body.Len()
		lengths[n], low, high = true, min(low, n), max(high, n)
	}
	if len(lengths) < 8 || high-low > 63 {
		t.Errorf("%d lengths from %d to %d", len(lengths), low, high)
	}
}

// Over a connection: the length on the wire is the one of the compressed
// bytes, the access log counts those, and a handler that flushes first gets
// its body through as it is.
func TestCompressionOnTheWire(t *testing.T) {
	s := compressing(t)
	addr := serveOn(t, s.srv)
	c := rawDial(t, addr)
	const size = 20000
	resp, body := c.get(t, "/shelf?"+sized(size)+"&etag=W/%22v1%22", "Accept-Encoding", "gzip", "X-Request-Id", "wire-1")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Encoding") != "gzip" || resp.ContentLength != int64(len(body)) || len(resp.TransferEncoding) != 0 ||
		resp.Header.Get("ETag") != `W/"v1"` || resp.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("%d %v, %d bytes, Content-Length %d, %v", resp.StatusCode, resp.Header, len(body), resp.ContentLength, resp.TransferEncoding)
	}
	if plain, _ := gunzip(t, body); len(plain) != size {
		t.Errorf("%d bytes after decompression", len(plain))
	}
	logged := func(id string) map[string]any {
		for range 400 {
			for _, line := range strings.Split(s.log.logged(), "\n") {
				var m map[string]any
				if json.Unmarshal([]byte(line), &m) == nil && m["msg"] == "request" && m["request_id"] == id {
					return m
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("no access-log line of %s", id)
		return nil
	}
	if m := logged("wire-1"); m["bytes"] != float64(len(body)) || m["status"] != float64(200) {
		t.Errorf("logged %v bytes, %d were sent", m["bytes"], len(body))
	}
	// The same connection goes on: the lengths were right.
	resp, body = c.get(t, "/shelf?"+sized(size), "X-Request-Id", "wire-2")
	if resp.Header.Get("Content-Encoding") != "" || len(body) != size || resp.ContentLength != size {
		t.Fatalf("without gzip: %v, %d bytes", resp.Header, len(body))
	}
	if m := logged("wire-2"); m["bytes"] != float64(size) {
		t.Errorf("logged %v bytes, %d were sent", m["bytes"], size)
	}
	resp, body = c.get(t, "/shelf?as=flush&"+sized(size), "Accept-Encoding", "gzip")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Encoding") != "" || len(body) != size || !strings.HasPrefix(string(body), `{"text":"xxx`) {
		t.Fatalf("after a flush: %d %v, %d bytes", resp.StatusCode, resp.Header, len(body))
	}
	resp, body = c.get(t, "/shelf?"+sized(size), "Accept-Encoding", "gzip", "If-None-Match", `"v0"`)
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.ContentLength != int64(len(body)) {
		t.Fatalf("last: %v", resp.Header)
	}
}

// An idempotent response is stored as the handler wrote it, and each
// request, the first or a retry, gets it as its own Accept-Encoding asks.
func TestCompressionOfReplays(t *testing.T) {
	s := compressing(t, WithIdempotency(nil, 0))
	const size = 5000
	target := "/shelf?" + sized(size) + "&etag=W/%22v1%22&location=/shelf/7"
	first := s.do("POST", target, "Idempotency-Key", "k1", "Accept-Encoding", "gzip")
	if first.Code != 201 || first.Header().Get("ETag") != `W/"v1"` || first.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("first: %d %v", first.Code, first.Header())
	}
	want := wantGzip(t, "first", first, size)

	plain := s.do("POST", target, "Idempotency-Key", "k1")
	if plain.Code != 201 || plain.Header().Get("Idempotent-Replayed") != "true" || plain.Header().Get("ETag") != `W/"v1"` || plain.Header().Get("Location") != "/shelf/7" ||
		!bytes.Equal(plain.Body.Bytes(), want) {
		t.Fatalf("replay without gzip: %d %v", plain.Code, plain.Header())
	}
	wantPlain(t, "replay without gzip", plain, size, "Accept-Encoding")

	again := s.do("POST", target, "Idempotency-Key", "k1", "Accept-Encoding", "gzip")
	if again.Code != 201 || again.Header().Get("Idempotent-Replayed") != "true" || again.Header().Get("ETag") != `W/"v1"` || again.Header().Get("Location") != "/shelf/7" {
		t.Fatalf("replay with gzip: %d %v", again.Code, again.Header())
	}
	if got := wantGzip(t, "replay with gzip", again, size); !bytes.Equal(got, want) {
		t.Error("the replay holds another body")
	}
	// A replay follows the rules of its own request.
	if w := s.do("POST", target, "Idempotency-Key", "k1", "Accept-Encoding", "gzip", "Range", "bytes=0-1"); w.Header().Get("Content-Encoding") != "" || w.Body.Len() != size {
		t.Errorf("replay for a request with Range: %v", w.Header())
	}
	if s.runs.Load() != 1 {
		t.Errorf("%d runs", s.runs.Load())
	}
	// A stored file is replayed as it is.
	for i := range 2 {
		w := s.do("POST", "/file?n=5000", "Idempotency-Key", "k2", "Accept-Encoding", "gzip")
		if w.Code != 200 || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" || w.Body.Len() < 5000 || (w.Header().Get("Idempotent-Replayed") == "true") != (i == 1) {
			t.Errorf("file, attempt %d: %d %v", i, w.Code, w.Header())
		}
	}
}

// Event streams and WebSockets are not touched.
func TestCompressionLeavesStreams(t *testing.T) {
	srv, _ := streamServer(t, forever(2), withCompression(0))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close) // after the client of open has left
	resp, r := open(t, ts.URL+"/items/events", "Accept-Encoding", "gzip")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Encoding") != "" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	for i := range 3 { // the retry time, then the events
		if b := block(t, r); i > 0 && !strings.Contains(b, fmt.Sprintf(`"n":%d`, i-1)) {
			t.Errorf("event %d: %q", i-1, b)
		}
	}

	sock, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), withCompression(0))
	c := dial(t, sock, u, "/items/desk", "Accept-Encoding", "gzip")
	c.in <- `{"id":"1","data":{"n":1}}`
	if a := answerOf(t, c.next(t)); a.Event != "dovela.ok" {
		t.Errorf("answer %+v", a)
	}
}

// What bounds the cost of compression: a fixed number of compressors, a body
// that does not shrink is sent as it is, and so is every body while all the
// compressors are busy or memory is short.
func TestCompressionBounds(t *testing.T) {
	s := compressing(t)
	pool := s.srv.gzip
	if cap(pool.free) != min(runtime.GOMAXPROCS(0), maxCompressors) || len(pool.free) != cap(pool.free) {
		t.Fatalf("%d compressors, %d free", cap(pool.free), len(pool.free))
	}
	const size = 5000
	gz := []string{"Accept-Encoding", "gzip"}
	target := "/shelf?" + sized(size) + "&etag=W/%22v1%22"

	// Random bytes do not shrink.
	noise := make([]byte, 4096)
	_, _ = rand.Read(noise)
	if z := s.srv.compress(noise); z != nil {
		t.Errorf("random bytes compressed to %d", len(z.b))
	}
	if z := s.srv.compress(bytes.Repeat([]byte("a"), 4096)); z == nil || len(z.b) >= 200 {
		t.Error("a run of one letter was not compressed")
	} else {
		z.release()
	}
	if len(pool.free) != cap(pool.free) {
		t.Fatalf("%d of %d compressors are free", len(pool.free), cap(pool.free))
	}

	// Every compressor is busy.
	var taken []*gzip.Writer
	for range cap(pool.free) {
		taken = append(taken, <-pool.free)
	}
	w := s.get(target, gz...)
	wantPlain(t, "compressors busy", w, size, "Accept-Encoding")
	if w.Header().Get("ETag") != `W/"v1"` {
		t.Errorf("compressors busy: ETag %s", w.Header().Get("ETag"))
	}
	for _, zw := range taken {
		pool.free <- zw
	}
	wantGzip(t, "compressors free again", s.get(target, gz...), size)

	// Memory runs short while a request is handled (a request that comes
	// later is refused before its handler runs).
	guarded := compressing(t)
	guarded.srv.mem.limit = 1 // as if it watched
	t.Cleanup(func() { memWatch.pressure.Store(false) })
	wantPlain(t, "under pressure", guarded.get(target+"&as=pressure", gz...), size, "Accept-Encoding")
	if !memWatch.pressure.Load() {
		t.Fatal("no pressure")
	}
	wantGzip(t, "a server that does not watch memory", s.get(target, gz...), size)
	memWatch.pressure.Store(false)
	wantGzip(t, "after the pressure", guarded.get(target, gz...), size)

	// Many at once: each one is whole, compressed or not.
	results := make(chan *httptest.ResponseRecorder, 64)
	for range cap(results) {
		go func() { results <- s.get(target, gz...) }()
	}
	for range cap(results) {
		w := <-results
		if w.Header().Get("Content-Encoding") == "gzip" {
			wantGzip(t, "at once", w, size)
		} else {
			wantPlain(t, "at once", w, size, "Accept-Encoding")
		}
	}
	if len(pool.free) != cap(pool.free) {
		t.Errorf("%d of %d compressors are free", len(pool.free), cap(pool.free))
	}
}

// A compressed copy whose buffer is over 64 KiB is counted in the body
// budget while it is written, and is not made when the budget has no room
// for it.
func TestCompressionAndTheBodyBudget(t *testing.T) {
	base := Memory().Bodies
	const size, budget = 300 * kib, 2 * mib
	gz := []string{"Accept-Encoding", "gzip"}
	// A body of random letters: its compressed copy is about half of it.
	target := "/shelf?as=noise&" + sized(size)
	for _, budgeted := range []bool{false, true} {
		opts := []Option{withMemory(memoryConfig{bodyMemory: budget})}
		if budgeted {
			opts = append(opts, withResponseBudget(0))
		}
		s := compressing(t, opts...)
		slow := newSlowWriter()
		done := s.serve(slow, s.request("GET", target, gz...))
		<-slow.started
		during, copies := s.used(), s.srv.gzipHeld.Load()
		close(slow.release)
		<-done
		sent := int64(slow.n)
		if slow.header.Get("Content-Encoding") != "gzip" || slow.header.Get("Content-Length") != strconv.FormatInt(sent, 10) || sent <= 64*kib || sent >= size {
			t.Fatalf("budgeted %t: %v, %d bytes sent of %d", budgeted, slow.header, sent, size)
		}
		// The whole buffer of the copy is counted, not only what it holds;
		// it never grows to the size of the body.
		if copies < sent || copies >= size {
			t.Errorf("budgeted %t: %d bytes counted for a copy of %d", budgeted, copies, sent)
		}
		want := copies
		if budgeted {
			want += size // the body and its copy are both in memory
		}
		if during != want {
			t.Errorf("budgeted %t: %d bytes of the budget taken while %d compressed bytes are written, want %d", budgeted, during, sent, want)
		}
		if s.used() != 0 || s.srv.gzipHeld.Load() != 0 || Memory().Bodies != base {
			t.Errorf("budgeted %t: %d bytes are still taken (%d by copies)", budgeted, s.used(), s.srv.gzipHeld.Load())
		}

		// Without room for the copy, the body goes as it is: the room left
		// is that of a buffer of 64 KiB, which is not counted, and less
		// than the next size.
		hold := int64(budget - 100*kib)
		if budgeted {
			hold -= size
		}
		if err := s.srv.bodies.take(context.Background(), hold, 0); err != nil {
			t.Fatal(err)
		}
		w := s.get(target, gz...)
		wantPlain(t, fmt.Sprintf("budgeted %t, no room for the copy", budgeted), w, size, "Accept-Encoding")
		if w.Code != 200 || s.used() != hold || s.srv.gzipHeld.Load() != 0 {
			t.Errorf("budgeted %t: %d, %d bytes taken, want %d", budgeted, w.Code, s.used(), hold)
		}
		// A copy under 64 KiB takes nothing, so it is still made.
		if !budgeted {
			wantGzip(t, "a small copy", s.get("/shelf?"+sized(size), gz...), size)
		}
		s.srv.bodies.give(hold)
		wantGzip(t, "with room again", s.get(target, gz...), size)
		if s.used() != 0 || s.srv.gzipHeld.Load() != 0 || Memory().Bodies != base {
			t.Errorf("budgeted %t: %d bytes are still taken", budgeted, s.used())
		}
	}
}

// The compressed copies of large bodies take at most a quarter of the body
// budget together: slow readers of compressed responses leave the rest to
// the bodies of requests, and the next response goes as it is.
func TestCompressionSharesTheBodyBudget(t *testing.T) {
	const size, budget = 300 * kib, 2 * mib
	gz := []string{"Accept-Encoding", "gzip"}
	target := "/shelf?as=noise&" + sized(size)
	s := compressing(t, withMemory(memoryConfig{bodyMemory: budget}))
	var finish []func()
	read := func() *slowWriter {
		slow := newSlowWriter()
		done := s.serve(slow, s.request("GET", target, gz...))
		<-slow.started
		finish = append(finish, func() { close(slow.release); <-done })
		return slow
	}
	if first := read(); first.header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("the first slow reader: %v", first.header)
	}
	one := s.used()
	if one <= 64*kib || one > budget/gzipBudgetShare {
		t.Fatalf("one copy takes %d bytes", one)
	}
	fit := int(budget / gzipBudgetShare / one)
	for i := 1; i < fit; i++ {
		if r := read(); r.header.Get("Content-Encoding") != "gzip" {
			t.Fatalf("slow reader %d of %d that fit: %v", i+1, fit, r.header)
		}
	}
	// As many slow readers as anybody opens: the copies stay within their
	// share, and the others get the body as it is.
	for range 4 {
		if r := read(); r.header.Get("Content-Encoding") != "" || r.header.Get("Vary") != "Accept-Encoding" || r.header.Get("Content-Length") != strconv.Itoa(size) {
			t.Fatalf("a slow reader beyond the share: %v", r.header)
		}
	}
	if used := s.used(); used != int64(fit)*one || used > budget/gzipBudgetShare || s.srv.gzipHeld.Load() != used {
		t.Errorf("%d bytes of the budget taken by %d copies of %d (counted %d)", used, fit, one, s.srv.gzipHeld.Load())
	}
	// The rest of the budget is there for a request body.
	if err := s.srv.bodies.take(context.Background(), budget-budget/gzipBudgetShare, 0); err != nil {
		t.Errorf("three quarters of the budget: %v", err)
	} else {
		s.srv.bodies.give(budget - budget/gzipBudgetShare)
	}
	for _, f := range finish {
		f()
	}
	if s.used() != 0 || s.srv.gzipHeld.Load() != 0 {
		t.Errorf("%d bytes are still taken (%d by copies)", s.used(), s.srv.gzipHeld.Load())
	}
	wantGzip(t, "afterwards", s.get(target, gz...), size)
}

// The buffer of a compressed body is counted whole, from 64 KiB on, before
// it is made.
func TestGzipBodyCountsItsBuffer(t *testing.T) {
	s := compressing(t, withMemory(memoryConfig{bodyMemory: 4 * mib}))
	g := &gzipBody{max: 600 * kib, srv: s.srv}
	chunk := bytes.Repeat([]byte("x"), 10*kib)
	for len(g.b)+len(chunk) <= g.max {
		if _, err := g.Write(chunk); err != nil {
			t.Fatalf("at %d bytes: %v", len(g.b), err)
		}
		want := int64(cap(g.b))
		if want <= budgetedResponse {
			want = 0
		}
		if g.held != want || s.used() != want || s.srv.gzipHeld.Load() != want {
			t.Fatalf("%d bytes in a buffer of %d: %d counted (%d in the budget), want %d", len(g.b), cap(g.b), g.held, s.used(), want)
		}
		if cap(g.b) > g.max {
			t.Fatalf("a buffer of %d bytes for at most %d", cap(g.b), g.max)
		}
	}
	if _, err := g.Write(chunk); err != errNotSmaller {
		t.Errorf("past the size of the body: %v", err)
	}
	g.release()
	if s.used() != 0 || s.srv.gzipHeld.Load() != 0 {
		t.Errorf("%d bytes are still taken", s.used())
	}
	// A buffer that would pass the share of the copies is not made.
	g = &gzipBody{max: 2 * mib, srv: s.srv}
	var err error
	for err == nil {
		_, err = g.Write(chunk)
	}
	if err != errNoGzipRoom || cap(g.b) > mib || g.held != int64(cap(g.b)) || s.used() != g.held {
		t.Errorf("%v with a buffer of %d, %d counted", err, cap(g.b), g.held)
	}
	g.release()
	if s.used() != 0 || s.srv.gzipHeld.Load() != 0 {
		t.Errorf("%d bytes are still taken", s.used())
	}
}

// The memory that compression can hold is part of the plan: it is taken out
// of what the connections share, and a limit that cannot hold one compressor
// refuses the setting.
func TestCompressionMemoryPlan(t *testing.T) {
	procs := min(runtime.GOMAXPROCS(0), maxCompressors)
	on := settings{compression: true}
	for limit, want := range map[int64]int{0: procs, 256 * mib: min(procs, 12), 20 * mib: 1, 20*mib - 1: 0, 40 * mib: min(procs, 2), 1 << 40: procs} {
		if got := on.compressors(limit); got != want || on.compressorMemory(limit) != int64(want)*compressorBytes {
			t.Errorf("limit %d: %d compressors, want %d", limit, got, want)
		}
		if (&settings{}).compressors(limit) != 0 {
			t.Errorf("limit %d: compressors without compression", limit)
		}
	}

	keepGoLimit(t)
	server := func(limit string, change func(*Settings)) (*Server, error) {
		fakeCgroup(t, "0::/\n", map[string]string{"cgroup.controllers": "cpu memory", "memory.max": limit + "\n", "memory.current": "1\n"})
		s := plainSettings()
		s.HTTP.Compression = true
		if change != nil {
			change(&s)
		}
		return settingsServer(t, s)
	}
	srv, err := server("268435456", nil)
	if err != nil {
		t.Fatal(err)
	}
	n := min(procs, 12)
	if want := (256*mib - n*compressorBytes) / memPerConnection; srv.mem.conns != want || srv.mem.conns >= 128 || cap(srv.gzip.free) != n {
		t.Errorf("256 MiB: %d connections, want %d; %d compressors, want %d", srv.mem.conns, want, cap(srv.gzip.free), n)
	}
	// A cap set by hand stays.
	if srv, err = server("268435456", func(s *Settings) { s.HTTP.MaxConnections = 500 }); err != nil || srv.mem.conns != 500 {
		t.Errorf("a cap by hand: %v", err)
	}
	if srv, err = server("20971520", nil); err != nil || cap(srv.gzip.free) != 1 {
		t.Errorf("20 MiB: %v", err)
	}
	_, err = server("20971519", nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP_COMPRESSION") || !strings.Contains(err.Error(), "20971520") {
		t.Errorf("under 20 MiB: %v", err)
	}
	// Without compression the same limit starts, as before.
	if _, err = server("20971519", func(s *Settings) { s.HTTP.Compression = false }); err != nil {
		t.Errorf("under 20 MiB without compression: %v", err)
	}
}

// One compressor holds no more memory than the plan counts for it.
func TestCompressorSize(t *testing.T) {
	data := bytes.Repeat([]byte(`{"name":"a value that repeats","n":12345},`), 25000) // 1 MiB
	least := uint64(1 << 62)
	for range 5 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		zw, err := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = zw.Write(data)
		_ = zw.Close()
		zw.Reset(io.Discard)
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(zw)
		least = min(least, after.TotalAlloc-before.TotalAlloc)
	}
	if least > compressorBytes || least < compressorBytes/4 {
		t.Errorf("a compressor allocated %d bytes; the plan counts %d", least, compressorBytes)
	}
}
