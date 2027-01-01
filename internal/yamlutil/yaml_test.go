package yamlutil

import (
	"strings"
	"testing"
)

func TestValidateDocument(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
		wantErr          bool
	}{
		{name: "valid", body: "a: 1\n"},
		{name: "empty", body: ""},
		{name: "multiple documents", body: "a: 1\n---\nb: 2\n", want: "multiple YAML documents", wantErr: true},
		{name: "duplicate key", body: "a: 1\na: 2\n", want: "duplicate YAML mapping key", wantErr: true},
		{name: "nested duplicate key", body: "a:\n  b: 1\n  b: 2\n", want: "duplicate YAML mapping key", wantErr: true},
		{name: "aliased duplicate key", body: "&key a: 1\n*key: 2\n", want: "duplicate YAML mapping key", wantErr: true},
		{name: "numeric and string key collision", body: "1: first\n!!str 1: second\n", want: "duplicate YAML mapping key", wantErr: true},
		{name: "malformed", body: "a: [\n", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateDocument([]byte(test.body))
			if (err != nil) != test.wantErr {
				t.Fatalf("ValidateDocument() error = %v, wantErr %v", err, test.wantErr)
			}
			if test.want != "" && !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateDocument() error = %v, want %q", err, test.want)
			}
		})
	}
}
