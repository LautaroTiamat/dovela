package grpcdovela

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	grpcproto "google.golang.org/grpc/encoding/proto"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

// An operation that answers with a file is left out of the contract, as a
// stream is: the contract and the .proto are those of the application
// without it.
func TestFileOperationsNotPublished(t *testing.T) {
	const watch = `    {"id": "items.watch",`
	withFile := strings.Replace(shopManifest, watch, `    {"id": "items.export", "method": "GET", "path": "/items/export", "summary": "Exports the items.", "security": "none", "status": 200,
     "file_types": ["text/csv"]},
`+watch, 1)
	if withFile == shopManifest {
		t.Fatal("the fixture changed")
	}
	routes := append(shopRoutes(), dovela.Route{ID: "items.export", Method: "GET", Path: "/items/export", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			return dovela.ServeFile(w, r, 200, 0, nil, dovela.File{ContentType: "text/csv"}, "text/csv")
		}})
	srv, err := dovela.New(dovela.App{Manifest: []byte(withFile), Routes: routes}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	if op, ok := srv.Operation("items.export"); !ok || len(op.FileTypes) != 1 {
		t.Fatalf("the operation: %+v", op)
	}
	got, err := Proto(srv, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	want, err := Proto(shopServer(t), Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if got != want || strings.Contains(got, "ItemsExport") {
		t.Errorf("the contract changed with a file operation:\n%s", got)
	}
}

// An operation that takes an upload is left out too: gRPC carries no file as
// a body.
func TestUploadOperationsNotPublished(t *testing.T) {
	const watch = `    {"id": "items.watch",`
	withUpload := strings.Replace(shopManifest, watch, `    {"id": "items.import", "method": "POST", "path": "/items/import", "summary": "Imports items.", "security": "none", "status": 200,
     "upload_types": ["text/csv"]},
`+watch, 1)
	if withUpload == shopManifest {
		t.Fatal("the fixture changed")
	}
	routes := append(shopRoutes(), dovela.Route{ID: "items.import", Method: "POST", Path: "/items/import", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			t.Error("the upload operation ran")
			return nil
		}})
	srv, err := dovela.New(dovela.App{Manifest: []byte(withUpload), Routes: routes}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	if op, ok := srv.Operation("items.import"); !ok || len(op.UploadTypes) != 1 || op.Body != nil {
		t.Fatalf("the operation: %+v", op)
	}
	got, err := Proto(srv, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	want, err := Proto(shopServer(t), Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if got != want || strings.Contains(got, "ItemsImport") {
		t.Errorf("the contract changed with an upload operation:\n%s", got)
	}
}

// ───────────────────────── GRPC_FILES: the contract ─────────────────────────

// golden compares got with a file of testdata/files, which
// GRPCDOVELA_RECORD_FILES=1 writes.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "files", name)
	if os.Getenv("GRPCDOVELA_RECORD_FILES") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s changed:\n%s", name, got)
	}
}

// With GRPC_FILES the operations with an upload or a file are streaming
// methods, in the .proto, in the descriptors and in what reflection serves.
// Without it the contract is the one of v1.2.0.
func TestFilesContract(t *testing.T) {
	srv := depotServer(t, &depot{}, testSettings(apiKey))
	text, err := Proto(srv, Settings{Files: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := describeFor(srv.App(), srv.Operations(), Settings{Files: true})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := proto.MarshalOptions{Deterministic: true}.Marshal(protodesc.ToFileDescriptorProto(c.desc))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "depot.proto", []byte(text))
	golden(t, "depot.desc.hex", []byte(hex.EncodeToString(desc)+"\n"))
	for _, line := range []string{
		"  rpc ReportsExport(ReportsExportRequest2) returns (stream ReportsExportResponse2);",
		"  rpc ReportsImport(stream ReportsImportRequest2) returns (Report);",
		"  rpc ReportsConvert(stream ReportsConvertRequest) returns (stream ReportsConvertResponse) {",
		"  rpc ReportsRender(ReportsRenderRequest) returns (stream ReportsRenderResponse);",
		"  rpc ReportsGet(ReportsGetRequest) returns (ReportsExportResponse);",
		"  ReportsImportRequest2Body body = 176224;",
		"  optional bytes data = 202946;",
		"  optional string content_type = 129257 [json_name = \"content_type\"];",
		"  optional string name = 123189;",
		"  // The media type of the file. One of: text/csv, text/plain.",
		"  // The media type of the file. One of: text/csv, application/pdf.",
	} {
		if !strings.Contains(text, line+"\n") {
			t.Errorf("the .proto has no line %q", line)
		}
	}
	if strings.Contains(text, "ReportsWatch(") || strings.Contains(text, "inline") {
		t.Errorf("the .proto holds a stream of events or File.Inline:\n%s", text)
	}

	type flow struct{ client, server bool }
	want := map[string]flow{
		"ReportsExport": {false, true}, "ReportsImport": {true, false}, "ReportsConvert": {true, true}, "ReportsRender": {false, true},
		"ReportsGet": {}, "ReportsPut": {}, "ReportsLast": {}, "ReportsFind": {},
	}
	methods := c.desc.Services().Get(0).Methods()
	if methods.Len() != len(want) {
		t.Fatalf("%d methods", methods.Len())
	}
	for i := range methods.Len() {
		m := methods.Get(i)
		if got := (flow{m.IsStreamingClient(), m.IsStreamingServer()}); got != want[string(m.Name())] {
			t.Errorf("%s: streaming %+v", m.Name(), got)
		}
	}
	// The order of the service is the one of the manifest.
	var order []string
	for _, m := range c.methods {
		order = append(order, m.name)
	}
	if got := strings.Join(order, " "); got != "ReportsExport ReportsImport ReportsConvert ReportsRender ReportsGet ReportsPut ReportsLast ReportsFind" {
		t.Errorf("the methods: %s", got)
	}
	// They are registered as gRPC registers streams, the others as before.
	sd := c.serviceDesc(srv, quiet(), make(gate, 1))
	registered := map[string]flow{}
	for _, s := range sd.Streams {
		registered[s.StreamName] = flow{s.ClientStreams, s.ServerStreams}
	}
	for _, m := range sd.Methods {
		registered[m.MethodName] = flow{}
	}
	if len(sd.Streams) != 4 || len(sd.Methods) != 4 || fmt.Sprint(registered) != fmt.Sprint(want) {
		t.Errorf("registered: %v", registered)
	}

	// Reflection serves the same file.
	on := true
	served := func(s Settings) *descriptorpb.FileDescriptorProto {
		t.Helper()
		s.Reflection = &on
		h := start(t, srv, s)
		stream, err := reflectionv1.NewServerReflectionClient(h.conn).ServerReflectionInfo(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: "depot.v1.DepotService"}}); err != nil {
			t.Fatal(err)
		}
		res, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range res.GetFileDescriptorResponse().GetFileDescriptorProto() {
			fd := &descriptorpb.FileDescriptorProto{}
			if err := proto.Unmarshal(b, fd); err != nil {
				t.Fatal(err)
			}
			if len(fd.Service) == 1 {
				return fd
			}
		}
		t.Fatalf("no file with the service: %v", res)
		return nil
	}
	if fd := served(Settings{Files: true}); !proto.Equal(fd, protodesc.ToFileDescriptorProto(c.desc)) {
		t.Errorf("reflection serves another file with GRPC_FILES:\n%v", fd)
	}

	// Without the setting: the contract of v1.2.0, byte for byte.
	old, err := os.ReadFile(filepath.Join("testdata", "v1.2.0", "depot.proto"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Proto(srv, Settings{}); err != nil || got != string(old) {
		t.Errorf("without GRPC_FILES the .proto is not the one of v1.2.0: %v", err)
	}
	if fd := served(Settings{}); len(fd.Service[0].Method) != 4 || strings.Contains(fd.String(), "streaming") {
		t.Errorf("reflection without GRPC_FILES:\n%v", fd)
	}

	for _, tc := range []struct {
		op      dovela.Operation
		without bool
		with    bool
	}{
		{dovela.Operation{}, true, true},
		{dovela.Operation{FileTypes: []string{"text/csv"}}, false, true},
		{dovela.Operation{UploadTypes: []string{"text/csv"}}, false, true},
		{dovela.Operation{FileTypes: []string{"a/b"}, UploadTypes: []string{"a/b"}}, false, true},
		{dovela.Operation{Stream: true}, false, false},
		{dovela.Operation{Stream: true, FileTypes: []string{"a/b"}}, false, false},
	} {
		if got := (Settings{}).carries(tc.op); got != tc.without {
			t.Errorf("%+v without GRPC_FILES: %v", tc.op, got)
		}
		if got := (Settings{Files: true}).carries(tc.op); got != tc.with {
			t.Errorf("%+v with GRPC_FILES: %v", tc.op, got)
		}
	}
}

// The operations that GRPC_FILES adds never rename a message of an operation
// that v1.2.0 published, even when they come first in the manifest and a
// later operation uses a type called like one of their messages.
func TestNewMethodsKeepNames(t *testing.T) {
	srv := depotServer(t, &depot{}, testSettings(apiKey))
	before, err := describeFor(srv.App(), srv.Operations(), Settings{})
	if err != nil {
		t.Fatal(err)
	}
	after, err := describeFor(srv.App(), srv.Operations(), Settings{Files: true})
	if err != nil {
		t.Fatal(err)
	}
	// Every message of the contract of v1.2.0 is there, the same, in the
	// same place.
	old, now := before.desc.Messages(), after.desc.Messages()
	if now.Len() <= old.Len() {
		t.Fatalf("%d messages with GRPC_FILES, %d without", now.Len(), old.Len())
	}
	for i := range old.Len() {
		if !proto.Equal(protodesc.ToDescriptorProto(old.Get(i)), protodesc.ToDescriptorProto(now.Get(i))) {
			t.Errorf("message %s changed with GRPC_FILES: %v", old.Get(i).Name(), protodesc.ToDescriptorProto(now.Get(i)))
		}
	}
	// Every method of v1.2.0 has the messages that it had.
	for _, m := range before.methods {
		i := slices.IndexFunc(after.methods, func(x *method) bool { return x.name == m.name })
		if i < 0 || after.methods[i].in != m.in || after.methods[i].out != m.out || after.methods[i].streaming() {
			t.Errorf("method %s changed with GRPC_FILES", m.name)
		}
	}
	// The same in the text: the messages of v1.2.0 are one block of the new
	// file, and each method keeps its lines.
	oldText, newText := before.proto(srv.App()), after.proto(srv.App())
	messages := oldText[strings.Index(oldText, "\nmessage "):]
	if !strings.Contains(newText, messages) {
		t.Errorf("the messages of v1.2.0 are not a block of the .proto with GRPC_FILES:\n%s", newText)
	}
	for _, name := range []string{"ReportsGet", "ReportsPut", "ReportsLast", "ReportsFind"} {
		i := strings.Index(oldText, "  rpc "+name+"(")
		line := oldText[i : i+strings.Index(oldText[i:], "\n")]
		if !strings.Contains(newText, line+"\n") {
			t.Errorf("the .proto with GRPC_FILES has no line %q", line)
		}
	}
	// The new messages took the names that were left.
	for name, want := range map[string][2]string{
		"ReportsExport": {"depot.v1.ReportsExportRequest2", "depot.v1.ReportsExportResponse2"},
		"ReportsImport": {"depot.v1.ReportsImportRequest2", "depot.v1.Report"},
	} {
		m := after.methods[slices.IndexFunc(after.methods, func(x *method) bool { return x.name == name })]
		if m.in != want[0] || m.out != want[1] {
			t.Errorf("%s: %s, %s", name, m.in, m.out)
		}
	}
	if now.ByName("ReportsImportRequest2Body") == nil {
		t.Error("no message for the body of ReportsImport")
	}
}

// ─────────────────────────── GRPC_FILES: the calls ───────────────────────────

// ends records how the requests of a server ended.
type ends struct {
	mu   sync.Mutex
	list []string
}

func (e *ends) option() dovela.Option {
	return dovela.WithObserver(dovela.Observer{RequestEnd: func(_ context.Context, ev dovela.RequestEvent) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.list = append(e.list, strings.TrimSpace(fmt.Sprintf("%s %d %s", ev.Endpoint, ev.Status, ev.Code)))
	}})
}

// wait returns the requests that ended, once they are n.
func (e *ends) wait(t *testing.T, n int) []string {
	t.Helper()
	for range 2000 {
		e.mu.Lock()
		list := slices.Clone(e.list)
		e.mu.Unlock()
		if len(list) >= n {
			return list
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d requests ended", n)
	return nil
}

func (e *ends) reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = nil
}

// noBodies waits until no body or file holds room in the memory budget.
func noBodies(t *testing.T) {
	t.Helper()
	for range 1000 {
		if dovela.Memory().Bodies == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%d bytes of the body budget are still taken", dovela.Memory().Bodies)
}

// depotSettings are the settings of the depot: a body budget, so that what
// uploads and files hold can be seen, and no rate limit.
func depotSettings() dovela.Settings {
	s := rateLimited(testSettings(apiKey), 0, 0)
	s.HTTP.BodyMemory = 64 << 20
	return s
}

// recvCounter counts the messages that the handlers ask gRPC for.
type recvCounter struct{ calls, recvs atomic.Int64 }

type countedStream struct {
	grpc.ServerStream
	n *atomic.Int64
}

func (s countedStream) RecvMsg(m any) error {
	s.n.Add(1)
	return s.ServerStream.RecvMsg(m)
}

func (c *recvCounter) intercept(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
	if !strings.HasPrefix(info.FullMethod, "/depot.") {
		return next(srv, ss)
	}
	c.calls.Add(1)
	return next(srv, countedStream{ss, &c.recvs})
}

func (c *recvCounter) reset() { c.calls.Store(0); c.recvs.Store(0) }

// method returns a method of the contract and its descriptor.
func (h *harness) method(name string) (*method, protoreflect.MethodDescriptor) {
	h.t.Helper()
	for _, m := range h.c.methods {
		if m.name == name {
			return m, h.c.methodDesc(m)
		}
	}
	h.t.Fatalf("no method %s", name)
	return nil, nil
}

// open starts a call of a method with an upload or a file.
func (h *harness) open(ctx context.Context, name string, opts ...grpc.CallOption) grpc.ClientStream {
	h.t.Helper()
	m, _ := h.method(name)
	stream, err := h.conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: m.upload, ServerStreams: m.file}, "/"+h.c.pkg+"."+h.c.service+"/"+name, opts...)
	if err != nil {
		h.t.Fatal(err)
	}
	return stream
}

// part is a request message of a call: the parameters (and the JSON body) as
// JSON, and the file of an upload.
type part struct {
	params    string
	typ, name string
	data      []byte
	bare      bool // without the field of the upload
}

func (h *harness) message(name string, p part) *dynamicpb.Message {
	h.t.Helper()
	m, md := h.method(name)
	in := dynamicpb.NewMessage(md.Input())
	if p.params != "" {
		v, err := decodeJSON([]byte(p.params))
		if err != nil {
			h.t.Fatal(err)
		}
		if err := h.c.fromJSON(in, v); err != nil {
			h.t.Fatal(err)
		}
	}
	if p.bare || !m.upload {
		return in
	}
	body := in.Mutable(md.Input().Fields().ByName("body")).Message()
	fs := body.Descriptor().Fields()
	if p.typ != "" {
		body.Set(fs.ByName(fileType), protoreflect.ValueOfString(p.typ))
	}
	if p.name != "" {
		body.Set(fs.ByName(fileName), protoreflect.ValueOfString(p.name))
	}
	if p.data != nil {
		body.Set(fs.ByName(fileData), protoreflect.ValueOfBytes(p.data))
	}
	return in
}

// send sends the messages of a call and ends them.
func (h *harness) send(stream grpc.ClientStream, name string, parts ...part) {
	for _, p := range parts {
		if err := stream.SendMsg(h.message(name, p)); err != nil {
			break // the call ended; receiving tells how
		}
	}
	_ = stream.CloseSend()
}

// upload makes a call of a method that takes an upload and answers JSON.
func (h *harness) upload(ctx context.Context, name string, parts ...part) (map[string]any, metadata.MD, error) {
	h.t.Helper()
	stream := h.open(ctx, name)
	h.send(stream, name, parts...)
	_, md := h.method(name)
	out := dynamicpb.NewMessage(md.Output())
	if err := stream.RecvMsg(out); err != nil {
		return nil, nil, err
	}
	header, _ := stream.Header()
	got, err := h.c.toJSON(out)
	return got, header, err
}

// gotFile is a file as a client got it.
type gotFile struct {
	header    metadata.MD
	typ, name string
	encoding  string
	data      []byte
	sizes     []int // of the content of each message
	described int   // messages with a media type or a name
	encoded   int   // messages with a content coding
}

// receive reads the file of a call until the call ends.
func (h *harness) receive(stream grpc.ClientStream, name string) (gotFile, error) {
	_, md := h.method(name)
	fs := md.Output().Fields()
	var got gotFile
	var err error
	if got.header, err = stream.Header(); err != nil {
		return got, err
	}
	for {
		msg := dynamicpb.NewMessage(md.Output())
		if err := stream.RecvMsg(msg); err == io.EOF {
			return got, nil
		} else if err != nil {
			return got, err
		}
		if msg.Has(fs.ByName(fileType)) || msg.Has(fs.ByName(fileName)) {
			got.described++
			got.typ, got.name = msg.Get(fs.ByName(fileType)).String(), msg.Get(fs.ByName(fileName)).String()
		}
		if msg.Has(fs.ByName(fileEncoding)) {
			got.encoded++
			got.encoding = msg.Get(fs.ByName(fileEncoding)).String()
		}
		b := msg.Get(fs.ByName(fileData)).Bytes()
		got.sizes, got.data = append(got.sizes, len(b)), append(got.data, b...)
	}
}

// download makes a call of a method that answers with a file.
func (h *harness) download(ctx context.Context, name string, parts ...part) (gotFile, error) {
	h.t.Helper()
	stream := h.open(ctx, name)
	h.send(stream, name, parts...)
	return h.receive(stream, name)
}

// outcome is the code of a call and the reason of its problem.
func outcome(err error) string {
	st := status.Convert(err)
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return st.Code().String() + " " + info.Reason
		}
	}
	return st.Code().String()
}

