// Package lang holds the messages Dovela itself writes to API clients (problem
// titles, built-in error details and validation messages) in every supported
// language. The runtime stores the configured language in the request
// context; rt and the middleware read it from there.
//
// English is the default and its texts never change, so applications that do
// not choose a language see exactly the messages of earlier versions.
// Messages of the application's own errors are never translated.
package lang

import (
	"context"
	"fmt"
	"net/http"
	"slices"
)

// Supported languages.
const (
	English = "en"
	Spanish = "es"
)

// Supported reports whether tag is a language Dovela can speak.
func Supported(tag string) bool { return tag == English || tag == Spanish }

type ctxKey struct{}

// With returns a context that carries the language tag.
func With(ctx context.Context, tag string) context.Context {
	if tag == "" || tag == English {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, tag)
}

// From returns the language of ctx, English when none was set.
func From(ctx context.Context) string {
	if ctx == nil {
		return English
	}
	if tag, ok := ctx.Value(ctxKey{}).(string); ok {
		return tag
	}
	return English
}

// Keys of the validation and parsing messages.
const (
	Required     = "required"
	MinNumber    = "min.number"
	MaxNumber    = "max.number"
	MinLen       = "min.len"
	MaxLen       = "max.len"
	Len          = "len"
	MinItems     = "min.items"
	MaxItems     = "max.items"
	LenItems     = "len.items"
	OneOf        = "oneof"
	Email        = "email"
	URL          = "url"
	Pattern      = "pattern"
	TypeInt      = "type.int"
	TypeUint     = "type.uint"
	TypeFloat    = "type.float"
	TypeBool     = "type.bool"
	TypeTime     = "type.time"
	TypeText     = "type.text"
	TypeDate     = "type.date"
	GtNumber     = "gt.number"
	LtNumber     = "lt.number"
	UUID         = "uuid"
	Date         = "date"
	IP           = "ip"
	IPv4         = "ipv4"
	IPv6         = "ipv6"
	Hostname     = "hostname"
	Alpha        = "alpha"
	Alnum        = "alnum"
	Unique       = "unique"
	MaxUTF16     = "max.utf16"
	JSONType     = "json.type"
	JSONUnknown  = "json.unknown"
	JSONSyntax   = "json.syntax"
	JSONTrailing = "json.trailing"
	// Strict JSON (rt.DecodeJSON).
	JSONDuplicate = "json.duplicate"
	JSONUTF8      = "json.utf8"

	// Cookies (rt.Cookie).
	CookieDuplicate = "cookie.duplicate"
)

