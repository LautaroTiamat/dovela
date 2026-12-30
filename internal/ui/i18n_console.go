package ui

import (
	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// consoleTexts are the texts of the cookie fields of the console and of the
// caller that a simulation runs as. They are added to the catalog when the
// package starts, so that the checks of the catalog cover them too. None is
// a text of app.js ("js."): those are sent with every page, and these are
// needed only on the pages that have the fields.
var consoleTexts = map[string]map[string]string{
	lang.English: {
		"try.cookies.both":     "The whole Cookie header, which this endpoint also reads, holds only these cookies.",
		"try.cookies.header":   "This endpoint reads the whole Cookie header. The console has no field for it and sends no cookie. Copy the request as cURL and set the cookies there.",
		"try.cookies.show":     "Show the cookie",
		"try.cookies.hide":     "Hide the cookie",
		"try.cookies.reserved": "A cookie that this endpoint reads has the name of the session cookie of the docs. The console has no field for it.",
		"try.as.title":         "Simulate as",
		"try.as.subject":       "subject",
		"try.as.subject.hint":  "Optional. Simulate runs as the caller with this subject. The scheme of the caller stays \"simulation\", and your account and this subject are recorded. In these fields Enter runs Simulate, and Send does not run while one of them has a value.",
		"try.as.scopes":        "scopes",
		"try.as.scopes.hint":   "Separated by spaces, at most 50. Empty keeps the scopes of a plain simulation. The handler reads them; the server does not check them.",
		"try.as.claims":        "claims",
		"try.as.claims.hint":   "A JSON object of at most 16 KiB. Empty means no claims.",
		"try.as.send":          "Nothing was sent. A real request cannot run as a chosen caller: use Simulate, or empty the \"Simulate as\" fields to send.",
		"api.asForbidden":      "Your account cannot choose the caller of a simulation: it needs single sign-on and the required role.",
		"api.as.subject":       "The subject to simulate as must have 1 to 512 bytes, without spaces around it or characters that do not show.",
		"api.as.scopes":        "The scopes to simulate with must be at most 50 scope names: printable ASCII without spaces, quotes or backslashes.",
		"api.as.claims":        "The claims to simulate with must be a JSON object of at most 16 KiB.",
		"api.as.send":          "A real request cannot run as a chosen caller: only Simulate can.",
		"api.cookie.name":      "The console sends only the cookies that this endpoint declares as parameters, and never one with the name of the session cookie of the docs.",
		"api.cookie.value":     "A cookie value cannot hold spaces, double quotes, commas, semicolons, backslashes, control characters or characters outside ASCII.",
		"api.cookie.size":      "The cookies are too long: at most 32 cookies, 4096 bytes each and 8 KiB together.",
	},
	lang.Spanish: {
		"try.cookies.both":     "La cabecera Cookie completa, que este endpoint también lee, contiene solo estas cookies.",
		"try.cookies.header":   "Este endpoint lee la cabecera Cookie completa. La consola no tiene un campo para ella y no envía ninguna cookie. Copia la solicitud como cURL y define las cookies allí.",
		"try.cookies.show":     "Mostrar la cookie",
		"try.cookies.hide":     "Ocultar la cookie",
		"try.cookies.reserved": "Una cookie que este endpoint lee tiene el nombre de la cookie de sesión de la documentación. La consola no tiene un campo para ella.",
		"try.as.title":         "Simular como",
		"try.as.subject":       "sujeto",
		"try.as.subject.hint":  "Opcional. Simular se ejecuta como el llamador con este sujeto. El esquema del llamador sigue siendo \"simulation\", y se registran tu cuenta y este sujeto. En estos campos, Enter ejecuta Simular, y Enviar no se ejecuta mientras alguno tenga un valor.",
		"try.as.scopes":        "scopes",
		"try.as.scopes.hint":   "Separados por espacios, 50 como máximo. Si queda vacío, se usan los scopes de una simulación normal. El handler los lee; el servidor no los comprueba.",
		"try.as.claims":        "claims",
		"try.as.claims.hint":   "Un objeto JSON de 16 KiB como máximo. Si queda vacío, no hay claims.",
		"try.as.send":          "No se envió nada. Una solicitud real no se puede ejecutar como un llamador elegido: usa Simular, o vacía los campos de \"Simular como\" para enviar.",
		"api.asForbidden":      "Tu cuenta no puede elegir el llamador de una simulación: necesita inicio de sesión único y el rol requerido.",
		"api.as.subject":       "El sujeto con el que se simula debe tener de 1 a 512 bytes, sin espacios alrededor ni caracteres que no se ven.",
		"api.as.scopes":        "Los scopes con los que se simula deben ser 50 nombres de scope como máximo: ASCII imprimible sin espacios, comillas ni barras invertidas.",
		"api.as.claims":        "Los claims con los que se simula deben ser un objeto JSON de 16 KiB como máximo.",
		"api.as.send":          "Una solicitud real no se puede ejecutar como un llamador elegido: solo Simular puede hacerlo.",
		"api.cookie.name":      "La consola envía solo las cookies que este endpoint declara como parámetros, y nunca una con el nombre de la cookie de sesión de la documentación.",
		"api.cookie.value":     "El valor de una cookie no puede contener espacios, comillas dobles, comas, punto y coma, barras invertidas, caracteres de control ni caracteres fuera de ASCII.",
		"api.cookie.size":      "Las cookies son demasiado largas: 32 cookies como máximo, 4096 bytes cada una y 8 KiB en total.",
	},
}

func init() {
	for l, texts := range consoleTexts {
		for key, text := range texts {
			catalog[l][key] = text
		}
	}
	phrases[lang.Spanish][sim.WarnAsIgnored] = "Se ignoró el llamador con el que se quería simular: este endpoint no autentica a quienes lo llaman."
}
