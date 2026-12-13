package workspace

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// overBucket points EnsureBucket at an in-memory double: it resolves its
// client through the package seam, the same way the store's calls do.
func overBucket(t *testing.T, mem *memS3) {
	t.Helper()
	orig := defaultS3Client
	t.Cleanup(func() { defaultS3Client = orig })
	client := s3ClientOver(mem)
	defaultS3Client = func(context.Context) (*s3.Client, error) { return client, nil }
}

// The factory probe passes a bucket it can read and write, and leaves
// nothing behind: the probe key is emptied away by its own cleanup.
func TestVerifyAccessPassesAWorkableBucket(t *testing.T) {
	s, mem := memStore()
	if err := s.VerifyAccess(context.Background()); err != nil {
		t.Fatalf("VerifyAccess: %v", err)
	}
	if len(mem.objects) != 0 {
		t.Errorf("the probe stranded keys: %v", keysOf(mem))
	}
}

// A missing bucket is named with the command that makes it stand — and
// the factory, which asked the question, must not be the one standing.
func TestVerifyAccessMissingBucketRefusesAndNeverCreates(t *testing.T) {
	s, mem := memStore()
	mem.mu.Lock()
	mem.bucket = false
	mem.mu.Unlock()
	err := s.VerifyAccess(context.Background())
	if err == nil {
		t.Fatal("a missing bucket should refuse the run")
	}
	for _, want := range []string{"does not exist", "runtime deploy", "create-if-not-exists"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal should name %q: %v", want, err)
		}
	}
	if mem.creates != 0 {
		t.Errorf("the factory must never create a bucket; saw %d creates", mem.creates)
	}
}

// Each missing grant fails naming the permission and the resources to
// grant it — and the denial that comes first must not be misread as
// another one: a denied read is a read refusal, not a bucket story.
func TestVerifyAccessNamesTheMissingGrant(t *testing.T) {
	for _, tc := range []struct {
		name string
		deny []string
		want string
	}{
		{"no read", []string{"get"}, "s3:GetObject"},
		{"no write", []string{"put"}, "s3:PutObject"},
		{"no read and no inspect", []string{"head-bucket", "get"}, "s3:GetObject"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, mem := memStore()
			for _, op := range tc.deny {
				mem.deny(op)
			}
			err := s.VerifyAccess(context.Background())
			if err == nil {
				t.Fatalf("a missing %s should refuse", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal should name %s: %v", tc.want, err)
			}
			if !strings.Contains(err.Error(), "arn:aws:s3:::ws-bucket/workspaces/*") {
				t.Errorf("refusal should name the resources to grant on: %v", err)
			}
		})
	}
}

// The probe inspects the bucket it will work, but demands no permission
// a work item would not otherwise need: an identity that cannot see the
// bucket at all, yet reads and writes objects freely, works the backlog
// unchanged — and an identity that cannot delete leaves only an empty,
// harmless probe key, which is tolerated rather than fatal.
func TestVerifyAccessDemandsNothingItemsDoNotNeed(t *testing.T) {
	s, mem := memStore()
	mem.deny("head-bucket")
	if err := s.VerifyAccess(context.Background()); err != nil {
		t.Fatalf("an object-scoped identity should pass: %v", err)
	}

	s2, mem2 := memStore()
	mem2.deny("delete")
	if err := s2.VerifyAccess(context.Background()); err != nil {
		t.Fatalf("a denied cleanup should be tolerated: %v", err)
	}
	if _, ok := mem2.objects["workspaces/.access-probe"]; !ok {
		t.Error("the tolerated probe key should be the one left behind")
	}
}

// The deploy's guarantee, case by case: standing is enough; a missing
// bucket is created only on the file's word, in the client's region;
// refusal without it names the fix both ways; and a bucket that will
// not be inspected but might stand does not raise a scene.
func TestEnsureBucket(t *testing.T) {
	for _, tc := range []struct {
		name       string
		bucket     bool
		create     bool
		denies     []string
		wantErr    string
		wantCreate bool
	}{
		{"stands", true, false, nil, "", false},
		{"missing, no word", false, false, nil, "does not exist", false},
		{"missing, told to create", false, true, nil, "", true},
		{"missing, cannot create", false, true, []string{"create-bucket"}, "s3:CreateBucket", false},
		{"uninspectable, passes", true, false, []string{"head-bucket"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := newMemS3()
			mem.bucket = tc.bucket
			for _, op := range tc.denies {
				mem.deny(op)
			}
			overBucket(t, mem)
			created, err := EnsureBucket(context.Background(), "ws-bucket", tc.create)
			switch {
			case tc.wantErr != "" && err == nil:
				t.Fatalf("want an error naming %q", tc.wantErr)
			case tc.wantErr == "" && err != nil:
				t.Fatalf("EnsureBucket: %v", err)
			}
			if tc.wantErr != "" {
				for _, want := range []string{tc.wantErr, "ws-bucket"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error should name %q: %v", want, err)
					}
				}
				if strings.Contains(tc.wantErr, "does not exist") && !strings.Contains(err.Error(), "create-if-not-exists") {
					t.Errorf("the plain refusal should name the fix: %v", err)
				}
			}
			if created != tc.wantCreate {
				t.Errorf("created = %v; want %v", created, tc.wantCreate)
			}
			if tc.wantCreate {
				if mem.creates != 1 || !mem.bucket {
					t.Errorf("the bucket should stand by exactly one create: creates=%d stands=%v", mem.creates, mem.bucket)
				}
				if !strings.Contains(mem.createBody, "eu-west-2") {
					t.Errorf("the create should carry the client's region constraint, got %q", mem.createBody)
				}
			} else if mem.creates != 0 {
				t.Errorf("no create was warranted, saw %d", mem.creates)
			}
		})
	}
}

// A transport fault is a fault, not a verdict: neither the probe nor
// the guarantee mistakes a broken chain for a missing bucket.
func TestBucketFaultIsNotReadAsMissing(t *testing.T) {
	orig := defaultS3Client
	t.Cleanup(func() { defaultS3Client = orig })
	defaultS3Client = func(context.Context) (*s3.Client, error) {
		return nil, errors.New("credentials chain broke")
	}
	if _, err := EnsureBucket(context.Background(), "ws-bucket", true); err == nil ||
		!strings.Contains(err.Error(), "credentials chain broke") {
		t.Fatalf("the fault should surface as itself: %v", err)
	}
	s := NewS3("ws-bucket", "workspaces", nil)
	s.client = defaultS3Client
	if err := s.VerifyAccess(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "credentials chain broke") {
		t.Fatalf("the fault should surface as itself: %v", err)
	}
}

func keysOf(m *memS3) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.objects))
	for k := range m.objects {
		out = append(out, k)
	}
	return out
}
