package grpcdovela

import (
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	_ "google.golang.org/protobuf/types/known/emptypb"     // registers google/protobuf/empty.proto
	_ "google.golang.org/protobuf/types/known/structpb"    // registers google/protobuf/struct.proto
	_ "google.golang.org/protobuf/types/known/timestamppb" // registers google/protobuf/timestamp.proto

	"github.com/LautaroTiamat/dovela"
)

// The contract: every operation of the application is one unary method of
// one service. The request message holds the parameters (path, query and
// header) at the top level and the JSON body in a field named body; the
// response is the operation's output: the message of its named type, or a
// message with the output in a field named items (arrays) or value, or
// google.protobuf.Empty when there is none.
//
// Field numbers come from a hash of the field's name, so adding, removing or
// reordering fields never renumbers the others. Two names of one message
// whose hashes collide make the contract fail to build, naming both, so a
// new field can never take the number of an existing one: rename it. Every scalar field is
// optional (explicit presence), so a field the client does not send is
// absent from the JSON, as it would be over HTTP, and validation of
// required fields works the same.
//
// With Settings.Files, an operation that takes an upload or answers with a
// file is a streaming method: the upload is the field body of the request, a
// message with the media type, the name and the content, which the client
// may send in parts; and the file is the response, a stream of messages with
// the same three fields. These methods get their message names after every
// other operation has its own, so publishing them never renames a message
// that clients already use.
//
// With Settings.Events, an operation that sends a stream of events is a
// server-streaming method, whose messages are an event each: its ID, its name
// and, typed as the operation's output, its data. Their names come last, after
// the ones that the operations with files have or would have, so neither
// setting renames what the other one published.

const (
	wktEmpty     = "google.protobuf.Empty"
	wktTimestamp = "google.protobuf.Timestamp"
	wktValue     = "google.protobuf.Value"
	wktStruct    = "google.protobuf.Struct"
)

var wktFiles = map[string]string{
	wktEmpty:     "google/protobuf/empty.proto",
	wktTimestamp: "google/protobuf/timestamp.proto",
	wktValue:     "google/protobuf/struct.proto",
	wktStruct:    "google/protobuf/struct.proto",
}

// contract is the gRPC description of an application.
type contract struct {
	pkg, service, file string
	doc                string
	messages           []*message
	methods            []*method
	imports            []string

	desc     protoreflect.FileDescriptor
	files    *protoregistry.Files
	fieldMap map[protoreflect.FullName][]fieldJSON

	// set are the settings the contract was built for, with their defaults.
	set Settings
}

type message struct {
	name, doc string
	fields    []*field
}

type field struct {
	name, json, doc string
	number          int32
	repeated        bool
	mapValue        string // value type of a map<string, T>; typ is unused
	typ             string // scalar keyword or full message name
}

type method struct {
	name, doc string
	in, out   string // full message names
	op        dovela.Operation
	// wrap is the field the output JSON goes into ("items", "value"), or "".
	wrap string
	// params maps request fields to parameters; body is the body field.
	params []paramField
	body   string
	// upload: the body is a file, which the client sends as a stream of
	// request messages. file: the answer is a file, which the server sends as
	// a stream of response messages. The method is then a streaming one.
	upload, file bool
	// events: the answer is a stream of events, a response message each.
	events bool
}

// streaming reports whether the method is registered as a stream.
func (m *method) streaming() bool { return m.upload || m.serverStreams() }

// serverStreams reports whether the server sends a stream of messages.
func (m *method) serverStreams() bool { return m.file || m.events }

// The fields of the message of a file, in a request (the body of an upload)
// and in a response. Only a response has the content coding: a request body
// with one is refused, as over HTTP.
const (
	fileData     = "data"
	fileType     = "content_type"
	fileName     = "name"
	fileEncoding = "content_encoding"
)

type paramField struct {
	field string
	param dovela.Parameter
}

// fieldJSON pairs a field with the JSON name of the value it carries.
type fieldJSON struct {
	fd   protoreflect.FieldDescriptor
	json string
}

type builder struct {
	c        *contract
	names    map[string]bool           // message names taken
	named    map[string]string         // named schema → message name
	building map[string]*message       // message by name
	byPtr    map[*dovela.Schema]string // unnamed object schema → message
	pending  []func()                  // deferred work
	imports  map[string]bool
	errs     []messageError
}