// messages are fmt templates. Every key must exist in every language; the
// English texts are part of the compatibility promise and must not change.
var messages = map[string]map[string]string{
	English: {
		Required:      "is required",
		MinNumber:     "must be greater than or equal to %v",
		MaxNumber:     "must be less than or equal to %v",
		MinLen:        "must be at least %d characters long",
		MaxLen:        "must be at most %d characters long",
		Len:           "must be exactly %d characters long",
		MinItems:      "must contain at least %d items",
		MaxItems:      "must contain at most %d items",
		LenItems:      "must contain exactly %d items",
		OneOf:         "must be one of: %s",
		Email:         "must be a valid e-mail address",
		URL:           "must be an absolute http or https URL",
		Pattern:       "must match the pattern %s",
		TypeInt:       "must be an integer",
		TypeUint:      "must be a non-negative integer",
		TypeFloat:     "must be a number",
		TypeBool:      "must be true or false",
		TypeTime:      "must be an RFC 3339 date-time (2006-01-02T15:04:05Z)",
		TypeText:      "is not a valid value",
		TypeDate:      "must be an RFC 3339 date (2006-01-02)",
		GtNumber:      "must be greater than %v",
		LtNumber:      "must be less than %v",
		UUID:          "must be a UUID",
		Date:          "must be a date (2006-01-02)",
		IP:            "must be an IP address",
		IPv4:          "must be an IPv4 address",
		IPv6:          "must be an IPv6 address",
		Hostname:      "must be a host name",
		Alpha:         "must contain only letters (A-Z, a-z)",
		Alnum:         "must contain only letters and digits (A-Z, a-z, 0-9)",
		Unique:        "must not contain repeated items",
		MaxUTF16:      "must be at most %d characters long, counting each character outside the Basic Multilingual Plane (such as an emoji) as two",
		JSONType:      "must be of type %s",
		JSONUnknown:   "is not a known field",
		JSONSyntax:    "syntax error at byte %d",
		JSONTrailing:  "unexpected data after the JSON value",
		JSONDuplicate: "duplicate name in an object at byte %d",
		JSONUTF8:      "invalid UTF-8 or unpaired surrogate in a string at byte %d",

		CookieDuplicate: "is sent more than once with different values",
	},
	Spanish: {
		Required:      "es obligatorio",
		MinNumber:     "debe ser mayor o igual a %v",
		MaxNumber:     "debe ser menor o igual a %v",
		MinLen:        "debe tener al menos %d caracteres",
		MaxLen:        "debe tener como máximo %d caracteres",
		Len:           "debe tener exactamente %d caracteres",
		MinItems:      "debe contener al menos %d elementos",
		MaxItems:      "debe contener como máximo %d elementos",
		LenItems:      "debe contener exactamente %d elementos",
		OneOf:         "debe ser uno de: %s",
		Email:         "debe ser una dirección de e-mail válida",
		URL:           "debe ser una URL absoluta http o https",
		Pattern:       "debe cumplir el patrón %s",
		TypeInt:       "debe ser un número entero",
		TypeUint:      "debe ser un número entero no negativo",
		TypeFloat:     "debe ser un número",
		TypeBool:      "debe ser true o false",
		TypeTime:      "debe ser una fecha y hora RFC 3339 (2006-01-02T15:04:05Z)",
		TypeText:      "no es un valor válido",
		TypeDate:      "debe ser una fecha RFC 3339 (2006-01-02)",
		GtNumber:      "debe ser mayor que %v",
		LtNumber:      "debe ser menor que %v",
		UUID:          "debe ser un UUID",
		Date:          "debe ser una fecha (2006-01-02)",
		IP:            "debe ser una dirección IP",
		IPv4:          "debe ser una dirección IPv4",
		IPv6:          "debe ser una dirección IPv6",
		Hostname:      "debe ser un nombre de host",
		Alpha:         "debe contener solo letras (A-Z, a-z)",
		Alnum:         "debe contener solo letras y dígitos (A-Z, a-z, 0-9)",
		Unique:        "no debe contener elementos repetidos",
		MaxUTF16:      "debe tener como máximo %d caracteres, contando como dos cada carácter fuera del plano multilingüe básico (como un emoji)",
		JSONType:      "debe ser de tipo %s",
		JSONUnknown:   "no es un campo conocido",
		JSONSyntax:    "error de sintaxis en el byte %d",
		JSONTrailing:  "hay datos después del valor JSON",
		JSONDuplicate: "nombre duplicado en un objeto en el byte %d",
		JSONUTF8:      "UTF-8 inválido o surrogate sin par en una cadena en el byte %d",

		CookieDuplicate: "se envía más de una vez con valores distintos",
	},
}

// Message formats the message key in language tag, falling back to English.
func Message(tag, key string, args ...any) string {
	t, ok := messages[tag][key]
	if !ok {
		t = messages[English][key]
	}
	if len(args) == 0 {
		return t
	}
	return fmt.Sprintf(t, args...)
}

