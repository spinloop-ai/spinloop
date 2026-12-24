package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestModelStatusCommand(t *testing.T) {
	paths := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		switch r.URL.Path {
		case "/v1/engines":
			fmt.Fprint(w, "{\"instances\":[{\"instanceId\":\"engine-1\",\"state\":\"running\"}]}\n")
		case "/v1/engines/engine-1":
			fmt.Fprint(w, "{\"instanceId\":\"engine-1\",\"state\":\"running\"}\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	stdout, stderr, err := runModelCommandForTest(t, modelStatusCmd(), []string{"--daemon", server.URL}, "")
	if err != nil {
		t.Fatalf("model status: %v", err)
	}
	if !strings.Contains(stdout, `"instances"`) || !strings.Contains(stderr, "reading model instances") {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
	if got := <-paths; got != "/v1/engines" {
		t.Errorf("list path = %q", got)
	}

	stdout, _, err = runModelCommandForTest(t, modelStatusCmd(), []string{"--daemon", server.URL, "--instance-id", "engine-1"}, "")
	if err != nil {
		t.Fatalf("model status instance: %v", err)
	}
	if !strings.Contains(stdout, `"instanceId":"engine-1"`) {
		t.Errorf("instance stdout = %q", stdout)
	}
	if got := <-paths; got != "/v1/engines/engine-1" {
		t.Errorf("instance path = %q", got)
	}
}

func TestModelStatusRejectsInvalidTargetsAndResponses(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "{\"instanceId\":\"other\",\"state\":\"running\"}\n")
	}))
	defer server.Close()

	for _, args := range [][]string{
		{"--instance-id", " "},
		{"--instance-id", "one", "--instance-id", "two"},
	} {
		args = append([]string{"--daemon", server.URL}, args...)
		if _, _, err := runModelCommandForTest(t, modelStatusCmd(), args, ""); err == nil {
			t.Fatalf("invalid status target accepted: %v", args)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid status targets sent %d requests", hits.Load())
	}

	if _, _, err := runModelCommandForTest(t, modelStatusCmd(), []string{"--daemon", server.URL, "--instance-id", "engine-1"}, ""); err == nil {
		t.Fatal("mismatched instance response was accepted")
	}
}

func TestModelLsCommand(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("SPINLOOP_CONFIG_DIR", configDir)
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(`{"aliases":{"local-only":"/tmp/local"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/aliases" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "{\"aliases\":[{\"alias\":\"friendly\",\"sourceKind\":\"local\",\"provider\":\"llamacpp\",\"model\":\"org/model\"}]}\n")
	}))
	defer server.Close()

	stdout, stderr, err := runModelCommandForTest(t, modelLsCmd(), []string{"--daemon", server.URL}, "")
	if err != nil {
		t.Fatalf("model ls: %v", err)
	}
	if !strings.Contains(stdout, `"alias":"friendly"`) || strings.Contains(stdout, "local-only") {
		t.Errorf("alias stdout = %q", stdout)
	}
	if !strings.Contains(stderr, "listing daemon model aliases") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestModelLsRejectsUnsafeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{\"aliases\":[{\"alias\":\"friendly\",\"apiKey\":\"secret-canary\"}]}\n")
	}))
	defer server.Close()
	stdout, _, err := runModelCommandForTest(t, modelLsCmd(), []string{"--daemon", server.URL}, "")
	if err == nil || stdout != "" || strings.Contains(err.Error(), "secret-canary") {
		t.Fatalf("unsafe alias response: stdout %q, error %v", stdout, err)
	}
}
