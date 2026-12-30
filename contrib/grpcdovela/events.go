package grpcdovela

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/live"
)

// Streams of events (Settings.Events). An operation that sends a stream of
// events is a server-streaming method, run by dovela.Server.InvokeStream: the
// limits, the heartbeats, the check of the credentials, the maximum duration
// and the logs are those of the streams over HTTP.
//
// Nothing here waits without a bound for a client that does not read. gRPC
// takes a message only while less than 64 KiB of the call wait to leave, so
// a client that stops reading makes SendMsg wait, and with it the stream,
// whose events wait in the server up to its own bound. When the time that the
// server gives to a write passes, the call is canceled, with the function that
// Transport.tap made for it.

// The fields of the message of an event.
const (
	eventID   = "id"
	eventName = "event"
	eventData = "data"
)

// resetEvent is the name of live.Reset, as over HTTP.
const resetEvent = "dovela.reset"

// eventFields are the fields of the message of a method that streams events;
// data is nil when the operation documents no output.
type eventFields struct{ id, name, data protoreflect.FieldDescriptor }

func newEventFields(md protoreflect.MessageDescriptor) *eventFields {
	fs := md.Fields()
	return &eventFields{id: fs.ByName(eventID), name: fs.ByName(eventName), data: fs.ByName(eventData)}
}

