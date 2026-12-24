package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModelTokenSources(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "daemon-token")
	if err := os.WriteFile(file, []byte("  file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := modelToken(file, "")
	if err != nil || token != "file-token" {
		t.Fatalf("file token = %q, %v", token, err)
	}

	t.Setenv("MODEL_DAEMON_TOKEN", "env-token")
	token, err = modelToken("", "MODEL_DAEMON_TOKEN")
	if err != nil || token != "env-token" {
		t.Fatalf("environment token = %q, %v", token, err)
	}

	t.Setenv("SPINLOOP_API_TOKEN", "ambient-token")
	token, err = modelToken("", "")
	if err != nil || token != "" {
		t.Fatalf("ambient token was used implicitly: %q, %v", token, err)
	}

	if _, err := modelToken("", "BAD-NAME"); err == nil {
		t.Fatal("invalid token environment name was accepted")
	}
	if _, err := modelToken(file, "MODEL_DAEMON_TOKEN"); err == nil {
		t.Fatal("conflicting token sources were accepted")
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := modelToken(file, ""); err == nil {
		t.Fatal("empty token file was accepted")
	}
	t.Setenv("MODEL_DAEMON_TOKEN", "")
	if _, err := modelToken("", "MODEL_DAEMON_TOKEN"); err == nil {
		t.Fatal("empty token environment variable was accepted")
	}
}

func TestModelClientConfigReadsTokenFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "daemon-token")
	if err := os.WriteFile(file, []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := modelStopCmd()
	if err := c.Flags().Set("daemon", "https://example.com"); err != nil {
		t.Fatal(err)
	}
	resolve(c)
	_, token, err := modelClientConfig(c, file, "")
	if err != nil || token != "file-token" {
		t.Fatalf("file token config = %q, %v", token, err)
	}
}

func TestModelClientConfigAuthentication(t *testing.T) {
	t.Setenv(modelDaemonEnvVar, "")
	t.Setenv("SPINLOOP_API_TOKEN", "ambient-token")

	remote := modelStopCmd()
	if err := remote.Flags().Set("daemon", "https://example.com"); err != nil {
		t.Fatal(err)
	}
	resolve(remote)
	if _, _, err := modelClientConfig(remote, "", ""); err == nil {
		t.Fatal("remote daemon without an explicit token was accepted")
	}

	t.Setenv("MODEL_DAEMON_TOKEN", "explicit-token")
	remoteWithToken := modelStopCmd()
	if err := remoteWithToken.Flags().Set("daemon", "https://example.com"); err != nil {
		t.Fatal(err)
	}
	if err := remoteWithToken.Flags().Set("token-env", "MODEL_DAEMON_TOKEN"); err != nil {
		t.Fatal(err)
	}
	resolve(remoteWithToken)
	_, token, err := modelClientConfig(remoteWithToken, "", "MODEL_DAEMON_TOKEN")
	if err != nil || token != "explicit-token" {
		t.Fatalf("remote token config = %q, %v", token, err)
	}

	loopback := modelStopCmd()
	if err := loopback.Flags().Set("daemon", "http://127.0.0.1:4242"); err != nil {
		t.Fatal(err)
	}
	resolve(loopback)
	_, token, err = modelClientConfig(loopback, "", "")
	if err != nil || token != "" {
		t.Fatalf("tokenless loopback config = %q, %v", token, err)
	}
}
