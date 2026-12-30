package dovela

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/resil"
)

// Circuit breakers with values of their own for some ports (BREAKER_PORTS).

const (
	maxBreakerPorts    = 64  // entries of BREAKER_PORTS
	maxBreakerPortName = 128 // bytes of the name of a port
)

// portBreaker is an entry of BREAKER_PORTS; nil fields follow the values of
// every port.
type portBreaker struct {
	enabled       *bool
	failureRatio  *float64
	minCalls      *int
	window        *time.Duration
	openFor       *time.Duration
	halfOpenCalls *int
}

// breakerPorts are the entries by port.
type breakerPorts map[string]portBreaker

// portProblem is what is wrong with an entry of BREAKER_PORTS.
type portProblem struct {
	entry  int    // its position, from 1; 0 for the whole value
	reason string // a key of portMessages
	arg    string
}

func (p portProblem) text(language string) string {
	m := portMessages[lang.English]
	if t, ok := portMessages[language]; ok {
		m = t
	}
	msg := m[p.reason]
	if strings.Contains(msg, "%") {
		msg = fmt.Sprintf(msg, p.arg)
	}
	if p.entry == 0 {
		return "BREAKER_PORTS: " + msg
	}
	return fmt.Sprintf(m["entry"], p.entry) + msg
}

var portMessages = map[string]map[string]string{
	lang.English: {
		"entry":    "BREAKER_PORTS entry #%d: ",
		"many":     "at most 64 entries",
		"empty":    "it is empty",
		"name":     "it must start with the name of a port, of at most 128 characters, and not %q",
		"noKeys":   "%q has no values: write key=value after the name",
		"dupPort":  "%q is listed twice",
		"dupKey":   "%s is given twice",
		"key":      "%q is not enabled, failure_ratio, min_calls, window, open_for or half_open_calls with its value (key=value)",
		"enabled":  "enabled must be true or false, not %q",
		"ratio":    "failure_ratio must be from 0.01 to 1, not %q",
		"count":    "%s must be a whole number of at least 1",
		"duration": "%s must be a duration of at least 1s",
	},
	lang.Spanish: {
		"entry":    "BREAKER_PORTS, entrada #%d: ",
		"many":     "como máximo 64 entradas",
		"empty":    "está vacía",
		"name":     "debe empezar con el nombre de un puerto, de 128 caracteres como máximo, y no %q",
		"noKeys":   "%q no tiene valores: escribir clave=valor después del nombre",
		"dupPort":  "%q aparece dos veces",
		"dupKey":   "%s aparece dos veces",
		"key":      "%q no es enabled, failure_ratio, min_calls, window, open_for ni half_open_calls con su valor (clave=valor)",
		"enabled":  "enabled debe ser true o false, no %q",
		"ratio":    "failure_ratio debe estar entre 0.01 y 1, no %q",
		"count":    "%s debe ser un número entero de al menos 1",
		"duration": "%s debe ser una duración de al menos 1s",
	},
}

// parseBreakerPorts reads BREAKER_PORTS. The bounds are those of the
// variables of every port.
func parseBreakerPorts(value string) (breakerPorts, []portProblem) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	if strings.Count(value, ",") >= maxBreakerPorts {
		return nil, []portProblem{{reason: "many"}}
	}
	ports := breakerPorts{}
	var problems []portProblem
	for i, entry := range strings.Split(value, ",") {
		add := func(reason, arg string) {
			problems = append(problems, portProblem{entry: i + 1, reason: reason, arg: truncateReason(arg)})
		}
		fields := strings.Fields(entry)
		if len(fields) == 0 {
			add("empty", "")
			continue
		}
		port := fields[0]
		if len(port) > maxBreakerPortName || strings.Contains(port, "=") {
			add("name", port)
			continue
		}
		if _, twice := ports[port]; twice {
			add("dupPort", port)
			continue
		}
		var b portBreaker
		if len(fields) == 1 {
			add("noKeys", port)
		}
		seen := map[string]bool{}
		for _, f := range fields[1:] {
			key, v, _ := strings.Cut(f, "=")
			reason, arg := b.set(key, v)
			switch {
			case reason == "key":
				add(reason, f)
			case seen[key]:
				add("dupKey", key)
			case reason != "":
				add(reason, arg)
			}
			seen[key] = true
		}
		ports[port] = b
	}
	return ports, problems
}

