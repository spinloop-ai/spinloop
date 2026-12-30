// Package workspace is the durable per-item workspace beneath every
// dispatch backend: a step attempt works a scratch copy mirrored exactly
// from the store at attempt start, and a successful attempt syncs the
// scratch back exactly. A failed, stopped or interrupted attempt leaves
// the store untouched, and the retry mirrors clean. Two implementations
// stand behind the one interface: a directory on the factory host, and a
// snapshot object per item in an S3 bucket.
package workspace

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// DefaultPrefix is the key prefix the S3 store puts its snapshots under
// when factory.yaml names none, and DefaultStore is the store the run
// gets when factory.yaml carries no workspace section at all.
const (
	DefaultPrefix = "workspaces"
	DefaultStore  = "local"
)

// DefaultExcludes are the name patterns the S3 snapshot omits when
// factory.yaml names none: dependency trees an agent can rebuild but no
// step should pay to carry. Git history is not excluded — it is workspace
// state a step may need to see.
var DefaultExcludes = []string{"node_modules", ".venv"}

// presignTTL is the life of a presigned URL the S3 store mints: long
// enough for one sync of a code-sized workspace, short enough that a
// leaked URL expires before anyone notices it leaked.
const presignTTL = 5 * time.Minute

// Scope identifies one item's workspace to a store: the id, which keys
// the S3 snapshot, and the item's resolved directory on the factory host,
// which is where the local store lives.
type Scope struct {
	ID  string
	Dir string
}

// Store is the item's durable workspace: the state that survives an
// attempt. MirrorIn replaces the scratch with an exact copy of the store
// — an empty scratch where the store holds no snapshot yet — and returns
// the bytes it moved. SyncBack replaces the store with an exact copy of
// the scratch, deletions included. HasSnapshot reports whether the store
// holds a snapshot at all: false says this attempt is the item's first
// durable one, and whatever stands around is not workspace state.
type Store interface {
	HasSnapshot(ctx context.Context, s Scope) (bool, error)
	MirrorIn(ctx context.Context, s Scope, scratch string) (int64, error)
	SyncBack(ctx context.Context, s Scope, scratch string) (int64, error)
}

// Config is the resolved workspace section of factory.yaml: the store
// kind, and the S3 store's bucket, prefix and excludes. Callers resolve
// the defaults; New refuses what no default can fix.
type Config struct {
	Store    string
	Bucket   string
	Prefix   string
	Excludes []string
	// Region pins the S3 client when the deployment selects a non-ambient
	// region. Empty retains the standard AWS credential chain.
	Region string
}

// New builds the store the config names: a LocalStore in the item's own
// directory, or an S3Store holding one snapshot per item in the bucket.
// An empty Store is a local one; an S3 store without a bucket is a
// config error naming the field that fixes it.
func New(cfg Config) (Store, error) {
	switch cfg.Store {
	case "", "local":
		return &LocalStore{}, nil
	case "s3":
		if cfg.Bucket == "" {
			return nil, fmt.Errorf("the workspace store is s3 but names no bucket: set workspace.bucket in factory.yaml")
		}
		prefix := cfg.Prefix
		if prefix == "" {
			prefix = DefaultPrefix
		}
		excludes := cfg.Excludes
		if excludes == nil {
			excludes = DefaultExcludes
		}
		if cfg.Region != "" {
			return NewS3WithRegion(cfg.Bucket, prefix, excludes, cfg.Region), nil
		}
		return NewS3(cfg.Bucket, prefix, excludes), nil
	default:
		return nil, fmt.Errorf("the workspace store %q is unknown: workspace.store is local or s3", cfg.Store)
	}
}

// FormatBytes renders a byte count the way the item's log notes it: the
// count itself when it is small, a one-decimal human size when it is not.
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	f := float64(n)
	for _, u := range units {
		f /= unit
		if f < unit || u == units[len(units)-1] {
			return fmt.Sprintf("%.1f %s", f, u)
		}
	}
	return fmt.Sprintf("%d B", n)
}

// token matches one whitespace-delimited word of a command or error
// line; loneParam matches a signing parameter standing inside one.
var (
	token     = regexp.MustCompile(`\S+`)
	loneParam = regexp.MustCompile(`[?&]?(X-Amz-[A-Za-z-]+|Signature|sig|token)=[^\s'"<>|&]+`)
)

// MaskURLs erases presigned URLs and their signatures from text: the
// command that failed may be quoted in the item's log, and the URL it
// carries is a credential while its TTL stands.
func MaskURLs(text string) string {
	if !strings.Contains(text, "X-Amz-") && !strings.Contains(text, "Signature=") {
		return text
	}
	return token.ReplaceAllStringFunc(text, func(tok string) string {
		if strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") {
			if strings.Contains(tok, "X-Amz-") || strings.Contains(tok, "Signature=") {
				if i := strings.Index(tok, "?"); i >= 0 {
					tok = tok[:i]
				}
				return tok + "/[presigned]"
			}
			return tok // an ordinary URL is not a secret
		}
		return loneParam.ReplaceAllString(tok, "[masked]")
	})
}
