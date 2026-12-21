package daemonclient

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/inference"
)

func TestCredentialReferenceParser(t *testing.T) {
	for _, test := range []struct {
		value string
		names []string
		want  bool
	}{
		{value: "$ENGINE_KEY", names: []string{"ENGINE_KEY"}, want: true},
		{value: "${ENGINE_KEY}", names: []string{"ENGINE_KEY"}, want: true},
		{value: "${ENGINE_KEY:-fallback}", names: []string{"ENGINE_KEY"}, want: true},
		{value: "$$ENGINE_KEY", names: []string{"ENGINE_KEY"}, want: true},
		{value: "$ENGINE_KEY_SUFFIX", names: []string{"ENGINE_KEY"}, want: false},
		{value: "prefix ${OTHER} suffix", names: []string{"OTHER"}, want: true},
		{value: "plain-value", names: []string{"ENGINE_KEY"}, want: false},
		{value: "literal $ value", want: true},
		{value: "literal-value", want: false},
	} {
		if got := ContainsCredentialReference(test.value, test.names...); got != test.want {
			t.Errorf("ContainsCredentialReference(%q, %v) = %v, want %v", test.value, test.names, got, test.want)
		}
	}
	data := []byte(`{"model":"$ENGINE_KEY","nested":["${OTHER:-fallback}","$$THIRD"]}`)
	if contains, err := JSONContainsReference(data, "ENGINE_KEY"); err != nil || !contains {
		t.Fatalf("JSONContainsReference = %v, %v", contains, err)
	}
	if contains, err := JSONContainsReference(data, "OTHER"); err != nil || !contains {
		t.Fatalf("nested JSONContainsReference = %v, %v", contains, err)
	}
	if contains, err := JSONContainsReference(data); err != nil || !contains {
		t.Fatalf("unrestricted JSONContainsReference = %v, %v", contains, err)
	}
	if contains, err := JSONContainsReference([]byte(`{"model":"org/model"}`)); err != nil || contains {
		t.Fatalf("safe JSONContainsReference = %v, %v", contains, err)
	}
	if _, err := JSONContainsReference([]byte(`not-json`)); err == nil {
		t.Fatal("invalid JSON was accepted")
	}
}

func TestDecodeJSONRequiresOneValue(t *testing.T) {
	for _, data := range []string{"", "not-json", `{} {}`} {
		if _, err := decodeJSON([]byte(data)); err == nil {
			t.Errorf("decodeJSON accepted %q", data)
		}
	}
	if _, err := JSONContainsSecret([]byte(`not-json`), []string{"secret"}); err == nil {
		t.Fatal("JSONContainsSecret accepted invalid JSON")
	}
}

func TestValidateURLRejectsUnsafeComponents(t *testing.T) {
	const secret = "daemon/secret"
	for _, raw := range []string{
		"", "not a URL", "http://[::1", "ftp://example.com", "http:opaque",
		"http://user:password@example.com", "http://example.com/?token=secret",
		"http://example.com?", "http://example.com/#fragment", "http://example.com/#",
		"http://example.com/../secret", "http://example.com/%2e%2e/secret",
		"http://example.com/$ENGINE_KEY", "http://example.com/%zz",
		"http://example.com/" + secret, "http://example.com/" + strings.ReplaceAll(secret, "/", "%2F"),
	} {
		if err := ValidateURL(raw, []string{secret}); err == nil {
			t.Errorf("ValidateURL accepted %q", raw)
		}
	}
	if err := ValidateURL("https://example.com/v1/models", []string{secret}); err != nil {
		t.Fatalf("safe URL rejected: %v", err)
	}
}

func TestRequestValidationRejectsSensitiveFieldsAndArguments(t *testing.T) {
	for _, arg := range []string{"--api-key", "--hf-token=secret", "-hft", "--api-key-file", "--API_KEY"} {
		if !credentialArgument(arg) {
			t.Errorf("credentialArgument(%q) = false", arg)
		}
	}
	for _, arg := range []string{"org/model", "--temperature", "https://example.com/v1"} {
		if credentialArgument(arg) {
			t.Errorf("credentialArgument(%q) = true", arg)
		}
	}
	request := daemon.StartRequest{DeployConfig: inference.DeployConfig{Runner: "llamacpp", ServeArgs: []string{"--api-key", "secret"}}}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateRequestBody("start", data, request, nil, ""); err == nil {
		t.Fatal("start accepted a credential argument")
	}
	nested := map[string]any{"outer": []any{map[string]any{"token": "secret"}}}
	if !sensitiveRequestValue(nested, false) {
		t.Fatal("nested sensitive request field was not detected")
	}
	if sensitiveRequestValue(map[string]any{"engineApiKey": "allowed"}, true) {
		t.Fatal("designated engine key field was not allowed")
	}
	if !sensitiveRequestValue(map[string]any{"nested": map[string]any{"engineApiKey": "not-allowed"}}, true) {
		t.Fatal("nested engine key field was allowed")
	}
	if !sensitiveResponseValue(map[string]any{"outer": []any{map[string]any{"authorization": "secret"}}}) {
		t.Fatal("nested sensitive response field was not detected")
	}
}
