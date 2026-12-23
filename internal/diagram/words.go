package diagram

import (
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// words translates the texts a diagram draws. The keys are the English texts;
// English needs no table. Texts that come from the application (summaries,
// doc comments, names) are drawn as written.
type words string

// condText returns a condition without the "if " that manifests of v1.0
// wrote before the condition of a plain branch ("if x > 0 and if y"), so
// that the diagrams do not draw "if if" or "when if".
func condText(cond string) string {
	return strings.ReplaceAll(strings.TrimPrefix(cond, "if "), " and if ", " and ")
}

// when introduces the condition that a step runs under.
func (w words) when(cond string) string {
	cond = condText(cond)
	const each = "for each message" // of a WebSocket; what follows it is inside
	rest, ok := strings.CutPrefix(cond, each)
	switch {
	case ok && rest == "":
		return w.t(each)
	case ok && strings.HasPrefix(rest, " and "):
		return w.t(each) + ", " + w.t("when ") + rest[len(" and "):]
	}
	return w.t("when ") + cond
}

var dictionary = map[string]map[string]string{
	lang.Spanish: {
		// Flow step kinds.
		"HANDLER":            "HANDLER",
		"USE CASE":           "CASO DE USO",
		"PORT":               "PUERTO",
		"DOMAIN":             "DOMINIO",
		"CHECK":              "VERIFICACIÓN",
		"BEGIN UNIT OF WORK": "INICIO DE LA UNIDAD DE TRABAJO",
		"COMMIT":             "CONFIRMACIÓN",
		"RESPONSE":           "RESPUESTA",
		// Frames and conditions.
		"use case":         "caso de uso",
		"transaction":      "transacción",
		"when ":            "cuando ",
		"if ":              "si ",
		"for each message": "por cada mensaje",
		"error":            "error",
		"yes":              "sí",
		"no":               "no",
		// Titles and empty states.
		"Flow of %s":                          "Flujo de %s",
		"Sequence of %s":                      "Secuencia de %s",
		"Architecture of %s":                  "Arquitectura de %s",
		"Data model":                          "Modelo de datos",
		"This endpoint has no recorded flow.": "Este endpoint no tiene un flujo registrado.",
		"No persistence models were found.":   "No se encontraron modelos de persistencia.",
		"implemented by ":                     "implementado por ",
		// Sequence.
		"Client":   "Cliente",
		"Database": "Base de datos",
		"begin":    "inicio",
		"commit":   "confirmación",
		// Data model.
		"primary key":    "clave primaria",
		"auto increment": "autoincremental",
		"unique":         "único",
		"index ":         "índice ",
		"nullable":       "admite nulos",
		"not null":       "no nulo",
		"default ":       "por defecto ",
		"references ":    "referencia a ",
		// Architecture.
		"INBOUND ADAPTERS":                   "ADAPTADORES DE ENTRADA",
		"OUTBOUND ADAPTERS":                  "ADAPTADORES DE SALIDA",
		"APPLICATION":                        "APLICACIÓN",
		"PORTS":                              "PUERTOS",
		"nothing here yet":                   "todavía no hay nada",
		"(empty)":                            "(vacío)",
		"%s imports %s (%d package imports)": "%s importa %s (%d importaciones de paquetes)",
		"Arrows on the left: imports between layers. Dependencies point inward, toward the domain.": "Flechas a la izquierda: importaciones entre capas. Las dependencias apuntan hacia adentro, hacia el dominio.",
		// Component kinds.
		"handler":       "handler",
		"inbound port":  "puerto de entrada",
		"outbound port": "puerto de salida",
		"adapter":       "adaptador",
		"model":         "modelo",
		"entity":        "entidad",
		// Layer names (Mermaid subgraph titles use the uppercase forms above).
		"domain": "dominio",
	},
}

// t translates an English text.
func (w words) t(s string) string {
	if v, ok := dictionary[string(w)][s]; ok {
		return v
	}
	return s
}

// step translates the step texts the analyzer writes in English; texts taken
// from the application's doc comments are returned as written.
func (w words) step(s string) string {
	if string(w) != lang.Spanish {
		return s
	}
	switch {
	case s == "Bind and validate the input":
		return "Vincula y valida la entrada"
	case s == "Commit (roll back on error)":
		return "Confirma (revierte si hay error)"
	case s == "Send the events as they come":
		return "Envía los eventos a medida que llegan"
	case s == "Receive messages and send events until one of the two ends":
		return "Recibe mensajes y envía eventos hasta que una de las partes termine"
	case strings.HasPrefix(s, "Check: "):
		return "Verifica: " + strings.TrimPrefix(s, "Check: ")
	case strings.HasPrefix(s, "Respond "):
		rest := strings.TrimPrefix(s, "Respond ")
		code, _, _ := strings.Cut(rest, " ")
		if n, err := strconv.Atoi(code); err == nil {
			return "Responde " + code + " " + lang.StatusText(lang.Spanish, n)
		}
	}
	return s
}

// StepText translates a flow step text the analyzer wrote in English into
// lang; texts taken from the application are returned as written.
func StepText(lang, s string) string { return words(lang).step(s) }

// status is the reason phrase of an HTTP status code.
func (w words) status(code int) string { return lang.StatusText(string(w), code) }

var layerNames = map[string]map[string]string{
	lang.Spanish: {
		"domain":      "dominio",
		"ports":       "puertos",
		"application": "aplicación",
		"inbound":     "entrada",
		"outbound":    "salida",
		"database":    "base de datos",
	},
}

// layer names an architecture layer.
func (w words) layer(name string) string {
	if v, ok := layerNames[string(w)][name]; ok {
		return v
	}
	return name
}
