package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestLegacyItemAndWorkflowFieldsAreRefused(t *testing.T) {
	if _, err := ParseItems([]byte("- id: a\n  instructions: old\n  dir: .\n")); err == nil ||
		!strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "instructions") || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("the old item field was not refused with a replacement: %v", err)
	}

	path := filepath.Join(t.TempDir(), "workflows.yaml")
	body := "release:\n  - name: prepare\n    instructions: old\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWorkflows(path, ""); err == nil ||
		!strings.Contains(err.Error(), "release") || !strings.Contains(err.Error(), "prepare") ||
		!strings.Contains(err.Error(), "instructions") || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("the old workflow field was not refused with its context: %v", err)
	}
}

func TestYAMLMergeKeysCannotBypassLegacyOrInputValidation(t *testing.T) {
	if _, err := ParseItems([]byte("- id: a\n  <<: {prompt: old, instructions: old}\n  dir: .\n")); err == nil ||
		!strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "instructions") {
		t.Fatalf("a merged legacy item field was not refused: %v", err)
	}

	path := filepath.Join(t.TempDir(), "workflows.yaml")
	body := "release:\n  - name: bad\n    <<: {prompt: do, instructions: old}\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWorkflows(path, ""); err == nil ||
		!strings.Contains(err.Error(), "release") || !strings.Contains(err.Error(), "bad") ||
		!strings.Contains(err.Error(), "instructions") {
		t.Fatalf("a merged legacy workflow field was not refused: %v", err)
	}

	body = "release:\n  - name: bad\n    <<: {prompt: do}\n    run: printf ok\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	workflows, err := LoadWorkflows(path, "")
	if err == nil {
		err = ValidateWorkflows(workflows)
	}
	if err == nil || !strings.Contains(err.Error(), "exactly one of prompt or run") {
		t.Fatalf("merged prompt presence did not participate in XOR validation: %v", err)
	}
}

func TestLegacyAPIAndFactoryConfigFieldsAreRefused(t *testing.T) {
	var body addItemBody
	if err := json.Unmarshal([]byte(`{"id":"a","instructions":"old","dir":"."}`), &body); err == nil ||
		!strings.Contains(err.Error(), "instructions") || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("the old API field was not refused: %v", err)
	}

	path := filepath.Join(t.TempDir(), "factory.yaml")
	if err := os.WriteFile(path, []byte("instructions: old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFactoryConfig(path, ""); err == nil ||
		!strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
		t.Fatalf("the old factory config field was not refused with migration guidance: %v", err)
	}

	merged := "base: &base\n  instructions: old\n<<: *base\n"
	if err := os.WriteFile(path, []byte(merged), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFactoryConfig(path, ""); err == nil ||
		!strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
		t.Fatalf("a merged old factory config field was not refused: %v", err)
	}
}

func TestLegacyAPIViewFieldIsRefused(t *testing.T) {
	var view ItemView
	if err := json.Unmarshal([]byte(`{"id":"a","instructions":"old","dir":".","state":"backlog"}`), &view); err == nil ||
		!strings.Contains(err.Error(), `item "a"`) || !strings.Contains(err.Error(), "instructions") || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("the old API view field was not refused: %v", err)
	}
}

func TestLegacyDurableFieldsAreRefusedWithMigrationGuidance(t *testing.T) {
	var intent DispatchIntent
	data := []byte(`{"itemId":"a","attemptId":"att_a","item":{"id":"a","instructions":"old"}}`)
	if err := json.Unmarshal(data, &intent); err == nil ||
		!strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "rename instructions to prompt") {
		t.Fatalf("the old durable field was not refused with migration guidance: %v", err)
	}

	row := map[string]types.AttributeValue{"id": sAttr("a"), "instructions": sAttr("")}
	if err := rejectLegacyItemRow(row); err == nil || !strings.Contains(err.Error(), "back up") {
		t.Fatalf("an old durable item row was accepted: %v", err)
	}
}