// builtin maps the codes of Dovela's own errors to their English message
// (to recognize them) and their translations.
var builtin = map[string]map[string]string{
	"invalid_input":           {English: "The request input is not valid.", Spanish: "Los datos de la solicitud no son válidos."},
	"invalid_json":            {English: "The request body is not valid JSON for this operation.", Spanish: "El cuerpo de la solicitud no es un JSON válido para esta operación."},
	"body_required":           {English: "The request body is required.", Spanish: "El cuerpo de la solicitud es obligatorio."},
	"body_too_large":          {English: "The request body is too large.", Spanish: "El cuerpo de la solicitud es demasiado grande."},
	"body_timeout":            {English: "The request body did not arrive in time.", Spanish: "El cuerpo de la solicitud no llegó a tiempo."},
	"unsupported_media_type":  {English: "The request body must be sent as application/json.", Spanish: "El cuerpo de la solicitud debe enviarse como application/json."},
	"route_not_found":         {English: "No route matches the request.", Spanish: "Ninguna ruta coincide con la solicitud."},
	"invalid_api_key":         {English: "The API key is missing or invalid.", Spanish: "La API key falta o no es válida."},
	"rate_limited":            {English: "Too many requests. Retry later.", Spanish: "Demasiadas solicitudes. Reintente más tarde."},
	"timeout":                 {English: "The request took too long to complete.", Spanish: "La solicitud tardó demasiado en completarse."},
	"internal_error":          {English: "An unexpected error occurred.", Spanish: "Ocurrió un error inesperado."},
	"cors_origin_not_allowed": {English: "This origin may not call the API from a browser.", Spanish: "Este origen no puede llamar a la API desde un navegador."},
	"method_not_allowed":      {English: "The method is not allowed for this resource.", Spanish: "El método no está permitido para este recurso."},
	"database_unavailable":    {English: "The database is not available right now. Retry in a few seconds.", Spanish: "La base de datos no está disponible en este momento. Reintente en unos segundos."},
	"transaction_conflict":    {English: "The request conflicted with another one running at the same time. Retry it in a moment.", Spanish: "La solicitud entró en conflicto con otra que se ejecutaba al mismo tiempo. Reintente en un momento."},
	"invalid_token":           {English: "The access token is missing, invalid or expired.", Spanish: "El token de acceso falta, no es válido o venció."},
	"insufficient_scope":      {English: "The access token does not grant the scopes this operation requires.", Spanish: "El token de acceso no otorga los permisos (scopes) que requiere esta operación."},
	"auth_unavailable":        {English: "The access token cannot be verified right now. Retry in a few seconds.", Spanish: "El token de acceso no puede verificarse en este momento. Reintente en unos segundos."},
	"dependency_unavailable":  {English: "A service this operation needs is not available right now. Retry in a few seconds.", Spanish: "Un servicio que esta operación necesita no está disponible en este momento. Reintente en unos segundos."},
	"overloaded":              {English: "The server is busy. Retry in a few seconds.", Spanish: "El servidor está ocupado. Reintente en unos segundos."},
	"upgrade_required":        {English: "This endpoint is a WebSocket: connect to it with a WebSocket client.", Spanish: "Este endpoint es un WebSocket: conéctese con un cliente WebSocket."},
	"too_many_streams":        {English: "Too many event streams are open. Close some of them and retry.", Spanish: "Hay demasiados flujos de eventos abiertos. Cierre algunos y reintente."},
	"invalid_idempotency_key": {English: "The Idempotency-Key header must be 1 to 255 printable ASCII characters.", Spanish: "El encabezado Idempotency-Key debe tener de 1 a 255 caracteres ASCII imprimibles."},
	"idempotency_in_progress": {English: "A request with this Idempotency-Key is still being processed. Retry later.", Spanish: "Una solicitud con esta Idempotency-Key todavía se está procesando. Reintente más tarde."},
	"idempotency_key_reused":  {English: "This Idempotency-Key was already used for a different request.", Spanish: "Esta Idempotency-Key ya se usó para una solicitud diferente."},
	"invalid_cursor":          {English: "The pagination cursor is not valid. Start again from the first page.", Spanish: "El cursor de paginación no es válido. Vuelva a empezar desde la primera página."},
	"simulation_mismatch":     {English: "The simulated request leads to another endpoint, which was not run.", Spanish: "La solicitud simulada lleva a otro endpoint, que no se ejecutó."},

	// Protocol checks of the middleware (HTTP_ALLOWED_HOSTS, compressed bodies).
	"misdirected_request":          {English: "This server does not answer requests for this host.", Spanish: "Este servidor no atiende solicitudes para este host."},
	"headers_too_large":            {English: "The headers and the parameters of the request are too large.", Spanish: "Los encabezados y los parámetros de la solicitud son demasiado grandes."},
	"unsupported_content_encoding": {English: "Compressed request bodies are not accepted: send the body without Content-Encoding.", Spanish: "No se aceptan cuerpos de solicitud comprimidos: enviar el cuerpo sin Content-Encoding."},

	// Uploads (dovela.Upload) whose Content-Type //dovela:accepts does not list.
	"unsupported_upload_type": {English: "The request body must be a file of a type that this operation accepts.", Spanish: "El cuerpo de la solicitud debe ser un archivo de un tipo que esta operación acepte."},

	// Client certificates (HTTP_TLS_CLIENT_CA_FILE).
	"client_certificate_required": {English: "A client certificate is required.", Spanish: "Se requiere un certificado de cliente."},

	// A response that was refused (HTTP_MAX_RESPONSE_BYTES, HTTP_RESPONSE_BUDGET)
	// and is too large to store under its Idempotency-Key.
	"idempotency_response_unavailable": {English: "The request with this Idempotency-Key was completed, but its response could not be sent and is too large to keep. The request was not run again.", Spanish: "La solicitud con esta Idempotency-Key se completó, pero su respuesta no se pudo enviar y es demasiado grande para guardarla. La solicitud no se ejecutó de nuevo."},
}

