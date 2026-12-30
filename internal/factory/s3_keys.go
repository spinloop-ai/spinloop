package factory

import (
	"fmt"
	"strings"

	runtimecontract "github.com/spinloop-ai/spinloop/internal/runtime"
)

// The factory and the generated runtime deliberately share the runtime's S3
// key rules. S3 keys are not filesystem paths: in particular, dot segments and
// encoded separators must be rejected rather than normalized by one caller and
// interpreted differently by another.
func normalizeFactoryS3Prefix(prefix, fallback string) (string, error) {
	return runtimecontract.NormalizeS3Prefix(prefix, fallback)
}

func joinFactoryS3Key(prefix, relative string) (string, error) {
	return runtimecontract.JoinS3Key(prefix, relative)
}

func validateFactoryS3Key(key string) error {
	return runtimecontract.ValidateS3Key(key)
}

func validateFactoryS3Bucket(bucket string) error {
	if bucket == "" || bucket == "." || bucket == ".." || strings.ContainsAny(bucket, "/\\?#:\x00\r\n\t ") {
		return fmt.Errorf("the S3 bucket %q is invalid", bucket)
	}
	for _, char := range bucket {
		if char < 0x20 || char == 0x7f {
			return fmt.Errorf("the S3 bucket %q contains a control character", bucket)
		}
	}
	return nil
}

// parseFactoryS3URI splits an exact S3 location without applying a prefix or
// accepting a different bucket. Callers apply their destination policy before
// using the returned key.
func parseFactoryS3URI(location string) (string, string, error) {
	if !strings.HasPrefix(location, "s3://") {
		return "", "", fmt.Errorf("the S3 location %q is not an S3 URI", location)
	}
	bucket, key, found := strings.Cut(strings.TrimPrefix(location, "s3://"), "/")
	if !found || bucket == "" || key == "" {
		return "", "", fmt.Errorf("the S3 location %q has no object key", location)
	}
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return "", "", fmt.Errorf("the S3 location %q is invalid: %v", location, err)
	}
	if err := validateFactoryS3Key(key); err != nil {
		return "", "", fmt.Errorf("the S3 location %q is unsafe: %v", location, err)
	}
	return bucket, key, nil
}

// factoryLocationKey validates a full location against one configured
// destination and returns its full object key. A relative key is never
// accepted here: the runtime records the complete s3://bucket/key location.
func factoryLocationKey(location, bucket, prefix string) (string, error) {
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return "", err
	}
	locationBucket, key, err := parseFactoryS3URI(location)
	if err != nil {
		return "", err
	}
	if locationBucket != bucket {
		return "", fmt.Errorf("the S3 location %q is outside bucket %s", location, bucket)
	}
	normalizedPrefix := ""
	if prefix != "" {
		normalizedPrefix, err = normalizeFactoryS3Prefix(prefix, "")
		if err != nil {
			return "", fmt.Errorf("invalid configured S3 prefix %q: %v", prefix, err)
		}
	}
	if normalizedPrefix != "" && !strings.HasPrefix(key, normalizedPrefix+"/") {
		return "", fmt.Errorf("the S3 location %q is outside prefix %s", location, prefix)
	}
	return key, nil
}

// joinFactoryS3Prefix is the prefix counterpart of joinFactoryS3Key. Log
// cleanup deliberately names prefixes such as "item/", which are not object
// keys and therefore may end in one slash. Dot segments and encoded separators
// are still refused; no caller may turn one into a different S3 prefix.
func joinFactoryS3Prefix(prefix, relative string) (string, error) {
	normalizedPrefix := ""
	var err error
	if prefix != "" {
		normalizedPrefix, err = normalizeFactoryS3Prefix(prefix, "")
		if err != nil {
			return "", fmt.Errorf("invalid configured S3 prefix %q: %v", prefix, err)
		}
	}
	if relative == "" {
		if normalizedPrefix == "" {
			return "", nil
		}
		return normalizedPrefix + "/", nil
	}
	trailingSlash := strings.HasSuffix(relative, "/")
	base := strings.TrimSuffix(relative, "/")
	if base == "" {
		return "", fmt.Errorf("the S3 prefix %q is unsafe", relative)
	}
	if err := validateFactoryS3Key(base); err != nil {
		return "", fmt.Errorf("invalid S3 prefix %q: %v", relative, err)
	}
	key, err := joinFactoryS3Key(normalizedPrefix, base)
	if err != nil {
		return "", err
	}
	if trailingSlash {
		key += "/"
	}
	return key, nil
}