// follow is the handler of a method that streams events.
func (h *handler) follow(_ any, stream grpc.ServerStream) (err error) {
	ctx := stream.Context()
	defer h.recovered(ctx, &err)
	cancel, err := h.canceler(ctx)
	if err != nil {
		return err
	}
	call, err := h.only(ctx, stream)
	if err != nil {
		return err
	}
	// The transport that stops ends its streams, also when the server that
	// would tell them goes on.
	tapped := receiveOf(ctx)
	closing := tapped.closing
	run, leave := context.WithCancel(ctx)
	defer leave()
	defer context.AfterFunc(closing, leave)()

	sink := &eventSink{h: h, stream: stream, cancel: cancel, deadline: tapped.deadline}
	res, err := h.srv.InvokeStream(run, call, dovela.EventSink{Start: sink.start, Event: sink.event})
	if err != nil {
		if errors.Is(err, dovela.ErrStreamOperation) {
			return status.Error(codes.Unimplemented, err.Error())
		}
		// A path parameter that is missing or not usable.
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if !sink.started {
		_ = stream.SetHeader(responseMetadata(res.Header))
	}
	return h.ended(ctx, res, sink, closing.Err() != nil)
}

// only reads the one message of a call. The decoded message is not kept: the
// call may last for hours.
func (h *handler) only(ctx context.Context, stream grpc.ServerStream) (dovela.Call, error) {
	in := &request{Message: dynamicpb.NewMessage(h.in)}
	defer in.free()
	return h.first(ctx, stream, in)
}

// ended is the status of a call whose stream ended as res says. It is OK only
// for a stream that sent everything: a client that gets any other status
// connects again, from the last ID it has, or knows why it cannot.
func (h *handler) ended(ctx context.Context, res *dovela.Result, sink *eventSink, closing bool) error {
	switch {
	case sink.mismatch:
		return status.Error(codes.Internal, "internal error")
	case closing && (res.StreamEnd == "client" || res.StreamEnd == "" && res.Status == statusClientClosed):
		// This transport canceled it.
		return tryAgain("shutdown")
	case res.Status == http.StatusRequestHeaderFieldsTooLarge && res.StreamEnd == "":
		// Too large, as a message is. The code of a 431 stays the one of any
		// other 4xx for the methods of v1.2.0, which never answer it.
		return withCode(problemStatus(res.Problem(), h.srv.App().Name), codes.ResourceExhausted)
	case !res.OK():
		return problemStatus(res.Problem(), h.srv.App().Name)
	}
	switch res.StreamEnd {
	case "done":
		if sink.err != nil { // the server does not call that done
			return status.Error(codes.Internal, "internal error")
		}
		return nil
	case "client", "slow":
		// The client left, or did not read in time. gRPC wrote the status of
		// the call when sending failed.
		if _, ok := status.FromError(sink.err); ok && sink.err != nil {
			return sink.err
		}
		if err := ctx.Err(); errors.Is(err, context.DeadlineExceeded) {
			return status.FromContextError(err).Err() // the deadline of the client
		}
		return status.Error(codes.Canceled, "grpcdovela: the events were not read")
	case "":
		// The handler answered something else than a stream.
		h.log.ErrorContext(ctx, "grpcdovela: the operation answered without a stream of events", "operation", h.m.op.ID, "status", res.Status, "request_id", res.Header.Get("X-Request-Id"))
		return status.Error(codes.Internal, "internal error")
	}
	return tryAgain(res.StreamEnd)
}

// withCode returns the status of err with another code.
func withCode(err error, code codes.Code) error {
	p := status.Convert(err).Proto()
	p.Code = int32(code)
	return status.ErrorProto(p)
}

// statusClientClosed is the status of a request whose context was canceled.
const statusClientClosed = 499

// tryAgain is the status of a stream that ended although there may be more
// events: the client connects again, as an EventSource does by itself.
func tryAgain(reason string) error {
	return status.Errorf(codes.Unavailable, "grpcdovela: the stream ended (%s): connect again", reason)
}

// eventSink sends the events of a call (dovela.EventSink). The server calls it
// from one goroutine at a time, and is done with it when InvokeStream returns.
type eventSink struct {
	h      *handler
	stream grpc.ServerStream
	cancel context.CancelFunc

	// deadline is the one of the client, if any (receive.deadline).
	deadline time.Time

	started   bool
	requestID string
	err       error // of the last message that was sent
	mismatch  bool  // an event could not be written as the contract says
}

// errMismatch ends the stream as a failure of the server, which the server
// reports: it is the problem of a stream that fails over HTTP.
var errMismatch = fault.Internal("internal_error", "An unexpected error occurred.")

// lateFor is how long the messages that wait may still leave after a deadline
// that an interceptor gave to the call, before the call is canceled: a client
// that reads then gets the status of the deadline.
const lateFor = time.Second

// start sends the metadata before the first event.
func (s *eventSink) start(header http.Header) error {
	s.started, s.requestID = true, header.Get("X-Request-Id")
	return s.stream.SendHeader(responseMetadata(header))
}

func (s *eventSink) event(ctx context.Context, e live.Event[json.RawMessage]) error {
	msg, err := s.h.eventMessage(e)
	if err != nil {
		s.mismatch = true
		s.h.log.ErrorContext(ctx, "grpcdovela: an event does not match the operation's schema", "operation", s.h.m.op.ID, "error", withoutData(err), "request_id", s.requestID)
		return errMismatch
	}
	if msg == nil {
		return nil
	}
	// The server gives the client some time to read: canceling the call is
	// what unblocks SendMsg when it passes. A transport that stops, which also
	// ends ctx, does not cut the message on its way. gRPC itself ends a call at
	// the deadline of its client, and only at that one: the deadline that an
	// interceptor gives to the context means nothing to it.
	if d, ok := ctx.Deadline(); ok {
		if s.deadline.IsZero() || d.Before(s.deadline) {
			if given, has := s.stream.Context().Deadline(); has && !d.Before(given) {
				d = given.Add(lateFor)
			}
			timer := time.AfterFunc(time.Until(d), s.cancel)
			defer timer.Stop()
		}
	} else {
		defer context.AfterFunc(ctx, s.cancel)()
	}
	// The access of the caller ended, and with it the time of this message,
	// before the deadline that ctx had (dovela.EventSink).
	defer context.AfterFunc(ctx, func() {
		if errors.Is(context.Cause(ctx), os.ErrDeadlineExceeded) {
			s.cancel()
		}
	})()
	s.err = s.stream.SendMsg(msg)
	return s.err
}

// eventMessage returns the message of e, or nil for a kind of event that this
// version does not know. It is a new one each time: gRPC may read a sent
// message later.
func (h *handler) eventMessage(e live.Event[json.RawMessage]) (*dynamicpb.Message, error) {
	name := ""
	switch e.Kind {
	case live.Data:
		if name = e.Name; name == "" {
			name = "message"
		}
	case live.Position:
	case live.Reset:
		name = resetEvent
	default:
		return nil, nil
	}
	if !utf8.ValidString(e.ID) || !utf8.ValidString(name) {
		// A string of protobuf cannot hold it, and an ID that is changed would
		// resume from somewhere else.
		return nil, errors.New("the ID or the name of the event is not valid UTF-8")
	}
	msg := dynamicpb.NewMessage(h.out)
	if e.ID != "" {
		msg.Set(h.event.id, protoreflect.ValueOfString(e.ID))
	}
	if name != "" {
		msg.Set(h.event.name, protoreflect.ValueOfString(name))
	}
	if e.Kind != live.Data || h.event.data == nil {
		return msg, nil
	}
	v, err := decodeJSON(e.Data)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return msg, nil // null leaves the field unset
	}
	return msg, h.c.setField(msg, h.event.data, v)
}

// mapKey matches the keys that setField writes in its errors.
var mapKey = regexp.MustCompile(`\["(?:[^"\\]|\\.)*"\]`)

// withoutData is the text of an error of setField for the log: where the
// data does not match and how, without the values and keys that the error
// quotes.
func withoutData(err error) string {
	var leaf error
	var value *valueError
	var date *time.ParseError
	var num *strconv.NumError
	safe := ""
	switch {
	case errors.As(err, &value):
		leaf, safe = value, "the value "+value.problem
	case errors.As(err, &date):
		leaf, safe = date, "the value is not a date-time (RFC 3339)"
	case errors.As(err, &num):
		leaf, safe = num, "the value is not a number that fits"
	default:
		return mapKey.ReplaceAllString(err.Error(), "[key]")
	}
	return mapKey.ReplaceAllString(strings.TrimSuffix(err.Error(), leaf.Error()), "[key]") + safe
}
