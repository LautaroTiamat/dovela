package grpcdovela

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The conversion follows the contract, not protojson: JSON names are the
// application's own, 64-bit integers are JSON numbers (as Go encodes them),
// timestamps are RFC 3339 strings and bytes are standard base64.

// fromJSON fills m from a JSON object; unknown keys are ignored, nulls leave
// fields unset.
func (c *contract) fromJSON(m protoreflect.Message, v any) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("want an object, got %s", jsonKind(v))
	}
	for _, f := range c.fieldMap[m.Descriptor().FullName()] {
		raw, ok := obj[f.json]
		if !ok || raw == nil {
			continue
		}
		if err := c.setField(m, f.fd, raw); err != nil {
			return fmt.Errorf("%s: %w", f.json, err)
		}
	}
	return nil
}

// valueError is a value that its field cannot hold. The problem is the text
// after the value, for a log that must not have it (withoutData).
type valueError struct{ value, problem string }

func (e *valueError) Error() string { return e.value + " " + e.problem }

func (c *contract) setField(m protoreflect.Message, fd protoreflect.FieldDescriptor, raw any) error {
	switch {
	case fd.IsList():
		arr, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("want an array, got %s", jsonKind(raw))
		}
		l := m.Mutable(fd).List()
		for i, e := range arr {
			if e == nil && !holdsNull(fd) {
				continue // lists hold no nulls
			}
			var v protoreflect.Value
			var err error
			if fd.Kind() == protoreflect.MessageKind {
				v = l.NewElement()
				err = c.fillValue(fd, v, e)
			} else {
				v, err = scalarFromJSON(fd, e)
			}
			if err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
			l.Append(v)
		}
		return nil
	case fd.IsMap():
		obj, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("want an object, got %s", jsonKind(raw))
		}
		mp := m.Mutable(fd).Map()
		vd := fd.MapValue()
		for k, e := range obj {
			if e == nil && !holdsNull(vd) {
				continue
			}
			var v protoreflect.Value
			var err error
			if vd.Kind() == protoreflect.MessageKind {
				v = mp.NewValue()
				err = c.fillValue(vd, v, e)
			} else {
				v, err = scalarFromJSON(vd, e)
			}
			if err != nil {
				return fmt.Errorf("[%q]: %w", k, err)
			}
			mp.Set(protoreflect.ValueOfString(k).MapKey(), v)
		}
		return nil
	case fd.Kind() == protoreflect.MessageKind:
		return c.fillValue(fd, m.Mutable(fd), raw)
	}
	v, err := scalarFromJSON(fd, raw)
	if err != nil {
		return err
	}
	m.Set(fd, v)
	return nil
}

// holdsNull reports whether an element of type fd can be null: a
// google.protobuf.Value (any JSON value), where dropping it would move the
// elements that follow.
func holdsNull(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.MessageKind && fd.Message().FullName() == wktValue
}

// fillValue fills a message value of fd from JSON.
func (c *contract) fillValue(fd protoreflect.FieldDescriptor, v protoreflect.Value, raw any) error {
	m := v.Message()
	switch fd.Message().FullName() {
	case wktTimestamp:
		s, ok := raw.(string)
		if !ok {
			return fmt.Errorf("want a date-time string, got %s", jsonKind(raw))
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return err
		}
		ts := timestamppb.New(t)
		if err := ts.CheckValid(); err != nil {
			// A Timestamp holds 0001-01-01 to 9999-12-31; RFC 3339 also
			// writes year 0000 and offsets that move a date outside it.
			return &valueError{s, "is outside the dates a Timestamp holds (0001-01-01 to 9999-12-31)"}
		}
		m.Set(fd.Message().Fields().ByName("seconds"), protoreflect.ValueOfInt64(ts.Seconds))
		m.Set(fd.Message().Fields().ByName("nanos"), protoreflect.ValueOfInt32(ts.Nanos))
		return nil
	case wktValue, wktStruct:
		if _, ok := raw.(map[string]any); !ok && fd.Message().FullName() == wktStruct {
			return fmt.Errorf("want an object, got %s", jsonKind(raw))
		}
		fillValueMessage(m, raw)
		return nil
	}
	return c.fromJSON(m, raw)
}

