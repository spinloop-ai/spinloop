package daemon

import (
	"net/url"
	"strings"
)

// redactedDeploymentValue is used instead of a deployment value that could
// disclose a credential. It is a string in the existing response schemas, so
// redacting a value does not change the API shape.
const redactedDeploymentValue = "[redacted]"

// sanitiseDeploymentValue protects model and served-name fields at the daemon
// response boundary. The original value remains in the deploy config and in
// the engine command; only the value returned to an API caller is replaced.
//
// This is deliberately a display heuristic, not a general secret scanner. It
// recognises URL userinfo, including scheme-less and encoded forms, and
// credential-named query or fragment fields. Ordinary repository IDs, local
// paths, aliases, and credential-free URLs pass through unchanged. Arbitrary
// secrets in otherwise ordinary identifiers or unrecognised URL parameter names
// cannot be distinguished from safe text by this heuristic.
func sanitiseDeploymentValue(value string) string {
	if value == "" {
		return value
	}
	for _, candidate := range deploymentValueCandidates(value) {
		if unsafeDeploymentValue(candidate) {
			return redactedDeploymentValue
		}
	}
	return value
}

// deploymentValueCandidates includes the raw value and up to three decoded
// forms. Decoding matters for encoded authorities and delimiters: a credential
// must not become visible merely because it was percent-encoded.
func deploymentValueCandidates(value string) []string {
	candidates := []string{value}
	current := value
	for range 3 {
		decoded, err := url.PathUnescape(current)
		if err != nil || decoded == current {
			break
		}
		candidates = append(candidates, decoded)
		current = decoded
	}
	return candidates
}

func unsafeDeploymentValue(value string) bool {
	if parsed, err := url.Parse(value); err == nil && parsed.User != nil {
		return true
	}
	if hasDeploymentURLUserinfo(value) {
		return true
	}
	if looksLikeDeploymentURL(value) && hasCredentialURLData(value) {
		return true
	}

	// A scheme-less user:password@host or key=value@host reference is not a
	// valid ordinary model ID or alias. Do not mistake an @ in a local path or
	// repository name for userinfo.
	if strings.Contains(value, "://") {
		return false
	}
	at := strings.LastIndexByte(value, '@')
	if at <= 0 {
		return false
	}
	before := value[:at]
	if strings.ContainsAny(before, "/\\") {
		return false
	}
	return strings.Contains(before, ":") || strings.Contains(before, "=")
}

// hasDeploymentURLUserinfo also inspects the raw authority. url.Parse can
// reject a malformed URL, but its userinfo is still unsafe to return.
func hasDeploymentURLUserinfo(value string) bool {
	for offset := 0; offset < len(value); {
		relative := strings.Index(value[offset:], "://")
		if relative < 0 {
			break
		}
		start := offset + relative + 3
		end := len(value)
		if i := strings.IndexAny(value[start:], "/?#"); i >= 0 {
			end = start + i
		}
		if strings.Contains(value[start:end], "@") {
			return true
		}
		offset = start
	}
	if strings.HasPrefix(value, "//") {
		authority := value[2:]
		if i := strings.IndexAny(authority, "/?#"); i >= 0 {
			authority = authority[:i]
		}
		return strings.Contains(authority, "@")
	}
	return false
}

// hasCredentialURLData recognises common credential parameter names without
// rejecting benign URLs merely because they have a query or fragment. An @ in
// the data is also treated as a credential indicator, which covers nested
// scheme-less userinfo references.
func hasCredentialURLData(value string) bool {
	start := strings.IndexAny(value, "?#")
	if start < 0 {
		return false
	}
	data := value[start+1:]
	if strings.Contains(data, "@") {
		return true
	}
	for _, field := range strings.FieldsFunc(data, func(r rune) bool {
		return r == '&' || r == '#' || r == '?'
	}) {
		key, _, _ := strings.Cut(field, "=")
		key = strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(key))
		switch key {
		case "key", "token", "secret", "password", "passwd", "pwd", "auth",
			"authorization", "apikey", "accesstoken", "refreshtoken", "session",
			"signature", "sig", "credential", "credentials":
			return true
		}
		if strings.HasSuffix(key, "token") || strings.HasSuffix(key, "secret") ||
			strings.HasSuffix(key, "password") || strings.HasSuffix(key, "apikey") ||
			strings.HasSuffix(key, "auth") || strings.HasSuffix(key, "credential") {
			return true
		}
	}
	return false
}

func looksLikeDeploymentURL(value string) bool {
	if strings.Contains(value, "://") || strings.HasPrefix(value, "//") {
		return true
	}
	lower := strings.ToLower(value)
	for _, scheme := range []string{"http:", "https:", "file:", "ftp:", "ftps:", "ws:", "wss:"} {
		if strings.HasPrefix(lower, scheme) {
			return true
		}
	}
	return false
}
