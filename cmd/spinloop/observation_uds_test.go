//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func TestDirectObservationCommandsUnixSocket(t *testing.T) {
	endpoints := []struct {
		name string
		args func(string) []string
	}{
		{name: "unix authority", args: func(path string) []string { return []string{"--daemon", "unix://" + path} }},
		{name: "unix opaque", args: func(path string) []string { return []string{"--daemon", "unix:" + path} }},
		{name: "legacy socket flag", args: func(path string) []string { return []string{"--daemon-socket", path} }},
	}
	commands := []struct {
		name string
		run  func([]string) error
		want string
	}{
		{name: "logs", run: cmdLogs, want: "no engine log"},
		{name: "status", run: cmdStatus, want: "idle"},
		{name: "metrics", run: func(args []string) error {
			return cmdMetrics(append(append([]string{}, args...), "--format", "json"))
		}, want: `"state": "idle"`},
	}
	for _, endpoint := range endpoints {
		for _, command := range commands {
			t.Run(endpoint.name+"/"+command.name, func(t *testing.T) {
				t.Chdir(t.TempDir())
				t.Setenv(modelDaemonEnvVar, "")
				t.Setenv(modelDaemonSocketEnvVar, "")
				path := filepath.Join("socket", "api.sock")
				ln, err := daemon.ListenUnix(path, "")
				if err != nil {
					t.Fatal(err)
				}
				srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/engines" {
						http.NotFound(w, r)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprint(w, `{"instances":[]}`)
				})}
				go srv.Serve(ln)
				t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })

				out, err := captureObservationCommand(t, func() error {
					return command.run(endpoint.args(path))
				})
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out, command.want) {
					t.Fatalf("output = %q, want it to contain %q", out, command.want)
				}
			})
		}
	}
}

func TestDirectObservationUnixSocketMissingDoesNotUseTCP(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(modelDaemonEnvVar, "")
	t.Setenv(modelDaemonSocketEnvVar, "")
	out, err := captureObservationCommand(t, func() error {
		return cmdStatus([]string{"--daemon", "unix:socket/missing.sock"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "unreachable") || !strings.Contains(out, "no such file") {
		t.Fatalf("missing UDS output = %q, want the socket failure rather than a TCP fallback", out)
	}
}

func TestDirectObservationUnixSocketAuthentication(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(modelDaemonEnvVar, "")
	t.Setenv(modelDaemonSocketEnvVar, "")
	path := filepath.Join("socket", "api.sock")
	ln, err := daemon.ListenUnix(path, "secret")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"instances":[]}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	tokenFile := filepath.Join(t.TempDir(), "daemon-token")
	if err := os.WriteFile(tokenFile, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := captureObservationCommand(t, func() error {
		return cmdStatus([]string{"--daemon", "unix:" + path, "--api-token-file", tokenFile})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "idle") {
		t.Fatalf("authenticated UDS output = %q, want idle status", out)
	}
}
