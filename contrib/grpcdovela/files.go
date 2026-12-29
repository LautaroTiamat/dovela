package grpcdovela

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela"
)

// Uploads and files (Settings.Files). An operation that takes an upload or
// answers with a file is a streaming method, and the transport holds none of
// the file outside the guard of the server:
//
//   - The first message of the call is read as the message of a unary call
//     is, within the same bounds, before anyone is authenticated. It brings
//     the parameters, the media type and the name of the file, and the first
//     part of its content.
//   - The rest of an upload is received only when the server reads the body
//     of the request (dovela.Call.UploadBody), which it does after the caller
//     is authenticated and the media type is accepted, through the guard of
//     bodies: HTTP_MAX_BODY_BYTES and the memory budget (HTTP_BODY_MEMORY).
//     A caller that is refused never makes the transport receive a second
//     message. The messages after the first are not decoded: their bytes are
//     scanned for the content.
//   - A file is sent from inside the response of the operation
//     (dovela.Call.FileSink), in parts, while the server counts it in the
//     same budget. gRPC takes a part only while less than 64 KiB of the call
//     wait to leave, so a client that does not read holds the file where it
//     is counted, never in a queue of the transport.
//
// A unary method could not do either: gRPC receives a unary request whole
// before any handler runs, and queues a unary response whole when the handler
// returns.
//
// Both directions have a time bound that ends the call by canceling its
// context, with the function that Transport.tap made for it: ReadTimeout for
// the rest of an upload, WriteTimeout for a file.

// filePart is the most content that a message of a file response carries.
// With gRPC's write quota of 64 KiB per call, at most that and one part wait
// in the transport.
const filePart = 32 << 10

// The numbers of the two fields that are read from the messages of an upload
// after the first without decoding them.
var (
	bodyNumber = protowire.Number(fieldNumber("body", 0))
	dataNumber = protowire.Number(fieldNumber(fileData, 0))
)

// transfer is what the handler of a method with an upload or a file needs
// besides the handler of the method.
type transfer struct {
	h *handler
	// The field of the upload in the request, and the fields of its
	// message; nil without an upload.
	body, upData, upType, upName protoreflect.FieldDescriptor
	// The fields of the response of a method that answers with a file.
	data, typ, name, encoding protoreflect.FieldDescriptor

	read, write time.Duration
}

func newTransfer(h *handler) *transfer {
	t := &transfer{h: h, read: h.c.set.ReadTimeout, write: h.c.set.WriteTimeout}
	if h.m.upload {
		t.body = h.in.Fields().ByName("body")
		fs := t.body.Message().Fields()
		t.upData, t.upType, t.upName = fs.ByName(fileData), fs.ByName(fileType), fs.ByName(fileName)
	}
	if h.m.file {
		fs := h.out.Fields()
		t.data, t.typ, t.name, t.encoding = fs.ByName(fileData), fs.ByName(fileType), fs.ByName(fileName), fs.ByName(fileEncoding)
	}
	return t
}

