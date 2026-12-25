//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/daemontransport"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/modelclient"
)

func TestUDSDaemonClientsIntegration(t *testing.T) {
	tests := []struct {
		name       string
		token      string
		args       func(string) []string
		useDefault bool
	}{
		{name: "private tokenless", args: func(string) []string { return []string{"--api-socket"} }, useDefault: true},
		{name: "configured bearer", token: "tok", args: func(path string) []string { return []string{"--api-socket", path} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", "xdg-config")
			t.Setenv("SPINLOOP_CONFIG_DIR", "")
			t.Setenv(daemon.TokenEnvVar, tt.token)
			socketPath := filepath.Join("socket", "api.sock")
			if tt.useDefault {
				socketPath = filepath.Join("xdg-config", "spinloop", "daemon", "spinloop.sock")
			}

			waitAddr := apiAddrFromStderr(t)
			done := make(chan error, 1)
			go func() { done <- cmdDaemon(tt.args(socketPath)) }()
			if got := waitAddr(); got != socketPath {
				interruptSelf(t)
				t.Fatalf("daemon socket = %q, want %q", got, socketPath)
			}

			model := modelclient.Client{Socket: socketPath, Token: tt.token}
			if _, err := model.Status(context.Background(), ""); err != nil {
				interruptSelf(t)
				t.Fatalf("modelclient over UDS: %v", err)
			}
			fleetClient := fleet.Client{BaseURL: daemontransport.LogicalBaseURL, Socket: socketPath, Token: tt.token}
			if _, err := fleetClient.ListInstances(context.Background()); err != nil {
				interruptSelf(t)
				t.Fatalf("fleet client over UDS: %v", err)
			}

			if tt.token != "" {
				missingModel := modelclient.Client{Socket: socketPath}
				if _, err := missingModel.Status(context.Background(), ""); err == nil {
					interruptSelf(t)
					t.Fatal("modelclient accepted a missing bearer token")
				}
				missingFleet := fleet.Client{BaseURL: daemontransport.LogicalBaseURL, Socket: socketPath}
				if _, err := missingFleet.ListInstances(context.Background()); err == nil {
					interruptSelf(t)
					t.Fatal("fleet client accepted a missing bearer token")
				}
			}

			interruptSelf(t)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("daemon exited with %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("daemon did not exit on SIGINT")
			}

			if tt.token == "" {
				if _, err := model.Status(context.Background(), ""); err == nil {
					t.Fatal("modelclient accepted a missing socket after shutdown")
				}
				if _, err := fleetClient.ListInstances(context.Background()); err == nil {
					t.Fatal("fleet client accepted a missing socket after shutdown")
				}
			}
		})
	}
}
