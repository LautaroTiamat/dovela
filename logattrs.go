package dovela

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/textclean"
)

// Bounds of LogAttrs.
const (
	// maxLogAttrs is how many attributes one request adds to its log line.
	maxLogAttrs = 16
	// maxLogAttrKey and maxLogAttrValue are the longest key and the longest
	// string value, in bytes.
	maxLogAttrKey   = 64
	maxLogAttrValue = 256
)

// reservedLogAttrs are the keys that LogAttrs refuses: the attributes that
// Dovela writes in the line of a request, the ones that log/slog writes in
// every line, the ones that Settings.Logger adds to them, and the names that
// log collectors give to the time, the level and the message. A handler
// cannot repeat one, so a line never says twice, with two values, who called,
// from where or with what result.
//
// They are in the form of logKeyForm, in which keys are compared: log
// stores fold the case of field names, and take request_id, request-id,
// request.id and requestId for one field.
var reservedLogAttrs = map[string]bool{
	"method": true, "path": true, "route": true, "status": true, "bytes": true, "durationms": true, "ip": true,
	"requestid": true, "auth": true, "subject": true, "autherror": true, "limit": true, "events": true,
	"streamend": true, "messages": true, "transport": true, "clientcert": true,
	"time": true, "level": true, "msg": true, "source": true,
	"error": true, "code": true, "traceid": true, "spanid": true,
	"service": true, "version": true, "env": true,
	"timestamp": true, "severity": true, "message": true,
}

// logKeyForm is key as log stores compare field names: in lower case and
// without the separators "_", "-" and ".".
func logKeyForm(key string) string {
	plain := true
	for i := 0; i < len(key); i++ {
		if c := key[i]; c == '_' || c == '-' || c == '.' || c >= 'A' && c <= 'Z' {
			plain = false
			break
		}
	}
	if plain {
		return key
	}
	b := make([]byte, 0, len(key))
	for i := 0; i < len(key); i++ {
		switch c := key[i]; {
		case c == '_' || c == '-' || c == '.':
		case c >= 'A' && c <= 'Z':
			b = append(b, c+'a'-'A')
		default:
			b = append(b, c)
		}
	}
	return string(b)
}

// reservedLogKey reports whether key is a reserved one, in any spelling, or
// a field of one: a store that reads "status.code" as the field "code" of an
// object "status" cannot keep it next to the status of the request, and may
// drop the whole line.
func reservedLogKey(key string) bool {
	if reservedLogAttrs[logKeyForm(key)] {
		return true
	}
	for i := 0; i < len(key); i++ {
		if key[i] == '.' && reservedLogAttrs[logKeyForm(key[:i])] {
			return true
		}
	}
	return false
}

// logAttrDropped is set once the process has reported an attribute that
// LogAttrs left out.
var logAttrDropped atomic.Bool

// LogAttrs adds attributes to the line that the access log writes for the
// request of ctx (message "request"), after the ones Dovela writes:
//
//	dovela.LogAttrs(ctx, slog.String("tenant", tenant.ID))
//
// A request holds at most 16 of them, in the order in which their keys were
// first added; a key added again, in any letter case, replaces its value. A
// key has 1 to 64 of the characters A-Z, a-z, 0-9, "_", "." and "-", and is
// not one that Dovela, log/slog or Settings.Logger write (method, path,
// status, subject, ip, request_id, time, level, service and so on), nor
// timestamp, severity or message. Those are refused in every spelling that
// log stores take for the same field (requestId, Request-ID, request.id),
// and so is a key that starts with one of them and a dot (status.code). A
// value is a string, cut to 256 bytes, an integer, a float, a boolean, a
// duration or a time; a slog.LogValuer is resolved first. Anything else is
// left out: the first time in the process, a DEBUG line names the key and the
// reason.
//
// It is safe to call from several goroutines of the request, and does
// nothing outside a request. Each message of a WebSocket is a request of its
// own. The attributes reach the access log only: observers, traces, metrics
// and the audit log do not see them. Do not add credentials, or personal data
// that the log may not keep.
func LogAttrs(ctx context.Context, attrs ...slog.Attr) {
	ri := info(ctx)
	if ri == nil || len(attrs) == 0 {
		return
	}
	for _, a := range attrs {
		// Outside the lock: resolving a value runs code of the application,
		// which may call LogAttrs itself.
		a, reason := cleanLogAttr(a)
		ri.addLogAttr(a, reason)
	}
}

// addLogAttr keeps a for the log line of the request, unless reason says why
// cleanLogAttr left it out or the request has its 16 attributes already.
func (ri *requestInfo) addLogAttr(a slog.Attr, reason string) {
	ri.logMu.Lock()
	defer ri.logMu.Unlock()
	if reason == "" {
		if i := slices.IndexFunc(ri.logAttrs, func(have slog.Attr) bool { return strings.EqualFold(have.Key, a.Key) }); i >= 0 {
			ri.logAttrs[i].Value = a.Value
			return
		}
		if len(ri.logAttrs) < maxLogAttrs {
			ri.logAttrs = append(ri.logAttrs, a)
			return
		}
		reason = "the request already has 16 attributes"
	}
	if ri.logDrop == "" {
		ri.logDrop, ri.logDropKey = reason, textclean.Clean(a.Key, "", maxLogAttrKey)
	}
}

// cleanLogAttr returns a as the access log writes it, or the reason why it
// is left out.
func cleanLogAttr(a slog.Attr) (slog.Attr, string) {
	if a.Key == "" || len(a.Key) > maxLogAttrKey {
		return a, "the key must have 1 to 64 characters"
	}
	for i := 0; i < len(a.Key); i++ {
		if c := a.Key[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return a, "the key may hold letters, digits, _, . and - only"
		}
	}
	if reservedLogKey(a.Key) {
		return a, "the key is one that Dovela or the logger writes"
	}
	a.Value = a.Value.Resolve()
	switch a.Value.Kind() {
	case slog.KindString:
		if s := a.Value.String(); len(s) > maxLogAttrValue {
			cut := maxLogAttrValue
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}
			a.Value = slog.StringValue(s[:cut])
		}
	case slog.KindInt64, slog.KindUint64, slog.KindFloat64, slog.KindBool, slog.KindDuration, slog.KindTime:
	default:
		return a, "the value must be a string, a number, a boolean, a duration or a time"
	}
	return a, ""
}

// appendLogAttrs adds to attrs what LogAttrs gave the request of ri, and
// reports, once in the process, an attribute that was left out. With
// nothing added it returns attrs as it is.
func (s *Server) appendLogAttrs(ctx context.Context, attrs []slog.Attr, ri *requestInfo) []slog.Attr {
	ri.logMu.Lock()
	attrs = append(attrs, ri.logAttrs...)
	reason, key := ri.logDrop, ri.logDropKey
	ri.logMu.Unlock()
	if reason != "" && logAttrDropped.CompareAndSwap(false, true) {
		s.settings.logger.DebugContext(ctx, "dovela: LogAttrs left an attribute out; this is reported once", "key", key, "reason", reason, "request_id", ri.id)
	}
	return attrs
}
