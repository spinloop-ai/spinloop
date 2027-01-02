// Package harnesssrc retrieves the production Node.js harness from the
// spinloop repository. It keeps source retrieval separate from scaffold
// writing so deployment can fetch before making any AWS changes.
package harnesssrc

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/scaffoldcontract"
)

const repositoryArchive = "https://codeload.github.com/spinloop-ai/spinloop/tar.gz/"

var productionFileSet = map[string]struct{}{
	"main.ts":                              {},
	"package.json":                         {},
	"tsconfig.json":                        {},
	"gitignore":                            {},
	"README.md":                            {},
	"src/types.ts":                         {},
	"src/config.ts":                        {},
	"src/invocation.ts":                    {},
	"src/keys.ts":                          {},
	"src/signal.ts":                        {},
	"src/workspace.ts":                     {},
	"src/agent.ts":                         {},
	"src/completion.ts":                    {},
	"src/main.ts":                          {},
	"src/model/load.ts":                    {},
	"src/domain/attempt.ts":                {},
	"src/domain/active-attempts.ts":        {},
	"src/domain/signals.ts":                {},
	"src/application/ports.ts":             {},
	"src/application/attempt-delivery.ts":  {},
	"src/application/attempt-execution.ts": {},
	"src/infrastructure/http/invocation-schema.ts": {},
	"src/infrastructure/http/server.ts":            {},
}

var harnessHTTPClient = &http.Client{Timeout: 2 * time.Minute}

// ProductionFiles returns the scaffold assets that may be read from a
// downloaded harness or embedded for local tests. Test fixtures are never in
// this list.
func ProductionFiles() []string {
	files := make([]string, 0, len(productionFileSet))
	for file := range productionFileSet {
		files = append(files, file)
	}
	sort.Strings(files)
	return files
}

// SourceRoot returns the machine-local, ref-keyed harness cache root.
func SourceRoot() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "harness"), nil
}

// SourceDir returns the cache directory for ref. The ref is hashed so distinct
// refs cannot alias on case-insensitive filesystems or escape the cache root.
func SourceDir(ref string) (string, error) {
	if err := validateRef(ref); err != nil {
		return "", err
	}
	root, err := SourceRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, sourceCacheKey(ref)), nil
}

func sourceCacheKey(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return hex.EncodeToString(sum[:])
}

func validateRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "/") || strings.ContainsAny(ref, "?#\\\x00\r\n") {
		return fmt.Errorf("invalid harness source ref %q", ref)
	}
	for _, segment := range strings.Split(ref, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("invalid harness source ref %q", ref)
		}
	}
	return nil
}

func harnessArchiveURL(ref string) string {
	segments := strings.Split(ref, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	return repositoryArchive + strings.Join(segments, "/")
}

// Download fetches the production harness at ref into destDir. A complete
// cache is reused; an incomplete cache is replaced only after a complete
// archive has been extracted and validated.
func Download(ctx context.Context, ref, destDir string) error {
	if err := validateRef(ref); err != nil {
		return err
	}
	if destDir == "" || filepath.Clean(destDir) == string(filepath.Separator) {
		return fmt.Errorf("invalid harness cache destination %q", destDir)
	}
	if sourceComplete(destDir) {
		return nil
	}
	parent := filepath.Dir(destDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("creating harness cache parent: %w", err)
	}
	temporary, err := os.MkdirTemp(parent, ".harness-download-")
	if err != nil {
		return fmt.Errorf("creating temporary harness cache: %w", err)
	}
	defer os.RemoveAll(temporary)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, harnessArchiveURL(ref), nil)
	if err != nil {
		return fmt.Errorf("creating harness source request at %s: %w", ref, err)
	}
	resp, err := harnessHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("downloading harness sources at %s: %w", ref, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading harness sources at %s: HTTP %d", ref, resp.StatusCode)
	}
	if err := Extract(resp.Body, temporary); err != nil {
		return fmt.Errorf("extracting harness sources at %s: %w", ref, err)
	}
	if err := validateSource(temporary); err != nil {
		return fmt.Errorf("validating harness sources at %s: %w", ref, err)
	}
	if err := os.RemoveAll(destDir); err != nil {
		return fmt.Errorf("replacing incomplete harness cache: %w", err)
	}
	if err := os.Rename(temporary, destDir); err != nil {
		return fmt.Errorf("installing harness cache: %w", err)
	}
	return nil
}

