package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// S3Store keeps the item's durable workspace as one snapshot object per
// item — <prefix>/items/<item-id>.tar.gz — in the operator's bucket. The
// factory moves snapshots with the S3 API under its own credentials;
// where the attempt runs on a session microVM, the store instead signs
// short-TTL URLs and the session's own curl and tar do the transfer, so
// the execution role is asked for nothing and the image needs no AWS
// CLI. The bucket is the artifact store for free: every step boundary
// overwrites the object, and versioning, if the operator turns it on,
// makes every boundary a restore point.
type S3Store struct {
	Bucket   string
	Prefix   string
	Excludes []string

	// client resolves the S3 client a call signs with; a test seam. The
	// default resolves the standard chain once per call, the way the
	// agentcore launcher resolves its data-plane clients.
	client func(ctx context.Context) (*s3.Client, error)
}

// NewS3 builds the store for one bucket. An empty prefix takes the
// default; nil excludes take theirs.
func NewS3(bucket, prefix string, excludes []string) *S3Store {
	if prefix == "" {
		prefix = DefaultPrefix
	}
	if excludes == nil {
		excludes = DefaultExcludes
	}
	return &S3Store{Bucket: bucket, Prefix: prefix, Excludes: excludes, client: defaultS3Client}
}

// NewS3WithRegion is NewS3 with an explicitly pinned AWS region. Hosted
// deployment uses it so a --region flag cannot be ignored by the ambient
// credential chain when probing a remote workspace.
func NewS3WithRegion(bucket, prefix string, excludes []string, region string) *S3Store {
	store := NewS3(bucket, prefix, excludes)
	if region != "" {
		store.client = func(ctx context.Context) (*s3.Client, error) {
			cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
			if err != nil {
				return nil, fmt.Errorf("resolving the AWS configuration for the workspace store: %v", err)
			}
			return s3.NewFromConfig(cfg), nil
		}
	}
	return store
}

// defaultS3Client resolves the standard chain, defaulting the region
// where the chain names none — a presigned URL and an S3 call both need
// one, and the bucket's own region is what the operator pins with
// AWS_REGION. A var so EnsureBucket — which works before any store
// exists — has the same test seam the store's calls do.
var defaultS3Client = func(ctx context.Context) (*s3.Client, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for the workspace store: %v", err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	return s3.NewFromConfig(cfg), nil
}

// defaultS3ClientWithRegion pins both the credential chain and the client
// region. It is separate from defaultS3Client so existing test and caller
// seams retain their original signature.
var defaultS3ClientWithRegion = func(ctx context.Context, region string) (*s3.Client, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for the workspace store: %v", err)
	}
	return s3.NewFromConfig(cfg), nil
}

// staticS3Client builds the offline client the presign tests sign with:
// static credentials, no network, a real signer.
func staticS3Client(region string) *s3.Client {
	return s3.New(s3.Options{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider("AKIDTEST", "SECRET", ""),
		HTTPClient:  doerFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("no network") }),
	})
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

// Key is the snapshot object one item's workspace stands at.
func (s *S3Store) Key(id string) string {
	return s.Prefix + "/items/" + id + ".tar.gz"
}

// PresignTTL is the life of every URL the store signs.
func PresignTTL() time.Duration { return presignTTL }

// PresignGet signs the download URL for one item's snapshot, and
// PresignPut its upload URL: each minted immediately before the command
// that carries it, so the URL's only job is the one transfer.
func (s *S3Store) PresignGet(ctx context.Context, id string) (string, error) {
	client, err := s.client(ctx)
	if err != nil {
		return "", err
	}
	url, err := s3.NewPresignClient(client).PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(s.Key(id)),
	}, func(o *s3.PresignOptions) { o.Expires = presignTTL })
	if err != nil {
		return "", fmt.Errorf("signing the snapshot download for item %q: %v", id, err)
	}
	return url.URL, nil
}

func (s *S3Store) PresignPut(ctx context.Context, id string) (string, error) {
	client, err := s.client(ctx)
	if err != nil {
		return "", err
	}
	url, err := s3.NewPresignClient(client).PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(s.Key(id)),
	}, func(o *s3.PresignOptions) { o.Expires = presignTTL })
	if err != nil {
		return "", fmt.Errorf("signing the snapshot upload for item %q: %v", id, err)
	}
	return url.URL, nil
}

// HasSnapshot reports whether the object stands in the bucket.
func (s *S3Store) HasSnapshot(ctx context.Context, sc Scope) (bool, error) {
	client, err := s.client(ctx)
	if err != nil {
		return false, err
	}
	_, err = client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(s.Key(sc.ID)),
	})
	switch {
	case err == nil:
		return true, nil
	case isMissingObject(err):
		return false, nil
	default:
		return false, MaskURLsErr(fmt.Errorf("reading the snapshot for item %q: %w", sc.ID, err))
	}
}

