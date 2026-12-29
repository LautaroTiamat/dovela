package grpcdovela

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/LautaroTiamat/dovela"
)

// serviceDesc builds the grpc.ServiceDesc of the contract: one unary handler
// per operation, each running Server.Invoke, and one stream handler for each
// operation with an upload or a file (files.go) or that streams events
// (events.go).
func (c *contract) serviceDesc(srv *dovela.Server, log *slog.Logger, g gate) *grpc.ServiceDesc {
	sd := &grpc.ServiceDesc{ServiceName: c.pkg + "." + c.service, HandlerType: (*any)(nil), Metadata: c.file}
	// With methods that are streams, the first unary call that arrives through
	// a unary interceptor says so once: see intercepted.
	var note *sync.Once
	if slices.ContainsFunc(c.methods, (*method).streaming) {
		note = new(sync.Once)
	}
	for _, m := range c.methods {
		md := c.methodDesc(m)
		full := "/" + sd.ServiceName + "/" + m.name
		h := &handler{c: c, m: m, srv: srv, log: log, in: md.Input(), out: md.Output(), gate: g, lateTimer: c.set.hardened()}
		if m.streaming() {
			handle := h.stream
			if m.events {
				h.event = newEventFields(h.out)
				handle = h.follow
			} else {
				h.transfer = newTransfer(h)
			}
			sd.Streams = append(sd.Streams, grpc.StreamDesc{StreamName: m.name, Handler: handle, ClientStreams: m.upload, ServerStreams: m.serverStreams()})
			continue
		}
		sd.Methods = append(sd.Methods, grpc.MethodDesc{
			MethodName: m.name,
			Handler: func(_ any, ctx context.Context, dec func(any) error, ic grpc.UnaryServerInterceptor) (_ any, err error) {
				defer h.recovered(ctx, &err)
				in := &request{Message: dynamicpb.NewMessage(h.in)}
				defer in.free()
				if err := dec(in); err != nil {
					return nil, err
				}
				if !h.lateTimer {
					received(ctx)
				}
				if err := h.gate.enter(ctx); err != nil {
					return nil, err
				}
				if h.lateTimer {
					// The time to send the message also covers the wait for
					// the gate: a message that waits longer is dropped with
					// its call.
					received(ctx)
				}
				err = in.decode()
				if in.refused != nil || err != nil {
					h.gate.leave()
					if in.refused != nil {
						return nil, in.refused
					}
					return nil, err
				}
				if ic == nil {
					// The decoded request is converted in the same slot: a
					// request that left the gate holding its decoded message
					// to queue again would not count against the budget.
					call, err := h.convert(ctx, in)
					return h.invoke(ctx, call, err)
				}
				h.gate.leave()
				if note != nil {
					note.Do(func() { intercepted(ctx, log, c.set) })
				}
				return ic(ctx, in, &grpc.UnaryServerInfo{FullMethod: full}, func(ctx context.Context, req any) (any, error) {
					msg, ok := req.(proto.Message)
					if !ok {
						return nil, status.Error(codes.Internal, "grpcdovela: an interceptor replaced the request")
					}
					return h.call(ctx, msg)
				})
			},
		})
	}
	return sd
}

// intercepted logs, once for a server, that the application has unary
// interceptors and methods that are streams (GRPC_FILES, GRPC_EVENTS). gRPC
// runs unary interceptors for unary methods only, so what such an interceptor
// enforces (an authorization of its own, an audit record) does not run for the
// upload, file and event methods. The server learns that there are unary
// interceptors only when gRPC hands them to a unary call, so this is logged at
// the first one.
func intercepted(ctx context.Context, log *slog.Logger, s Settings) {
	which := "the upload and file methods of GRPC_FILES"
	switch {
	case s.Files && s.Events:
		which = "the upload, file and event methods of GRPC_FILES and GRPC_EVENTS"
	case s.Events:
		which = "the event methods of GRPC_EVENTS"
	}
	log.InfoContext(ctx, "grpcdovela: the server has unary interceptors, which gRPC does not run for "+which+" (they are streams): what must also run for them goes in a stream interceptor")
}

