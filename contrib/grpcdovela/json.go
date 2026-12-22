package grpcdovela

import (
	"encoding/base64"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The JSON of a request is appended to one buffer, straight from the message:
// building it as Go maps first, for encoding/json to write, took as long as
// running the rest of the request.

// wktListValue is the list inside a google.protobuf.Value.
const wktListValue = "google.protobuf.ListValue"

// The fields of google.protobuf.Value.
const (
	valueNull   = 1
	valueNumber = 2
	valueString = 3
	valueBool   = 4
	valueStruct = 5
	valueList   = 6
)

// appendMessage appends the JSON object of a message: the fields that are
// set, in the order of the contract.
func (c *contract) appendMessage(b []byte, m protoreflect.Message) ([]byte, error) {
	b = append(b, '{')
	first := true
	for _, f := range c.fieldMap[m.Descriptor().FullName()] {
		if !m.Has(f.fd) {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(appendString(b, f.json), ':')
		var err error
		if b, err = c.appendField(b, f.fd, m.Get(f.fd)); err != nil {
			return nil, fmt.Errorf("%s: %w", f.json, err)
		}
	}
	return append(b, '}'), nil
}

func (c *contract) appendField(b []byte, fd protoreflect.FieldDescriptor, v protoreflect.Value) ([]byte, error) {
	switch {
	case fd.IsList():
		l := v.List()
		b = append(b, '[')
		for i := range l.Len() {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = c.appendValue(b, fd, l.Get(i)); err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
		}
		return append(b, ']'), nil
	case fd.IsMap():
		vd := fd.MapValue()
		return appendMap(b, v.Map(), func(b []byte, v protoreflect.Value) ([]byte, error) { return c.appendValue(b, vd, v) })
	}
	return c.appendValue(b, fd, v)
}

// appendValue appends one value (a singular field, a list element, a map
// value).
func (c *contract) appendValue(b []byte, fd protoreflect.FieldDescriptor, v protoreflect.Value) ([]byte, error) {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return appendString(b, v.String()), nil
	case protoreflect.BytesKind:
		b = append(b, '"')
		b = base64.StdEncoding.AppendEncode(b, v.Bytes())
		return append(b, '"'), nil
	case protoreflect.BoolKind:
		return strconv.AppendBool(b, v.Bool()), nil
	case protoreflect.Int32Kind, protoreflect.Int64Kind:
		return strconv.AppendInt(b, v.Int(), 10), nil
	case protoreflect.Uint64Kind:
		return strconv.AppendUint(b, v.Uint(), 10), nil
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%v is not a JSON number", f)
		}
		bits := 64
		if fd.Kind() == protoreflect.FloatKind {
			bits = 32
		}
		return appendFloat(b, f, bits), nil
	case protoreflect.MessageKind:
		m := v.Message()
		switch m.Descriptor().FullName() {
		case wktTimestamp:
			fields := m.Descriptor().Fields()
			ts := &timestamppb.Timestamp{Seconds: m.Get(fields.ByName("seconds")).Int(), Nanos: int32(m.Get(fields.ByName("nanos")).Int())}
			if err := ts.CheckValid(); err != nil {
				return nil, err
			}
			b = append(b, '"')
			b = ts.AsTime().UTC().AppendFormat(b, time.RFC3339Nano)
			return append(b, '"'), nil
		case wktValue, wktStruct:
			return appendValueMessage(b, m)
		}
		return c.appendMessage(b, m)
	}
	return nil, fmt.Errorf("unsupported kind %s", fd.Kind())
}

// appendValueMessage appends the JSON of a google.protobuf.Value, Struct or
// ListValue. Numbers JSON cannot write are strings, as in protobuf's own JSON.
func appendValueMessage(b []byte, m protoreflect.Message) ([]byte, error) {
	fields := m.Descriptor().Fields()
	switch m.Descriptor().FullName() {
	case wktStruct:
		return appendMap(b, m.Get(fields.ByNumber(1)).Map(), func(b []byte, v protoreflect.Value) ([]byte, error) { return appendValueMessage(b, v.Message()) })
	case wktListValue:
		l := m.Get(fields.ByNumber(1)).List()
		b = append(b, '[')
		for i := range l.Len() {
			if i > 0 {
				b = append(b, ',')
			}
			var err error
			if b, err = appendValueMessage(b, l.Get(i).Message()); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	}
	fd := m.WhichOneof(m.Descriptor().Oneofs().Get(0))
	if fd == nil {
		return append(b, "null"...), nil
	}
	v := m.Get(fd)
	switch fd.Number() {
	case valueNumber:
		switch f := v.Float(); {
		case math.IsNaN(f):
			return append(b, `"NaN"`...), nil
		case math.IsInf(f, 1):
			return append(b, `"Infinity"`...), nil
		case math.IsInf(f, -1):
			return append(b, `"-Infinity"`...), nil
		default:
			return appendFloat(b, f, 64), nil
		}
	case valueString:
		return appendString(b, v.String()), nil
	case valueBool:
		return strconv.AppendBool(b, v.Bool()), nil
	case valueStruct, valueList:
		return appendValueMessage(b, v.Message())
	}
	return append(b, "null"...), nil
}

// appendMap appends a map with its keys sorted: the same request always gives
// the same bytes, which the fingerprint of an idempotency key depends on.
func appendMap(b []byte, m protoreflect.Map, value func([]byte, protoreflect.Value) ([]byte, error)) ([]byte, error) {
	keys := make([]string, 0, m.Len())
	m.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
		keys = append(keys, k.String())
		return true
	})
	slices.Sort(keys)
	b = append(b, '{')
	for i, k := range keys {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(appendString(b, k), ':')
		var err error
		if b, err = value(b, m.Get(protoreflect.ValueOfString(k).MapKey())); err != nil {
			return nil, err
		}
	}
	return append(b, '}'), nil
}

// appendFloat writes f in the shortest form that reads back as the same
// number, with an exponent where encoding/json uses one.
func appendFloat(b []byte, f float64, bits int) []byte {
	format := byte('f')
	if a := math.Abs(f); a != 0 && (a < 1e-6 || a >= 1e21) {
		format = 'e'
	}
	return strconv.AppendFloat(b, f, format, -1, bits)
}

// appendString writes s, valid UTF-8 as every protobuf string, between quotes.
func appendString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= ' ' && c != '"' && c != '\\' {
			continue
		}
		b = append(b, s[start:i]...)
		start = i + 1
		switch c {
		case '"', '\\':
			b = append(b, '\\', c)
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		case '\t':
			b = append(b, '\\', 't')
		default:
			b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&15])
		}
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}
