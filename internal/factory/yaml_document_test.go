package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateYAMLDocumentRejectsAmbiguousStreams(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
	}{
		{name: "multiple documents", body: "a: 1\n---\nb: 2\n", want: "multiple YAML documents"},
		{name: "duplicate key", body: "a: 1\na: 2\n", want: "duplicate YAML mapping key"},
		{name: "nested duplicate key", body: "a:\n  b: 1\n  b: 2\n", want: "duplicate YAML mapping key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateYAMLDocument([]byte(test.body))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateYAMLDocument error = %v, want %q", err, test.want)
			}
		})
	}
	if err := ValidateYAMLDocument([]byte("a: 1\n")); err != nil {
		t.Fatalf("valid YAML was rejected: %v", err)
	}
	if err := ValidateYAMLDocument(nil); err != nil {
		t.Fatalf("empty YAML stream was rejected: %v", err)
	}
}

func TestAuthoredLoadersRejectMultipleYAMLDocuments(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(configPath, []byte("dispatch: bare\n---\ndispatch: docker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFactoryConfig(configPath, ""); err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("config multi-document error = %v", err)
	}

	itemsPath := filepath.Join(dir, "work.yaml")
	itemsData := []byte("- id: one\n---\n- id: two\n")
	if err := os.WriteFile(itemsPath, itemsData, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseItems(itemsData); err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("items multi-document error = %v", err)
	}

	workflowsPath := filepath.Join(dir, "workflows.yaml")
	if err := os.WriteFile(workflowsPath, []byte("one: []\n---\ntwo: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWorkflows(workflowsPath, dir); err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("workflows multi-document error = %v", err)
	}
}