// messageError is what is wrong with a message of the contract.
type messageError struct {
	message *message
	error
}

// prune leaves out the messages that no method of the contract uses, what is
// wrong with them, and the imports that only they need.
func (b *builder) prune() {
	kept := map[string]bool{}
	b.imports = map[string]bool{}
	var keep func(typ string)
	keep = func(typ string) {
		if f := wktFiles[typ]; f != "" {
			b.imports[f] = true
			return
		}
		name := strings.TrimPrefix(typ, b.c.pkg+".")
		m := b.building[name]
		if m == nil || kept[name] { // a scalar, or a message already seen
			return
		}
		kept[name] = true
		for _, f := range m.fields {
			keep(f.typ)
			keep(f.mapValue)
		}
	}
	for _, m := range b.c.methods {
		keep(m.in)
		keep(m.out)
	}
	b.c.messages = slices.DeleteFunc(b.c.messages, func(m *message) bool { return !kept[m.name] })
	b.errs = slices.DeleteFunc(b.errs, func(e messageError) bool { return !kept[e.message.name] })
}

var (
	packageRE = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
	identRE   = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
)

// describe builds the contract of the operations with the default settings:
// the operations that v1.2.0 carries.
func describe(app dovela.AppInfo, ops []dovela.Operation, pkg, service string) (*contract, error) {
	return describeFor(app, ops, Settings{Package: pkg, Service: service})
}

// describeFor builds the contract of the operations that s carries.
func describeFor(app dovela.AppInfo, ops []dovela.Operation, s Settings) (*contract, error) {
	pkg, service := s.Package, s.Service
	if pkg == "" {
		pkg = defaultPackage(app)
	}
	if service == "" {
		service = pascal(app.Name) + "Service"
	}
	if !packageRE.MatchString(pkg) {
		return nil, fmt.Errorf("grpcdovela: %q is not a valid protobuf package (lowercase words separated by dots)", pkg)
	}
	if !identRE.MatchString(service) {
		return nil, fmt.Errorf("grpcdovela: %q is not a valid service name (UpperCamelCase)", service)
	}
	c := &contract{pkg: pkg, service: service, file: strings.ReplaceAll(pkg, ".", "/") + "/service.proto", doc: app.Description, set: s.withDefaults()}
	b := &builder{c: c, names: map[string]bool{service: true}, named: map[string]string{}, building: map[string]*message{},
		byPtr: map[*dovela.Schema]string{}, imports: map[string]bool{}}

	// Names are given in passes. A message gets its name when it is first
	// asked for, and a name that is taken gets a number ("Book2"). The first
	// pass is the one of v1.2.0, with the operations it carried, in the order
	// of the manifest: their messages keep the names that clients know. The
	// operations that a setting adds come after it, whatever their place in
	// the manifest, so it is always the new message that gets the number: first
	// the ones with uploads and files, then the ones that stream events.
	//
	// The streams of events also stay clear of the names that uploads and files
	// would take: with Events alone, those operations are described too, and
	// left out at the end (prune). Turning Files on later then renames nothing.
	methods := map[string]string{}
	byOp := make([]*method, len(ops))
	add := func(i int, hidden bool) error {
		op := ops[i]
		name := pascal(op.ID)
		if prev, ok := methods[name]; ok {
			if hidden {
				return nil // Files cannot be turned on: there is no name to keep
			}
			return fmt.Errorf("grpcdovela: operations %s and %s both become the method %s", prev, op.ID, name)
		}
		m := &method{name: name, op: op, doc: joinDoc(op.Summary, op.Description), upload: len(op.UploadTypes) > 0, file: len(op.FileTypes) > 0, events: op.Stream}
		m.in = b.requestMessage(m)
		m.out = b.responseMessage(m)
		if !hidden {
			methods[name] = op.ID
			byOp[i] = m
		}
		return nil
	}
	drain := func() {
		for len(b.pending) > 0 {
			next := b.pending[0]
			b.pending = b.pending[1:]
			next()
		}
	}
	withFiles := s
	withFiles.Files = true
	var files, hidden, events []int
	for i, op := range ops {
		switch {
		case op.Stream:
			if s.carries(op) {
				events = append(events, i)
			}
		case len(op.FileTypes) > 0 || len(op.UploadTypes) > 0:
			if s.carries(op) {
				files = append(files, i)
			} else if s.Events && withFiles.carries(op) {
				hidden = append(hidden, i)
			}
		default:
			if err := add(i, false); err != nil {
				return nil, err
			}
		}
	}
	drain()
	for _, i := range files {
		if err := add(i, false); err != nil {
			return nil, err
		}
	}
	for _, i := range hidden {
		_ = add(i, true)
	}
	drain()
	for _, i := range events {
		if err := add(i, false); err != nil {
			return nil, err
		}
	}
	drain()
	// The service lists its methods in the order of the manifest.
	for _, m := range byOp {
		if m != nil {
			c.methods = append(c.methods, m)
		}
	}
	if len(hidden) > 0 {
		b.prune()
	}
	var errs []error
	for _, e := range b.errs {
		errs = append(errs, e.error)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	for f := range b.imports {
		c.imports = append(c.imports, f)
	}
	slices.Sort(c.imports)
	if err := c.build(); err != nil {
		return nil, err
	}
	return c, nil
}

func defaultPackage(app dovela.AppInfo) string {
	var b strings.Builder
	for _, r := range strings.ToLower(app.Name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "_"):
			b.WriteByte('_')
		}
	}
	name := strings.Trim(b.String(), "_")
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = "app" + name
	}
	major := "1"
	if v := strings.TrimPrefix(app.Version, "v"); v != "" && v[0] >= '1' && v[0] <= '9' {
		major = strings.SplitN(v, ".", 2)[0]
	}
	return name + ".v" + major
}