// MirrorIn fetches the snapshot and unpacks it over a wiped scratch; an
// empty scratch where the bucket holds no snapshot — a clean start, not
// a failure.
func (s *S3Store) MirrorIn(ctx context.Context, sc Scope, scratch string) (int64, error) {
	if err := os.RemoveAll(scratch); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return 0, err
	}
	has, err := s.HasSnapshot(ctx, sc)
	if err != nil {
		return 0, err
	}
	if !has {
		return 0, nil
	}
	client, err := s.client(ctx)
	if err != nil {
		return 0, err
	}
	out, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(s.Key(sc.ID)),
	})
	if err != nil {
		return 0, MaskURLsErr(fmt.Errorf("fetching the snapshot for item %q: %w", sc.ID, err))
	}
	defer out.Body.Close()
	return untarGz(out.Body, scratch)
}

// SyncBack tars the scratch and uploads it over the snapshot: the object
// is replaced, exactly, by what the step ended with.
func (s *S3Store) SyncBack(ctx context.Context, sc Scope, scratch string) (int64, error) {
	var buf bytes.Buffer
	total, err := tarGz(&buf, scratch, s.Excludes)
	if err != nil {
		return 0, fmt.Errorf("packing the workspace of item %q: %v", sc.ID, err)
	}
	client, err := s.client(ctx)
	if err != nil {
		return 0, err
	}
	_, err = client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(s.Key(sc.ID)),
		Body:   bytes.NewReader(buf.Bytes()),
	})
	if err != nil {
		return 0, MaskURLsErr(fmt.Errorf("uploading the snapshot of item %q: %w", sc.ID, err))
	}
	return total, nil
}

// SnapshotExcludes is the name set the snapshot omits, for callers that
// hold the store as an interface.
func (s *S3Store) SnapshotExcludes() []string { return s.Excludes }

// isNotFound says whether an S3 error is the object not standing — the
// answer a first-ever attempt wants, as opposed to a fault.
func isNotFound(err error) bool {
	var ns *types.NotFound
	if errors.As(err, &ns) {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NotFound", "NoSuchKey", "NoSuchBucket", "404":
			return true
		}
	}
	var re *ResponseStatus
	return errors.As(err, &re) && re.Status == http.StatusNotFound
}

// isMissingObject is deliberately narrower than isNotFound for snapshot reads.
// A missing bucket is a configuration/IAM failure, not an empty workspace.
func isMissingObject(err error) bool {
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() == "NoSuchBucket" {
		return false
	}
	return isNotFound(err)
}

// isNoSuchBucket distinguishes an explicitly missing bucket from an absent
// object. HeadObject can return the same 404 status for both, so callers must
// not collapse this case into an empty-workspace answer.
func isNoSuchBucket(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "NoSuchBucket"
}

// isForbidden says whether an S3 error is the identity not being allowed
// — the answer that names which permission to go and ask for.
func isForbidden(err error) bool {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "Forbidden", "AccessDenied", "403":
			return true
		}
	}
	var re *ResponseStatus
	return errors.As(err, &re) && re.Status == http.StatusForbidden
}

// accessProbeKey is the key the factory's startup probe reads, writes
// and removes: outside items/, so it stands beside no snapshot, and
// empty, so a cleanup a scoped identity cannot perform strands nothing
// but an empty key.
func (s *S3Store) accessProbeKey() string {
	return s.Prefix + "/.access-probe"
}

// VerifyAccess is the factory's startup question, answered once before
// an item is admitted: does the bucket stand, and can this identity do
// what working an item means — read a snapshot and write one. Nothing
// here creates: standing a bucket up is `spinloop runtime deploy`'s,
// under workspace.create-if-not-exists, and never a backlog's. Each
// refusal names what is missing — the absent bucket and the command
// that makes it stand, or the permission and the resources to grant it
// — so the operator fixes one thing instead of reading item failures.
//
// Inspecting the bucket itself is the one permission the probe does not
// demand: where HeadBucket answers "not yours to see", the object
// probes below answer "yours to work", and an identity scoped to
// objects alone runs the backlog unchanged.
func (s *S3Store) VerifyAccess(ctx context.Context) error {
	client, err := s.client(ctx)
	if err != nil {
		return err
	}
	if _, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.Bucket)}); err != nil && !isForbidden(err) {
		if isNotFound(err) {
			return fmt.Errorf("the workspace bucket %q does not exist — run 'spinloop runtime deploy' where factory.yaml sets create-if-not-exists, or create it; the factory never creates one", s.Bucket)
		}
		return MaskURLsErr(fmt.Errorf("reaching the workspace bucket %q: %w", s.Bucket, err))
	}
	return verifyObjectAccess(ctx, client, s.Bucket, s.Prefix, "the factory's identity")
}

