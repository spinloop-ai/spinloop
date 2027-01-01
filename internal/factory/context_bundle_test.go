package factory

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestContextBundleContainsRootManifestMetadata(t *testing.T) {
	manifest := contextDispatchManifest(t)
	bundle, err := createContextBundle(manifest)
	if err != nil {
		t.Fatal(err)
	}
	gzipReader, err := gzip.NewReader(bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	defer gzipReader.Close()
	tarReader := tar.NewReader(gzipReader)
	metadata := 0
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == ContextManifestFile {
			metadata++
			data, err := io.ReadAll(tarReader)
			if err != nil {
				t.Fatal(err)
			}
			var got ContextManifest
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if !sameContextManifest(&got, manifest) || got.Hash != manifest.Hash {
				t.Fatalf("bundle metadata = %#v, want %#v", got, manifest)
			}
			if !strings.Contains(string(data), `"hash"`) {
				t.Fatal("bundle metadata omitted the manifest hash")
			}
			continue
		}
		if strings.HasSuffix(header.Name, "/"+ContextManifestFile) {
			t.Fatalf("manifest metadata was written as workspace content: %s", header.Name)
		}
	}
	if metadata != 1 {
		t.Fatalf("root manifest metadata entries = %d, want 1", metadata)
	}
}

func TestContextBundleRejectsInvalidManifestBeforeArchiving(t *testing.T) {
	manifest := NewContextManifest([]ContextItem{contextTestResolvedItem("repo", ContextRepoKind)})
	manifest.Hash = ""
	if _, err := createContextBundle(manifest); err == nil {
		t.Fatal("bundle accepted a durable manifest with an empty hash")
	}
}