func withKey(ctx context.Context, more ...string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, append([]string{"x-api-key", apiKey}, more...)...)
}

// chunks cuts b in parts of n bytes.
func chunks(b []byte, n int) []part {
	var parts []part
	for len(b) > 0 {
		k := min(n, len(b))
		parts = append(parts, part{data: b[:k]})
		b = b[k:]
	}
	return parts
}

func TestUploadCall(t *testing.T) {
	d := &depot{}
	var ended ends
	var count recvCounter
	hs := depotSettings()
	hs.HTTP.MaxBodyBytes = 8 << 20
	h := start(t, depotServer(t, d, hs, ended.option(), dovela.WithIdempotency(nil, 0)), Settings{Files: true},
		WithServerOptions(grpc.StreamInterceptor(count.intercept)))
	ctx := withKey(t.Context())
	csv := part{typ: "text/csv", name: "r.csv"}
	with := func(p part, data []byte) part { p.data = data; return p }
	same := func(name string, got map[string]any, err error, want string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s := fmt.Sprintf("%v %v %v %v %v", got["name"], got["type"], got["size"], got["tenant"], got["dry"]); s != want {
			t.Errorf("%s: the operation got %s, want %s", name, s, want)
		}
	}

	// The whole file in one message, with the parameters.
	one := with(csv, pattern(1000))
	one.params = `{"dry": true, "X-Tenant": "acme"}`
	got, header, err := h.upload(ctx, "ReportsImport", one)
	same("one message", got, err, "r.csv text/csv 1000 acme true")
	if len(header.Get("x-request-id")) != 1 || count.calls.Load() != 1 {
		t.Errorf("one message: metadata %v, %d calls through the stream interceptor", header, count.calls.Load())
	}

	// In parts of every size, the first message without content.
	file := pattern(300_000)
	parts := []part{csv}
	for rest, n := file, 1; len(rest) > 0; n = n*3 + 1 {
		k := min(n, len(rest), 60_000)
		parts, rest = append(parts, part{data: rest[:k]}), rest[k:]
		if n%2 == 0 {
			parts = append(parts, part{data: []byte{}}, part{bare: true}) // parts without content
		}
	}
	got, _, err = h.upload(ctx, "ReportsImport", parts...)
	same("many parts", got, err, "r.csv text/csv 300000  false")

	// A file larger than a message of gRPC may be, within the limit of bodies.
	count.reset()
	big := pattern(4 << 20)
	got, _, err = h.upload(ctx, "ReportsImport", append([]part{with(csv, big[:48<<10])}, chunks(big[48<<10:], 48<<10)...)...)
	same("4 MiB", got, err, "r.csv text/csv 4194304  false")
	if n := count.recvs.Load(); n < 80 {
		t.Errorf("4 MiB: %d messages received", n)
	}
	noBodies(t)

	// What only the first message may say is ignored in the others; a name
	// with directories arrives clean.
	odd := csv
	odd.name = `../../etc/"pass wd".csv`
	got, _, err = h.upload(ctx, "ReportsImport", with(odd, []byte("id\n")), part{typ: "image/png", name: "evil.exe", params: `{"dry": true, "X-Tenant": "other"}`, data: []byte("1\n")})
	same("later parts", got, err, "_pass wd_.csv text/csv 5  false")

	// The metadata never names the file or its type.
	forged := withKey(t.Context(), "content-disposition", `attachment; filename="evil.sh"`, "x-tenant", "from-metadata")
	got, _, err = h.upload(forged, "ReportsImport", with(part{typ: "text/plain; charset=utf-8"}, []byte("id\n")))
	same("metadata", got, err, " text/plain; charset=utf-8 3 from-metadata false")

	// The refusals of the operation, with the statuses of unary calls.
	runs := d.runs.Load()
	for name, tc := range map[string]struct {
		ctx   context.Context
		parts []part
		want  string
	}{
		"empty file":               {ctx, []part{csv}, "InvalidArgument body_required"},
		"empty file, two parts":    {ctx, []part{csv, {data: []byte{}}}, "InvalidArgument body_required"},
		"no body field":            {ctx, []part{{bare: true}, {data: []byte("id\n")}}, "InvalidArgument unsupported_upload_type"},
		"no type":                  {ctx, []part{{name: "r.csv", data: []byte("id\n")}}, "InvalidArgument unsupported_upload_type"},
		"the type in a later part": {ctx, []part{{data: []byte("id\n")}, csv}, "InvalidArgument unsupported_upload_type"},
		"a type not declared":      {ctx, []part{{typ: "image/png", data: []byte("id\n")}}, "InvalidArgument unsupported_upload_type"},
		"a type of 256 bytes":      {ctx, []part{{typ: "text/csv; a=" + strings.Repeat("x", 244), data: []byte("id\n")}}, "InvalidArgument unsupported_upload_type"},
		"no credential":            {t.Context(), []part{with(csv, []byte("id\n"))}, "Unauthenticated invalid_api_key"},
		"refused by the handler":   {ctx, []part{with(csv, []byte("refuse"))}, "Aborted report_exists"},
		"over the limit of bodies": {ctx, append([]part{csv}, chunks(make([]byte, 8<<20+1), 60_000)...), "ResourceExhausted body_too_large"},
	} {
		if _, _, err := h.upload(tc.ctx, "ReportsImport", tc.parts...); outcome(err) != tc.want {
			t.Errorf("%s: %s (%v), want %s", name, outcome(err), err, tc.want)
		}
	}
	if d.runs.Load() != runs+1 {
		t.Errorf("%d handlers ran for the refused calls, want 1", d.runs.Load()-runs)
	}
	noBodies(t)

	// A caller that is refused before the body is read never makes the
	// server receive a second message, whatever it goes on sending.
	for name, tc := range map[string]struct {
		ctx   context.Context
		first part
		want  string
	}{
		"wrong type":    {ctx, part{typ: "image/png", data: pattern(30_000)}, "InvalidArgument unsupported_upload_type"},
		"no credential": {t.Context(), with(csv, pattern(30_000)), "Unauthenticated invalid_api_key"},
	} {
		count.reset()
		_, _, err := h.upload(tc.ctx, "ReportsImport", append([]part{tc.first}, chunks(pattern(600_000), 30_000)...)...)
		if outcome(err) != tc.want || count.recvs.Load() != 1 || count.calls.Load() != 1 {
			t.Errorf("%s: %s, %d messages received in %d calls; want %s and 1 message", name, outcome(err), count.recvs.Load(), count.calls.Load(), tc.want)
		}
	}

	// A call without a message.
	stream := h.open(ctx, "ReportsImport")
	_ = stream.CloseSend()
	if err := stream.RecvMsg(dynamicpb.NewMessage(h.c.desc.Messages().ByName("Report"))); outcome(err) != "InvalidArgument" || !strings.Contains(err.Error(), "without a message") {
		t.Errorf("no message: %v", err)
	}

	// The same key and the same file: the first answer again, and the
	// handler does not run. Another file under that key is refused.
	keyed := withKey(t.Context(), "idempotency-key", "import-1")
	runs = d.runs.Load()
	first, header, err := h.upload(keyed, "ReportsImport", with(csv, []byte("id\n1\n")))
	same("idempotent", first, err, "r.csv text/csv 5  false")
	if len(header.Get("idempotent-replayed")) != 0 {
		t.Errorf("the first answer says that it is a replay: %v", header)
	}
	again, header, err := h.upload(keyed, "ReportsImport", csv, part{data: []byte("id\n")}, part{data: []byte("1\n")})
	same("replay", again, err, "r.csv text/csv 5  false")
	if d.runs.Load() != runs+1 || fmt.Sprint(header.Get("idempotent-replayed")) != "[true]" {
		t.Errorf("replay: %d runs, metadata %v", d.runs.Load()-runs, header)
	}
	if _, _, err := h.upload(keyed, "ReportsImport", with(csv, []byte("id\n2\n"))); outcome(err) != "InvalidArgument idempotency_key_reused" {
		t.Errorf("another file under the key: %v", err)
	}

	// How the requests ended, as the server saw them.
	ended.reset()
	_, _, _ = h.upload(ctx, "ReportsImport", with(csv, []byte("id\n")))
	_, _, _ = h.upload(ctx, "ReportsImport", csv)
	if got := strings.Join(ended.wait(t, 2), ", "); got != "reports.import 200, reports.import 400 body_required" {
		t.Errorf("the requests ended: %s", got)
	}
}

