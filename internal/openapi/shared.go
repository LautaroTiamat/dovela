package openapi

import "encoding/json"

// ProblemSchema returns the DovelaProblem schema of the OpenAPI document, the
// problem document of every error. The AsyncAPI document (internal/asyncapi)
// writes the same one, so the two documents cannot differ.
func ProblemSchema() json.Marshaler { return problemSchema() }