// fillValueMessage fills a google.protobuf.Value, Struct or ListValue, whose
// JSON raw is (an object for a Struct, an array for a ListValue). It writes
// the fields by their numbers in google/protobuf/struct.proto, whichever
// implementation backs the message.
func fillValueMessage(m protoreflect.Message, raw any) {
	fields := m.Descriptor().Fields()
	switch m.Descriptor().FullName() {
	case wktStruct:
		mp := m.Mutable(fields.ByNumber(1)).Map()
		for k, e := range raw.(map[string]any) {
			v := mp.NewValue()
			fillValueMessage(v.Message(), e)
			mp.Set(protoreflect.ValueOfString(k).MapKey(), v)
		}
		return
	case wktListValue:
		l := m.Mutable(fields.ByNumber(1)).List()
		for _, e := range raw.([]any) {
			v := l.NewElement()
			fillValueMessage(v.Message(), e)
			l.Append(v)
		}
		return
	}
	switch x := raw.(type) {
	case json.Number:
		f, _ := x.Float64()
		m.Set(fields.ByNumber(valueNumber), protoreflect.ValueOfFloat64(f))
	case string:
		m.Set(fields.ByNumber(valueString), protoreflect.ValueOfString(x))
	case bool:
		m.Set(fields.ByNumber(valueBool), protoreflect.ValueOfBool(x))
	case map[string]any:
		fillValueMessage(m.Mutable(fields.ByNumber(valueStruct)).Message(), x)
	case []any:
		fillValueMessage(m.Mutable(fields.ByNumber(valueList)).Message(), x)
	default:
		m.Set(fields.ByNumber(valueNull), protoreflect.ValueOfEnum(0))
	}
}

func scalarFromJSON(fd protoreflect.FieldDescriptor, raw any) (protoreflect.Value, error) {
	switch fd.Kind() {
	case protoreflect.StringKind:
		if s, ok := raw.(string); ok {
			return protoreflect.ValueOfString(s), nil
		}
	case protoreflect.BytesKind:
		if s, ok := raw.(string); ok {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return protoreflect.Value{}, err
			}
			return protoreflect.ValueOfBytes(b), nil
		}
	case protoreflect.BoolKind:
		if b, ok := raw.(bool); ok {
			return protoreflect.ValueOfBool(b), nil
		}
	case protoreflect.Int32Kind, protoreflect.Int64Kind:
		if n, ok := raw.(json.Number); ok {
			i, err := strconv.ParseInt(string(n), 10, 64)
			if err != nil {
				return protoreflect.Value{}, &valueError{string(n), "is not a 64-bit integer"}
			}
			if fd.Kind() == protoreflect.Int32Kind {
				if i < math.MinInt32 || i > math.MaxInt32 {
					return protoreflect.Value{}, &valueError{strconv.FormatInt(i, 10), "does not fit 32 bits"}
				}
				return protoreflect.ValueOfInt32(int32(i)), nil
			}
			return protoreflect.ValueOfInt64(i), nil
		}
	case protoreflect.Uint64Kind:
		if n, ok := raw.(json.Number); ok {
			u, err := strconv.ParseUint(string(n), 10, 64)
			if err != nil {
				return protoreflect.Value{}, &valueError{string(n), "is not an unsigned 64-bit integer"}
			}
			return protoreflect.ValueOfUint64(u), nil
		}
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		if n, ok := raw.(json.Number); ok {
			f, err := n.Float64()
			if err != nil {
				return protoreflect.Value{}, err
			}
			if fd.Kind() == protoreflect.FloatKind {
				return protoreflect.ValueOfFloat32(float32(f)), nil
			}
			return protoreflect.ValueOfFloat64(f), nil
		}
	}
	return protoreflect.Value{}, fmt.Errorf("want %s, got %s", fd.Kind(), jsonKind(raw))
}

func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case json.Number, float64:
		return "a number"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}

// decodeJSON decodes a response body, keeping numbers exact.
func decodeJSON(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// paramString formats a parameter value as the text of a query string, path
// segment or header.
func paramString(fd protoreflect.FieldDescriptor, v protoreflect.Value) (string, error) {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return v.String(), nil
	case protoreflect.BoolKind:
		return strconv.FormatBool(v.Bool()), nil
	case protoreflect.Int32Kind, protoreflect.Int64Kind:
		return strconv.FormatInt(v.Int(), 10), nil
	case protoreflect.Uint64Kind:
		return strconv.FormatUint(v.Uint(), 10), nil
	case protoreflect.FloatKind:
		return strconv.FormatFloat(v.Float(), 'g', -1, 32), nil
	case protoreflect.DoubleKind:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64), nil
	case protoreflect.BytesKind:
		return base64.StdEncoding.EncodeToString(v.Bytes()), nil
	case protoreflect.MessageKind:
		if fd.Message().FullName() == wktTimestamp {
			m := v.Message()
			ts := &timestamppb.Timestamp{Seconds: m.Get(fd.Message().Fields().ByName("seconds")).Int(), Nanos: int32(m.Get(fd.Message().Fields().ByName("nanos")).Int())}
			if err := ts.CheckValid(); err != nil {
				return "", err
			}
			return ts.AsTime().UTC().Format(time.RFC3339Nano), nil
		}
	}
	return "", fmt.Errorf("unsupported parameter type %s", fd.Kind())
}
