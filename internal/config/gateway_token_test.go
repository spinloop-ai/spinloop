package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGatewayTokenPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DirEnvVar, dir)
	got, err := GatewayTokenPath("gateway-localhost-4000")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "gateway-tokens", "gateway-localhost-4000")
	if got != want {
		t.Errorf("GatewayTokenPath = %q, want %q", got, want)
	}
}

func TestWriteGatewayToken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DirEnvVar, dir)
	if err := WriteGatewayToken("gateway-remote-llms", "sekret"); err != nil {
		t.Fatal(err)
	}
	path, err := GatewayTokenPath("gateway-remote-llms")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "sekret" {
		t.Errorf("token file contents = %q, want %q", data, "sekret")
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestWriteGatewayToken_EnforcesModeOnExistingFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DirEnvVar, dir)
	path, err := GatewayTokenPath("gateway-old")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteGatewayToken("gateway-old", "new"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("token file contents = %q, want %q", data, "new")
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestRemoveGatewayToken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(DirEnvVar, dir)
	// A key that never had a file — in a config directory whose token
	// directory was never created, the directory being made on write — removes
	// nothing and errors nothing.
	if err := RemoveGatewayToken("gateway-never"); err != nil {
		t.Errorf("RemoveGatewayToken with no token directory = %v, want nil", err)
	}
	if err := WriteGatewayToken("gateway-gone", "tok"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveGatewayToken("gateway-gone"); err != nil {
		t.Fatal(err)
	}
	path, err := GatewayTokenPath("gateway-gone")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("token file still exists after removal (stat err = %v)", err)
	}
}
