package spinloopsrc

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ErrUnsafeReference reports a source or preset reference that must not be
// fetched. The error deliberately does not include the reference: a reference
// can contain a credential even when it is not a valid URL.
var ErrUnsafeReference = errors.New("unsafe Spinloop source reference")

// ValidateReference applies the outbound-reference policy before any file or
// network access. Ordinary local paths remain local paths. URL-shaped values
// are accepted only when they are literal, lowercase HTTP(S) URLs without
// userinfo, query, fragment, unresolved environment references, or encoded
// URL forms. In particular, scheme-relative and non-HTTP URLs are rejected
// rather than being mistaken for local filenames.
func ValidateReference(ref string) error {
	if ref == "" {
		return nil
	}
	if strings.TrimSpace(ref) != ref || strings.ContainsAny(ref, "\x00\r\n\t") {
		return unsafeReference("reference contains whitespace or control characters")
	}

	// Decode a few times so double-encoded authority and query delimiters cannot
	// hide credentials from the checks below. A malformed escape is left for the
	// URL parser when the reference is already known to be a URL; otherwise it
	// is just a local path unless it looks like an encoded outbound URL.
	candidates := []string{ref}
	current := ref
	for range 3 {
		decoded, err := url.PathUnescape(current)
		if err != nil {
			// The current candidate is only a partially decoded value (for
			// example, a literal %25 became %). Keep the last complete candidate;
			// the raw URL parser will still reject a genuinely malformed URL.
			if len(candidates) > 1 {
				candidates = candidates[:len(candidates)-1]
			}
			break
		}
		if decoded == current {
			break
		}
		candidates = append(candidates, decoded)
		current = decoded
	}

	rawOutbound := looksLikeOutboundURL(ref)
	for i, candidate := range candidates {
		if strings.HasPrefix(candidate, "//") {
			return unsafeReference("scheme-relative URLs are not allowed")
		}
		if hasCredentialReference(candidate) {
			return unsafeReference("credential-bearing references are not allowed")
		}
		scheme, rest, ok := splitURLScheme(candidate)
		if !ok || isWindowsDrivePath(candidate) {
			continue
		}
		if !isOutboundScheme(scheme) && !strings.HasPrefix(rest, "//") {
			continue
		}
		if i > 0 && !rawOutbound {
			return unsafeReference("encoded URL references are not allowed")
		}
		if !isHTTPScheme(scheme) {
			return unsafeReference("only HTTP(S) URLs are allowed")
		}
		// IsURL intentionally retains its prefix-based classification for
		// existing callers. Fetch must not silently treat an uppercase or
		// malformed HTTP reference as a local path.
		if !strings.HasPrefix(candidate, "http://") && !strings.HasPrefix(candidate, "https://") {
			return unsafeReference("URL must use lowercase http:// or https://")
		}
		if err := validateHTTPURL(candidate); err != nil {
			return err
		}
	}

	if !rawOutbound && looksLikeEncodedOutboundURL(ref) && len(candidates) == 1 {
		return unsafeReference("malformed encoded URL reference")
	}
	return nil
}

func unsafeReference(reason string) error {
	return fmt.Errorf("%w: %s", ErrUnsafeReference, reason)
}

func splitURLScheme(ref string) (scheme, rest string, ok bool) {
	i := strings.IndexByte(ref, ':')
	if i <= 0 || !isASCIILetter(ref[0]) {
		return "", "", false
	}
	for j := 1; j < i; j++ {
		c := ref[j]
		if !isASCIILetter(c) && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return "", "", false
		}
	}
	return ref[:i], ref[i+1:], true
}

func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isWindowsDrivePath(ref string) bool {
	return len(ref) >= 2 && isASCIILetter(ref[0]) && ref[1] == ':'
}

func isOutboundScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "http", "https", "file", "ftp", "ftps", "ws", "wss":
		return true
	default:
		return false
	}
}

func isHTTPScheme(scheme string) bool {
	return scheme == "http" || scheme == "https"
}

func looksLikeOutboundURL(ref string) bool {
	if strings.HasPrefix(ref, "//") {
		return true
	}
	scheme, rest, ok := splitURLScheme(ref)
	if !ok || isWindowsDrivePath(ref) {
		return false
	}
	return isOutboundScheme(scheme) || strings.HasPrefix(rest, "//")
}

func looksLikeEncodedOutboundURL(ref string) bool {
	lower := strings.ToLower(ref)
	if !strings.Contains(lower, "http") && !strings.Contains(lower, "file") && !strings.Contains(lower, "ftp") {
		return false
	}
	return strings.Contains(lower, "%3a") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%40")
}

func hasCredentialReference(ref string) bool {
	// A scheme-less user:password@host or key=value@host reference is not a
	// valid local filename we should try to read and report verbatim. URLs with
	// an authority are handled by validateHTTPURL, where path @ characters are
	// not mistaken for userinfo.
	if strings.Contains(ref, "://") {
		return false
	}
	at := strings.LastIndexByte(ref, '@')
	if at <= 0 {
		return false
	}
	before := ref[:at]
	return strings.Contains(before, ":") || strings.Contains(before, "=")
}

func validateHTTPURL(ref string) error {
	if strings.ContainsAny(ref, "\x00\r\n\t\\") {
		return unsafeReference("URL contains control characters or backslashes")
	}
	if strings.Contains(ref, "$") || strings.Contains(ref, "${") {
		return unsafeReference("unresolved environment references are not allowed in URLs")
	}
	parsed, err := url.Parse(ref)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" || parsed.Opaque != "" {
		return unsafeReference("malformed HTTP URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return unsafeReference("only HTTP(S) URLs are allowed")
	}
	if strings.HasSuffix(parsed.Host, ":") {
		return unsafeReference("invalid empty URL port")
	}
	if port := parsed.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return unsafeReference("invalid URL port")
		}
	}
	if parsed.User != nil || strings.Contains(urlAuthority(ref), "@") ||
		strings.Contains(parsed.Path, "@") || strings.Contains(parsed.RawPath, "@") {
		return unsafeReference("credential-bearing URLs are not allowed")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return unsafeReference("URLs with query or fragment data are not allowed")
	}
	if strings.Contains(parsed.Host, "%") || strings.ContainsAny(parsed.Host, "${}") {
		return unsafeReference("malformed or unresolved URL host")
	}
	return nil
}

func urlAuthority(ref string) string {
	start := strings.Index(ref, "://")
	if start < 0 {
		return ""
	}
	authority := ref[start+3:]
	if i := strings.IndexAny(authority, "/?#"); i >= 0 {
		authority = authority[:i]
	}
	return authority
}