// Builtin returns the message of one of Dovela's own errors in language tag.
// message is the error's current (English) message: an application error that
// happens to reuse a built-in code keeps its own message.
func Builtin(tag, code, message string) string {
	m, ok := builtin[code]
	if !ok || m[English] != message {
		return message
	}
	if t, ok := m[tag]; ok {
		return t
	}
	return message
}

// builtinByEnglish maps the English message of each of Dovela's own errors to
// its code. The messages are distinct (TestBuiltinMessagesDistinct).
var builtinByEnglish = func() map[string]string {
	out := make(map[string]string, len(builtin))
	for code, m := range builtin {
		out[m[English]] = code
	}
	return out
}()

// BuiltinMessage translates message into language tag when it is the English
// message of one of Dovela's own errors, whatever its code; ok reports whether
// it is one. The docs UI uses it for response descriptions, which carry the
// message without the code.
func BuiltinMessage(tag, message string) (t string, ok bool) {
	code, ok := builtinByEnglish[message]
	if !ok {
		return message, false
	}
	return Builtin(tag, code, message), true
}

// BuiltinEnglish returns the English messages of Dovela's own errors, sorted.
func BuiltinEnglish() []string {
	out := make([]string, 0, len(builtinByEnglish))
	for en := range builtinByEnglish {
		out = append(out, en)
	}
	slices.Sort(out)
	return out
}

var titles = map[string]map[int]string{
	Spanish: {
		http.StatusBadRequest:                  "Solicitud incorrecta",
		http.StatusUnauthorized:                "No autenticado",
		http.StatusForbidden:                   "Prohibido",
		http.StatusNotFound:                    "No encontrado",
		http.StatusMethodNotAllowed:            "Método no permitido",
		http.StatusConflict:                    "Conflicto",
		http.StatusMisdirectedRequest:          "Solicitud mal dirigida",
		http.StatusPreconditionFailed:          "Falló la precondición",
		http.StatusRequestEntityTooLarge:       "Contenido demasiado grande",
		http.StatusUnsupportedMediaType:        "Tipo de contenido no soportado",
		http.StatusUnprocessableEntity:         "Entidad no procesable",
		http.StatusUpgradeRequired:             "Cambio de protocolo requerido",
		http.StatusPreconditionRequired:        "Precondición requerida",
		http.StatusRequestHeaderFieldsTooLarge: "Encabezados demasiado grandes",
		http.StatusTooManyRequests:             "Demasiadas solicitudes",
		http.StatusInternalServerError:         "Error interno del servidor",
		http.StatusNotImplemented:              "No implementado",
		http.StatusServiceUnavailable:          "Servicio no disponible",
	},
}

// Title returns the problem title of an HTTP status in language tag.
func Title(tag string, status int) string {
	if t, ok := titles[tag][status]; ok {
		return t
	}
	return http.StatusText(status)
}

// statusTexts completes titles with the statuses that are not problems, for
// documentation (the docs UI and diagrams).
var statusTexts = map[string]map[int]string{
	Spanish: {
		http.StatusSwitchingProtocols: "Cambio de protocolo",
		http.StatusOK:                 "OK",
		http.StatusCreated:            "Creado",
		http.StatusAccepted:           "Aceptado",
		http.StatusNoContent:          "Sin contenido",
		http.StatusMovedPermanently:   "Movido permanentemente",
		http.StatusFound:              "Encontrado",
		http.StatusSeeOther:           "Ver otro",
		http.StatusNotModified:        "No modificado",
		http.StatusTemporaryRedirect:  "Redirección temporal",
		http.StatusPermanentRedirect:  "Redirección permanente",
		http.StatusPaymentRequired:    "Pago requerido",
		http.StatusNotAcceptable:      "No aceptable",
		http.StatusRequestTimeout:     "Tiempo de espera agotado",
		http.StatusGone:               "Ya no existe",
		http.StatusBadGateway:         "Puerta de enlace incorrecta",
		http.StatusGatewayTimeout:     "Tiempo de espera de la puerta de enlace agotado",
	},
}

// StatusText returns the reason phrase of an HTTP status in language tag,
// falling back to the English text of net/http.
func StatusText(tag string, status int) string {
	if t, ok := statusTexts[tag][status]; ok {
		return t
	}
	return Title(tag, status)
}
