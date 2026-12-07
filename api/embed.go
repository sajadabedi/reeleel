package api

import _ "embed"

// OpenAPISpec contains the checked-in OpenAPI 3.1 specification YAML.
//
//go:embed openapi.yaml
var OpenAPISpec []byte
