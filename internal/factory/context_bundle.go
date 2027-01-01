package factory

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	runtimecontract "github.com/spinloop-ai/spinloop/internal/runtime"
)

const contextBundleContractVersion = runtimecontract.ScaffoldContractVersion

// createContextBundle materialises a manifest in a temporary workspace and
// archives only that workspace. The materialiser has already rejected links
// and unsafe paths, so the archive has the same confinement contract.
func createContextBundle(manifest *ContextManifest) ([]byte, error) {
	// Validate before creating an archive or uploading any payload bytes. The
	// materialiser repeats this check at its own direct-launch boundary.
	if err := validateContextManifest(manifest); err != nil {
		return nil, err
	}
	if manifest == nil || len(manifest.Items) == 0 {
		return nil, nil
	}
	workspace, err := os.MkdirTemp("", "spinloop-context-bundle-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workspace)
	if err := materialiseContextFiles(workspace, manifest); err != nil {
		return nil, err
	}
	var compressed bytes.Buffer
	gzipWriter := gzip.NewWriter(&compressed)
	tarWriter := tar.NewWriter(gzipWriter)
	err = filepath.Walk(workspace, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported context bundle entry %s", path)
		}
		relative, err := filepath.Rel(workspace, path)
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(relative)
		header.ModTime = time.Time{}
		header.AccessTime = time.Time{}
		header.ChangeTime = time.Time{}
		header.Uid = 0
		header.Gid = 0
		header.Uname = ""
		header.Gname = ""
		if err := tarWriter.WriteHeader(header); err != nil {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tarWriter, file)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		return nil, err
	}

	// ContextManifestFile is archive-root protocol metadata, not workspace
	// content. Keep it out of the workspace tree so it cannot affect any item's
	// content identity; the runtime agent must consume and exclude this entry
	// when merging the bundle into an attempt workspace.
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding context bundle manifest: %w", err)
	}
	manifestData = append(manifestData, '\n')
	header := &tar.Header{
		Name: ContextManifestFile, Mode: 0o600, Size: int64(len(manifestData)),
		Typeflag: tar.TypeReg, ModTime: time.Time{}, AccessTime: time.Time{}, ChangeTime: time.Time{},
	}
	if err := tarWriter.WriteHeader(header); err != nil {
		return nil, err
	}
	if _, err := tarWriter.Write(manifestData); err != nil {
		return nil, err
	}
	if err := tarWriter.Close(); err != nil {
		return nil, err
	}
	if err := gzipWriter.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}
