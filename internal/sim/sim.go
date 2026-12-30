// Package sim runs an endpoint for real and records everything that happened
// inside (spans, SQL, response): as a simulation, inside a unit of work that is
// always rolled back, or as a traced request, which is a real request in every
// way (authentication, rate limits, committed changes).
package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/respond"
	"github.com/LautaroTiamat/dovela/trace"
)

// Limits of a simulation.
const (
	MaxBody     = 256 << 10 // Response body bytes kept in the result.
	MaxDuration = 30 * time.Second
	// StreamDuration is how long the events of a stream are collected.
	StreamDuration = 4 * time.Second
)

// Request describes the HTTP request to simulate.
type Request struct {
	Path    map[string]string `json:"path"`
	Query   map[string]string `json:"query"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body,omitempty"`
	// Upload is the file of an endpoint that takes one as its body
	// (UploadTypes), sent as the whole body instead of Body.
	Upload *Upload `json:"upload,omitempty"`
	// Cookies are the cookie fields of the console: values of the cookie
	// parameters that the endpoint declares, by name. The Cookie header of the
	// request is built from them alone (cookies.go).
	Cookies map[string]string `json:"cookies,omitempty"`
	// As is the caller that a simulation runs as, when the reader chose one
	// and may (identity.go). Never with a real request.
	As *As `json:"as,omitempty"`
}

// Upload is a file to send as the body of a request: its bytes, its media
// type and, optionally, its name, which goes in Content-Disposition.
type Upload struct {
	Name        string `json:"name,omitempty"`
	ContentType string `json:"content_type"`
	Data        []byte `json:"data"` // base64 in JSON
}

// Result is what happened.
type Result struct {
	Endpoint string            `json:"endpoint"`
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Status   int               `json:"status"`
	Headers  map[string]string `json:"headers"`
	Body     json.RawMessage   `json:"body,omitempty"`
	// BodyJSON is Body as text, for the docs console: a browser that parses
	// the result turns integers above 2^53 into other numbers, and the
	// console shows the response as the API sent it.
	BodyJSON  string `json:"body_json,omitempty"`
	BodyText  string `json:"body_text,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// File describes a response that is a file; its bytes are never kept,
	// and Body, BodyJSON and BodyText are empty.
	File       *FileInfo         `json:"file,omitempty"`
	Duration   time.Duration     `json:"duration_ns"`
	Spans      []trace.SpanData  `json:"spans"`
	Queries    []trace.QueryData `json:"queries"`
	RolledBack bool              `json:"rolled_back"`
	// ValuesHidden reports that the argument values and the rows of the
	// statements were left out: a real request reads and writes real data.
	// Its errors, of spans and statements, are then shown by kind and code
	// (trace.Recorder.RedactErrors), never with their text.
	ValuesHidden bool     `json:"values_hidden,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	// RollbackError is why the rollback of a simulation failed, for the
	// server's log; RolledBack is false then. Never sent to the browser.
	RollbackError error `json:"-"`
}

