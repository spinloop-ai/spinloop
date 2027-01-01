package harnesssrc

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/scaffoldcontract"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func stubHarnessTransport(t *testing.T, fn roundTripFunc) {
	t.Helper()
	original := harnessHTTPClient
	harnessHTTPClient = &http.Client{Transport: fn}
	t.Cleanup(func() { harnessHTTPClient = original })
}

func harnessArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func requiredHarnessFiles() map[string]string {
	files := make(map[string]string)
	for _, name := range ProductionFiles() {
		files["spinloop-main/harness/"+name] = "production asset"
	}
	files["spinloop-main/harness/package.json"] = fmt.Sprintf(`{"name":"spinloop-runtime","scaffoldContractVersion":%d}`, scaffoldcontract.Version)
	return files
}

func TestExtractHarnessAllowlistAndFixtureExclusion(t *testing.T) {
	files := requiredHarnessFiles()
	files["spinloop-main/README.md"] = "not part of the harness"
	files["spinloop-main/harness/README.md"] = "harness readme"
	files["spinloop-main/harness/src/__test__/api.test.ts"] = "test only"
	files["spinloop-main/harness/node_modules/dependency/index.js"] = "dependency"
	dest := t.TempDir()
	if err := Extract(bytes.NewReader(harnessArchive(t, files)), dest); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"package.json", "src/agent.ts", "src/main.ts"} {
		if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(name))); err != nil {
			t.Errorf("production file %s was not extracted: %v", name, err)
		}
	}
	for _, name := range []string{"src/__test__/api.test.ts", "node_modules/dependency/index.js"} {
		if _, err := os.Stat(filepath.Join(dest, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("non-production file %s was extracted", name)
		}
	}
	data, err := os.ReadFile(filepath.Join(dest, "README.md"))
	if err != nil {
		t.Fatalf("harness README was not extracted: %v", err)
	}
	if string(data) != "harness readme" {
		t.Error("repository README was extracted instead of the harness allowlist")
	}
}

func TestExtractHarnessRejectsTraversalAndLinks(t *testing.T) {
	t.Run("traversal", func(t *testing.T) {
		archive := harnessArchive(t, map[string]string{"spinloop-main/harness/../../evil": "bad"})
		if err := Extract(bytes.NewReader(archive), t.TempDir()); err == nil {
			t.Fatal("expected traversal to be refused")
		}
	})
	t.Run("link", func(t *testing.T) {
		var buffer bytes.Buffer
		gz := gzip.NewWriter(&buffer)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{Name: "spinloop-main/harness/src/agent.ts", Typeflag: tar.TypeSymlink, Linkname: "../../evil"}); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := Extract(bytes.NewReader(buffer.Bytes()), t.TempDir()); err == nil {
			t.Fatal("expected a linked production asset to be refused")
		}
	})
}

func TestDownloadHarnessUsesRefAndReusesCompleteCache(t *testing.T) {
	archive := harnessArchive(t, requiredHarnessFiles())
	requests := 0
	var gotURL string
	stubHarnessTransport(t, func(req *http.Request) (*http.Response, error) {
		requests++
		gotURL = req.URL.String()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archive)), Header: make(http.Header)}, nil
	})
	dest := filepath.Join(t.TempDir(), "cache")
	if err := Download(context.Background(), "v1.13.0", dest); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}
	if !strings.HasSuffix(gotURL, "/tar.gz/v1.13.0") {
		t.Fatalf("download URL = %q", gotURL)
	}
	if err := Download(context.Background(), "v1.13.0", dest); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("complete cache was downloaded again; requests = %d", requests)
	}
}

func TestDownloadHarnessHTTPErrorNamesRef(t *testing.T) {
	stubHarnessTransport(t, func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})
	err := Download(context.Background(), "v1.13.0", filepath.Join(t.TempDir(), "cache"))
	if err == nil || !strings.Contains(err.Error(), "v1.13.0") || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("error = %v", err)
	}
}

func TestDownloadRejectsInvalidManifest(t *testing.T) {
	files := requiredHarnessFiles()
	files["spinloop-main/harness/package.json"] = "not json"
	archive := harnessArchive(t, files)
	stubHarnessTransport(t, func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archive)), Header: make(http.Header)}, nil
	})
	err := Download(context.Background(), "v1.13.0", filepath.Join(t.TempDir(), "cache"))
	if err == nil || !strings.Contains(err.Error(), "package manifest") {
		t.Fatalf("invalid manifest error = %v", err)
	}
}

func TestValidateSourceRejectsInvalidCachedManifest(t *testing.T) {
	dest := t.TempDir()
	for _, name := range ProductionFiles() {
		path := filepath.Join(dest, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "production asset"
		if name == "package.json" {
			body = fmt.Sprintf(`{"name":"spinloop-runtime","scaffoldContractVersion":%d}`, scaffoldcontract.Version)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dest, "package.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if validateSource(dest) == nil {
		t.Fatal("invalid cached manifest was accepted")
	}
}

func TestDownloadRejectsIncompatibleManifest(t *testing.T) {
	files := requiredHarnessFiles()
	files["spinloop-main/harness/package.json"] = fmt.Sprintf(`{"name":"spinloop-runtime","scaffoldContractVersion":%d}`, scaffoldcontract.Version+1)
	archive := harnessArchive(t, files)
	stubHarnessTransport(t, func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archive)), Header: make(http.Header)}, nil
	})
	err := Download(context.Background(), "v1.13.0", filepath.Join(t.TempDir(), "cache"))
	if err == nil || !strings.Contains(err.Error(), "contract") {
		t.Fatalf("incompatible manifest error = %v", err)
	}
}

func TestDownloadRejectsEmptyProductionAsset(t *testing.T) {
	files := requiredHarnessFiles()
	files["spinloop-main/harness/src/agent.ts"] = ""
	archive := harnessArchive(t, files)
	stubHarnessTransport(t, func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archive)), Header: make(http.Header)}, nil
	})
	err := Download(context.Background(), "v1.13.0", filepath.Join(t.TempDir(), "cache"))
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty asset error = %v", err)
	}
}

func TestDownloadEscapesRefSegments(t *testing.T) {
	archive := harnessArchive(t, requiredHarnessFiles())
	var gotURL string
	stubHarnessTransport(t, func(req *http.Request) (*http.Response, error) {
		gotURL = req.URL.String()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archive)), Header: make(http.Header)}, nil
	})
	if err := Download(context.Background(), "feature/%2Fharness", filepath.Join(t.TempDir(), "cache")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(gotURL, "/tar.gz/feature/%252Fharness") {
		t.Fatalf("download URL = %q", gotURL)
	}
}

func TestSourceDirUsesCaseSafeDistinctCacheKeys(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	root, err := SourceRoot()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(root) != "harness" {
		t.Fatalf("source root = %q", root)
	}
	dir, err := SourceDir("feature/harness")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, sourceCacheKey("feature/harness")); dir != want {
		t.Fatalf("SourceDir = %q, want %q", dir, want)
	}
	lower, err := SourceDir("main")
	if err != nil {
		t.Fatal(err)
	}
	upper, err := SourceDir("MAIN")
	if err != nil {
		t.Fatal(err)
	}
	if lower == upper {
		t.Fatal("refs that differ only by case share a cache directory")
	}
	if _, err := SourceDir("../escape"); err == nil {
		t.Fatal("expected an escaping ref to be refused")
	}
}