func sourceComplete(dir string) bool {
	return validateSource(dir) == nil
}

func validateSource(dir string) error {
	for _, name := range ProductionFiles() {
		filePath := filepath.Join(dir, filepath.FromSlash(name))
		info, err := os.Lstat(filePath)
		if err != nil {
			return fmt.Errorf("required file %s is missing: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("required file %s is not a regular file", name)
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return fmt.Errorf("reading required file %s: %w", name, err)
		}
		if strings.TrimSpace(string(data)) == "" {
			return fmt.Errorf("required file %s is empty", name)
		}
	}
	return validatePackageManifest(dir)
}

func validatePackageManifest(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return fmt.Errorf("reading package manifest: %w", err)
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("parsing package manifest: %w", err)
	}
	if manifest == nil {
		return fmt.Errorf("parsing package manifest: expected a JSON object")
	}
	var name string
	if err := json.Unmarshal(manifest["name"], &name); err != nil || name == "" {
		return fmt.Errorf("package manifest has no valid name")
	}
	var contract int
	if err := json.Unmarshal(manifest["scaffoldContractVersion"], &contract); err != nil || contract <= 0 {
		return fmt.Errorf("package manifest has no valid scaffoldContractVersion")
	}
	if contract != scaffoldcontract.Version {
		return fmt.Errorf("package manifest scaffold contract %d does not match required contract %d", contract, scaffoldcontract.Version)
	}
	return nil
}

// Extract reads a GitHub source archive and writes only allowlisted files
// beneath the harness/ subtree. Archive paths are validated before filtering,
// so traversal cannot be hidden in a skipped entry.
func Extract(r io.Reader, destDir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("reading harness source archive: %w", err)
	}
	defer gz.Close()
	cleanDest := filepath.Clean(destDir)
	if err := os.MkdirAll(cleanDest, 0o755); err != nil {
		return fmt.Errorf("creating harness extraction directory: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading harness source archive: %w", err)
		}
		rel, inHarness, err := harnessArchivePath(hdr.Name)
		if err != nil {
			return err
		}
		if !inHarness || rel == "" {
			continue
		}
		if _, allowed := productionFileSet[rel]; !allowed {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg, tar.TypeRegA:
		default:
			return fmt.Errorf("harness archive entry %q is not a regular file", hdr.Name)
		}
		target := filepath.Join(cleanDest, filepath.FromSlash(rel))
		if target != cleanDest && !strings.HasPrefix(target, cleanDest+string(os.PathSeparator)) {
			return fmt.Errorf("unsafe path in harness archive: %q", hdr.Name)
		}
		if info, err := os.Lstat(target); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("harness archive target %q is not a regular file", rel)
		} else if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("checking harness archive target %q: %w", rel, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("creating harness asset directory: %w", err)
		}
		file, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("writing harness asset %s: %w", rel, err)
		}
		_, copyErr := io.Copy(file, tr)
		closeErr := file.Close()
		if copyErr != nil {
			return fmt.Errorf("writing harness asset %s: %w", rel, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("writing harness asset %s: %w", rel, closeErr)
		}
	}
}

// harnessArchivePath strips GitHub's top-level repository directory and
// returns a harness-relative path. It rejects traversal even in entries that
// would otherwise be ignored.
func harnessArchivePath(name string) (rel string, inHarness bool, err error) {
	raw := strings.TrimSuffix(name, "/")
	if raw == "" || strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") {
		return "", false, fmt.Errorf("unsafe path in harness archive: %q", name)
	}
	clean := path.Clean(raw)
	if clean != raw || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false, fmt.Errorf("unsafe path in harness archive: %q", name)
	}
	slash := strings.IndexByte(clean, '/')
	if slash < 0 {
		return "", false, nil
	}
	rel = clean[slash+1:]
	if rel == "harness" {
		return "", true, nil
	}
	if !strings.HasPrefix(rel, "harness/") {
		return "", false, nil
	}
	rel = strings.TrimPrefix(rel, "harness/")
	if rel == "" || rel == ".." || strings.HasPrefix(rel, "../") || path.IsAbs(rel) {
		return "", false, fmt.Errorf("unsafe path in harness archive: %q", name)
	}
	return rel, true, nil
}