type handler struct {
	c       *contract
	m       *method
	srv     *dovela.Server
	log     *slog.Logger
	in, out protoreflect.MessageDescriptor
	gate    gate
	// lateTimer: the hardened receive path, where the read timeout of a call
	// stops once it has its slot of the gate, not before.
	lateTimer bool
	// transfer is set for a method with an upload or a file, and event for one
	// that streams events.
	transfer *transfer
	event    *eventFields
	untapped sync.Once
}

// call converts and runs a request that went through the interceptors.
func (h *handler) call(ctx context.Context, req proto.Message) (any, error) {
	if err := h.gate.enter(ctx); err != nil {
		return nil, err
	}
	call, err := h.convert(ctx, req)
	return h.invoke(ctx, call, err)
}

// convert runs request in the slot of the gate the caller holds, and leaves it.
func (h *handler) convert(ctx context.Context, req proto.Message) (dovela.Call, error) {
	defer h.gate.leave()
	return h.request(ctx, req.ProtoReflect())
}

// recovered answers a call that panicked: gRPC recovers nothing, so a panic
// would stop the process. The server answers those of the operations itself,
// except http.ErrAbortHandler, which asks for the connection to be cut; a
// call ends with Internal instead, and the connection serves the others.
func (h *handler) recovered(ctx context.Context, err *error) {
	v := recover()
	if v == nil {
		return
	}
	if v != http.ErrAbortHandler {
		h.log.ErrorContext(ctx, "grpcdovela: a call panicked", "operation", h.m.op.ID, "panic", v, "stack", string(debug.Stack()))
	}
	*err = status.Error(codes.Internal, "internal error")
}

// invoke runs a converted call; err is the conversion's.
func (h *handler) invoke(ctx context.Context, call dovela.Call, err error) (any, error) {
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	res, err := h.srv.Invoke(ctx, call)
	if err != nil {
		// A path parameter that is missing or not usable.
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if md := responseMetadata(res.Header); len(md) > 0 {
		_ = grpc.SetHeader(ctx, md)
	}
	if !res.OK() {
		return nil, problemStatus(res.Problem(), h.srv.App().Name)
	}
	return h.output(ctx, res)
}

// output turns the JSON of a successful result into the response message.
func (h *handler) output(ctx context.Context, res *dovela.Result) (*dynamicpb.Message, error) {
	out := dynamicpb.NewMessage(h.out)
	if h.out.FullName() == wktEmpty || len(res.Body) == 0 {
		return out, nil
	}
	v, err := decodeJSON(res.Body)
	if err == nil && v == nil && h.m.wrap == "" {
		return out, nil // a null where the operation documents it: the empty message
	}
	if err == nil {
		if h.m.wrap != "" {
			v = map[string]any{h.m.wrap: v}
		}
		err = h.c.fromJSON(out, v)
	}
	if err != nil {
		h.log.ErrorContext(ctx, "grpcdovela: the response does not match the operation's schema", "operation", h.m.op.ID, "error", err, "request_id", res.Header.Get("X-Request-Id"))
		return nil, status.Error(codes.Internal, "internal error")
	}
	return out, nil
}

// request turns a request message into a call.
func (h *handler) request(ctx context.Context, msg protoreflect.Message) (dovela.Call, error) {
	call := dovela.Call{Operation: h.m.op.ID, Path: map[string]string{}, Query: url.Values{}, Header: requestHeader(ctx), Transport: "grpc"}
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		call.RemoteAddr = p.Addr.String()
		if p.Addr.Network() != "tcp" {
			// A unix socket or an in-memory listener: the peer is on this
			// host, such as a sidecar proxy. Its calls are limited as the
			// local host's, and its x-forwarded-for counts when 127.0.0.1 is
			// a trusted proxy.
			call.RemoteAddr = localPeer
		}
	}
	fields := msg.Descriptor().Fields()
	for _, pf := range h.m.params {
		fd := fields.ByName(protoreflect.Name(pf.field))
		if !msg.Has(fd) {
			continue
		}
		var values []string
		if fd.IsList() {
			l := msg.Get(fd).List()
			for i := range l.Len() {
				s, err := paramString(fd, l.Get(i))
				if err != nil {
					return call, err
				}
				values = append(values, s)
			}
		} else {
			s, err := paramString(fd, msg.Get(fd))
			if err != nil {
				return call, err
			}
			values = []string{s}
		}
		switch pf.param.In {
		case "path":
			call.Path[pf.param.Name] = strings.Join(values, ",")
		case "query":
			call.Query[pf.param.Name] = values
		case "header":
			call.Header[http.CanonicalHeaderKey(pf.param.Name)] = values
		}
	}
	if h.m.body != "" {
		fd := fields.ByName(protoreflect.Name(h.m.body))
		var err error
		switch {
		case msg.Has(fd):
			call.Body, err = h.c.appendField(nil, fd, msg.Get(fd))
		case fd.IsList():
			call.Body = []byte("[]")
		case fd.IsMap():
			call.Body = []byte("{}")
		}
		if err != nil {
			return call, errors.New("body." + err.Error())
		}
	}
	return call, nil
}