// A message of an upload that gRPC or the transport cannot read ends the
// call, and the handler does not get part of a file.
func TestUploadBadParts(t *testing.T) {
	d := &depot{}
	h := start(t, depotServer(t, d, depotSettings()), Settings{Files: true})
	ctx := withKey(t.Context())
	_, md := h.method("ReportsImport")
	raw := func(p part) *[]byte {
		b, err := proto.Marshal(h.message("ReportsImport", p))
		if err != nil {
			t.Fatal(err)
		}
		return &b
	}
	call := func(msgs ...*[]byte) error {
		stream := h.open(ctx, "ReportsImport", grpc.ForceCodecV2(rawCodec{}))
		for _, m := range msgs {
			if err := stream.SendMsg(m); err != nil {
				break
			}
		}
		_ = stream.CloseSend()
		var out []byte
		return stream.RecvMsg(&out)
	}
	first := raw(part{typ: "text/csv", data: []byte("id\n")})
	if err := call(first, raw(part{data: []byte("1\n")})); err != nil {
		t.Fatalf("a good upload: %v", err)
	}
	runs := d.runs.Load()
	garbage := []byte{0x0a, 0xff, 0xff, 0xff, 0xff, 0x0f}
	// The field of the upload with a length that runs past the message.
	cut := protowire.AppendVarint(protowire.AppendTag(nil, md.Input().Fields().ByName("body").Number(), protowire.BytesType), 100)
	huge := raw(part{data: make([]byte, 1<<20+1)})
	for name, tc := range map[string]struct {
		msgs []*[]byte
		want string
	}{
		"a first message that is not protobuf": {[]*[]byte{&garbage}, "InvalidArgument"},
		"a part that is not protobuf":          {[]*[]byte{first, &garbage}, "InvalidArgument invalid_input"},
		"a part cut inside the file":           {[]*[]byte{first, &cut}, "InvalidArgument invalid_input"},
		"a first message over the limit":       {[]*[]byte{raw(part{typ: "text/csv", data: make([]byte, 1<<20+1)})}, "ResourceExhausted"},
		"a part over the limit":                {[]*[]byte{first, huge}, "ResourceExhausted"},
	} {
		if err := call(tc.msgs...); outcome(err) != tc.want {
			t.Errorf("%s: %s (%v), want %s", name, outcome(err), err, tc.want)
		}
	}
	if d.runs.Load() != runs {
		t.Errorf("%d handlers ran", d.runs.Load()-runs)
	}
	noBodies(t)
	if _, err := healthgrpc.NewHealthClient(h.conn).Check(t.Context(), &healthgrpc.HealthCheckRequest{}); err != nil {
		t.Fatalf("after: %v", err)
	}
}

