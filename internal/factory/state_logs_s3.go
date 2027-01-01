// The durable mirror behind the shared state's logs: the launchers
// keep writing files in scratch, and the store pushes what changed to one
// object per log under the bucket's prefix, so a state opened on any
// machine answers any item's kept output — and an operator's bucket, with
// a lifecycle rule on it, retires the logs on its own schedule. The
// factory creates no bucket: a mirror the identity cannot work is a
// startup refusal naming the fix, the way the workspace store's is.
package factory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// logObjectStore is the seam the log mirror works through: fetch one
// kept log, replace it, and take a prefix out. newLogObjects resolves the
// real one; tests stand a map behind it.
type logObjectStore interface {
	// fetch reads one kept log; ok false where no mirror stands.
	fetch(ctx context.Context, key string) (string, bool, error)
	put(ctx context.Context, key, body string) error
	// deletePrefix takes every mirror standing under key.
	deletePrefix(ctx context.Context, key string) error
}

// newLogObjects opens the mirror and verifies it: the identity must be
// able to read, write and delete under the prefix, and the bucket must
// stand. A bucket it cannot work is a refusal naming the fix — the
// factory creates nothing. A test seam.
func openLogObjects(ctx context.Context, bucket, prefix string, verify bool) (logObjectStore, error) {
	ctx, cancel := factoryAWSOperationContext(ctx)
	defer cancel()
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return nil, err
	}
	normalizedPrefix, err := normalizeFactoryS3Prefix(prefix, DefaultLogPrefix)
	if err != nil {
		return nil, fmt.Errorf("invalid logs prefix %q: %v", prefix, err)
	}
	prefix = normalizedPrefix
	cfg, err := loadFactoryAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for the logs bucket %s: %v", bucket, err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	m := &s3LogStore{bucket: bucket, prefix: prefix, client: s3.NewFromConfig(cfg, func(o *s3.Options) {
		// An explicitly named endpoint — a local emulator, a MinIO, an
		// S3-shaped gateway — is addressed path-style: virtual-host style
		// would prepend the bucket to a host like `localhost` that
		// resolves to nothing off a workstation's wildcard DNS. Real AWS
		// names no base endpoint and is untouched.
		if cfg.BaseEndpoint != nil && *cfg.BaseEndpoint != "" {
			o.UsePathStyle = true
		}
	})}
	if verify {
		if err := m.verify(ctx); err != nil {
			return nil, err
		}
	}
	return m, nil
}

var newLogObjects = func(ctx context.Context, bucket, prefix string) (logObjectStore, error) {
	return openLogObjects(ctx, bucket, prefix, true)
}

// newLogObjectsReadOnly opens an object store for a supervisor that only
// needs to fetch a durable launch document. It deliberately does not perform
// the log mirror's write/delete probe.
var newLogObjectsReadOnly = func(ctx context.Context, bucket, prefix string) (logObjectStore, error) {
	return openLogObjects(ctx, bucket, prefix, false)
}

// newContextBundleObjects opens a write-only context bundle destination without
// the log mirror's read/write/delete probe. The dispatcher role is deliberately
// granted only s3:PutObject on attempt context bundles, so construction must not
// perform any other S3 operation. The recorded deployment region is carried in
// the context to avoid silently uploading to an ambient region.
var newContextBundleObjects = func(ctx context.Context, bucket, prefix, region string) (logObjectStore, error) {
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return nil, err
	}
	normalizedPrefix, err := normalizeFactoryS3Prefix(prefix, DefaultLogPrefix)
	if err != nil {
		return nil, fmt.Errorf("invalid context bundle prefix %q: %v", prefix, err)
	}
	cfg, err := loadFactoryAWSConfig(withAWSRegion(ctx, region))
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for the context bundle bucket %s: %v", bucket, err)
	}
	if cfg.Region == "" {
		cfg.Region = region
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	return &s3LogStore{bucket: bucket, prefix: normalizedPrefix, client: s3.NewFromConfig(cfg, func(o *s3.Options) {
		if cfg.BaseEndpoint != nil && *cfg.BaseEndpoint != "" {
			o.UsePathStyle = true
		}
	})}, nil
}

// VerifyHostedLogBucket checks an existing hosted log bucket with the
// supplied regional AWS configuration. It is used by deploy before an
// existing bucket is imported; a missing bucket remains a stack create case.
func VerifyHostedLogBucket(ctx context.Context, cfg aws.Config, bucket, prefix string) error {
	ctx, cancel := factoryAWSOperationContext(ctx)
	defer cancel()
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return err
	}
	normalizedPrefix, err := normalizeFactoryS3Prefix(prefix, DefaultLogPrefix)
	if err != nil {
		return fmt.Errorf("invalid logs prefix %q: %v", prefix, err)
	}
	store := &s3LogStore{bucket: bucket, prefix: normalizedPrefix, client: s3.NewFromConfig(cfg, func(o *s3.Options) {
		if cfg.BaseEndpoint != nil && *cfg.BaseEndpoint != "" {
			o.UsePathStyle = true
		}
	})}
	return store.verify(ctx)
}

