package factorycontext

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

// contextSourceForError removes userinfo and query/fragment material before a
// source is included in a diagnostic. Malformed URLs are redacted wholesale:
// url.Parse errors themselves often quote the complete input.
func contextSourceForError(value string) string {
	if value == "" {
		return value
	}
	if strings.ContainsAny(value, "?#") || strings.Contains(value, "%") || strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return "[redacted]"
	}
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil || strings.ContainsAny(u.Path, "@:") {
			return "[redacted URL]"
		}
		if u.User != nil {
			u.User = nil
		}
		u.RawQuery = ""
		u.ForceQuery = false
		u.Fragment = ""
		return u.String()
	}
	if strings.ContainsAny(value, "@:") {
		return "[redacted]"
	}
	return value
}

func contextSourceHasCredentials(value string) bool {
	if scheme, rest, found := strings.Cut(value, "://"); found {
		authority := strings.SplitN(rest, "/", 2)[0]
		at := strings.LastIndex(authority, "@")
		if at < 0 {
			return false
		}
		// The standard SSH transport uses git@ as its user, not a credential.
		return !strings.EqualFold(scheme, "ssh") || authority[:at] != "git"
	}
	if at := strings.LastIndex(value, "@"); at > 0 && strings.Contains(value, ":") {
		return value[:at] != "git"
	}
	return false
}

func contextSourceErrorf(format string, args ...any) error {
	safe := make([]any, len(args))
	for i, arg := range args {
		if text, ok := arg.(string); ok {
			safe[i] = contextSourceForError(text)
		} else {
			safe[i] = arg
		}
	}
	return fmt.Errorf(format, safe...)
}