// stream is the handler of a method with an upload or a file.
func (h *handler) stream(_ any, stream grpc.ServerStream) (err error) {
	ctx := stream.Context()
	defer h.recovered(ctx, &err)
	t := h.transfer
	cancel, err := h.canceler(ctx)
	if err != nil {
		return err
	}
	in := &request{Message: dynamicpb.NewMessage(h.in)}
	defer in.free()
	call, err := h.first(ctx, stream, in)
	if err != nil {
		return err
	}

	var up *uploadBody
	if h.m.upload {
		up = t.upload(ctx, stream, cancel, in)
		defer up.close()
		call.Upload, call.UploadBody = up.file, up
	}
	var sink *fileSink
	if h.m.file {
		sink = &fileSink{t: t, stream: stream, cancel: cancel}
		call.FileSink = sink.send
	}

	res, err := h.srv.Invoke(ctx, call)
	if up != nil {
		// Nothing reads the upload any more: its time stops counting.
		up.close()
	}
	if err != nil {
		if errors.Is(err, dovela.ErrFileOperation) || errors.Is(err, dovela.ErrUploadOperation) || errors.Is(err, dovela.ErrStreamOperation) {
			// The server does not let this transport carry the operation.
			return status.Error(codes.Unimplemented, err.Error())
		}
		// A path parameter that is missing or not usable.
		return status.Error(codes.InvalidArgument, err.Error())
	}
	md := responseMetadata(res.Header)
	if !res.OK() {
		// Also when parts of a file were sent: a file is complete only when
		// its call ends with OK.
		_ = stream.SetHeader(md)
		return problemStatus(res.Problem(), h.srv.App().Name)
	}
	if h.m.file {
		if !sink.called {
			// A success without a file (204, 304): no messages.
			_ = stream.SetHeader(md)
		}
		return sink.outcome()
	}
	_ = stream.SetHeader(md)
	out, err := h.output(ctx, res)
	if err != nil {
		return err
	}
	return stream.SendMsg(out)
}

// canceler returns the function that cancels the call of a streaming method,
// or the status of a call that is refused for not having one.
func (h *handler) canceler(ctx context.Context) (context.CancelFunc, error) {
	if cancel := canceler(ctx); cancel != nil {
		return cancel, nil
	}
	// The context is not the one of Transport.tap: a stream interceptor
	// replaced it with one of its own. Nothing can end a call whose client
	// stopped sending or reading, so the call is refused instead of served
	// without a bound.
	h.untapped.Do(func() {
		h.log.ErrorContext(ctx, "grpcdovela: the context of the call is not the one of the transport (an interceptor replaced it): the call is refused, because its time cannot be bounded", "operation", h.m.op.ID)
	})
	return nil, status.Error(codes.Internal, "internal error")
}

// first receives the first message of the call of a streaming method into in,
// within the bounds of a unary call, and converts it. Its error is a status.
func (h *handler) first(ctx context.Context, stream grpc.ServerStream, in *request) (dovela.Call, error) {
	if err := stream.RecvMsg(in); err != nil {
		if err == io.EOF {
			return dovela.Call{}, status.Error(codes.InvalidArgument, "grpcdovela: the call ended without a message")
		}
		return dovela.Call{}, err
	}
	if err := h.gate.enter(ctx); err != nil {
		return dovela.Call{}, err
	}
	// After the gate: a message that waits for its slot longer than
	// ReadTimeout is dropped with its call.
	received(ctx)
	err := in.decode()
	if in.refused != nil || err != nil {
		h.gate.leave()
		if in.refused != nil {
			return dovela.Call{}, in.refused
		}
		return dovela.Call{}, errNotProtobuf
	}
	call, err := h.convert(ctx, in)
	if err != nil {
		return dovela.Call{}, status.Error(codes.InvalidArgument, err.Error())
	}
	return call, nil
}

// upload returns the body of the upload of a call, from its first message.
func (t *transfer) upload(ctx context.Context, stream grpc.ServerStream, cancel context.CancelFunc, in *request) *uploadBody {
	u := &uploadBody{t: t, ctx: ctx, stream: stream, cancel: cancel, file: &dovela.Upload{}}
	if in.Has(t.body) {
		b := in.Mutable(t.body).Message()
		u.file.ContentType, u.file.Name = b.Get(t.upType).String(), b.Get(t.upName).String()
		u.rest = b.Get(t.upData).Bytes()
		// From here on the reader alone holds the content of the first
		// message, until the server has read it.
		b.Clear(t.upData)
	}
	return u
}