const logProbeKey = ".spinloop-probe"

type s3LogStore struct {
	bucket string
	prefix string
	client *s3.Client
}

func (m *s3LogStore) keyChecked(k string) (string, error) {
	if err := validateFactoryS3Bucket(m.bucket); err != nil {
		return "", err
	}
	prefix := ""
	var err error
	if m.prefix != "" {
		prefix, err = normalizeFactoryS3Prefix(m.prefix, "")
		if err != nil {
			return "", fmt.Errorf("invalid logs prefix %q: %v", m.prefix, err)
		}
	}
	key, err := joinFactoryS3Key(prefix, k)
	if err != nil {
		return "", fmt.Errorf("invalid kept-log key %q: %v", k, err)
	}
	return key, nil
}

// key retains the small test/helper seam. Production paths use keyChecked so
// an unsafe key is returned as an error instead of reaching S3.
func (m *s3LogStore) key(k string) string {
	key, _ := m.keyChecked(k)
	return key
}

// logLocationObjectStore is implemented by stores that can read the exact
// durable location reported by a runtime, including when it differs from the
// attempt's original relative LogKey.
type logLocationObjectStore interface {
	fetchLocation(context.Context, string) (string, bool, error)
}

func (m *s3LogStore) fetch(ctx context.Context, k string) (string, bool, error) {
	key, err := m.keyChecked(k)
	if err != nil {
		return "", false, err
	}
	return m.fetchKey(ctx, key)
}

// locationKey validates an exact runtime log location against this store's
// bucket and configured prefix. It returns the key without adding the prefix a
// second time. Dot segments are refused rather than interpreted by a caller.
func (m *s3LogStore) locationKey(location string) (string, error) {
	return factoryLocationKey(location, m.bucket, m.prefix)
}

func (m *s3LogStore) validateLocation(location string) error {
	_, err := m.locationKey(location)
	return err
}

// fetchLocation reads an s3://bucket/key URI without adding the configured
// prefix a second time. It refuses a location in another bucket or outside the
// configured prefix rather than silently reading a different object.
func (m *s3LogStore) fetchLocation(ctx context.Context, location string) (string, bool, error) {
	key, err := m.locationKey(location)
	if err != nil {
		return "", false, err
	}
	return m.fetchKey(ctx, key)
}

// attemptObjectMetadata is the optional HeadObject evidence available from an
// object store. ETag and VersionId are returned when S3 supplies them; the
// completion contract does not require either field to be present.
type attemptObjectMetadata struct {
	ETag      string
	VersionID string
}

// attemptObjectHeadStore is implemented by stores that can verify an exact
// object before a workspace pointer is promoted. The location has already
// been validated against the workspace destination by the attempt store.
type attemptObjectHeadStore interface {
	headLocation(context.Context, string) (attemptObjectMetadata, bool, error)
}

func (m *s3LogStore) headLocation(ctx context.Context, location string) (attemptObjectMetadata, bool, error) {
	bucket, key, err := parseFactoryS3URI(location)
	if err != nil {
		return attemptObjectMetadata{}, false, err
	}
	out, err := m.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
	})
	if err != nil {
		if isS3Missing(err) {
			return attemptObjectMetadata{}, false, nil
		}
		return attemptObjectMetadata{}, false, fmt.Errorf("reading the staged object %s from bucket %s: %v", key, bucket, err)
	}
	if out == nil {
		return attemptObjectMetadata{}, false, fmt.Errorf("reading the staged object %s from bucket %s returned no response", key, bucket)
	}
	return attemptObjectMetadata{ETag: aws.ToString(out.ETag), VersionID: aws.ToString(out.VersionId)}, true, nil
}

