package factory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	// fargateLaunchRefEnv carries a small pointer to an externally staged
	// foreground launch. The full launch remains in SPINLOOP_FARGATE_LAUNCH for
	// launches which fit in ECS's override document.
	fargateLaunchRefEnv = "SPINLOOP_FARGATE_LAUNCH_REF"
)

// fargateLaunchReference is the ECS-safe pointer to a foreground launch
// document. Key is relative to Prefix: the S3 object key is Prefix + "/" + Key.
// SHA256 is the lowercase hexadecimal digest of the exact launchJSON bytes,
// not of a re-marshalled or decoded launch document.
type fargateLaunchReference struct {
	Version int    `json:"version"`
	Bucket  string `json:"bucket"`
	Prefix  string `json:"prefix"`
	Key     string `json:"key"`
	SHA256  string `json:"sha256"`
}

// fargateLaunchKey is the attempt-scoped relative key used for both the upload
// and the reference. PathEscape keeps an explicitly supplied attempt ID in one
// S3 key segment; it is not a filesystem path.
func fargateLaunchKey(attemptID string) string {
	return "attempts/" + url.PathEscape(attemptID) + "/launch.json"
}

// joinFargateLaunchKey joins the fixed launch key to its workspace prefix.
// Percent-encoded separators produced by PathEscape are literal S3 key bytes,
// not path separators, so they are intentionally accepted here. Raw dot
// segments, absolute paths and malformed percent escapes are still refused.
func joinFargateLaunchKey(prefix, relative string) (string, error) {
	if relative == "" || strings.HasPrefix(relative, "/") || strings.Contains(relative, "\\") {
		return "", fmt.Errorf("the fargate launch key %q is not a safe relative key", relative)
	}
	for _, char := range relative {
		if char < 0x20 || char == 0x7f {
			return "", fmt.Errorf("the fargate launch key %q contains a control character", relative)
		}
	}
	for _, segment := range strings.Split(relative, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", fmt.Errorf("the fargate launch key %q contains an empty or dot segment", relative)
		}
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			return "", fmt.Errorf("the fargate launch key %q has invalid percent encoding: %v", relative, err)
		}
		if decoded == "." || decoded == ".." {
			return "", fmt.Errorf("the fargate launch key %q contains an encoded dot segment", relative)
		}
	}
	if prefix == "" {
		return relative, nil
	}
	normalizedPrefix, err := normalizeFactoryS3Prefix(prefix, "")
	if err != nil {
		return "", err
	}
	return normalizedPrefix + "/" + relative, nil
}

// makeFargateLaunchReference builds the pointer without changing launchJSON.
// The workspace destination is part of the launch contract, so an oversized
// foreground launch cannot silently fall back to a local or unconfigured store.
func makeFargateLaunchReference(spec fargateLaunchSpec, launchJSON []byte) (fargateLaunchReference, error) {
	if spec.WorkspaceStore != "s3" || spec.WorkspaceBucket == "" {
		return fargateLaunchReference{}, errors.New("an oversized fargate launch requires an S3 workspace: set workspace.store to s3 and workspace.bucket")
	}
	if err := validateFactoryS3Bucket(spec.WorkspaceBucket); err != nil {
		return fargateLaunchReference{}, fmt.Errorf("the fargate launch workspace bucket is invalid: %v", err)
	}
	prefix, err := normalizeFactoryS3Prefix(spec.WorkspacePrefix, "workspaces")
	if err != nil {
		return fargateLaunchReference{}, fmt.Errorf("the fargate launch workspace prefix is unsafe: %v", err)
	}
	key := fargateLaunchKey(spec.AttemptID)
	if _, err := joinFargateLaunchKey(prefix, key); err != nil {
		return fargateLaunchReference{}, fmt.Errorf("the fargate launch object key is unsafe: %v", err)
	}
	digest := sha256.Sum256(launchJSON)
	return fargateLaunchReference{
		Version: 1,
		Bucket:  spec.WorkspaceBucket,
		Prefix:  prefix,
		Key:     key,
		SHA256:  hex.EncodeToString(digest[:]),
	}, nil
}

// objectKey resolves the reference's relative key beneath its configured
// workspace prefix. It is also the location contract the supervisor fetch side
// must use; Key is deliberately not treated as an already-prefixed S3 key.
func (r fargateLaunchReference) objectKey() (string, error) {
	if r.Version != 1 {
		return "", fmt.Errorf("unsupported fargate launch reference version %d", r.Version)
	}
	if r.Bucket == "" {
		return "", errors.New("the fargate launch reference has no bucket")
	}
	if r.Prefix == "" {
		return "", errors.New("the fargate launch reference has no workspace prefix")
	}
	if err := validateFactoryS3Bucket(r.Bucket); err != nil {
		return "", err
	}
	return joinFargateLaunchKey(r.Prefix, r.Key)
}

