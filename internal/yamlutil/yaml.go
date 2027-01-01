// Package yamlutil provides strict validation for authored YAML documents.
package yamlutil

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// ValidateDocument rejects ambiguous authored YAML before a loader or staging
// path can silently keep only its first document. It permits an empty document
// stream, but rejects later documents and duplicate mapping keys at every depth.
func ValidateDocument(data []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if err := validateNoDuplicateKeys(&document, make(map[*yaml.Node]bool)); err != nil {
		return err
	}
	var extra yaml.Node
	err := decoder.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("multiple YAML documents are not allowed")
}

// MappingKeyIdentity returns the string identity used by authored config
// loaders for scalar mapping keys, following aliases so an anchored key and its
// alias cannot evade duplicate detection. The tag is deliberately excluded:
// string-keyed loaders can decode numeric and explicitly string keys to the
// same Go map key. Non-scalar keys return false.
func MappingKeyIdentity(key *yaml.Node) (string, bool) {
	seen := make(map[*yaml.Node]bool)
	for key != nil && key.Kind == yaml.AliasNode {
		if seen[key] {
			return "", false
		}
		seen[key] = true
		key = key.Alias
	}
	if key == nil || key.Kind != yaml.ScalarNode {
		return "", false
	}
	return key.Value, true
}

func validateNoDuplicateKeys(node *yaml.Node, seen map[*yaml.Node]bool) error {
	if node == nil || seen[node] {
		return nil
	}
	seen[node] = true
	if node.Kind == yaml.MappingNode {
		keys := make(map[string]bool)
		for i := 0; i+1 < len(node.Content); i += 2 {
			identity, ok := MappingKeyIdentity(node.Content[i])
			if !ok {
				continue
			}
			if keys[identity] {
				return fmt.Errorf("duplicate YAML mapping key")
			}
			keys[identity] = true
		}
	}
	for _, child := range node.Content {
		if err := validateNoDuplicateKeys(child, seen); err != nil {
			return err
		}
	}
	return validateNoDuplicateKeys(node.Alias, seen)
}