func (m *s3LogStore) fetchKey(ctx context.Context, key string) (string, bool, error) {
	if err := validateFactoryS3Key(key); err != nil {
		return "", false, fmt.Errorf("invalid kept-log key %q: %v", key, err)
	}
	out, err := m.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(m.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isS3Missing(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("reading the kept log %s from bucket %s: %v", key, m.bucket, err)
	}
	defer out.Body.Close()
	const maxLogBytes = 64 << 20
	data, err := io.ReadAll(io.LimitReader(out.Body, maxLogBytes+1))
	if err != nil {
		return "", false, fmt.Errorf("reading the kept log %s from bucket %s: %v", key, m.bucket, err)
	}
	if len(data) > maxLogBytes {
		return "", false, fmt.Errorf("the kept log %s exceeds the %d-byte read limit", key, maxLogBytes)
	}
	return string(data), true, nil
}

func (m *s3LogStore) put(ctx context.Context, k, body string) error {
	key, err := m.keyChecked(k)
	if err != nil {
		return err
	}
	_, err = m.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(m.bucket),
		Key:    aws.String(key),
		Body:   strings.NewReader(body),
	})
	if err != nil {
		return fmt.Errorf("mirroring the kept log %s to bucket %s: %v", k, m.bucket, err)
	}
	return nil
}

func (m *s3LogStore) delete(ctx context.Context, key string) error {
	fullKey, err := m.keyChecked(key)
	if err != nil {
		return err
	}
	_, err = m.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(m.bucket),
		Key:    aws.String(fullKey),
	})
	if err != nil {
		return fmt.Errorf("removing the probe log %s from bucket %s: %v", key, m.bucket, err)
	}
	return nil
}

func (m *s3LogStore) deletePrefix(ctx context.Context, prefix string) error {
	if err := validateFactoryS3Bucket(m.bucket); err != nil {
		return err
	}
	fullPrefix, err := joinFactoryS3Prefix(m.prefix, prefix)
	if err != nil {
		return err
	}
	var cont *string
	for {
		out, err := m.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(m.bucket),
			Prefix:            aws.String(fullPrefix),
			ContinuationToken: cont,
		})
		if err != nil {
			return fmt.Errorf("listing the kept logs under %s in bucket %s: %v", prefix, m.bucket, err)
		}
		for _, o := range out.Contents {
			_, err := m.client.DeleteObject(ctx, &s3.DeleteObjectInput{
				Bucket: aws.String(m.bucket),
				Key:    o.Key,
			})
			if err != nil {
				return fmt.Errorf("removing the kept log %s from bucket %s: %v", aws.ToString(o.Key), m.bucket, err)
			}
		}
		if out.IsTruncated == nil || !*out.IsTruncated {
			return nil
		}
		cont = out.NextContinuationToken
	}
}

func (m *s3LogStore) deleteProbeBestEffort(ctx context.Context, key string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), factoryAWSOperationTimeout)
	defer cancel()
	_ = m.delete(cleanupCtx, key)
}

// verify asks the bucket, at startup, whether the run can work it: read,
// write, delete, under the prefix. The probe lands beside the logs and is
// gone again. The refusals tell the three faults apart — no bucket, no
// grant, no way to reach S3 from here — because only the first two are
// the operator's file or policy at fault.
func (m *s3LogStore) verify(ctx context.Context) error {
	probeID, err := newDurableAttemptID()
	if err != nil {
		return fmt.Errorf("naming the logs probe: %v", err)
	}
	probeKey := logProbeKey + "-" + probeID
	if err := m.put(ctx, probeKey, ""); err != nil {
		var ae smithy.APIError
		if errors.As(err, &ae) && (ae.ErrorCode() == "NoSuchBucket" || ae.ErrorCode() == "NotFound") {
			return fmt.Errorf("the logs bucket %q does not exist — stand it up (a lifecycle rule retiring old logs is the point of the mirror) or fix state.logs-bucket in factory.yaml; the factory never creates it: %v", m.bucket, err)
		}
		if errors.As(err, &ae) && (ae.ErrorCode() == "AccessDenied" || ae.ErrorCode() == "AccessDeniedException") {
			return fmt.Errorf("the logs bucket %q refuses writes: the factory's identity needs s3:PutObject on arn:aws:s3:::%s/%s/*: %v", m.bucket, m.bucket, m.prefix, err)
		}
		return fmt.Errorf("the logs bucket %q cannot be worked from this machine: check the run's AWS credentials and its route to S3, or fix state.logs-bucket in factory.yaml: %v", m.bucket, err)
	}
	if _, ok, err := m.fetch(ctx, probeKey); err != nil {
		m.deleteProbeBestEffort(ctx, probeKey)
		return fmt.Errorf("reading the logs probe: %v", err)
	} else if !ok {
		m.deleteProbeBestEffort(ctx, probeKey)
		return fmt.Errorf("reading the logs probe: the object was not visible after writing")
	}
	if err := m.delete(ctx, probeKey); err != nil {
		return err
	}
	return nil
}

func isS3Missing(err error) bool {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "NoSuchKey", "NotFound", "404":
			return true
		}
	}
	return false
}
