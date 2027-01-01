package factory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

type supervisorLaunchReferenceStore struct {
	body   []byte
	gotKey string
}

func (s *supervisorLaunchReferenceStore) put(context.Context, string, []byte) error {
	return fmt.Errorf("supervisor must not write a launch object")
}

func (s *supervisorLaunchReferenceStore) get(_ context.Context, key string) ([]byte, error) {
	s.gotKey = key
	if s.body == nil {
		return nil, fmt.Errorf("object not found")
	}
	return append([]byte(nil), s.body...), nil
}

func installSupervisorLaunchReferenceStore(t *testing.T, body []byte) *supervisorLaunchReferenceStore {
	t.Helper()
	store := &supervisorLaunchReferenceStore{body: body}
	old := newFargateLaunchStore
	newFargateLaunchStore = func(context.Context, string, string) (fargateLaunchObjectStore, error) {
		return store, nil
	}
	t.Cleanup(func() { newFargateLaunchStore = old })
	return store
}

func stagedSupervisorLaunch(t *testing.T) (fargateLaunchSpec, []byte, []byte) {
	t.Helper()
	spec := fargateLaunchSpec{
		Version: 1, ItemID: "item", AttemptID: "att_test",
		WorkspaceStore: "s3", WorkspaceBucket: "workspace-bucket", WorkspacePrefix: "workspace-prefix",
	}
	t.Setenv("SPINLOOP_ATTEMPT_ID", spec.AttemptID)
	t.Setenv("SPINLOOP_WORKSPACE_STORE", spec.WorkspaceStore)
	t.Setenv("SPINLOOP_WORKSPACE_BUCKET", spec.WorkspaceBucket)
	t.Setenv("SPINLOOP_WORKSPACE_PREFIX", spec.WorkspacePrefix)
	launchJSON, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	reference, err := makeFargateLaunchReference(spec, launchJSON)
	if err != nil {
		t.Fatal(err)
	}
	referenceJSON, err := json.Marshal(reference)
	if err != nil {
		t.Fatal(err)
	}
	return spec, launchJSON, referenceJSON
}

func TestReadFargateLaunchSpecVerifiesReferencedLaunch(t *testing.T) {
	want, launchJSON, referenceJSON := stagedSupervisorLaunch(t)
	store := installSupervisorLaunchReferenceStore(t, launchJSON)
	t.Setenv(fargateLaunchEnv, "")
	t.Setenv(fargateLaunchRefEnv, string(referenceJSON))

	got, err := readFargateLaunchSpec(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AttemptID != want.AttemptID || got.ItemID != want.ItemID {
		t.Fatalf("resolved launch identity = %+v, want %+v", got, want)
	}
	if store.gotKey != "attempts/att_test/launch.json" {
		t.Fatalf("fetched key = %q", store.gotKey)
	}
}

func TestReadFargateLaunchSpecRejectsTamperingAndIdentityMismatch(t *testing.T) {
	for _, test := range []struct {
		name    string
		mutate  func(*fargateLaunchSpec, *fargateLaunchReference)
		body    func([]byte) []byte
		wantErr string
	}{
		{
			name:    "digest",
			body:    func(body []byte) []byte { return append(body, '\n') },
			wantErr: "digest",
		},
		{
			name: "attempt key",
			mutate: func(_ *fargateLaunchSpec, reference *fargateLaunchReference) {
				reference.Key = "attempts/other/launch.json"
			},
			wantErr: "not scoped",
		},
		{
			name: "workspace",
			mutate: func(spec *fargateLaunchSpec, _ *fargateLaunchReference) {
				spec.WorkspaceBucket = "other-bucket"
			},
			wantErr: "workspace destination",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			spec, launchJSON, referenceJSON := stagedSupervisorLaunch(t)
			var reference fargateLaunchReference
			if err := json.Unmarshal(referenceJSON, &reference); err != nil {
				t.Fatal(err)
			}
			if test.mutate != nil {
				test.mutate(&spec, &reference)
				launchJSON, _ = json.Marshal(spec)
				digest := sha256.Sum256(launchJSON)
				reference.SHA256 = fmt.Sprintf("%x", digest)
				referenceJSON, _ = json.Marshal(reference)
			}
			if test.body != nil {
				launchJSON = test.body(launchJSON)
			}
			installSupervisorLaunchReferenceStore(t, launchJSON)
			t.Setenv(fargateLaunchEnv, "")
			t.Setenv(fargateLaunchRefEnv, string(referenceJSON))
			_, err := readFargateLaunchSpec(context.Background())
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, test.wantErr)
			}
		})
	}
}

func TestReadFargateLaunchSpecRejectsConflictingModes(t *testing.T) {
	t.Setenv(fargateLaunchEnv, `{"attemptId":"inline"}`)
	t.Setenv(fargateLaunchRefEnv, `{"version":1}`)
	if _, err := readFargateLaunchSpec(context.Background()); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("conflicting launch modes error = %v", err)
	}
}
