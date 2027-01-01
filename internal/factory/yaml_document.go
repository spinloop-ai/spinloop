package factory

import "github.com/spinloop-ai/spinloop/internal/yamlutil"

// ValidateYAMLDocument rejects ambiguous authored YAML before a loader or
// staging path can silently keep only its first document.
func ValidateYAMLDocument(data []byte) error {
	return yamlutil.ValidateDocument(data)
}