// pascal turns "books.sell", "page_size" or "Bookstore SQL" into
// "BooksSell", "PageSize", "BookstoreSQL".
func pascal(s string) string {
	var b strings.Builder
	up := true
	for _, r := range s {
		if !(r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r))) {
			up = true
			continue
		}
		if up {
			r = unicode.ToUpper(r)
			up = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if out == "" || !unicode.IsLetter(rune(out[0])) {
		out = "X" + out
	}
	return out
}

// snake turns a JSON or parameter name into a protobuf field name:
// "createdAt" → "created_at", "X-Tenant" → "x_tenant".
func snake(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case r < 128 && unicode.IsUpper(r):
			if i > 0 && (unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]) && unicode.IsUpper(rs[i-1]))) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		case r < 128 && (unicode.IsLower(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	for strings.Contains(out, "__") {
		out = strings.ReplaceAll(out, "__", "_")
	}
	if out == "" || !(out[0] >= 'a' && out[0] <= 'z') {
		out = "f_" + out
	}
	return out
}

func joinDoc(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}

// fieldNumber is the number of a field: a hash of its name in [1, 2^18),
// out of the range protobuf reserves (19000-19999). Numbers below 2^18 keep
// tags at most three bytes long.
func fieldNumber(name string, salt int) int32 {
	h := fnv.New32a()
	h.Write([]byte(name))
	if salt > 0 {
		fmt.Fprintf(h, "#%d", salt)
	}
	n := int32(h.Sum32()%(1<<18-1)) + 1
	if n >= 19000 && n <= 19999 {
		return fieldNumber(name, salt+1000)
	}
	return n
}

// number assigns the field numbers of msg. Two fields with the same number
// are an error: resolving it would give one of them a number that depends
// on the other, so adding a field could renumber an existing one.
func (b *builder) number(msg *message) {
	byName := slices.Clone(msg.fields)
	slices.SortFunc(byName, func(a, b *field) int { return strings.Compare(a.json, b.json) })
	used := map[int32]*field{}
	for _, f := range byName {
		n := fieldNumber(f.json, 0)
		if g := used[n]; g != nil {
			b.errs = append(b.errs, messageError{msg, fmt.Errorf("grpcdovela: message %s: the fields %q and %q get the same field number (%d); rename one of them", msg.name, g.json, f.json, n)})
			continue
		}
		f.number, used[n] = n, f
	}
}

func (b *builder) newMessage(name, doc string) *message {
	base, n := name, 2
	for b.names[name] {
		name = fmt.Sprintf("%s%d", base, n)
		n++
	}
	b.names[name] = true
	m := &message{name: name, doc: doc}
	b.building[name] = m
	b.c.messages = append(b.c.messages, m)
	return m
}

func (b *builder) full(name string) string { return b.c.pkg + "." + name }

func (b *builder) addField(m *message, f *field) {
	for _, g := range m.fields {
		if g.name == f.name {
			b.errs = append(b.errs, messageError{m, fmt.Errorf("grpcdovela: message %s: %q and %q both become the field %s", m.name, g.json, f.json, f.name)})
			return
		}
	}
	m.fields = append(m.fields, f)
}

func (b *builder) requestMessage(m *method) string {
	msg := b.newMessage(m.name+"Request", "")
	for _, p := range m.op.Params {
		f := &field{name: snake(p.Name), json: p.Name, doc: p.Description}
		b.setType(f, p.Schema, msg.name+pascal(p.Name))
		if f.mapValue != "" || f.typ == wktValue || f.typ == wktStruct {
			// Parameters are scalars or lists of scalars.
			f.typ, f.mapValue, f.repeated = "string", "", false
		}
		b.addField(msg, f)
		m.params = append(m.params, paramField{field: f.name, param: p})
	}
	switch {
	case m.upload:
		// The body is a file, not JSON: m.body stays empty.
		msg.doc = "The request of " + m.name + ": its parameters and the file that it takes as its body.\n" +
			"Send the parameters, the media type and the name in the first message. Send the content in the\n" +
			"first message, or in parts in the messages that follow: only \"body.data\" of those is read."
		f := &field{name: "body", json: "body", doc: "The file."}
		f.typ = b.full(b.fileMessage(msg.name+"Body", "The file that "+m.name+" takes as its body.",
			"The content of the file, or a part of it. The parts are joined in order.", "The name of the file. Optional.", "", m.op.UploadTypes))
		b.addField(msg, f)
	case m.op.Body != nil:
		f := &field{name: "body", json: "body", doc: "The request body."}
		b.setType(f, m.op.Body, msg.name+"Body")
		b.addField(msg, f)
		m.body = "body"
	}
	b.number(msg)
	return b.full(msg.name)
}

// fileMessage builds the message of a file: its content, or a part of it,
// its media type (one of types), its name and, with encodingDoc, its content
// coding. It returns the name of the message.
func (b *builder) fileMessage(name, doc, dataDoc, nameDoc, encodingDoc string, types []string) string {
	msg := b.newMessage(name, doc)
	b.addField(msg, &field{name: fileData, json: fileData, typ: "bytes", doc: dataDoc})
	b.addField(msg, &field{name: fileType, json: fileType, typ: "string", doc: "The media type of the file. One of: " + strings.Join(types, ", ") + "."})
	b.addField(msg, &field{name: fileName, json: fileName, typ: "string", doc: nameDoc})
	if encodingDoc != "" {
		b.addField(msg, &field{name: fileEncoding, json: fileEncoding, typ: "string", doc: encodingDoc})
	}
	b.number(msg)
	return msg.name
}

func (b *builder) responseMessage(m *method) string {
	out := m.op.Output
	switch {
	case m.events:
		return b.full(b.eventMessage(m))
	case m.file:
		return b.full(b.fileMessage(m.name+"Response", "The file that "+m.name+" answers with. The first message holds the media type and the name.\n"+
			"Each message holds a part of the content: join them in order. The file is complete when the\ncall ends with OK.",
			"A part of the content of the file.", "The name of the file, when it has one.",
			"The content coding of the file (as the Content-Encoding header of HTTP), such as gzip, when the\ncontent is encoded: decode the joined content with it. Empty for content that is not encoded.", m.op.FileTypes))
	case out == nil:
		b.imports[wktFiles[wktEmpty]] = true
		return wktEmpty
	case out.Type == "object" && out.Name != "" && out.AdditionalProperties == nil:
		return b.full(b.namedMessage(out))
	case out.Type == "object" && out.Name == "" && len(out.Properties) > 0:
		msg := b.newMessage(m.name+"Response", out.Description)
		b.fillObject(msg, out)
		return b.full(msg.name)
	}
	msg := b.newMessage(m.name+"Response", "")
	m.wrap = "value"
	if out.Type == "array" {
		m.wrap = "items"
	}
	f := &field{name: m.wrap, json: m.wrap, doc: out.Description}
	b.setType(f, out, msg.name+"Item")
	b.addField(msg, f)
	b.number(msg)
	return b.full(msg.name)
}

// eventMessage builds the message of a method that streams events.
func (b *builder) eventMessage(m *method) string {
	msg := b.newMessage(m.name+"Event", "What the stream of "+m.name+" sends. A message with \"data\" is an event, and \"event\"\n"+
		"is its name (\"message\" when it has none). A message with only \"id\" is a\n"+
		"position to resume from. A message with the event \""+resetEvent+"\" tells\n"+
		"that events were lost: load the state again. A message without fields is a\n"+
		"heartbeat: ignore it.")
	b.addField(msg, &field{name: eventID, json: eventID, typ: "string", doc: "The position of the event. Send the last one received to resume."})
	b.addField(msg, &field{name: eventName, json: eventName, typ: "string", doc: "The name of the event."})
	if m.op.Output != nil {
		f := &field{name: eventData, json: eventData, doc: "The data of the event."}
		b.setType(f, m.op.Output, msg.name+"Data")
		b.addField(msg, f)
	}
	b.number(msg)
	return msg.name
}

// namedMessage returns the message of a named object type, building it on
// first use (later, so recursive types work).
func (b *builder) namedMessage(s *dovela.Schema) string {
	if name, ok := b.named[s.Name]; ok {
		return name
	}
	msg := b.newMessage(pascal(s.Name), s.Description)
	b.named[s.Name] = msg.name
	b.pending = append(b.pending, func() { b.fillObject(msg, s) })
	return msg.name
}

func (b *builder) fillObject(msg *message, s *dovela.Schema) {
	for _, p := range s.Properties {
		if p.Schema == nil {
			continue
		}
		f := &field{name: snake(p.Name), json: p.Name, doc: p.Schema.Description}
		b.setType(f, p.Schema, msg.name+pascal(p.Name))
		b.addField(msg, f)
	}
	b.number(msg)
}

// setType sets the protobuf type of f from s. nested names a message built
// for an unnamed object.
func (b *builder) setType(f *field, s *dovela.Schema, nested string) {
	if s.Type == "array" && s.Items != nil {
		if inner := b.elemType(s.Items, nested); inner != "" {
			f.typ, f.repeated = inner, true
			return
		}
		f.typ = b.wkt(wktValue)
		return
	}
	if s.Type == "object" && s.AdditionalProperties != nil && len(s.Properties) == 0 {
		if inner := b.elemType(s.AdditionalProperties, nested+"Value"); inner != "" {
			f.mapValue = inner
			return
		}
		f.typ = b.wkt(wktValue)
		return
	}
	f.typ = b.singleType(s, nested)
}

// elemType is the type of list elements and map values: anything but a list
// or a map ("" when it is one).
func (b *builder) elemType(s *dovela.Schema, nested string) string {
	if s.Type == "array" || (s.Type == "object" && s.AdditionalProperties != nil && len(s.Properties) == 0) {
		return ""
	}
	return b.singleType(s, nested)
}

func (b *builder) singleType(s *dovela.Schema, nested string) string {
	switch s.Type {
	case "string":
		switch s.Format {
		case "byte":
			return "bytes"
		case "date-time":
			return b.wkt(wktTimestamp)
		}
		return "string"
	case "integer":
		switch s.Format {
		case "int32", "uint64":
			return s.Format
		}
		return "int64"
	case "number":
		if s.Format == "float" {
			return "float"
		}
		return "double"
	case "boolean":
		return "bool"
	case "object":
		if s.Name != "" {
			return b.full(b.namedMessage(s))
		}
		if len(s.Properties) == 0 {
			return b.wkt(wktStruct)
		}
		if name, ok := b.byPtr[s]; ok {
			return b.full(name)
		}
		msg := b.newMessage(nested, s.Description)
		b.byPtr[s] = msg.name
		b.pending = append(b.pending, func() { b.fillObject(msg, s) })
		return b.full(msg.name)
	}
	return b.wkt(wktValue)
}

func (b *builder) wkt(name string) string {
	b.imports[wktFiles[name]] = true
	return name
}

var scalarTypes = map[string]descriptorpb.FieldDescriptorProto_Type{
	"string": descriptorpb.FieldDescriptorProto_TYPE_STRING,
	"bytes":  descriptorpb.FieldDescriptorProto_TYPE_BYTES,
	"int32":  descriptorpb.FieldDescriptorProto_TYPE_INT32,
	"int64":  descriptorpb.FieldDescriptorProto_TYPE_INT64,
	"uint64": descriptorpb.FieldDescriptorProto_TYPE_UINT64,
	"float":  descriptorpb.FieldDescriptorProto_TYPE_FLOAT,
	"double": descriptorpb.FieldDescriptorProto_TYPE_DOUBLE,
	"bool":   descriptorpb.FieldDescriptorProto_TYPE_BOOL,
}

func ptr[T any](v T) *T { return &v }

// build turns the contract into a file descriptor.
func (c *contract) build() error {
	fd := &descriptorpb.FileDescriptorProto{
		Name: ptr(c.file), Package: ptr(c.pkg), Syntax: ptr("proto3"), Dependency: c.imports,
	}
	for _, m := range c.messages {
		dp := &descriptorpb.DescriptorProto{Name: ptr(m.name)}
		for _, f := range m.fields {
			fp := &descriptorpb.FieldDescriptorProto{Name: ptr(f.name), JsonName: ptr(f.json), Number: ptr(f.number),
				Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()}
			switch {
			case f.mapValue != "":
				entry := pascal(f.name) + "Entry"
				dp.NestedType = append(dp.NestedType, &descriptorpb.DescriptorProto{
					Name:    ptr(entry),
					Options: &descriptorpb.MessageOptions{MapEntry: ptr(true)},
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: ptr("key"), JsonName: ptr("key"), Number: ptr(int32(1)), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
						typed(&descriptorpb.FieldDescriptorProto{Name: ptr("value"), JsonName: ptr("value"), Number: ptr(int32(2)), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()}, f.mapValue),
					},
				})
				fp.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
				fp.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
				fp.TypeName = ptr("." + c.pkg + "." + m.name + "." + entry)
			case f.repeated:
				fp.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
				typed(fp, f.typ)
			default:
				typed(fp, f.typ)
				if _, scalar := scalarTypes[f.typ]; scalar {
					fp.Proto3Optional = ptr(true)
					fp.OneofIndex = ptr(int32(len(dp.OneofDecl)))
					dp.OneofDecl = append(dp.OneofDecl, &descriptorpb.OneofDescriptorProto{Name: ptr("_" + f.name)})
				}
			}
			dp.Field = append(dp.Field, fp)
		}
		fd.MessageType = append(fd.MessageType, dp)
	}
	sd := &descriptorpb.ServiceDescriptorProto{Name: ptr(c.service)}
	for _, m := range c.methods {
		mp := &descriptorpb.MethodDescriptorProto{Name: ptr(m.name), InputType: ptr("." + m.in), OutputType: ptr("." + m.out),
			Options: deprecated(m.op.Deprecated)}
		// Set only when true: a unary method is described as before.
		if m.upload {
			mp.ClientStreaming = ptr(true)
		}
		if m.serverStreams() {
			mp.ServerStreaming = ptr(true)
		}
		sd.Method = append(sd.Method, mp)
	}
	fd.Service = []*descriptorpb.ServiceDescriptorProto{sd}

	desc, err := protodesc.NewFile(fd, protoregistry.GlobalFiles)
	if err != nil {
		return fmt.Errorf("grpcdovela: the generated contract is invalid: %w", err)
	}
	c.desc = desc
	c.files = new(protoregistry.Files)
	if err := c.files.RegisterFile(desc); err != nil {
		return fmt.Errorf("grpcdovela: %w", err)
	}
	c.fieldMap = map[protoreflect.FullName][]fieldJSON{}
	for _, m := range c.messages {
		md := desc.Messages().ByName(protoreflect.Name(m.name))
		for _, f := range m.fields {
			c.fieldMap[md.FullName()] = append(c.fieldMap[md.FullName()], fieldJSON{fd: md.Fields().ByName(protoreflect.Name(f.name)), json: f.json})
		}
	}
	return nil
}

func typed(fp *descriptorpb.FieldDescriptorProto, typ string) *descriptorpb.FieldDescriptorProto {
	if t, ok := scalarTypes[typ]; ok {
		fp.Type = t.Enum()
		return fp
	}
	fp.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
	fp.TypeName = ptr("." + typ)
	return fp
}

func deprecated(d bool) *descriptorpb.MethodOptions {
	if !d {
		return nil
	}
	return &descriptorpb.MethodOptions{Deprecated: ptr(true)}
}

// method returns the method descriptor of m.
func (c *contract) methodDesc(m *method) protoreflect.MethodDescriptor {
	return c.desc.Services().Get(0).Methods().ByName(protoreflect.Name(m.name))
}