// uploadBody is the content of an upload as the server reads it
// (dovela.Call.UploadBody): the data of the first message, then the data of
// each message that follows, received when the server asks for more. It is
// read by one goroutine, the one of the call.
type uploadBody struct {
	t      *transfer
	ctx    context.Context
	stream grpc.ServerStream
	cancel context.CancelFunc
	file   *dovela.Upload // the media type and the name, of the first message

	rest  []byte      // content received and not read yet
	part  *request    // the message after the first that is being read
	buf   mem.Buffer  // the bytes of part that hold rest, when the codec kept them
	timer *time.Timer // the time that the rest of the file has to arrive
	late  atomic.Bool // that time passed, and the call was canceled
	err   error
}

func (u *uploadBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(u.rest) == 0 {
		if u.err != nil {
			return 0, u.err
		}
		u.err = u.next()
	}
	n := copy(p, u.rest)
	u.rest = u.rest[n:]
	return n, nil
}

// next receives the next message of the upload and leaves its content in
// rest. The end of the client's messages is the end of the file (io.EOF).
func (u *uploadBody) next() error {
	u.release()
	if u.timer == nil {
		// Counted from the first time the server asks for more: a client
		// that stalls holds the room of what it sent for this long at most.
		// Canceling the call is what unblocks RecvMsg.
		u.timer = time.AfterFunc(u.t.read, func() {
			u.late.Store(true)
			u.cancel()
		})
	}
	if u.part == nil {
		u.part = &request{Message: dynamicpb.NewMessage(u.t.h.in)}
	}
	if err := u.stream.RecvMsg(u.part); err != nil {
		u.timer.Stop()
		switch {
		case err == io.EOF:
			return io.EOF
		case u.late.Load():
			// Answered 400 body_timeout; the client sees CANCELLED.
			return fmt.Errorf("grpcdovela: the upload did not arrive within GRPC_READ_TIMEOUT: %w", os.ErrDeadlineExceeded)
		case status.Code(err) == codes.ResourceExhausted:
			// A part over GRPC_MAX_MESSAGE_BYTES. gRPC answered the call with
			// this status, which also ended its context: the client did not
			// leave, and the request is recorded as a body that is too large
			// (413), not as one that was abandoned (499).
			return &http.MaxBytesError{Limit: int64(u.t.h.c.set.MaxMessageBytes)}
		case u.ctx.Err() != nil:
			// The client left, or the deadline of its call passed.
			return u.ctx.Err()
		}
		return err
	}
	if u.part.raw == nil {
		// A codec forced with WithServerOptions decoded the message.
		if u.part.Has(u.t.body) {
			u.rest = u.part.Get(u.t.body).Message().Get(u.t.upData).Bytes()
		}
		return nil
	}
	// Not decoded: a part brings content only, and scanning for it costs no
	// memory, however many fields the message has.
	u.buf = u.part.raw.MaterializeToBuffer(mem.DefaultBufferPool())
	u.part.free()
	data, err := partData(u.buf.ReadOnlyData())
	if err != nil {
		u.release()
		u.timer.Stop()
		return err
	}
	u.rest = data
	return nil
}

// release gives back the bytes of the message that was read.
func (u *uploadBody) release() {
	u.rest = nil
	if u.buf != nil {
		u.buf.Free()
		u.buf = nil
	}
}

// close ends the read when the call ends.
func (u *uploadBody) close() {
	if u.timer != nil {
		u.timer.Stop()
	}
	u.release()
	if u.part != nil {
		u.part.free()
	}
	if u.err == nil {
		u.err = io.ErrClosedPipe
	}
}