// With a codec that WithServerOptions forces, the parts arrive decoded and
// their content is read from the message.
func TestUploadWithAnotherCodec(t *testing.T) {
	h := start(t, depotServer(t, &depot{}, depotSettings()), Settings{Files: true},
		WithServerOptions(grpc.ForceServerCodecV2(encoding.GetCodecV2(grpcproto.Name))))
	file := pattern(100_000)
	got, _, err := h.upload(withKey(t.Context()), "ReportsImport", append([]part{{typ: "text/csv", name: "r.csv", data: file[:10]}}, chunks(file[10:], 30_000)...)...)
	if err != nil || fmt.Sprint(got["size"]) != "100000" {
		t.Fatalf("%v %v", got, err)
	}
	f, err := h.download(withKey(t.Context()), "ReportsExport", part{params: `{"id": "a", "size": 70000}`})
	if err != nil || !bytes.Equal(f.data, pattern(70_000)) {
		t.Fatalf("the file: %d bytes, %v", len(f.data), err)
	}
}

// foreignStream is a call whose context an interceptor replaced with one of
// its own.
type foreignStream struct{ grpc.ServerStream }

func (s foreignStream) Context() context.Context {
	md, _ := metadata.FromIncomingContext(s.ServerStream.Context())
	return metadata.NewIncomingContext(context.Background(), md)
}

// The methods of GRPC_FILES need the context that the transport gives each
// call: without it nothing could end a call whose client stalls, so they are
// refused. (gRPC itself refuses a second grpc.InTapHandle, so only an
// interceptor can take the context away.) The other methods work as before.
func TestFilesNeedTheContextOfTheTransport(t *testing.T) {
	var book logBook
	h := start(t, depotServer(t, &depot{}, depotSettings()), Settings{Files: true}, WithLogger(book.logger()),
		WithServerOptions(grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			return next(srv, foreignStream{ss})
		})))
	for range 2 {
		if _, _, err := h.upload(withKey(t.Context()), "ReportsImport", part{typ: "text/csv", data: []byte("id\n")}); outcome(err) != "Internal" {
			t.Errorf("an upload without the context of the transport: %v", err)
		}
		if _, err := h.download(withKey(t.Context()), "ReportsExport", part{params: `{"id": "a"}`}); outcome(err) != "Internal" {
			t.Errorf("a file without the context of the transport: %v", err)
		}
	}
	if _, err := h.call(t.Context(), "ReportsGet", `{"id": "a"}`); err != nil {
		t.Errorf("a unary call: %v", err)
	}
	if n := book.count("its time cannot be bounded"); n != 2 { // once for each method
		t.Errorf("logged %d times:\n%s", n, book.String())
	}
}

// A client that stops in the middle of an upload is cut after
// GRPC_READ_TIMEOUT, and what it sent is given back.
func TestUploadStalls(t *testing.T) {
	d := &depot{}
	var ended ends
	h := start(t, depotServer(t, d, depotSettings(), ended.option()), Settings{Files: true, ReadTimeout: 200 * time.Millisecond, WriteTimeout: 10 * time.Second})
	ctx := withKey(t.Context())
	for name, parts := range map[string][]part{
		"after the first message": {{typ: "text/csv", data: pattern(1000)}},
		"after some parts":        append([]part{{typ: "text/csv", data: pattern(50_000)}}, chunks(pattern(400_000)[50_000:], 50_000)...),
	} {
		ended.reset()
		began := time.Now()
		stream := h.open(ctx, "ReportsImport")
		for _, p := range parts {
			if err := stream.SendMsg(h.message("ReportsImport", p)); err != nil {
				t.Fatal(err)
			}
		}
		// The messages are not ended: the server waits for more.
		err := stream.RecvMsg(dynamicpb.NewMessage(h.c.desc.Messages().ByName("Report")))
		if took := time.Since(began); outcome(err) != "Canceled" || took < 200*time.Millisecond || took > 10*time.Second {
			t.Errorf("%s: %v after %s", name, err, took)
		}
		if got := strings.Join(ended.wait(t, 1), ", "); got != "reports.import 400 body_timeout" {
			t.Errorf("%s: the request ended: %s", name, got)
		}
		noBodies(t)
	}
	if d.runs.Load() != 0 {
		t.Error("the handler got part of a file")
	}

	// A call that never sends its first message is cut as a unary call is.
	began := time.Now()
	stream := h.open(ctx, "ReportsImport")
	if err := stream.RecvMsg(dynamicpb.NewMessage(h.c.desc.Messages().ByName("Report"))); outcome(err) != "Canceled" || time.Since(began) > 10*time.Second {
		t.Errorf("no first message: %v after %s", err, time.Since(began))
	}

	// An upload that arrived is not cut later: the time is for the upload,
	// not for the answer.
	text := bytes.Repeat([]byte("id,name\n"), 100_000)
	stream = h.open(ctx, "ReportsConvert")
	h.send(stream, "ReportsConvert", append([]part{{typ: "text/csv", name: "a.csv"}}, chunks(text, 40_000)...)...)
	time.Sleep(500 * time.Millisecond)
	if f, err := h.receive(stream, "ReportsConvert"); err != nil || !bytes.Equal(f.data, bytes.ToUpper(text)) {
		t.Errorf("a file read after the read timeout: %d bytes, %v", len(f.data), err)
	}
}