// set reads one value of an entry, and returns what is wrong with it.
func (b *portBreaker) set(key, v string) (reason, arg string) {
	count := func(dst **int) (string, string) {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return "count", key
		}
		*dst = &n
		return "", ""
	}
	duration := func(dst **time.Duration) (string, string) {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second {
			return "duration", key
		}
		*dst = &d
		return "", ""
	}
	switch key {
	case "enabled":
		on, err := strconv.ParseBool(v)
		if err != nil {
			return "enabled", v
		}
		b.enabled = &on
	case "failure_ratio":
		r, err := strconv.ParseFloat(v, 64)
		if err != nil || !(r >= 0.01 && r <= 1) { // NaN is neither
			return "ratio", v
		}
		b.failureRatio = &r
	case "min_calls":
		return count(&b.minCalls)
	case "half_open_calls":
		return count(&b.halfOpenCalls)
	case "window":
		return duration(&b.window)
	case "open_for":
		return duration(&b.openFor)
	default:
		return "key", ""
	}
	return "", ""
}

// withBreakerPorts gives some ports breakers of their own (BREAKER_PORTS).
func withBreakerPorts(value string) Option {
	return func(s *settings) {
		ports, problems := parseBreakerPorts(value)
		for _, p := range problems {
			s.errs = append(s.errs, errors.New("dovela: "+p.text(lang.English)))
		}
		s.breakerPorts = ports
	}
}

// checkBreakerPorts applies the rules of BREAKER_PORTS to the settings.
func (s Settings) checkBreakerPorts() []error {
	_, problems := parseBreakerPorts(s.Breakers.Ports)
	var errs []error
	for _, p := range problems {
		errs = append(errs, errors.New(p.text(s.Language)))
	}
	return errs
}

// port is what the breaker of a port without an entry follows.
func (b breakerConfig) port() resil.PortConfig {
	return resil.PortConfig{Disabled: b.Disabled, Config: resil.Config{
		FailureRatio: b.FailureRatio, MinCalls: b.MinCalls, Window: b.Window, OpenFor: b.OpenFor, HalfOpenCalls: b.HalfOpenCalls,
	}}
}

// enables reports whether some port has a breaker by its own entry.
func (p breakerPorts) enables() bool {
	for _, b := range p {
		if b.enabled != nil && *b.enabled {
			return true
		}
	}
	return false
}

// configs are the entries over the values of every port.
func (p breakerPorts) configs(base breakerConfig) map[string]resil.PortConfig {
	out := make(map[string]resil.PortConfig, len(p))
	for name, b := range p {
		c := base.port()
		if b.enabled != nil {
			c.Disabled = !*b.enabled
		}
		if b.failureRatio != nil {
			c.FailureRatio = *b.failureRatio
		}
		if b.minCalls != nil {
			c.MinCalls = *b.minCalls
		}
		if b.window != nil {
			c.Window = *b.window
		}
		if b.openFor != nil {
			c.OpenFor = *b.openFor
		}
		if b.halfOpenCalls != nil {
			c.HalfOpenCalls = *b.halfOpenCalls
		}
		out[name] = c
	}
	return out
}

// breakerWarnings tells about entries of BREAKER_PORTS that name no outbound
// port, by the name that its breaker has. It is no error: code may call
// rt.CircuitStart with any name.
func (s *Server) breakerWarnings() {
	if len(s.settings.breakerPorts) == 0 {
		return
	}
	names := breakerNames(s.manifest.Ports)
	var unknown []string
	for name := range s.settings.breakerPorts {
		if !slices.Contains(names, name) {
			unknown = append(unknown, name)
		}
	}
	slices.Sort(unknown)
	for _, name := range unknown {
		s.settings.logger.Warn("dovela: BREAKER_PORTS names a port that is not an outbound port of the application, as generated code names it: use one of the names in outbound_ports", "port", name, "outbound_ports", names)
	}
}

// breakerNames returns the names that generated code gives to the breakers of
// the outbound ports. The manifest has another one, with the package
// (ports.BookRepository): a breaker has the name of the interface alone, or,
// when several ports of the application share it, the path of the package
// with dots before it (internal.core.ports.BookRepository), as namePorts of
// internal/analyzer decides.
func breakerNames(ports []model.Port) []string {
	short := func(p model.Port) string { return p.Name[strings.LastIndexByte(p.Name, '.')+1:] }
	uses := map[string]int{}
	for _, p := range ports {
		uses[short(p)]++
	}
	var names []string
	for _, p := range ports {
		if p.Direction != model.PortOutbound {
			continue
		}
		name := short(p)
		if uses[name] > 1 {
			name = strings.ReplaceAll(p.Package, "/", ".") + "." + name
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
