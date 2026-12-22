// Package env fills configuration structs from environment variables.
//
// Every field that a variable sets carries an env tag; other tags describe its
// default and its rules:
//
//	type Config struct {
//		Port     int           `env:"HTTP_PORT" default:"8080" min:"1" max:"65535"`
//		Timeout  time.Duration `env:"HTTP_TIMEOUT" default:"30s"`
//		Origins  []string      `env:"CORS_ORIGINS"`                 // comma separated
//		Password string        `env:"DB_PASSWORD" secret:"true" required:"true"`
//		Mode     string        `env:"MODE" default:"fast" oneof:"fast|safe"`
//		DB       DBConfig      // structs without an env tag are filled too
//	}
//
// Tags:
//
//   - env: the variable. An empty or unset variable leaves the field as it is
//     (so a value set before Load is a default), then applies default.
//   - default: the value of an unset variable when the field is still zero.
//   - secret: the value may come from a file named by NAME_FILE, which wins
//     over NAME (Docker and Kubernetes secrets). Secret values never appear in
//     error messages.
//   - required: the field may not end up zero.
//   - oneof: the allowed values, separated by |; list an empty value ("|a|b")
//     to allow none.
//   - min, max: limits for numbers and durations.
//
// Supported types are strings, booleans, integers, floats, time.Duration,
// string slices and pointers to them (a pointer stays nil while its variable
// is unset and has no default, so "unset" can be told from "false").
//
// Load reports every problem at once. After the fields, it calls Validate on
// the struct and on every struct inside it that implements Validator.
package env

import (
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// Validator is implemented by configuration structs with rules that tags
// cannot express, such as one field that must be lower than another.
type Validator interface {
	Validate() error
}

// Option changes how Load reads the environment.
type Option func(*loader)

// WithLookup reads variables through f instead of os.LookupEnv (for tests).
func WithLookup(f func(string) (string, bool)) Option {
	return func(l *loader) { l.lookup = f }
}

// WithReadFile reads the files of secret variables through f instead of os.ReadFile.
func WithReadFile(f func(string) ([]byte, error)) Option {
	return func(l *loader) { l.readFile = f }
}

// WithLanguage writes the error messages in the given language ("en" or "es").
// English is the default.
func WithLanguage(tag string) Option {
	return func(l *loader) {
		if lang.Supported(tag) {
			l.lang = tag
		}
	}
}

type loader struct {
	lookup   func(string) (string, bool)
	readFile func(string) ([]byte, error)
	lang     string
	errs     []error
	seen     map[string]bool
}

// Load fills the struct that dst points to from the environment and checks it.
func Load(dst any, opts ...Option) error {
	l := &loader{lookup: os.LookupEnv, readFile: os.ReadFile, lang: lang.English, seen: map[string]bool{}}
	for _, o := range opts {
		o(l)
	}
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return errors.New("env: Load needs a pointer to a struct")
	}
	if err := l.fill(v.Elem()); err != nil {
		return err
	}
	l.validate(v.Elem())
	return errors.Join(l.errs...)
}

// fill sets the fields of the struct s. A malformed tag is a programming error
// and is returned at once.
func (l *loader) fill(s reflect.Value) error {
	t := s.Type()
	for i := 0; i < t.NumField(); i++ {
		f, fv := t.Field(i), s.Field(i)
		if !f.IsExported() && !(f.Anonymous && fv.Kind() == reflect.Struct) {
			continue // the fields of an embedded struct are set whatever its name
		}
		name, ok := f.Tag.Lookup("env")
		if !ok {
			if fv.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Time]() {
				if err := l.fill(fv); err != nil {
					return err
				}
			}
			continue
		}
		if name == "" {
			return fmt.Errorf("env: field %s.%s has an empty env tag", t.Name(), f.Name)
		}
		if err := l.field(f, fv, name); err != nil {
			return err
		}
	}
	return nil
}

