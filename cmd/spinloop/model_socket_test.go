//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func TestModelStatusCommandUnixSocket(t *testing.T) {
	tests := []struct {
		name string
		args func(string) []string
	}{
		{name: "unix authority URL", args: func(path string) []string {
			return []string{"--daemon", "unix://" + path}
		}},
		{name: "unix opaque URL", args: func(path string) []string {
			return []string{"--daemon", "unix:" + path}
		}},
		{name: "legacy socket flag", args: func(path string) []string {
			return []string{"--daemon-socket", path}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			path := filepath.Join("socket", "api.sock")
			ln, err := daemon.ListenUnix(path, "")
			if err != nil {
				t.Fatal(err)
			}
			auth := make(chan string, 1)
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auth <- r.Header.Get("Authorization")
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"instances":[]}`)
			})}
			go srv.Serve(ln)
			t.Cleanup(func() { srv.Close(); ln.Close() })

			t.Setenv(modelDaemonEnvVar, "")
			t.Setenv(modelDaemonSocketEnvVar, "")
			t.Setenv("SPINLOOP_API_TOKEN", "ambient-canary")
			stdout, _, err := runModelCommandForTest(t, modelStatusCmd(), tt.args(path), "")
			if err != nil {
				t.Fatalf("model status over UDS: %v", err)
			}
			if !strings.Contains(stdout, `"instances"`) {
				t.Fatalf("model status stdout = %q, want daemon JSON", stdout)
			}
			if got := <-auth; got != "" {
				t.Fatalf("ambient token was sent implicitly: %q", got)
			}
		})
	}
}
