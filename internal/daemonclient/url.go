package daemonclient

import (
	"fmt"
	"net/url"
	"strings"
)

type urlValidationPolicy struct {
	allowSchemeRelative bool
	allowBare           bool
}

// ValidateURLReference validates a URL reference when one is recognisable,
// while leaving ordinary local paths and non-URL values alone. Outbound source
// references use the strict absolute HTTP(S) policy in ValidateURL.
func ValidateURLReference(raw string, secrets []string) error {
	if !looksLikeURLReference(raw) {
		return nil
	}
	return ValidateURL(raw, secrets)
}

// ValidateURLParameter validates URL-valued parameters without treating every
// string as a URL. URL-valued keys also recognise bare hosts and safe
// scheme-relative references; unrelated strings such as org/model, temp=0.5,
// and Windows paths are not rejected merely because they contain punctuation.
func ValidateURLParameter(key, raw string, secrets []string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || !urlParameterMayBeURL(key, raw) {
		return nil
	}
	return validateURLCandidates(raw, secrets, urlValidationPolicy{
		allowSchemeRelative: true,
		allowBare:           true,
	})
}

// ValidateServeArgs applies URL validation to both flag/value pairs and
// standalone arguments. It is used for retained and derived argv so a URL
// cannot bypass validation by omitting :// or by using an encoded delimiter.
func ValidateServeArgs(args []string, secrets []string) error {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if strings.HasPrefix(arg, "-") {
			key, value, hasValue := strings.Cut(arg, "=")
			if hasValue && strings.ContainsAny(key, "/?#@") {
				key, value, hasValue = arg, "", false
			}
			consumedValue := false
			if !hasValue {
				if separator := strings.IndexAny(arg, " \t"); separator >= 0 {
					key = arg[:separator]
					value = strings.TrimSpace(arg[separator+1:])
					hasValue = true
				}
			}
			if !hasValue && index+1 < len(args) &&
				(!strings.HasPrefix(args[index+1], "-") || isURLParameterKey(key)) {
				value = args[index+1]
				index++
				consumedValue = true
			}
			if err := ValidateURLParameter(key, value, secrets); err != nil {
				return err
			}
			if !hasValue && !consumedValue {
				if err := ValidateURLParameter("", strings.TrimLeft(arg, "-"), secrets); err != nil {
					return err
				}
			}
			continue
		}
		if err := ValidateURLParameter("", arg, secrets); err != nil {
			return err
		}
	}
	return nil
}

func validateURLCandidates(raw string, secrets []string, policy urlValidationPolicy) error {
	if raw == "" {
		return fmt.Errorf("empty URL")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("URL contains whitespace")
	}
	forms, err := urlForms(raw)
	if err != nil {
		return fmt.Errorf("URL contains an invalid escape")
	}
	for _, form := range forms {
		if err := validateURLOnce(form, secrets, policy); err != nil {
			return err
		}
	}
	return nil
}

func validateURLOnce(raw string, secrets []string, policy urlValidationPolicy) error {
	if raw == "" {
		return fmt.Errorf("empty URL")
	}
	if strings.Contains(raw, "\\") {
		return fmt.Errorf("URL contains an ambiguous backslash")
	}
	if strings.HasPrefix(raw, "-") && looksLikeBareURL(raw) {
		return fmt.Errorf("URL contains an ambiguous prefix")
	}
	if !strings.Contains(raw, "://") && looksLikeBareUserinfoReference(raw) {
		return fmt.Errorf("URL contains userinfo")
	}
	parseRaw := raw
	schemeRelative := strings.HasPrefix(raw, "//")
	bare := false
	if schemeRelative {
		if !policy.allowSchemeRelative {
			return fmt.Errorf("URL must be absolute HTTP(S)")
		}
		parseRaw = "http:" + raw
	} else if policy.allowBare && looksLikeBareURL(raw) {
		parseRaw = "http://" + raw
		bare = true
	}
	u, err := url.Parse(parseRaw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Opaque != "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.RawFragment != "" || strings.Contains(parseRaw, "#") {
		return fmt.Errorf("URL must not contain userinfo, query, fragment, or a malformed host")
	}
	if !schemeRelative && !bare && u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("URL must use HTTP(S)")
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

// urlForms returns the raw value and a bounded set of percent-decoded forms.
// Validation of every form catches encoded delimiters and encoded userinfo;
// ordinary values are filtered out before this function is called by the
// parameter validator.
func urlForms(raw string) ([]string, error) {
	forms := []string{raw}
	seen := map[string]bool{raw: true}
	current := []string{raw}
	for depth := 0; depth < 3 && len(current) > 0; depth++ {
		var next []string
		for _, form := range current {
			for _, decode := range []func(string) (string, error){url.PathUnescape, url.QueryUnescape} {
				decoded, err := decode(form)
				if err != nil {
					return nil, err
				}
				if decoded != form && !seen[decoded] {
					seen[decoded] = true
					forms = append(forms, decoded)
					next = append(next, decoded)
				}
			}
		}
		current = next
		if len(forms) > 32 {
			return nil, fmt.Errorf("too many URL encodings")
		}
	}
	return forms, nil
}

func looksLikeURLReference(raw string) bool {
	forms, err := urlForms(raw)
	if err != nil {
		return looksLikeURLRaw(raw)
	}
	for _, form := range forms {
		if looksLikeURLRaw(form) {
			return true
		}
	}
	return false
}

func looksLikeURLRaw(raw string) bool {
	lower := strings.ToLower(raw)
	if strings.Contains(raw, "://") || strings.HasPrefix(raw, "//") ||
		strings.HasPrefix(lower, "http:") || strings.HasPrefix(lower, "https:") {
		return true
	}
	if looksLikeBareHostURL(raw) && strings.ContainsAny(raw, "?#") {
		return true
	}
	return looksLikeBareUserinfoReference(raw)
}

func looksLikeBareUserinfoReference(raw string) bool {
	if isWindowsPath(raw) || strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") ||
		strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") {
		return false
	}
	at := strings.LastIndex(raw, "@")
	if at < 0 {
		return false
	}
	if strings.Contains(raw[:at], ":") {
		return true
	}
	if !strings.ContainsAny(raw, "/?#") {
		return false
	}
	host := raw[at+1:]
	if index := strings.IndexAny(host, "/?#"); index >= 0 {
		host = host[:index]
	}
	// A relative path such as foo@bar/baz is not enough to call it a
	// userinfo URL. Require a domain-like host for the username-only form;
	// URL-valued parameter keys are more permissive in urlParameterMayBeURL.
	return strings.Contains(host, ".")
}