func (l *loader) field(f reflect.StructField, fv reflect.Value, name string) error {
	secret := f.Tag.Get("secret") == "true"
	raw, set, err := l.read(name, secret)
	if err != nil {
		l.errs = append(l.errs, err)
		return nil
	}
	target := fv
	if fv.Kind() == reflect.Pointer {
		if !set {
			def, hasDef := f.Tag.Lookup("default")
			if !hasDef || !fv.IsNil() {
				return l.check(f, fv, name, secret)
			}
			raw = def
		}
		if fv.IsNil() {
			fv.Set(reflect.New(fv.Type().Elem()))
		}
		target = fv.Elem()
	} else if !set {
		def, hasDef := f.Tag.Lookup("default")
		if !hasDef || !fv.IsZero() {
			return l.check(f, fv, name, secret)
		}
		raw = def
	}
	if err := l.set(target, raw, name, secret); err != nil {
		if errors.Is(err, errUnsupported) {
			return fmt.Errorf("env: field %s (%s) has an unsupported type %s", f.Name, name, target.Type())
		}
		l.errs = append(l.errs, err)
		return nil
	}
	return l.check(f, fv, name, secret)
}

// read returns the value of a variable, or of the file NAME_FILE names for a
// secret. Empty values count as unset.
func (l *loader) read(name string, secret bool) (string, bool, error) {
	if secret {
		if path, ok := l.lookup(name + "_FILE"); ok && strings.TrimSpace(path) != "" {
			b, err := l.readFile(strings.TrimSpace(path))
			if err != nil {
				return "", false, fmt.Errorf("%s_FILE: %s", name, l.msg("file"))
			}
			v := strings.TrimSpace(string(b))
			return v, v != "", nil
		}
	}
	v, ok := l.lookup(name)
	v = strings.TrimSpace(v)
	return v, ok && v != "", nil
}

var errUnsupported = errors.New("unsupported type")

func (l *loader) set(v reflect.Value, raw, name string, secret bool) error {
	bad := func(kind string) error {
		if secret {
			return fmt.Errorf("%s: %s", name, l.msg("badSecret", l.msg(kind)))
		}
		return fmt.Errorf("%s: %s", name, l.msg("bad", raw, l.msg(kind)))
	}
	if v.Type() == reflect.TypeFor[time.Duration]() {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return bad("duration")
		}
		v.SetInt(int64(d))
		return nil
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(raw)
	case reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return bad("boolean")
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, v.Type().Bits())
		if err != nil {
			return bad("integer")
		}
		v.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, v.Type().Bits())
		if err != nil {
			return bad("integer")
		}
		v.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(raw, v.Type().Bits())
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			// NaN and infinities parse, but no setting means them: a rate of
			// "inf" or "NaN" would break every comparison made with it.
			return bad("finite")
		}
		v.SetFloat(n)
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.String {
			return errUnsupported
		}
		var items []string
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				items = append(items, p)
			}
		}
		s := reflect.MakeSlice(v.Type(), len(items), len(items))
		for i, it := range items {
			s.Index(i).SetString(it)
		}
		v.Set(s)
	default:
		return errUnsupported
	}
	return nil
}

// check applies required, oneof, min and max to the final value of a field.
func (l *loader) check(f reflect.StructField, fv reflect.Value, name string, secret bool) error {
	if fv.Kind() == reflect.Pointer {
		if fv.IsNil() {
			if f.Tag.Get("required") == "true" {
				l.errs = append(l.errs, fmt.Errorf("%s", l.msg("required", name)))
			}
			return nil
		}
		fv = fv.Elem()
	}
	if f.Tag.Get("required") == "true" && (fv.IsZero() || fv.Kind() == reflect.Slice && fv.Len() == 0) {
		l.errs = append(l.errs, fmt.Errorf("%s", l.msg("required", name)))
		return nil
	}
	if allowed, ok := f.Tag.Lookup("oneof"); ok {
		if fv.Kind() != reflect.String {
			return fmt.Errorf("env: oneof on %s needs a string field", name)
		}
		if !strings.Contains(allowed, "|") && strings.ContainsAny(allowed, " \t") {
			return fmt.Errorf("env: oneof on %s separates its values with |, not spaces", name)
		}
		opts := strings.Split(allowed, "|")
		found := false
		for _, o := range opts {
			if fv.String() == o {
				found = true
			}
		}
		if !found {
			shown := strings.Join(nonEmpty(opts), " | ")
			if secret {
				l.errs = append(l.errs, fmt.Errorf("%s: %s", name, l.msg("oneofSecret", shown)))
			} else {
				l.errs = append(l.errs, fmt.Errorf("%s: %s", name, l.msg("oneof", fv.String(), shown)))
			}
		}
	}
	for _, bound := range []string{"min", "max"} {
		lim, ok := f.Tag.Lookup(bound)
		if !ok {
			continue
		}
		cmp, err := compare(fv, lim)
		if err != nil {
			return fmt.Errorf("env: %s tag of %s: %w", bound, name, err)
		}
		if bound == "min" && cmp < 0 || bound == "max" && cmp > 0 {
			l.errs = append(l.errs, fmt.Errorf("%s", l.msg(bound, name, lim)))
		}
	}
	return nil
}

