package daemonclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// decodeJSON decodes exactly one JSON value without losing number spelling.
// Callers use the decoded value, rather than the encoded bytes, for credential
// comparisons so JSON escapes cannot hide a secret.
func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values")
		}
		return nil, err
	}
	return value, nil
}

// JSONContainsSecret reports whether any decoded JSON key or value contains a
// supplied credential. It deliberately operates on decoded strings: a secret
// written as \u0073ecret is still the secret "secret".
func JSONContainsSecret(data []byte, secrets []string) (bool, error) {
	value, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	return ValueContainsSecret(value, secrets), nil
}

// ValueContainsSecret recursively compares decoded JSON-like values with
// credentials. Maps and slices are walked in full, including map keys.
func ValueContainsSecret(value any, secrets []string) bool {
	for _, secret := range secrets {
		if secret != "" && valueContainsSecret(value, secret) {
			return true
		}
	}
	return false
}

func valueContainsSecret(value any, secret string) bool {
	switch typed := value.(type) {
	case string:
		return stringContainsSecret(typed, secret)
	case json.Number:
		return strings.Contains(typed.String(), secret)
	case float64:
		return strings.Contains(fmt.Sprint(typed), secret)
	case []any:
		for _, child := range typed {
			if valueContainsSecret(child, secret) {
				return true
			}
		}
	case map[string]any:
		for key, child := range typed {
			if stringContainsSecret(key, secret) || valueContainsSecret(child, secret) {
				return true
			}
		}
	}
	return false
}

// stringContainsSecret also recognises URL-encoded forms. JSON encoding is
// handled by decodeJSON before this function is called.
func stringContainsSecret(value, secret string) bool {
	return stringContainsSecretDepth(value, secret, 0)
}

func stringContainsSecretDepth(value, secret string, depth int) bool {
	if secret == "" || depth > 3 {
		return false
	}
	if strings.Contains(value, secret) {
		return true
	}
	for _, encoded := range []string{url.PathEscape(secret), url.QueryEscape(secret)} {
		if encoded != secret && strings.Contains(value, encoded) {
			return true
		}
	}
	if encoded, err := json.Marshal(secret); err == nil {
		escaped := strings.TrimSuffix(strings.TrimPrefix(string(encoded), "\""), "\"")
		if escaped != secret && strings.Contains(value, escaped) {
			return true
		}
	}
	for _, decode := range []func(string) (string, error){url.PathUnescape, url.QueryUnescape} {
		if decoded, err := decode(value); err == nil && decoded != value && stringContainsSecretDepth(decoded, secret, depth+1) {
			return true
		}
	}
	return false
}

// JSONContainsReference reports whether decoded JSON strings contain an
// environment reference. With no names it rejects any dollar reference; with
// names it recognises $NAME, ${NAME}, ${NAME:-default}, and escaped-dollar
// spellings without confusing a longer variable name for a match.
func JSONContainsReference(data []byte, names ...string) (bool, error) {
	value, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	return ValueContainsReference(value, names...), nil
}

// ValueContainsReference is the decoded-value form of JSONContainsReference.
func ValueContainsReference(value any, names ...string) bool {
	switch typed := value.(type) {
	case string:
		return ContainsCredentialReference(typed, names...)
	case []any:
		for _, child := range typed {
			if ValueContainsReference(child, names...) {
				return true
			}
		}
	case map[string]any:
		for key, child := range typed {
			if ContainsCredentialReference(key, names...) || ValueContainsReference(child, names...) {
				return true
			}
		}
	}
	return false
}

// ContainsCredentialReference recognises environment references without
// expanding them. An empty name list means any reference is unsafe.
func ContainsCredentialReference(value string, names ...string) bool {
	if value == "" {
		return false
	}
	if len(names) == 0 {
		return strings.Contains(value, "$")
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		for offset := 0; offset < len(value); offset++ {
			if value[offset] != '$' {
				continue
			}
			start := offset + 1
			// Treat $$NAME as a reference too: it may be an escaped attempt
			// to smuggle the same credential into a later consumer.
			if start < len(value) && value[start] == '$' {
				start++
			}
			if start >= len(value) {
				continue
			}
			if value[start] == '{' {
				end := strings.IndexByte(value[start:], '}')
				if end < 0 {
					continue
				}
				inner := value[start+1 : start+end]
				if colon := strings.Index(inner, ":-"); colon >= 0 {
					inner = inner[:colon]
				}
				if inner == name {
					return true
				}
				continue
			}
			if !daemonNameStart(value[start]) {
				continue
			}
			end := start + 1
			for end < len(value) && daemonNameChar(value[end]) {
				end++
			}
			if value[start:end] == name {
				return true
			}
		}
	}
	return false
}

func daemonNameStart(char byte) bool {
	return char == '_' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
}

func daemonNameChar(char byte) bool {
	return daemonNameStart(char) || char >= '0' && char <= '9'
}

// ValidateURL rejects malformed or credential-bearing HTTP(S) URLs. Query and
// fragment components are rejected even when empty, and every remaining
// component is checked for environment references and supplied credentials,
// including percent-encoded forms. The error never includes the URL.
func ValidateURL(raw string, secrets []string) error {
	if raw == "" {
		return fmt.Errorf("empty URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" ||
		strings.Contains(raw, "#") {
		return fmt.Errorf("URL must be HTTP(S) without userinfo, query, or fragment")
	}
	if strings.Contains(u.Path, "..") {
		return fmt.Errorf("URL path contains an ambiguous segment")
	}
	components := []string{u.Scheme, u.Host, u.Path, u.RawPath}
	for index, component := range components {
		if strings.Contains(component, "$") || ValueContainsSecret(component, secrets) {
			return fmt.Errorf("URL contains a credential reference or value")
		}
		decoded, err := url.PathUnescape(component)
		if err != nil {
			return fmt.Errorf("URL contains an invalid escape")
		}
		if index >= 2 && strings.Contains(decoded, "..") {
			return fmt.Errorf("URL path contains an ambiguous segment")
		}
		if decoded != component && (strings.Contains(decoded, "$") || ValueContainsSecret(decoded, secrets)) {
			return fmt.Errorf("URL contains a credential reference or value")
		}
	}
	return nil
}

// ValidInstanceID admits one unambiguous, non-secret path segment. In
// particular, null, dot segments, slashes, escapes, whitespace, and repeated
// path syntax cannot be reinterpreted by a daemon or intermediary.
func ValidInstanceID(id string) bool {
	if id == "" || strings.TrimSpace(id) != id || strings.EqualFold(id, "null") ||
		id == "." || strings.Contains(id, "..") {
		return false
	}
	for _, char := range id {
		if !(char == '_' || char == '-' || char == '.' ||
			char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}