func TestFileCall(t *testing.T) {
	d := &depot{}
	var ended ends
	hs := depotSettings()
	h := start(t, depotServer(t, d, hs, ended.option(), dovela.WithIdempotency(nil, 0)), Settings{Files: true})
	ctx := withKey(t.Context())

	// The parts, the first with the media type and the name, after the
	// metadata.
	d.file = func(r *http.Request) (int, http.Header, dovela.File, error) {
		return 0, http.Header{"Etag": {`"v7"`}, "X-Private": {"p"}}, dovela.File{Name: "informe año.csv", ContentType: "text/csv; charset=utf-8", Data: pattern(100_000)}, nil
	}
	f, err := h.download(ctx, "ReportsExport", part{params: `{"id": "r1"}`})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.data, pattern(100_000)) || f.typ != "text/csv; charset=utf-8" || f.name != "informe año.csv" || f.described != 1 {
		t.Errorf("the file: %d bytes, type %q, name %q, described in %d messages", len(f.data), f.typ, f.name, f.described)
	}
	if fmt.Sprint(f.sizes) != fmt.Sprint([]int{32768, 32768, 32768, 1696}) {
		t.Errorf("the parts: %v", f.sizes)
	}
	if fmt.Sprint(f.header.Get("etag")) != `["v7"]` || len(f.header.Get("x-request-id")) != 1 || len(f.header.Get("x-private")) != 0 ||
		len(f.header.Get("content-disposition")) != 0 || len(f.header.Get("content-length")) != 0 {
		t.Errorf("the metadata: %v", f.header)
	}
	d.file = nil

	// The path and the query of the operation come from the request.
	f, err = h.download(ctx, "ReportsExport", part{params: `{"id": "r2", "size": 70000}`})
	if err != nil || f.name != "r2.csv" || !bytes.Equal(f.data, pattern(70_000)) {
		t.Errorf("parameters: name %q, %d bytes, %v", f.name, len(f.data), err)
	}

	// A file much larger than a message may be, with the client's defaults.
	f, err = h.download(ctx, "ReportsExport", part{params: `{"id": "big", "size": 8388608}`})
	if err != nil || !bytes.Equal(f.data, pattern(8<<20)) || len(f.sizes) != 256 || slices.Max(f.sizes) != filePart || f.described != 1 {
		t.Errorf("8 MiB: %d bytes in %d parts, %v", len(f.data), len(f.sizes), err)
	}
	noBodies(t)

	// An empty file is one message, with its type and its name.
	f, err = h.download(ctx, "ReportsExport", part{params: `{"id": "none"}`})
	if err != nil || fmt.Sprint(f.sizes) != "[0]" || f.typ != "text/csv; charset=utf-8" || f.name != "none.csv" {
		t.Errorf("an empty file: %+v %v", f, err)
	}

	// A file without a name.
	d.file = func(*http.Request) (int, http.Header, dovela.File, error) {
		return 0, nil, dovela.File{ContentType: "application/pdf", Data: []byte("%PDF")}, nil
	}
	_, md := h.method("ReportsExport")
	stream := h.open(ctx, "ReportsExport")
	h.send(stream, "ReportsExport", part{params: `{"id": "x"}`})
	msg := dynamicpb.NewMessage(md.Output())
	if err := stream.RecvMsg(msg); err != nil || msg.Has(md.Output().Fields().ByName(fileName)) || msg.Get(md.Output().Fields().ByName(fileType)).String() != "application/pdf" {
		t.Errorf("a file without a name: %v %v", msg, err)
	}

	// A success without a file: OK, and no message.
	d.file = func(*http.Request) (int, http.Header, dovela.File, error) {
		return http.StatusNoContent, http.Header{"Etag": {`"v8"`}}, dovela.File{}, nil
	}
	f, err = h.download(ctx, "ReportsExport", part{params: `{"id": "x"}`})
	if err != nil || len(f.sizes) != 0 || fmt.Sprint(f.header.Get("etag")) != `["v8"]` {
		t.Errorf("204: %+v %v", f, err)
	}

	// The problems of the operation, with their details and no message.
	d.file = func(*http.Request) (int, http.Header, dovela.File, error) {
		return 0, nil, dovela.File{}, fault.Conflict("report_locked", "The report is locked.").WithExtension("legacy_code", "17")
	}
	f, err = h.download(ctx, "ReportsExport", part{params: `{"id": "x"}`})
	if outcome(err) != "Aborted report_locked" || len(f.sizes) != 0 || len(f.header.Get("x-request-id")) != 1 {
		t.Errorf("a problem: %v %+v", err, f)
	}
	for _, detail := range status.Convert(err).Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && (info.Metadata["ext_legacy_code"] != "17" || info.Domain != "Depot") {
			t.Errorf("the details: %v", info)
		}
	}
	undeclared := func(*http.Request) (int, http.Header, dovela.File, error) {
		return 0, nil, dovela.File{ContentType: "image/png", Data: []byte("x")}, nil
	}
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		file   func(*http.Request) (int, http.Header, dovela.File, error)
		params string
		want   string
	}{
		{"no credential", t.Context(), nil, `{"id": "x"}`, "Unauthenticated invalid_api_key"},
		{"no path parameter", ctx, nil, `{}`, "InvalidArgument"},
		{"a type not declared", ctx, undeclared, `{"id": "x"}`, "Internal internal_error"},
		{"over HTTP_MAX_FILE_BYTES", ctx, nil, `{"id": "x", "size": 16777217}`, "Internal internal_error"},
	} {
		d.file = tc.file
		if f, err := h.download(tc.ctx, "ReportsExport", part{params: tc.params}); outcome(err) != tc.want || len(f.sizes) != 0 {
			t.Errorf("%s: %s (%v), want %s", tc.name, outcome(err), err, tc.want)
		}
	}
	d.file = nil
	noBodies(t)

	// A call without a message: gRPC itself refuses it, as it does for a
	// unary method.
	stream = h.open(ctx, "ReportsExport")
	_ = stream.CloseSend()
	if err := stream.RecvMsg(dynamicpb.NewMessage(md.Output())); outcome(err) != "Internal" || !strings.Contains(err.Error(), "cardinality violation") {
		t.Errorf("no message: %v", err)
	}

	// The file of a stored answer is sent like the first one.
	keyed := metadata.AppendToOutgoingContext(t.Context(), "idempotency-key", "render-1")
	runs := d.runs.Load()
	first, err := h.download(keyed, "ReportsRender", part{params: `{"body": {"name": "q3", "rows": 50000}}`})
	if err != nil || first.name != "q3.pdf" || first.typ != "application/pdf" || !bytes.Equal(first.data, pattern(50_000)) || len(first.header.Get("idempotent-replayed")) != 0 {
		t.Fatalf("a JSON body answered with a file: %q %q %d bytes %v", first.name, first.typ, len(first.data), err)
	}
	again, err := h.download(keyed, "ReportsRender", part{params: `{"body": {"name": "q3", "rows": 50000}}`})
	if err != nil || !bytes.Equal(again.data, first.data) || again.name != first.name || again.typ != first.typ || fmt.Sprint(again.sizes) != fmt.Sprint(first.sizes) ||
		fmt.Sprint(again.header.Get("idempotent-replayed")) != "[true]" || d.runs.Load() != runs+1 {
		t.Errorf("the replay: %q %d bytes, metadata %v, %d runs, %v", again.name, len(again.data), again.header, d.runs.Load()-runs, err)
	}

	// A client that leaves in the middle of a file ends its call; the server
	// gives the room of the file back.
	ended.reset()
	leaving, leave := context.WithCancel(ctx)
	stream = h.open(leaving, "ReportsExport")
	h.send(stream, "ReportsExport", part{params: `{"id": "x", "size": 4194304}`})
	if err := stream.RecvMsg(dynamicpb.NewMessage(md.Output())); err != nil {
		t.Fatal(err)
	}
	leave()
	ended.wait(t, 1)
	noBodies(t)
}

// An operation that takes an upload and answers with a file: both in parts.
func TestUploadAndFileCall(t *testing.T) {
	h := start(t, depotServer(t, &depot{}, depotSettings()), Settings{Files: true})
	text := bytes.Repeat([]byte("id,name\n1,lamp\n"), 14_000) // 210 kB
	f, err := h.download(t.Context(), "ReportsConvert", append([]part{{typ: "text/csv", name: "items.csv"}}, chunks(text, 50_000)...)...)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.data, bytes.ToUpper(text)) || f.name != "items.pdf" || f.typ != "application/pdf" || f.described != 1 || slices.Max(f.sizes) > filePart {
		t.Errorf("the file: %d bytes, %q, %q, parts %v", len(f.data), f.name, f.typ, f.sizes)
	}
	if _, err := h.download(t.Context(), "ReportsConvert", part{typ: "application/pdf", data: []byte("x")}); outcome(err) != "InvalidArgument unsupported_upload_type" {
		t.Errorf("wrong type: %v", err)
	}
	if _, err := h.download(t.Context(), "ReportsConvert", part{typ: "text/csv"}); outcome(err) != "InvalidArgument body_required" {
		t.Errorf("empty upload: %v", err)
	}
	noBodies(t)
}