// partData returns the content that a message of an upload after the first
// carries: the field data of its field body, as a part of b. Every other
// field is skipped, so a part cannot bring parameters, a media type or a
// name. As in protobuf, the last value of a field that comes twice counts.
// It allocates nothing.
func partData(b []byte) ([]byte, error) {
	var data []byte
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, errNotProtobuf
		}
		b = b[n:]
		if num != bodyNumber || typ != protowire.BytesType {
			if n = protowire.ConsumeFieldValue(num, typ, b); n < 0 {
				return nil, errNotProtobuf
			}
			b = b[n:]
			continue
		}
		body, n := protowire.ConsumeBytes(b)
		if n < 0 {
			return nil, errNotProtobuf
		}
		b = b[n:]
		for len(body) > 0 {
			num, typ, n := protowire.ConsumeTag(body)
			if n < 0 {
				return nil, errNotProtobuf
			}
			body = body[n:]
			if num != dataNumber || typ != protowire.BytesType {
				if n = protowire.ConsumeFieldValue(num, typ, body); n < 0 {
					return nil, errNotProtobuf
				}
				body = body[n:]
				continue
			}
			v, n := protowire.ConsumeBytes(body)
			if n < 0 {
				return nil, errNotProtobuf
			}
			data, body = v, body[n:]
		}
	}
	return data, nil
}

// fileSink sends the file of a call (dovela.Call.FileSink).
type fileSink struct {
	t      *transfer
	stream grpc.ServerStream
	cancel context.CancelFunc

	called bool
	err    error
}

// send sends the file in parts and returns when gRPC has taken the last one,
// or when sending failed. The server calls it inside the response, while the
// file holds its room in the memory budget of bodies.
func (s *fileSink) send(header http.Header, f dovela.File) error {
	// Not sent until parts returns: whatever ends it another way, a panic
	// included, must not leave a file that counts as sent.
	s.called, s.err = true, errFileNotSent
	s.err = s.parts(header, f)
	return s.err
}

// errFileNotSent is the outcome of a sink that has not returned.
var errFileNotSent = errors.New("grpcdovela: the file was not sent")

// outcome is how a call that the operation answered with success ends: with
// OK only when there was no file to send, or all of it was sent.
func (s *fileSink) outcome() error {
	switch {
	case !s.called || s.err == nil:
		return nil
	case s.err == errFileNotSent:
		// The sink did not return: it panicked on the way (the stream may be
		// one that an interceptor wrapped), and the server recovered. The
		// client may hold a part of the file, and OK would call it complete.
		return status.Error(codes.Internal, "internal error")
	}
	// The client left, or took longer than WriteTimeout. gRPC wrote the status
	// of the call when sending failed.
	if _, ok := status.FromError(s.err); ok {
		return s.err
	}
	return status.Error(codes.Canceled, "grpcdovela: the file was not sent")
}

func (s *fileSink) parts(header http.Header, f dovela.File) error {
	// The client has the metadata (x-request-id, etag…) before the first part.
	if err := s.stream.SendHeader(responseMetadata(header)); err != nil {
		return err
	}
	// A client that does not read makes SendMsg wait. After WriteTimeout the
	// call is canceled, which is what unblocks it.
	timer := time.AfterFunc(s.t.write, s.cancel)
	defer timer.Stop()
	data := f.Data
	for first := true; first || len(data) > 0; first = false {
		n := min(len(data), filePart)
		// A new message for each part: gRPC may read a sent message later.
		// The codec copies the part when it encodes it, so nothing of the
		// file is referred to once SendMsg returns.
		msg := dynamicpb.NewMessage(s.t.h.out)
		if n > 0 {
			msg.Set(s.t.data, protoreflect.ValueOfBytes(data[:n]))
		}
		if first {
			msg.Set(s.t.typ, protoreflect.ValueOfString(strings.ToValidUTF8(f.ContentType, "_")))
			if f.Name != "" {
				msg.Set(s.t.name, protoreflect.ValueOfString(strings.ToValidUTF8(f.Name, "_")))
			}
			// A handler may answer content that is already encoded (gzip) and
			// say so in Content-Encoding: without it the client would take the
			// bytes for the media type itself.
			if enc := strings.Join(header.Values("Content-Encoding"), ", "); enc != "" {
				msg.Set(s.t.encoding, protoreflect.ValueOfString(strings.ToValidUTF8(enc, "_")))
			}
		}
		if err := s.stream.SendMsg(msg); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}
