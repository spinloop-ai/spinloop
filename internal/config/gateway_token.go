package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// tokenDir is the subdirectory of spinloop's config directory holding the
// managed gateway token files — one per gateway provider key, each holding
// that gateway's bearer token and nothing else.
const tokenDir = "gateway-tokens"

// GatewayTokenPath returns the location of the managed token file for a
// gateway provider key: <config-dir>/gateway-tokens/<key>. It fails only when
// Dir cannot resolve the config directory.
func GatewayTokenPath(key string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, tokenDir, key), nil
}

// WriteGatewayToken writes a gateway's bearer token to the managed token file
// for key, owner-only (0600), the token as the only contents — no trailing
// newline, so a config loader substituting the file's contents reads the token
// verbatim. The permissions are enforced even when the file already existed
// with looser ones, the way the harness configs' are.
func WriteGatewayToken(key, token string) error {
	path, err := GatewayTokenPath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating the gateway token directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		return fmt.Errorf("writing the gateway token file: %w", err)
	}
	return os.Chmod(path, 0o600)
}

// RemoveGatewayToken removes the managed token file for key. A missing file —
// or a path whose parent directory was never created, the directory being made
// on write — is not an error: the file's life is the provider block referencing
// it, and a block removed before its file (or a key that never had one) has
// nothing left to take away.
func RemoveGatewayToken(key string) error {
	path, err := GatewayTokenPath(key)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(path); statErr != nil {
		return nil
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("removing the gateway token file: %w", err)
	}
	return nil
}