// Clients that ask for files and never read them hold the files only for
// GRPC_WRITE_TIMEOUT, and only in the memory budget of bodies: gRPC queues
// no more than its write quota and one part for each call.
func TestFileReaderStalls(t *testing.T) {
	const calls, size, writeTimeout = 8, 4 << 20, 1500 * time.Millisecond
	var ended ends
	// Every call answers the same bytes: memory that grows with the calls is
	// a copy that the transport holds.
	file := pattern(size)
	d := &depot{file: func(*http.Request) (int, http.Header, dovela.File, error) {
		return 0, nil, dovela.File{Name: "big.csv", ContentType: "text/csv", Data: file}, nil
	}}
	h := start(t, depotServer(t, d, depotSettings(), ended.option()), Settings{Files: true, WriteTimeout: writeTimeout, MaxConcurrentStreams: calls})
	// A client whose window does not grow: it takes 64 KiB of each call.
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return h.lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithInitialWindowSize(65535), grpc.WithInitialConnWindowSize(1<<20))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, md := h.method("ReportsExport")
	ctx, cancel := context.WithCancel(withKey(t.Context()))
	defer cancel()
	open := func() grpc.ClientStream {
		t.Helper()
		stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, "/depot.v1.DepotService/ReportsExport")
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.SendMsg(h.message("ReportsExport", part{params: `{"id": "x"}`})); err != nil {
			t.Fatal(err)
		}
		_ = stream.CloseSend()
		return stream
	}
	// One call that is read, so that the connection and its goroutines exist.
	warm := open()
	for {
		if err := warm.RecvMsg(dynamicpb.NewMessage(md.Output())); err != nil {
			break
		}
	}
	ended.wait(t, 1)
	ended.reset()
	noBodies(t)
	heap := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before, goroutines := heap(), runtime.NumGoroutine()

	began := time.Now()
	var streams []grpc.ClientStream
	for range calls {
		streams = append(streams, open())
	}
	// While the clients do not read, the files are counted in the budget,
	// and gRPC holds no copy of them: a part and its write quota for each.
	held := int64(0)
	for time.Since(began) < writeTimeout/2 {
		if held = dovela.Memory().Bodies; held >= calls*size {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if held < calls*size {
		t.Errorf("%d bytes counted in the body budget while %d files of %d bytes wait", held, calls, size)
	}
	if during := heap(); during >= before+size {
		t.Errorf("the heap grew from %d to %d bytes while the files wait: gRPC queued them", before, during)
	}
	list := ended.wait(t, calls)
	took := time.Since(began)
	if took < writeTimeout || took > 10*time.Second {
		t.Errorf("the calls ended after %s", took)
	}
	for _, e := range list {
		if !strings.HasPrefix(e, "reports.export ") {
			t.Errorf("a request ended: %s", e)
		}
	}
	noBodies(t)
	if after := heap(); after >= before+size {
		t.Errorf("the heap grew from %d to %d bytes: the files are kept", before, after)
	}
	// What each client can still read is what gRPC had taken, and the call
	// is canceled.
	for i, stream := range streams {
		n := 0
		var err error
		for err == nil {
			msg := dynamicpb.NewMessage(md.Output())
			if err = stream.RecvMsg(msg); err == nil {
				n += len(msg.Get(md.Output().Fields().ByName(fileData)).Bytes())
			}
		}
		if outcome(err) != "Canceled" || n > 64<<10+2*filePart {
			t.Errorf("call %d: %d bytes, then %v", i, n, err)
		}
	}
	cancel()
	for range 1000 {
		if runtime.NumGoroutine() <= goroutines {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > goroutines {
		t.Errorf("%d goroutines, %d before the calls", n, goroutines)
	}
}

// silentStream is a call whose message arrived, for a handler that is run
// by hand.
type silentStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s silentStream) Context() context.Context { return s.ctx }
func (s silentStream) RecvMsg(any) error        { return nil }

// With GRPC_FILES the receive path of the whole transport is stricter in
// three ways. Without it, each one is as in v1.2.0.
func TestHardenedReceive(t *testing.T) {
	// 1. The time to send a message covers the wait for the decode gate.
	srv := depotServer(t, &depot{}, depotSettings())
	for _, files := range []bool{false, true} {
		s := Settings{Files: files, ReadTimeout: 100 * time.Millisecond}
		tr, err := New(s, WithListener(h2Listener(t)), WithLogger(quiet()))
		if err != nil {
			t.Fatal(err)
		}
		c, err := describeFor(srv.App(), srv.Operations(), s)
		if err != nil {
			t.Fatal(err)
		}
		g := make(gate, 1)
		sd := c.serviceDesc(srv, quiet(), g)
		run := map[string]func(ctx context.Context) error{}
		for _, m := range sd.Methods {
			if m.MethodName == "ReportsLast" {
				run["a unary method"] = func(ctx context.Context) error {
					_, err := m.Handler(nil, ctx, func(any) error { return nil }, nil)
					return err
				}
			}
		}
		for _, m := range sd.Streams {
			if m.StreamName == "ReportsConvert" {
				run["a streaming method"] = func(ctx context.Context) error { return m.Handler(nil, silentStream{ctx: ctx}) }
			}
		}
		if want := map[bool]int{false: 1, true: 2}[files]; len(run) != want {
			t.Fatalf("GRPC_FILES %v: %d handlers", files, len(run))
		}
		for name, handle := range run {
			ctx, err := tr.tap(t.Context(), &tap.Info{FullMethodName: "/depot.v1.DepotService/X"})
			if err != nil {
				t.Fatal(err)
			}
			g <- struct{}{} // the gate is full
			done := make(chan error, 1)
			go func() { done <- handle(ctx) }()
			select {
			case err := <-done:
				if !files || status.Code(err) != codes.Canceled {
					t.Errorf("GRPC_FILES %v, %s: the call at a full gate ended with %v", files, name, err)
				}
				<-g
			case <-time.After(time.Second):
				// As in v1.2.0: the call waits for its slot as long as it takes.
				if files {
					t.Errorf("%s: the call at a full gate was not cut after the read timeout", name)
				}
				<-g
				if err := <-done; err != nil && files == false {
					t.Errorf("%s: after the gate: %v", name, err)
				}
			}
			if len(g) != 0 {
				t.Fatalf("GRPC_FILES %v, %s: %d slots taken", files, name, len(g))
			}
		}
	}

	// 2. The decode slots count the size of a message.
	procs := max(4, runtime.GOMAXPROCS(0))
	for _, tc := range []struct {
		s          Settings
		v120, hard int
	}{
		{Settings{}.withDefaults(), min(10, procs), min(10, procs)},
		{Settings{MaxMessageElements: 100_000, MaxMessageBytes: 8 << 20, DecodeMemoryBytes: 256 << 20}, min(10, procs), min(10, procs)},
		{Settings{MaxMessageElements: 100_000, MaxMessageBytes: 32 << 20, DecodeMemoryBytes: 256 << 20}, min(10, procs), 2},
		{Settings{MaxMessageElements: 1000, MaxMessageBytes: 64 << 20, DecodeMemoryBytes: 256 << 20}, procs, 1},
		{Settings{MaxMessageElements: 1, MaxMessageBytes: 1 << 62, DecodeMemoryBytes: 1 << 62}, procs, 1},
		{Settings{MaxMessageElements: 1, MaxMessageBytes: 1, DecodeMemoryBytes: 1 << 62}, procs, procs},
	} {
		if got := tc.s.decodeSlots(); got != tc.v120 {
			t.Errorf("%d elements, %d bytes: %d slots, want %d", tc.s.MaxMessageElements, tc.s.MaxMessageBytes, got, tc.v120)
		}
		tc.s.Files = true
		if got := tc.s.decodeSlots(); got != tc.hard {
			t.Errorf("%d elements, %d bytes with GRPC_FILES: %d slots, want %d", tc.s.MaxMessageElements, tc.s.MaxMessageBytes, got, tc.hard)
		}
	}

	// 3. What a client sends on a call that the server does not read stays
	// within the window of the call, which does not grow: 64 KiB. The call
	// is a reflection stream that an interceptor holds before its handler
	// reads anything.
	for _, files := range []bool{true, false} {
		on := true
		entered, release := make(chan struct{}, 1), make(chan struct{})
		hold := func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			if strings.HasPrefix(info.FullMethod, "/grpc.reflection.") {
				entered <- struct{}{}
				<-release
			}
			return next(srv, ss)
		}
		h := start(t, shopServer(t), Settings{Files: files, Reflection: &on}, WithServerOptions(grpc.StreamInterceptor(hold)))
		// Calls with large messages, which is how gRPC measures a connection
		// to widen the windows of the calls that follow.
		large := `{"body": {"name": "` + strings.Repeat("x", 700_000) + `"}}`
		for range 12 {
			_, _ = h.call(t.Context(), "ItemsCreate", large)
		}
		ctx, cancel := context.WithCancel(t.Context())
		stream, err := h.conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true},
			"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", grpc.ForceCodecV2(rawCodec{}))
		if err != nil {
			t.Fatal(err)
		}
		var sent atomic.Int64
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			msg := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), make([]byte, 16<<10))
			for stream.SendMsg(&msg) == nil {
				sent.Add(int64(len(msg)))
			}
		}()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the call did not arrive")
		}
		time.Sleep(400 * time.Millisecond)
		n := sent.Load()
		// The window of the call, what the client queues on its side (its
		// write quota of 64 KiB) and a message on its way.
		const bound = 64<<10 + 64<<10 + 2*(16<<10)
		if files && n > bound {
			t.Errorf("with GRPC_FILES the client sent %d bytes on a call that is not read", n)
		}
		t.Logf("GRPC_FILES %v: the client sent %d bytes on a call that is not read", files, n)
		cancel()
		close(release)
		<-stopped
	}
}

// h2Listener is a listener that nothing dials.
func h2Listener(t *testing.T) net.Listener {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	return lis
}

