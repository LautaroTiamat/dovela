package env_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/env"
)

type inner struct {
	Host string `env:"DB_HOST" required:"true"`
	Port int    `env:"DB_PORT" default:"1433" min:"1" max:"65535"`
}

type config struct {
	Name     string        `env:"NAME" default:"app"`
	Mode     string        `env:"MODE" default:"fast" oneof:"fast|safe"`
	Debug    bool          `env:"DEBUG"`
	Rate     float64       `env:"RATE" default:"2.5" min:"0"`
	Size     int64         `env:"SIZE" default:"1048576"`
	Workers  uint8         `env:"WORKERS" default:"4"`
	Timeout  time.Duration `env:"TIMEOUT" default:"30s" min:"1s"`
	Origins  []string      `env:"ORIGINS"`
	Password string        `env:"PASSWORD" secret:"true" required:"true"`
	Keys     []string      `env:"KEYS" secret:"true"`
	Docs     *bool         `env:"DOCS"`
	Lang     *string       `env:"LANG_X" default:"en"`
	DB       inner
	//lint:ignore U1000 the test checks that unexported fields are ignored
	skipped string
	Other   string // no env tag: ignored
}

func lookup(m map[string]string) env.Option {
	return env.WithLookup(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
}

func files(m map[string]string) env.Option {
	return env.WithReadFile(func(p string) ([]byte, error) {
		if v, ok := m[p]; ok {
			return []byte(v), nil
		}
		return nil, errors.New("no such file")
	})
}

func TestLoadDefaultsAndValues(t *testing.T) {
	var c config
	err := env.Load(&c, lookup(map[string]string{
		"PASSWORD": "  s3cret ", "DB_HOST": "db", "ORIGINS": " https://a.example, ,https://b.example ",
		"DEBUG": "true", "MODE": "", "WORKERS": "8",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := config{Name: "app", Mode: "fast", Debug: true, Rate: 2.5, Size: 1 << 20, Workers: 8, Timeout: 30 * time.Second,
		Origins: []string{"https://a.example", "https://b.example"}, Password: "s3cret", DB: inner{Host: "db", Port: 1433}}
	lang := c.Lang
	c.Lang = nil
	if !reflect.DeepEqual(c, want) {
		t.Errorf("got  %+v\nwant %+v", c, want)
	}
	if c.Docs != nil {
		t.Error("an unset pointer stays nil")
	}
	if lang == nil || *lang != "en" {
		t.Error("a pointer with a default gets it")
	}
}

func TestValuesSetBeforeLoadAreDefaults(t *testing.T) {
	c := config{Name: "mine", Mode: "safe"}
	if err := env.Load(&c, lookup(map[string]string{"PASSWORD": "x", "DB_HOST": "db"})); err != nil {
		t.Fatal(err)
	}
	if c.Name != "mine" || c.Mode != "safe" {
		t.Errorf("values set in code must survive unset variables: %+v", c)
	}
	if err := env.Load(&c, lookup(map[string]string{"PASSWORD": "x", "DB_HOST": "db", "NAME": "env"})); err != nil || c.Name != "env" {
		t.Errorf("a set variable wins: %q %v", c.Name, err)
	}
	f := false
	c = config{Docs: &f}
	if err := env.Load(&c, lookup(map[string]string{"PASSWORD": "x", "DB_HOST": "db"})); err != nil || c.Docs == nil || *c.Docs {
		t.Errorf("a pointer set in code survives: %v", err)
	}
}

func TestSecretFromFile(t *testing.T) {
	var c config
	err := env.Load(&c, lookup(map[string]string{"PASSWORD": "from-env", "PASSWORD_FILE": "/run/pw", "KEYS_FILE": "/run/keys", "DB_HOST": "db"}),
		files(map[string]string{"/run/pw": "from-file\n", "/run/keys": "a, b\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Password != "from-file" || !reflect.DeepEqual(c.Keys, []string{"a", "b"}) {
		t.Errorf("NAME_FILE wins: %q %v", c.Password, c.Keys)
	}
	err = env.Load(&config{}, lookup(map[string]string{"PASSWORD_FILE": "/missing", "DB_HOST": "db"}), files(nil))
	if err == nil || !strings.Contains(err.Error(), "PASSWORD_FILE: cannot read the file") {
		t.Errorf("unreadable secret file: %v", err)
	}
}

func TestEveryProblemAtOnce(t *testing.T) {
	err := env.Load(&config{}, lookup(map[string]string{
		"MODE": "turbo", "DEBUG": "maybe", "RATE": "-1", "SIZE": "big", "TIMEOUT": "10", "DB_PORT": "70000", "WORKERS": "300",
	}))
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{
		`MODE: "turbo" is not one of fast | safe`,
		`DEBUG: "maybe" is not a valid boolean`,
		"RATE must be at least 0",
		`SIZE: "big" is not a valid integer`,
		`TIMEOUT: "10" is not a valid duration`,
		"DB_PORT must be at most 65535",
		`WORKERS: "300" is not a valid integer`,
		"PASSWORD is required",
		"DB_HOST is required",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestSecretsNeverInMessages(t *testing.T) {
	type s struct {
		Key  string `env:"KEY" secret:"true" oneof:"a|b"`
		Port int    `env:"PORT" secret:"true"`
	}
	err := env.Load(&s{}, lookup(map[string]string{"KEY": "hunter2", "PORT": "hunter3"}))
	if err == nil || strings.Contains(err.Error(), "hunter") {
		t.Errorf("secret leaked or not reported: %v", err)
	}
}

func TestSpanish(t *testing.T) {
	err := env.Load(&config{}, lookup(map[string]string{"MODE": "x", "DB_HOST": "db"}), env.WithLanguage("es"))
	if err == nil || !strings.Contains(err.Error(), "PASSWORD es obligatoria") || !strings.Contains(err.Error(), `MODE: "x" no es uno de fast | safe`) {
		t.Errorf("Spanish messages: %v", err)
	}
}

type checked struct {
	Low  int `env:"LOW" default:"1"`
	High int `env:"HIGH" default:"2"`
	Sub  Sub
}

type Sub struct {
	N int `env:"N" default:"5"`
}

func (s Sub) Validate() error {
	if s.N > 10 {
		return errors.New("N must be at most 10")
	}
	return nil
}

func (c *checked) Validate() error {
	if c.Low > c.High {
		return errors.Join(errors.New("LOW must not exceed HIGH"), errors.New("second problem"))
	}
	return nil
}

type embeds struct {
	Sub
	X int `env:"X"`
}

func TestValidate(t *testing.T) {
	err := env.Load(&checked{}, lookup(map[string]string{"LOW": "5", "N": "11"}))
	if err == nil || !strings.Contains(err.Error(), "LOW must not exceed HIGH") || !strings.Contains(err.Error(), "second problem") || !strings.Contains(err.Error(), "N must be at most 10") {
		t.Errorf("Validate of the struct and of nested structs: %v", err)
	}
	// A promoted Validate is reported once, not once for the field and once for the parent.
	err = env.Load(&embeds{}, lookup(map[string]string{"N": "11"}))
	if err == nil || strings.Count(err.Error(), "N must be at most 10") != 1 {
		t.Errorf("promoted Validate: %v", err)
	}
}

func TestProgrammingErrors(t *testing.T) {
	if err := env.Load(config{}); err == nil {
		t.Error("a non-pointer must be refused")
	}
	type badType struct {
		M map[string]string `env:"M"`
	}
	if err := env.Load(&badType{}, lookup(map[string]string{"M": "x"})); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Errorf("unsupported type: %v", err)
	}
	type emptyTag struct {
		A string `env:""`
	}
	if err := env.Load(&emptyTag{}); err == nil {
		t.Error("an empty env tag must be refused")
	}
	type spaced struct {
		A string `env:"A" default:"x" oneof:"x y z"`
	}
	if err := env.Load(&spaced{}, lookup(nil)); err == nil || !strings.Contains(err.Error(), "separates its values with |") {
		t.Errorf("oneof separated by spaces: %v", err)
	}
}

// NaN and the infinities parse as floats but are never valid settings.
func TestNonFiniteNumbers(t *testing.T) {
	for _, raw := range []string{"NaN", "inf", "+Inf", "-infinity"} {
		err := env.Load(&config{}, lookup(map[string]string{"RATE": raw, "PASSWORD": "p", "DB_HOST": "h"}))
		if err == nil || !strings.Contains(err.Error(), "RATE: ") || !strings.Contains(err.Error(), "finite number") {
			t.Errorf("RATE=%s: err = %v", raw, err)
		}
	}
}

type embedded struct {
	User string `env:"DB_USER" required:"true"`
}

func (e embedded) Validate() error {
	if e.User == "root" {
		return errors.New("DB_USER: not root")
	}
	return nil
}

// TestUnexportedEmbeddedStruct: its fields are promoted, so they are set like
// any other, not left empty in silence.
func TestUnexportedEmbeddedStruct(t *testing.T) {
	var c struct{ embedded }
	if err := env.Load(&c, lookup(map[string]string{"DB_USER": "app"})); err != nil || c.User != "app" {
		t.Errorf("user %q, err %v", c.User, err)
	}
	if err := env.Load(&struct{ embedded }{}, lookup(nil)); err == nil || !strings.Contains(err.Error(), "DB_USER") {
		t.Errorf("required: %v", err)
	}
	if err := env.Load(&c, lookup(map[string]string{"DB_USER": "root"})); err == nil || strings.Count(err.Error(), "not root") != 1 {
		t.Errorf("Validate: %v", err)
	}
}