// extensionPrefix starts the ErrorInfo metadata keys of the extensions of a
// problem ("ext_legacy_code"), so that an extension never takes request_id
// or a key that a later release adds.
const extensionPrefix = "ext_"

// localPeer is the address of a peer that has none (a unix socket).
const localPeer = "127.0.0.1:0"

// requestHeader turns the incoming metadata into request headers: the
// credentials (authorization, the API key header), x-request-id,
// accept-language, if-match, traceparent... gRPC's own keys, binary values
// and if-none-match (gRPC has no "not modified" answer) are left out.
func requestHeader(ctx context.Context) http.Header {
	h := http.Header{}
	md, _ := metadata.FromIncomingContext(ctx)
	for k, vs := range md {
		if strings.HasPrefix(k, ":") || strings.HasPrefix(k, "grpc-") || strings.HasSuffix(k, "-bin") {
			continue
		}
		switch k {
		case "content-type", "te", "if-none-match", "user-agent":
			continue
		}
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	return h
}

// responseHeaders are the response headers sent as header metadata.
var responseHeaders = []string{"X-Request-Id", "Etag", "Location", "Last-Modified", "Retry-After", "Content-Language", "Deprecation", "Sunset", "Idempotent-Replayed"}

func responseMetadata(h http.Header) metadata.MD {
	md := metadata.MD{}
	for _, k := range responseHeaders {
		if vs := h.Values(k); len(vs) > 0 {
			md[strings.ToLower(k)] = vs
		}
	}
	return md
}

// codeOf maps an HTTP status to a gRPC code, as google.rpc.Code documents
// the correspondence.
func codeOf(status int) codes.Code {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusUnsupportedMediaType:
		return codes.InvalidArgument
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound, http.StatusGone:
		return codes.NotFound
	case http.StatusConflict:
		return codes.Aborted
	case http.StatusPreconditionFailed, http.StatusPreconditionRequired:
		return codes.FailedPrecondition
	case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return codes.ResourceExhausted
	case 499:
		return codes.Canceled
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return codes.Unimplemented
	case http.StatusServiceUnavailable, http.StatusBadGateway:
		return codes.Unavailable
	case http.StatusGatewayTimeout:
		return codes.DeadlineExceeded
	}
	switch {
	case status >= 500:
		return codes.Internal
	case status >= 400:
		return codes.FailedPrecondition
	}
	return codes.Unknown
}

// problemStatus turns a problem into a gRPC status with the standard error
// details: ErrorInfo (the problem code, the request ID and the extensions,
// as ext_<name>), BadRequest (field errors) and RetryInfo (Retry-After).
func problemStatus(p *dovela.Problem, domain string) error {
	msg := p.Detail
	if msg == "" {
		msg = p.Title
	}
	st := status.New(codeOf(p.Status), msg)
	info := &errdetails.ErrorInfo{Reason: p.Code, Domain: domain, Metadata: map[string]string{}}
	if p.RequestID != "" {
		info.Metadata["request_id"] = p.RequestID
	}
	for name, v := range p.Extensions {
		info.Metadata[extensionPrefix+name] = v
	}
	details := []protoadapt.MessageV1{info}
	if len(p.Errors) > 0 {
		br := &errdetails.BadRequest{}
		for _, fe := range p.Errors {
			br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{Field: fe.Field, Description: fe.Message, Reason: fe.Rule})
		}
		details = append(details, br)
	}
	if p.RetryAfter > 0 {
		details = append(details, &errdetails.RetryInfo{RetryDelay: durationpb.New(p.RetryAfter)})
	}
	if withDetails, err := st.WithDetails(details...); err == nil {
		st = withDetails
	}
	return st.Err()
}