// The warnings of GRPC_FILES: a message limit raised for it, and a server
// without a memory limit.
func TestFilesWarnings(t *testing.T) {
	for _, tc := range []struct {
		s    Settings
		want int
	}{
		{Settings{Files: true}, 0},
		{Settings{Files: true, MaxMessageBytes: 1 << 20}, 0},
		{Settings{Files: true, MaxMessageBytes: 1<<20 + 1}, 1},
		{Settings{MaxMessageBytes: 64 << 20}, 0},
	} {
		var book logBook
		if _, err := New(tc.s, WithListener(h2Listener(t)), WithLogger(book.logger())); err != nil {
			t.Fatal(err)
		}
		if n := book.count("grpcdovela: GRPC_MAX_MESSAGE_BYTES bounds each part of an upload, not the file: it does not need to be raised for GRPC_FILES"); n != tc.want || book.count("level=WARN") != tc.want {
			t.Errorf("%+v: warned %d times:\n%s", tc.s, n, book.String())
		}
	}
	const noLimit = "grpcdovela: GRPC_FILES without a known memory limit"
	for _, files := range []bool{false, true} {
		var book logBook
		h := start(t, depotServer(t, &depot{}, testSettings(apiKey)), Settings{Files: files}, WithLogger(book.logger()))
		waitServing(t, h.tr)
		want := 0
		if files && dovela.Memory().Limit == 0 {
			want = 1
		}
		if n := book.count(noLimit); n != want {
			t.Errorf("GRPC_FILES %v, memory limit %d: warned %d times:\n%s", files, dovela.Memory().Limit, n, book.String())
		}
	}
}

func TestPartData(t *testing.T) {
	field := func(b []byte, num protowire.Number, v []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(b, num, protowire.BytesType), v)
	}
	data := func(v string) []byte { return field(nil, dataNumber, []byte(v)) }
	other := protowire.AppendVarint(protowire.AppendTag(nil, 7, protowire.VarintType), 9)
	group := protowire.AppendTag(protowire.AppendTag(nil, 9, protowire.StartGroupType), 9, protowire.EndGroupType)
	for name, tc := range map[string]struct {
		msg  []byte
		want string
		bad  bool
	}{
		"empty":                        {nil, "", false},
		"a part":                       {field(nil, bodyNumber, data("abc")), "abc", false},
		"an empty part":                {field(nil, bodyNumber, data("")), "", false},
		"a body without content":       {field(nil, bodyNumber, nil), "", false},
		"other fields around":          {field(slices.Concat(other, group), bodyNumber, slices.Concat(other, field(nil, 123189, []byte("n")), data("abc"), group)), "abc", false},
		"the content twice":            {field(nil, bodyNumber, slices.Concat(data("abc"), data("de"))), "de", false},
		"the body twice":               {field(field(nil, bodyNumber, data("abc")), bodyNumber, data("de")), "de", false},
		"a second body without":        {field(field(nil, bodyNumber, data("abc")), bodyNumber, field(nil, 123189, []byte("n"))), "abc", false},
		"the body as a number":         {protowire.AppendVarint(protowire.AppendTag(nil, bodyNumber, protowire.VarintType), 5), "", false},
		"the content as a number":      {field(nil, bodyNumber, protowire.AppendVarint(protowire.AppendTag(nil, dataNumber, protowire.VarintType), 5)), "", false},
		"content outside the body":     {data("abc"), "", false},
		"a bad tag":                    {[]byte{0xff}, "", true},
		"a cut number":                 {[]byte{0x38, 0x80}, "", true},
		"a body longer than the part":  {protowire.AppendVarint(protowire.AppendTag(nil, bodyNumber, protowire.BytesType), 50), "", true},
		"content longer than the body": {field(nil, bodyNumber, protowire.AppendVarint(protowire.AppendTag(nil, dataNumber, protowire.BytesType), 50)), "", true},
		"a bad tag in the body":        {field(nil, bodyNumber, []byte{0xff}), "", true},
		"a group that does not end":    {protowire.AppendTag(nil, 9, protowire.StartGroupType), "", true},
	} {
		got, err := partData(tc.msg)
		if (err != nil) != tc.bad || string(got) != tc.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
		if tc.bad && status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The content is a part of the message, not a copy.
	msg := field(nil, bodyNumber, data("abcdef"))
	if n := testing.AllocsPerRun(100, func() { _, _ = partData(msg) }); n != 0 {
		t.Errorf("partData allocates %v times", n)
	}
	got, _ := partData(msg)
	if &got[0] != &msg[len(msg)-6] {
		t.Error("the content was copied")
	}
}

// FuzzPartData reads arbitrary bytes as a part of an upload: nothing panics,
// what is returned is inside the input, and when the bytes are a message of
// the contract it is the content that the protobuf runtime reads.
func FuzzPartData(f *testing.F) {
	h := fuzzUploadHandler(f)
	body := h.in.Fields().ByName("body")
	data := body.Message().Fields().ByName(fileData)
	for _, content := range []string{"", "abc", strings.Repeat("x", 300)} {
		in := dynamicpb.NewMessage(h.in)
		in.Mutable(body).Message().Set(data, protoreflect.ValueOfBytes([]byte(content)))
		b, _ := proto.Marshal(in)
		f.Add(b)
		f.Add(append(b, b...))
	}
	f.Add([]byte{0xff})
	f.Add(protowire.AppendVarint(protowire.AppendTag(nil, bodyNumber, protowire.BytesType), 50))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := partData(b)
		if err != nil {
			if got != nil {
				t.Fatal("content with an error")
			}
			return
		}
		if len(got) > len(b) {
			t.Fatalf("%d bytes of content in %d", len(got), len(b))
		}
		if len(got) > 0 && !bytes.Contains(b, got) {
			t.Fatal("the content is not in the message")
		}
		in := dynamicpb.NewMessage(h.in)
		if proto.Unmarshal(b, in) != nil {
			return
		}
		if want := in.Get(body).Message().Get(data).Bytes(); !bytes.Equal(got, want) {
			t.Fatalf("content %q, the runtime reads %q", got, want)
		}
	})
}

// newUploadHandler is the handler of ReportsImport, a method with an upload.
func newUploadHandler() (*handler, error) {
	d := &depot{}
	srv, err := dovela.New(dovela.App{Manifest: []byte(depotManifest), Routes: d.routes()},
		append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		return nil, err
	}
	c, err := describeFor(srv.App(), srv.Operations(), Settings{Files: true})
	if err != nil {
		return nil, err
	}
	for _, m := range c.methods {
		if m.name == "ReportsImport" {
			md := c.methodDesc(m)
			h := &handler{c: c, m: m, srv: srv, log: quiet(), in: md.Input(), out: md.Output(), gate: make(gate, 1)}
			h.transfer = newTransfer(h)
			return h, nil
		}
	}
	return nil, fmt.Errorf("no ReportsImport")
}

// ───────────────────── GRPC_FILES: findings of the review ─────────────────────

// slowConn is a connection whose client takes 64 KiB of each call and no
// more until it reads: the server then waits in SendMsg.
func slowConn(t *testing.T, h *harness) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return h.lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithInitialWindowSize(65535), grpc.WithInitialConnWindowSize(65535))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// An Idempotency-Key makes an operation that answers with a file run once,
// however long the client takes to read the file. The claim of a key lasts
// for HTTP_WRITE_TIMEOUT; a client that reads slowly, or that does not read
// and is cut after GRPC_WRITE_TIMEOUT, takes longer than that. Its retry gets
// the stored answer.
func TestFileIdempotentSlowReader(t *testing.T) {
	const claim, size = 400 * time.Millisecond, 900_000
	body := part{params: `{"body": {"name": "r", "rows": 900000}}`}
	for _, tc := range []struct {
		name         string
		writeTimeout time.Duration
		reads        bool
	}{
		{"a reader that takes three times the claim", 10 * time.Second, true},
		{"a reader that never reads, cut after the claim", 2 * claim, false},
	} {
		d := &depot{}
		var ended ends
		hs := depotSettings()
		hs.HTTP.WriteTimeout, hs.HTTP.RequestTimeout = claim, claim/2
		h := start(t, depotServer(t, d, hs, ended.option(), dovela.WithIdempotency(nil, 0)), Settings{Files: true, WriteTimeout: tc.writeTimeout})
		conn := slowConn(t, h)
		keyed := withKey(t.Context(), "idempotency-key", "render-1")
		_, md := h.method("ReportsRender")
		began := time.Now()
		stream, err := conn.NewStream(keyed, &grpc.StreamDesc{ServerStreams: true}, "/depot.v1.DepotService/ReportsRender")
		if err != nil {
			t.Fatal(err)
		}
		h.send(stream, "ReportsRender", body)
		// The request ends, and its response is stored, before the file is
		// read: the time of the reader is not part of it.
		if got := strings.Join(ended.wait(t, 1), ", "); got != "reports.render 200" {
			t.Errorf("%s: the request ended: %s", tc.name, got)
		}
		n := 0
		if tc.reads {
			for {
				msg := dynamicpb.NewMessage(md.Output())
				if err = stream.RecvMsg(msg); err != nil {
					break
				}
				n += len(msg.Get(md.Output().Fields().ByName(fileData)).Bytes())
				time.Sleep(3 * claim / (size/filePart + 1))
			}
			if err != io.EOF || n != size {
				t.Errorf("%s: the first call: %d bytes, %v", tc.name, n, err)
			}
		} else {
			time.Sleep(tc.writeTimeout + claim/2)
			for err == nil {
				err = stream.RecvMsg(dynamicpb.NewMessage(md.Output()))
			}
			if outcome(err) != "Canceled" {
				t.Errorf("%s: the first call: %v", tc.name, err)
			}
		}
		if took := time.Since(began); took < 2*claim {
			t.Errorf("%s: the first call took %s, less than the claim", tc.name, took)
		}
		noBodies(t)
		// The retry of a client that did not get its answer, or did.
		f, err := h.download(keyed, "ReportsRender", body)
		if err != nil || !bytes.Equal(f.data, pattern(size)) || fmt.Sprint(f.header.Get("idempotent-replayed")) != "[true]" || f.name != "r.pdf" {
			t.Errorf("%s: the retry: %d bytes, %v, metadata %v", tc.name, len(f.data), err, f.header)
		}
		if runs := d.runs.Load(); runs != 1 {
			t.Errorf("%s: the handler ran %d times, want 1", tc.name, runs)
		}
		noBodies(t)
	}
}