// verifyObjectAccess proves both sides of workspace use without treating a
// missing probe object as a missing bucket. HeadObject may return 404 for an
// absent object; PutObject must then succeed. An explicit NoSuchBucket remains
// a missing-bucket error, while 403 remains an access refusal. The empty probe
// is outside items/ and cleanup is best-effort because delete is not otherwise
// required by a workspace identity.
func verifyObjectAccess(ctx context.Context, client *s3.Client, bucket, prefix, identity string) error {
	if prefix == "" {
		prefix = DefaultPrefix
	}
	key := prefix + "/.access-probe"
	_, err := client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
	})
	switch {
	case err == nil:
	case isNoSuchBucket(err):
		return missingBucketError(bucket)
	case isForbidden(err):
		return fmt.Errorf("the workspace bucket %q refuses reads: %s needs s3:GetObject on arn:aws:s3:::%s/%s/*", bucket, identity, bucket, prefix)
	case isNotFound(err):
		// An absent probe object is the expected first-run answer.
	default:
		return MaskURLsErr(fmt.Errorf("probing reads of the workspace bucket %q: %w", bucket, err))
	}
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(nil),
	}); err != nil {
		switch {
		case isNoSuchBucket(err) || isNotFound(err):
			return missingBucketError(bucket)
		case isForbidden(err):
			return fmt.Errorf("the workspace bucket %q refuses writes: %s needs s3:PutObject on arn:aws:s3:::%s/%s/*", bucket, identity, bucket, prefix)
		default:
			return MaskURLsErr(fmt.Errorf("probing writes of the workspace bucket %q: %w", bucket, err))
		}
	}
	_, _ = client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
	})
	return nil
}

func missingBucketError(bucket string) error {
	return fmt.Errorf("the workspace bucket %q does not exist — create it, or set workspace.create-if-not-exists: true to have the deploy create it", bucket)
}

// EnsureBucket is the deploy's guarantee, and the only place in spinloop
// that creates a bucket: the deploy checks the named one stands, making
// it stand where create says so and refusing where it does not — the
// default, so a bucket appears only where an operator asked. A HeadBucket
// 403 is unverifiable, not proof of absence: object-level read/write probes
// must establish that the bucket is usable before deployment proceeds. It
// reports whether it created.
func EnsureBucket(ctx context.Context, bucket string, create bool) (bool, error) {
	return EnsureBucketWithRegion(ctx, bucket, create, "")
}

// EnsureBucketWithRegion is EnsureBucket with an explicitly pinned AWS region.
// It retains the original default-prefix behaviour for existing callers.
func EnsureBucketWithRegion(ctx context.Context, bucket string, create bool, region string) (bool, error) {
	return EnsureBucketWithRegionAndPrefix(ctx, bucket, DefaultPrefix, create, region)
}

// EnsureBucketWithRegionAndPrefix is EnsureBucketWithRegion for one canonical
// workspace prefix. The prefix is used by the object-level checks after a
// HeadBucket refusal and after creation; CreateBucket itself is bucket-scoped.
func EnsureBucketWithRegionAndPrefix(ctx context.Context, bucket, prefix string, create bool, region string) (bool, error) {
	if prefix == "" {
		prefix = DefaultPrefix
	}
	var client *s3.Client
	var err error
	if region == "" {
		client, err = defaultS3Client(ctx)
	} else {
		client, err = defaultS3ClientWithRegion(ctx, region)
	}
	if err != nil {
		return false, err
	}
	_, err = client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
	inspectionRefused := isForbidden(err)
	switch {
	case err == nil:
		return false, nil
	case inspectionRefused:
		// Do not create or even infer a missing bucket from this response.
		// Object operations can still prove that an object-scoped identity can
		// use the destination, and any refusal is actionable before secrets or
		// runtime resources are provisioned.
		if err := verifyObjectAccess(ctx, client, bucket, prefix, "the identity"); err != nil {
			return false, err
		}
		return false, nil
	case !isNotFound(err):
		return false, MaskURLsErr(fmt.Errorf("reaching the workspace bucket %q: %w", bucket, err))
	}
	if !create {
		return false, missingBucketError(bucket)
	}
	createRegion := client.Options().Region
	if createRegion == "" {
		createRegion = region
	}
	if createRegion == "" {
		createRegion = "us-east-1"
	}
	in := &s3.CreateBucketInput{Bucket: aws.String(bucket)}
	if createRegion != "us-east-1" {
		in.CreateBucketConfiguration = &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraint(createRegion),
		}
	}
	if _, err := client.CreateBucket(ctx, in); err != nil {
		return false, MaskURLsErr(fmt.Errorf("creating the workspace bucket %q in %s: the identity deploying needs s3:CreateBucket, or create the bucket and unset workspace.create-if-not-exists — %v", bucket, createRegion, err))
	}
	// Creation proves the bucket now exists, but not that this identity can
	// use its objects. Validate that boundary too, before the caller creates
	// secrets or asks AgentCore to provision a runtime.
	if err := verifyObjectAccess(ctx, client, bucket, prefix, "the identity"); err != nil {
		return true, err
	}
	return true, nil
}

// ResponseStatus is the seam's shape for a raw HTTP status: the in-memory
// S3 double answers plain 404s the way the wire does.
type ResponseStatus struct{ Status int }

func (*ResponseStatus) Error() string { return "s3 status" }

// MaskURLsErr masks a signed URL out of an error's message: an S3 error
// quotes the request URL, and while its TTL stands the URL is a
// credential — and an item's log is not a keystore.
func MaskURLsErr(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(MaskURLs(err.Error()))
}