// FileInfo is what the docs show of a file response: never its bytes, which
// could run on the origin of the docs (HTML, SVG).
type FileInfo struct {
	Name        string `json:"name,omitempty"` // from Content-Disposition
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`        // bytes the handler wrote
	Disposition string `json:"disposition"` // "attachment" or "inline"
}

// BeginFunc starts the always-rolled-back unit of work. The function it
// returns rolls it back and reports whether that failed.
type BeginFunc func(ctx context.Context) (context.Context, func() error, error)

// bypassKey marks a request as an authorized simulation: the operator already
// authenticated against the docs, so endpoint authentication is skipped.
type bypassKey struct{}

// IsSimulation reports whether ctx belongs to an authorized simulation.
func IsSimulation(ctx context.Context) bool {
	v, _ := ctx.Value(bypassKey{}).(bool)
	return v
}

// Mark returns ctx marked as a simulation, as Run marks it, for the tests of
// database integrations that must refuse work outside the simulation's
// transaction.
func Mark(ctx context.Context) context.Context { return context.WithValue(ctx, bypassKey{}, true) }

// targetKey carries the endpoint a simulation was authorized for.
type targetKey struct{}

// Target returns the ID of the endpoint an authorized simulation may run, or
// "" outside a simulation. A route reached by a simulation for another
// endpoint must refuse to run: only the requested endpoint was checked to be
// simulable.
func Target(ctx context.Context) string {
	v, _ := ctx.Value(targetKey{}).(string)
	return v
}

// ParamError reports a missing path parameter in a simulation request.
type ParamError struct{ Name string }

func (e *ParamError) Error() string { return fmt.Sprintf("path parameter %q is required", e.Name) }

// ErrNotSimulable is returned when the endpoint cannot be simulated.
var ErrNotSimulable = errors.New("dovela: endpoint cannot be simulated")

// ErrUnknownEndpoint is returned for an endpoint the manifest does not list.
var ErrUnknownEndpoint = errors.New("dovela: unknown endpoint")

// Run executes ep through handler with begin's unit of work, then rolls it back.
func Run(ctx context.Context, handler http.Handler, begin BeginFunc, ep *model.Endpoint, req Request) (*Result, error) {
	if begin == nil || !ep.Simulable {
		return nil, ErrNotSimulable
	}
	if req.As != nil {
		if err := req.As.Validate(); err != nil {
			return nil, err
		}
	}
	res, err := execute(ctx, handler, begin, ep, req, "127.0.0.1:0")
	// The places of ep.SimulationWarnings are in code that the handler
	// reaches. Generated code opens the span of the inbound layer right
	// before it calls the handler, so a request that was refused earlier (an
	// input that does not validate, a body that is not JSON) has none, and
	// none of that code ran.
	if err == nil && res != nil && len(ep.SimulationWarnings) > 0 && reached(res.Spans, trace.LayerInbound) {
		res.Warnings = append(res.Warnings, WarnOutsideUnitOfWork)
	}
	return res, err
}

// Trace executes ep through handler as a real request from remoteAddr and
// records what happened inside. Unlike Run nothing is rolled back and nothing
// is bypassed: handler must be the complete middleware chain, so the request
// is authenticated, rate limited and logged like any other.
func Trace(ctx context.Context, handler http.Handler, ep *model.Endpoint, req Request, remoteAddr string) (*Result, error) {
	if req.As != nil {
		// A real request has the caller of its own credentials.
		return nil, &InputError{Reason: ReasonAsOnSend}
	}
	return execute(ctx, handler, nil, ep, req, remoteAddr)
}

// execute runs one request. With begin it is a simulation: authentication is
// bypassed and the unit of work is always rolled back.
func execute(ctx context.Context, handler http.Handler, begin BeginFunc, ep *model.Endpoint, req Request, remoteAddr string) (*Result, error) {
	target, err := buildURL(ep, req)
	if err != nil {
		return nil, err
	}
	cookie, err := cookieHeader(ep, req.Cookies)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, MaxDuration)
	defer cancel()

	rec := trace.NewRecorder()
	if begin == nil {
		// A real request: its errors may repeat the values of real data (a
		// duplicate key names the value), so they are recorded by kind.
		rec.RedactErrors()
	}
	ctx = trace.WithRecorder(ctx, rec)
	rollback := func() error { return nil }
	if begin != nil {
		ctx = context.WithValue(ctx, bypassKey{}, true)
		ctx = context.WithValue(ctx, targetKey{}, ep.ID)
		if req.As != nil && HasCaller(ep) {
			ctx = context.WithValue(ctx, asKey{}, req.As)
		}
		ctx, rollback, err = begin(ctx)
		if err != nil {
			return nil, fmt.Errorf("dovela: starting simulation: %w", err)
		}
	}
	if ep.Stream {
		// Not the transaction too, or the end would roll it back on its own,
		// and the rollback that follows could not tell.
		var end context.CancelFunc
		ctx, end = context.WithTimeout(ctx, StreamDuration)
		defer end()
	}
	rolledBack := false
	defer func() {
		if !rolledBack {
			_ = rollback() // a panic is on its way; the database discards the transaction anyway
		}
	}()

	var socket *Socket
	if ep.Message != nil {
		var messages [][]byte
		if len(req.Body) > 0 && string(req.Body) != "null" {
			messages = append(messages, slices.Concat([]byte(`{"id":"1","data":`), req.Body, []byte("}")))
			req.Body = nil
		}
		ctx, socket = withSocket(ctx, messages...)
	}
	var body *bytes.Reader
	upload := req.Upload != nil && len(ep.UploadTypes) > 0
	switch {
	case upload:
		body = bytes.NewReader(req.Upload.Data)
	case len(req.Body) > 0 && string(req.Body) != "null":
		body = bytes.NewReader(req.Body)
	default:
		body = bytes.NewReader(nil)
	}
	hr, err := http.NewRequestWithContext(ctx, ep.Method, target, body)
	if err != nil {
		return nil, fmt.Errorf("dovela: building simulated request: %w", err)
	}
	for k, v := range req.Headers {
		if allowedHeader(k) {
			hr.Header.Set(k, v)
		}
	}
	switch {
	case upload:
		// The file as the client would send it: its own type, and its name
		// in Content-Disposition, where dovela.ReadUpload finds it.
		hr.Header.Set("Content-Type", req.Upload.ContentType)
		hr.Header.Del("Content-Disposition")
		if req.Upload.Name != "" {
			if cd := mime.FormatMediaType("attachment", map[string]string{"filename": req.Upload.Name}); cd != "" {
				hr.Header.Set("Content-Disposition", cd)
			}
		}
	case len(req.Body) > 0:
		hr.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		// After the headers of the reader, among which Cookie is refused.
		hr.Header.Set("Cookie", cookie)
	}
	hr.RemoteAddr = remoteAddr

	w := newRecorder()
	w.file = len(ep.FileTypes) > 0
	start := time.Now()
	handler.ServeHTTP(w, hr)
	elapsed := time.Since(start)
	rbErr := rollback()
	rolledBack = true

	res := &Result{
		Endpoint: ep.ID, Method: ep.Method, URL: target, Status: w.status, Headers: map[string]string{},
		Duration: elapsed, Spans: rec.Spans(), Queries: rec.Queries(), RolledBack: begin != nil && rbErr == nil,
		RollbackError: rbErr,
	}
	if begin == nil {
		// A real request ran against real data: its statements are shown
		// without the values they carried or returned, which may belong to
		// other users. Simulations show them: their changes are rolled back.
		for i := range res.Queries {
			res.Queries[i].Args, res.Queries[i].Result = nil, nil
		}
		res.ValuesHidden = len(res.Queries) > 0
	}
	respond.Length(w.header, w.status, w.body.Len())
	keys := make([]string, 0, len(w.header))
	for k := range w.header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		values := w.header[k]
		if http.CanonicalHeaderKey(k) == "Set-Cookie" {
			values = maskSetCookies(values, req.Cookies)
		}
		res.Headers[k] = strings.Join(values, ", ")
	}
	maskCookies(res.Headers, req.Cookies)
	asIgnored := begin != nil && req.As != nil && !HasCaller(ep)
	if w.discard {
		res.File = fileInfo(w.header, w.written)
		res.Warnings = warnings(ep, res.Spans, len(res.Queries), rec.Truncated())
		if asIgnored {
			res.Warnings = append(res.Warnings, WarnAsIgnored)
		}
		if rbErr != nil {
			res.Warnings = append(res.Warnings, WarnRollbackFailed)
		}
		return res, nil
	}
	b := w.body.Bytes()
	if socket != nil && len(b) == 0 {
		b = socket.text()
	}
	if len(b) > MaxBody {
		b, res.Truncated = b[:MaxBody], true
	}
	if socket == nil && json.Valid(b) {
		res.Body = append(json.RawMessage(nil), bytes.TrimSpace(b)...)
		res.BodyJSON = string(res.Body)
	} else if len(b) > 0 {
		res.BodyText = string(b)
	}
	res.Warnings = warnings(ep, res.Spans, len(res.Queries), rec.Truncated())
	if asIgnored {
		res.Warnings = append(res.Warnings, WarnAsIgnored)
	}
	if rbErr != nil {
		res.Warnings = append(res.Warnings, WarnRollbackFailed)
	}
	return res, nil
}

// Warnings a simulation can report. The docs UI translates them.
const (
	WarnTruncated = "The trace was truncated: too many spans or queries."
	WarnNoSQL     = "No SQL was captured. Register the database instrumentation (for GORM: gormdovela.Instrument)."
	// WarnRollbackFailed: the changes were never committed, and a database
	// discards a transaction that is not committed, but the server could not
	// confirm it. Its log has the cause.
	WarnRollbackFailed = "The rollback could not be confirmed. The changes were never committed, so the database discards them; the server log has the cause."
	// WarnOutsideUnitOfWork: the analyzer found database access that the
	// unit of work does not cover in code that the endpoint reaches (rules
	// DOV501 and DOV502). The endpoint page names the places. A simulation
	// carries it when the request reached the handler; whether that code
	// then ran depends on the path that the request took.
	WarnOutsideUnitOfWork = "This endpoint reaches database code outside the unit of work. If that code ran, what it wrote was not rolled back."
	// WarnAsIgnored: the reader chose a caller for an endpoint that
	// authenticates nobody, so its handler has no caller.
	WarnAsIgnored = "The caller to simulate as was ignored: this endpoint does not authenticate its callers."
)

// warnings explains gaps in a trace. Missing SQL is reported only when the
// request reached an outbound adapter of an endpoint that uses tables: a
// request rejected earlier (bad input, missing key) never touches the database.
func warnings(ep *model.Endpoint, spans []trace.SpanData, queries int, truncated bool) []string {
	var out []string
	if truncated {
		out = append(out, WarnTruncated)
	}
	if queries == 0 && hasTables(ep) && reached(spans, trace.LayerOutbound) {
		out = append(out, WarnNoSQL)
	}
	return out
}

func reached(spans []trace.SpanData, layer trace.Layer) bool {
	for _, s := range spans {
		if s.Layer == layer {
			return true
		}
	}
	return false
}

func hasTables(ep *model.Endpoint) bool {
	for _, s := range ep.Flow {
		if len(s.Tables) > 0 {
			return true
		}
	}
	return false
}

// allowedHeader keeps executed requests from smuggling hop-by-hop or
// connection-level headers, cookies, or a client address of their choosing
// (the forwarding headers would let a traced request pose as another client).
func allowedHeader(k string) bool {
	switch http.CanonicalHeaderKey(k) {
	case "Host", "Connection", "Content-Length", "Transfer-Encoding", "Upgrade", "Te", "Trailer", "Cookie",
		"X-Forwarded-For", "X-Real-Ip", "Forwarded":
		return false
	}
	return true
}

func buildURL(ep *model.Endpoint, req Request) (string, error) {
	path := strings.TrimSuffix(ep.Path, "{$}")
	for _, p := range ep.Params {
		if p.In != "path" {
			continue
		}
		v, ok := req.Path[p.Name]
		if !ok || v == "" {
			return "", &ParamError{Name: p.Name}
		}
		path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(v), 1)
		path = strings.Replace(path, "{"+p.Name+"...}", url.PathEscape(v), 1)
	}
	q := url.Values{}
	keys := make([]string, 0, len(req.Query))
	for k := range req.Query {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if req.Query[k] != "" {
			q.Set(k, req.Query[k])
		}
	}
	u := "http://dovela.simulation" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u, nil
}

// recorder is a minimal http.ResponseWriter that buffers the response.
type recorder struct {
	header      http.Header
	status      int
	body        bytes.Buffer
	wroteHeader bool
	// file: the endpoint answers with files. A response that is one (it has
	// Content-Disposition), whatever its status, is counted, not kept:
	// discard, written.
	file    bool
	discard bool
	written int64
}

func newRecorder() *recorder { return &recorder{header: http.Header{}, status: http.StatusOK} }

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if r.wroteHeader {
		return
	}
	r.status, r.wroteHeader = status, true
	// Whatever its status: ServeFile sends a file with any final status,
	// and only a file has Content-Disposition (never a problem document).
	r.discard = r.file && status >= 200 && r.header.Get("Content-Disposition") != ""
}

// Flush does nothing: whoever reads the response gets it when it ends.
func (r *recorder) Flush() {}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	if r.discard {
		r.written += int64(len(b))
		return len(b), nil
	}
	if r.body.Len() < MaxBody+1 {
		room := MaxBody + 1 - r.body.Len()
		if len(b) > room {
			r.body.Write(b[:room])
			return len(b), nil
		}
		r.body.Write(b)
	}
	return len(b), nil
}

// fileInfo describes a file response from its headers and its size.
func fileInfo(h http.Header, size int64) *FileInfo {
	f := &FileInfo{ContentType: h.Get("Content-Type"), Size: size, Disposition: "attachment"}
	if d, params, err := mime.ParseMediaType(h.Get("Content-Disposition")); err == nil {
		f.Disposition = d
		// ParseMediaType decodes filename* (RFC 8187) into filename.
		f.Name = params["filename"]
	}
	return f
}