// panicStream is the stream of an interceptor that panics when it sends its
// third message.
type panicStream struct {
	grpc.ServerStream
	sends *atomic.Int64
}

func (s panicStream) SendMsg(m any) error {
	if s.sends.Add(1) == 3 {
		panic("the stream of an interceptor panics")
	}
	return s.ServerStream.SendMsg(m)
}

// A panic while a file is being sent does not end the call with OK: the
// client has a part of the file, and OK says that it has all of it.
func TestFileSendPanics(t *testing.T) {
	var sends atomic.Int64
	hs := depotSettings()
	h := start(t, depotServer(t, &depot{}, hs, dovela.WithIdempotency(nil, 0)), Settings{Files: true},
		WithServerOptions(grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			return next(srv, panicStream{ss, &sends})
		})))
	ctx := withKey(t.Context())
	// Inside the response, and after it (a call with a key).
	for name, call := range map[string]func() (gotFile, error){
		"inside the response": func() (gotFile, error) {
			return h.download(ctx, "ReportsExport", part{params: `{"id": "a", "size": 500000}`})
		},
		"with a key": func() (gotFile, error) {
			return h.download(withKey(t.Context(), "idempotency-key", "p-1"), "ReportsRender", part{params: `{"body": {"name": "r", "rows": 500000}}`})
		},
	} {
		sends.Store(0)
		f, err := call()
		if outcome(err) != "Internal internal_error" || len(f.data) >= 500_000 || len(f.sizes) != 2 {
			t.Errorf("%s: %s (%v); the client got %d of 500000 bytes in %d messages", name, outcome(err), err, len(f.data), len(f.sizes))
		}
		noBodies(t)
	}
	sends.Store(3)
	if f, err := h.download(ctx, "ReportsExport", part{params: `{"id": "a", "size": 500000}`}); err != nil || len(f.data) != 500_000 {
		t.Errorf("after the panics: %d bytes, %v", len(f.data), err)
	}
}

// brokenStream panics or fails when it sends.
type brokenStream struct {
	grpc.ServerStream
	fail error
}

func (brokenStream) SendHeader(metadata.MD) error { return nil }

func (s brokenStream) SendMsg(any) error {
	if s.fail == nil {
		panic("broken")
	}
	return s.fail
}

// A sink counts as not sent until it returns, and only a file that was sent
// whole ends its call with OK.
func TestFileSinkOutcome(t *testing.T) {
	srv := depotServer(t, &depot{}, depotSettings())
	c, err := describeFor(srv.App(), srv.Operations(), Settings{Files: true, WriteTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	m := c.methods[slices.IndexFunc(c.methods, func(x *method) bool { return x.name == "ReportsExport" })]
	md := c.methodDesc(m)
	tr := newTransfer(&handler{c: c, m: m, in: md.Input(), out: md.Output()})
	send := func(stream grpc.ServerStream) (s *fileSink) {
		s = &fileSink{t: tr, stream: stream, cancel: func() {}}
		defer func() { _ = recover() }()
		_ = s.send(http.Header{}, dovela.File{ContentType: "text/csv", Data: []byte("id\n")})
		return s
	}
	gone := status.Error(codes.Canceled, "the client left")
	for name, tc := range map[string]struct {
		sink *fileSink
		want string
	}{
		"not called":   {&fileSink{}, "OK"},
		"panicked":     {send(brokenStream{}), "Internal"},
		"gRPC's error": {send(brokenStream{fail: gone}), "Canceled"},
		"other error":  {send(brokenStream{fail: io.ErrClosedPipe}), "Canceled"},
	} {
		if got := status.Code(tc.sink.outcome()).String(); got != tc.want {
			t.Errorf("%s: %s, want %s (called %v, err %v)", name, got, tc.want, tc.sink.called, tc.sink.err)
		}
	}
	if s := send(brokenStream{}); !s.called || s.err != errFileNotSent {
		t.Errorf("a sink that panicked: called %v, err %v", s.called, s.err)
	}
}

// A part of an upload over GRPC_MAX_MESSAGE_BYTES is refused by gRPC, and the
// server records a body that is too large: the client did not leave.
func TestUploadPartOverTheLimitIsRecorded(t *testing.T) {
	d := &depot{}
	var ended ends
	h := start(t, depotServer(t, d, depotSettings(), ended.option()), Settings{Files: true})
	stream := h.open(withKey(t.Context()), "ReportsImport")
	h.send(stream, "ReportsImport", part{typ: "text/csv", data: []byte("id\n")}, part{data: make([]byte, 1<<20+1)})
	err := stream.RecvMsg(dynamicpb.NewMessage(h.c.desc.Messages().ByName("Report")))
	if status.Code(err) != codes.ResourceExhausted {
		t.Errorf("the call: %v", err)
	}
	if got := strings.Join(ended.wait(t, 1), ", "); got != "reports.import 413 body_too_large" {
		t.Errorf("the request ended: %s", got)
	}
	if d.runs.Load() != 0 {
		t.Error("the handler got part of a file")
	}
	noBodies(t)
}

// The content coding that a handler sets on its file (Content-Encoding)
// reaches the client in the first message: without it, encoded bytes would
// pass for the media type itself.
func TestFileContentEncoding(t *testing.T) {
	d := &depot{}
	h := start(t, depotServer(t, d, depotSettings(), dovela.WithIdempotency(nil, 0)), Settings{Files: true})
	ctx := withKey(t.Context())
	zipped := append([]byte{0x1f, 0x8b}, pattern(70_000)...)
	d.file = func(*http.Request) (int, http.Header, dovela.File, error) {
		return 0, http.Header{"Content-Encoding": {"gzip"}}, dovela.File{Name: "r.csv", ContentType: "text/csv", Data: zipped}, nil
	}
	f, err := h.download(ctx, "ReportsExport", part{params: `{"id": "a"}`})
	if err != nil || f.encoding != "gzip" || f.encoded != 1 || f.typ != "text/csv" || !bytes.Equal(f.data, zipped) || len(f.sizes) != 3 {
		t.Errorf("an encoded file: coding %q in %d messages, type %q, %d bytes, %v", f.encoding, f.encoded, f.typ, len(f.data), err)
	}
	// Not encoded: the field is not there.
	d.file = nil
	if f, err := h.download(ctx, "ReportsExport", part{params: `{"id": "a", "size": 10}`}); err != nil || f.encoded != 0 || f.encoding != "" {
		t.Errorf("a file that is not encoded: coding %q in %d messages, %v", f.encoding, f.encoded, err)
	}
	// The message of an upload has no content coding: a request body with
	// one is refused.
	_, md := h.method("ReportsImport")
	if md.Input().Fields().ByName("body").Message().Fields().ByName(fileEncoding) != nil {
		t.Error("the body of an upload has a content coding")
	}
	_, md = h.method("ReportsExport")
	if fd := md.Output().Fields().ByName(fileEncoding); fd == nil || fd.Number() != 106144 || fd.Kind() != protoreflect.StringKind {
		t.Errorf("the field of the content coding: %v", fd)
	}
}

// With GRPC_FILES, a server that has unary interceptors says once, at its
// first unary call, that they do not run for the upload and file methods.
func TestUnaryInterceptorsNoted(t *testing.T) {
	const text = "unary interceptors, which gRPC does not run for the upload and file methods"
	pass := grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		return next(ctx, req)
	})
	for name, tc := range map[string]struct {
		set  Settings
		opts []Option
		want int
	}{
		"files and a unary interceptor":  {Settings{Files: true}, []Option{WithServerOptions(pass)}, 1},
		"files, no interceptor":          {Settings{Files: true}, nil, 0},
		"a unary interceptor, no files":  {Settings{}, []Option{WithServerOptions(pass)}, 0},
		"files and a stream interceptor": {Settings{Files: true}, []Option{WithServerOptions(grpc.StreamInterceptor(new(recvCounter).intercept))}, 0},
	} {
		var book logBook
		h := start(t, depotServer(t, &depot{}, depotSettings()), tc.set, append(tc.opts, WithLogger(book.logger()))...)
		for range 3 {
			if _, err := h.call(t.Context(), "ReportsGet", `{"id": "a"}`); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if n := book.count(text); n != tc.want {
			t.Errorf("%s: logged %d times, want %d:\n%s", name, n, tc.want, book.String())
		}
		if tc.want == 1 && !strings.Contains(book.String(), "level=INFO msg=\"grpcdovela: the server has unary interceptors") {
			t.Errorf("%s: not at info level:\n%s", name, book.String())
		}
	}
}