// fargateLaunchObjectStore is intentionally narrower than logObjectStore. It
// performs only exact object PUT/GET operations: no access probe, listing,
// deletion, or bucket verification is hidden behind this seam. Keys are
// relative to the store's configured workspace prefix.
type fargateLaunchObjectStore interface {
	put(context.Context, string, []byte) error
	get(context.Context, string) ([]byte, error)
}

// newFargateLaunchStore resolves a real S3 store without verifying access.
// Tests replace this seam with an in-memory put/get store. The region is carried
// through the context in the same way as the other factory AWS constructors.
var newFargateLaunchStore = newS3FargateLaunchStore

// fargateLaunchS3Client is the two-operation S3 boundary used by the launch
// store. The AWS SDK client satisfies it; keeping it small also makes the
// non-verifying behaviour straightforward to test.
type fargateLaunchS3Client interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

type s3FargateLaunchStore struct {
	bucket string
	prefix string
	client fargateLaunchS3Client
}

func newS3FargateLaunchStore(ctx context.Context, bucket, prefix string) (fargateLaunchObjectStore, error) {
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return nil, err
	}
	normalizedPrefix, err := normalizeFactoryS3Prefix(prefix, "workspaces")
	if err != nil {
		return nil, fmt.Errorf("invalid fargate launch workspace prefix %q: %v", prefix, err)
	}
	cfg, err := loadFactoryAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for the fargate launch store: %v", err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		// Match the workspace/log stores for explicitly configured S3-compatible
		// endpoints. Real AWS endpoints retain the SDK's normal addressing.
		if cfg.BaseEndpoint != nil && *cfg.BaseEndpoint != "" {
			o.UsePathStyle = true
		}
	})
	return &s3FargateLaunchStore{bucket: bucket, prefix: normalizedPrefix, client: client}, nil
}

func (s *s3FargateLaunchStore) objectKey(relative string) (string, error) {
	return joinFargateLaunchKey(s.prefix, relative)
}

func (s *s3FargateLaunchStore) put(ctx context.Context, relative string, body []byte) error {
	key, err := s.objectKey(relative)
	if err != nil {
		return err
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
		Body:   bytes.NewReader(body),
	})
	if err != nil {
		return fmt.Errorf("uploading the fargate launch object %s: %v", key, err)
	}
	return nil
}

func (s *s3FargateLaunchStore) get(ctx context.Context, relative string) ([]byte, error) {
	key, err := s.objectKey(relative)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, fmt.Errorf("reading the fargate launch object %s: %v", key, err)
	}
	if out == nil || out.Body == nil {
		return nil, fmt.Errorf("reading the fargate launch object %s returned no body", key)
	}
	defer out.Body.Close()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, fmt.Errorf("reading the fargate launch object %s: %v", key, err)
	}
	return data, nil
}

// uploadFargateLaunch stages the exact bytes which were originally marshalled
// for the inline launch. No launch document is reconstructed here, and no
// credential-bearing provider environment is included in the object.
func (l *fargateLauncher) uploadFargateLaunch(spec fargateLaunchSpec, launchJSON []byte) (fargateLaunchReference, []byte, error) {
	reference, err := makeFargateLaunchReference(spec, launchJSON)
	if err != nil {
		return fargateLaunchReference{}, nil, err
	}
	referenceJSON, err := json.Marshal(reference)
	if err != nil {
		return fargateLaunchReference{}, nil, fmt.Errorf("encoding the fargate launch reference: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fargateAPITimeout)
	defer cancel()
	region := l.config.Region
	if l.factoryConfig.Workspace != nil && l.factoryConfig.Workspace.Region != "" {
		region = l.factoryConfig.Workspace.Region
	}
	store, err := newFargateLaunchStore(withAWSRegion(ctx, region), reference.Bucket, reference.Prefix)
	if err != nil {
		return fargateLaunchReference{}, nil, fmt.Errorf("opening the fargate launch store: %v", err)
	}
	if err := store.put(ctx, reference.Key, launchJSON); err != nil {
		return fargateLaunchReference{}, nil, err
	}
	return reference, referenceJSON, nil
}
