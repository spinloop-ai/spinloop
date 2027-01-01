package runtime

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestRenderPackageManifestRejectsInvalidRequiredFields(t *testing.T) {
	for _, body := range []string{
		`null`,
		`{}`,
		`{"name":"","scaffoldContractVersion":1}`,
		`{"name":"spinloop-runtime","scaffoldContractVersion":0}`,
		`{"name":123,"scaffoldContractVersion":1}`,
		fmt.Sprintf(`{"name":"spinloop-runtime","scaffoldContractVersion":%d}`, ScaffoldContractVersion+1),
	} {
		if _, err := renderPackageManifest([]byte(body), "strands"); err == nil {
			t.Errorf("invalid manifest %s was accepted", body)
		}
	}
}

func TestRenderPackageManifestPreservesUnknownMetadata(t *testing.T) {
	body := []byte(fmt.Sprintf(`{
		"name": "old-name",
		"scaffoldContractVersion": %d,
		"overrides": {"example": "1.0.0"},
		"optionalDependencies": {"optional": "1.0.0"},
		"peerDependencies": {"peer": "1.0.0"},
		"workspaces": ["app/*"],
		"custom": {"nested": true}
	}`, ScaffoldContractVersion))
	rendered, err := renderPackageManifest(body, "new-name")
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(rendered), &document); err != nil {
		t.Fatal(err)
	}
	if document["name"] != "new-name" || document["scaffoldContractVersion"] != float64(ScaffoldContractVersion) {
		t.Fatalf("deployment-owned fields were not rendered: %+v", document)
	}
	for key, want := range map[string]any{
		"overrides":            map[string]any{"example": "1.0.0"},
		"optionalDependencies": map[string]any{"optional": "1.0.0"},
		"peerDependencies":     map[string]any{"peer": "1.0.0"},
		"workspaces":           []any{"app/*"},
		"custom":               map[string]any{"nested": true},
	} {
		if !reflect.DeepEqual(document[key], want) {
			t.Errorf("metadata %s = %#v, want %#v", key, document[key], want)
		}
	}
}