func urlParameterMayBeURL(key, raw string) bool {
	keyURL := isURLParameterKey(key)
	forms, err := urlForms(raw)
	if err != nil {
		return looksLikeURLRaw(raw) || keyURL && looksLikeBareURL(raw)
	}
	for _, form := range forms {
		lower := strings.ToLower(form)
		if strings.Contains(form, "://") || strings.HasPrefix(lower, "http:") || strings.HasPrefix(lower, "https:") {
			return true
		}
		if strings.HasPrefix(form, "//") {
			if keyURL || strings.Contains(form, "@") || strings.ContainsAny(form, "?#") {
				return true
			}
		}
		if looksLikeBareUserinfoReference(form) || keyURL && strings.Contains(form, "@") {
			return true
		}
		if looksLikeBareHostURL(form) && strings.ContainsAny(form, "?#") {
			return true
		}
		if keyURL && looksLikeBareURL(form) {
			return true
		}
	}
	return false
}

func looksLikeBareHostURL(raw string) bool {
	if raw == "" || isWindowsPath(raw) || strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") {
		return false
	}
	host := raw
	if index := strings.IndexAny(host, "/?#"); index >= 0 {
		host = host[:index]
	}
	return strings.Contains(host, ".")
}

func looksLikeBareURL(raw string) bool {
	if raw == "" || isWindowsPath(raw) || strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") ||
		strings.Contains(raw, "://") || strings.HasPrefix(strings.ToLower(raw), "http:") ||
		strings.HasPrefix(strings.ToLower(raw), "https:") {
		return false
	}
	if strings.Contains(raw, "@") {
		return true
	}
	if strings.Contains(raw, "/") && !strings.Contains(raw, ":") {
		return true
	}
	return strings.Contains(raw, ".") && !strings.Contains(raw, ":")
}

func isWindowsPath(raw string) bool {
	return len(raw) >= 3 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' && (raw[2] == '\\' || raw[2] == '/')
}

func isURLParameterKey(key string) bool {
	key = strings.TrimLeft(key, "-")
	if decoded, err := url.PathUnescape(key); err == nil {
		key = decoded
	}
	key = strings.ToLower(strings.ReplaceAll(key, "_", "-"))
	aliases := map[string]string{
		"mmu": "mmproj-url", "mu": "model-url", "hff": "hf-file", "hfr": "hf-repo", "m": "model",
	}
	if alias, ok := aliases[key]; ok {
		key = alias
	}
	if key == "spec-draft-hf" {
		return true
	}
	compact := strings.ReplaceAll(key, "-", "")
	switch compact {
	case "url", "uri", "baseurl", "endpoint", "host", "hostname", "server", "address",
		"model", "modelid", "modelurl", "mmproj", "mmprojurl", "endpointurl",
		"hosturl", "hostnameurl", "serverurl", "addressurl", "hffile", "hfrepo",
		"specdraftmodel", "draft":
		return true
	}
	return strings.HasSuffix(key, "-url") || strings.HasSuffix(key, "-uri")
}