// compare returns -1, 0 or 1 as the field is lower than, equal to or greater than lim.
func compare(v reflect.Value, lim string) (int, error) {
	sign := func(d float64) int {
		switch {
		case d < 0:
			return -1
		case d > 0:
			return 1
		}
		return 0
	}
	if v.Type() == reflect.TypeFor[time.Duration]() {
		d, err := time.ParseDuration(lim)
		if err != nil {
			return 0, err
		}
		return sign(float64(v.Int() - int64(d))), nil
	}
	n, err := strconv.ParseFloat(lim, 64)
	if err != nil {
		return 0, err
	}
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return sign(float64(v.Int()) - n), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return sign(float64(v.Uint()) - n), nil
	case reflect.Float32, reflect.Float64:
		return sign(v.Float() - n), nil
	}
	return 0, fmt.Errorf("min and max need a number or a duration, not %s", v.Type())
}

// validate calls Validate on every struct inside s, then on s itself. An
// embedded struct's Validate is promoted to its parent, so the same message can
// come twice: each is reported once.
func (l *loader) validate(s reflect.Value) {
	t := s.Type()
	for i := 0; i < t.NumField(); i++ {
		f, fv := t.Field(i), s.Field(i)
		if (f.IsExported() || f.Anonymous) && fv.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Time]() {
			l.validate(fv)
		}
	}
	if !s.CanInterface() {
		return // embedded, of an unexported type: its Validate is also the one of its parent
	}
	var err error
	switch v := s.Addr().Interface().(type) {
	case Validator:
		err = v.Validate()
	default:
		if vv, ok := s.Interface().(Validator); ok {
			err = vv.Validate()
		}
	}
	for _, e := range unwrapJoined(err) {
		if !l.seen[e.Error()] {
			l.seen[e.Error()] = true
			l.errs = append(l.errs, e)
		}
	}
}

func unwrapJoined(err error) []error {
	if err == nil {
		return nil
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		var out []error
		for _, e := range j.Unwrap() {
			out = append(out, unwrapJoined(e)...)
		}
		return out
	}
	return []error{err}
}

func nonEmpty(list []string) []string {
	var out []string
	for _, s := range list {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

var messages = map[string]map[string]string{
	lang.English: {
		"file":        "cannot read the file",
		"bad":         "%q is not a valid %s",
		"badSecret":   "the value is not a valid %s",
		"required":    "%s is required",
		"oneof":       "%q is not one of %s",
		"oneofSecret": "the value is not one of %s",
		"min":         "%s must be at least %s",
		"max":         "%s must be at most %s",
		"duration":    "duration (such as 10s or 5m)",
		"boolean":     "boolean (true or false)",
		"integer":     "integer",
		"number":      "number",
		"finite":      "finite number",
	},
	lang.Spanish: {
		"file":        "no se pudo leer el archivo",
		"bad":         "%q no es un valor válido: se espera un %s",
		"badSecret":   "el valor no es válido: se espera un %s",
		"required":    "%s es obligatoria",
		"oneof":       "%q no es uno de %s",
		"oneofSecret": "el valor no es uno de %s",
		"min":         "%s debe ser al menos %s",
		"max":         "%s debe ser como máximo %s",
		"duration":    "duración (como 10s o 5m)",
		"boolean":     "booleano (true o false)",
		"integer":     "entero",
		"number":      "número",
		"finite":      "número finito",
	},
}

func (l *loader) msg(key string, args ...any) string {
	m, ok := messages[l.lang][key]
	if !ok {
		m = messages[lang.English][key]
	}
	if len(args) == 0 {
		return m
	}
	return fmt.Sprintf(m, args...)
}
