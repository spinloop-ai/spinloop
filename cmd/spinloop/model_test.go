package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/daemontransport"
)

func TestModelCommandSurface(t *testing.T) {
	root := newRootCmd()
	var model *cobra.Command
	for _, c := range root.Commands() {
		if c.Name() == "model" {
			model = c
			break
		}
	}
	if model == nil {
		t.Fatal("model command is not registered")
	}
	for _, name := range []string{"serve", "stop", "status", "ls"} {
		found := false
		for _, c := range model.Commands() {
			if c.Name() == name {
				found = true
			}
		}
		if !found {
			t.Errorf("model %s subcommand is missing", name)
		}
	}

	var out bytes.Buffer
	model.SetOut(&out)
	if err := model.Help(); err != nil {
		t.Fatalf("model help: %v", err)
	}
	for _, want := range []string{"serve", "stop", "status", "ls"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("model help does not mention %q: %s", want, out.String())
		}
	}

	serve := modelServeCmd()
	var serveOut bytes.Buffer
	serve.SetOut(&serveOut)
	if err := serve.Help(); err != nil {
		t.Fatalf("model serve help: %v", err)
	}
	for _, want := range []string{"--daemon", "unix://", "unix:", "--alias", "--runner", "--param", "--engine-key-env"} {
		if !strings.Contains(serveOut.String(), want) {
			t.Errorf("model serve help does not mention %q", want)
		}
	}

	stop := modelStopCmd()
	var stopOut bytes.Buffer
	stop.SetOut(&stopOut)
	if err := stop.Help(); err != nil {
		t.Fatalf("model stop help: %v", err)
	}
	for _, want := range []string{"--daemon", "unix://", "unix:", "--instance-id", "--all", "--yes"} {
		if !strings.Contains(stopOut.String(), want) {
			t.Errorf("model stop help does not mention %q", want)
		}
	}

	status := modelStatusCmd()
	var statusOut bytes.Buffer
	status.SetOut(&statusOut)
	if err := status.Help(); err != nil {
		t.Fatalf("model status help: %v", err)
	}
	for _, want := range []string{"--daemon", "unix://", "unix:", "--instance-id", "--api-token-file", "--token-env"} {
		if !strings.Contains(statusOut.String(), want) {
			t.Errorf("model status help does not mention %q", want)
		}
	}

	ls := modelLsCmd()
	var lsOut bytes.Buffer
	ls.SetOut(&lsOut)
	if err := ls.Help(); err != nil {
		t.Fatalf("model ls help: %v", err)
	}
	for _, want := range []string{"--daemon", "unix://", "unix:", "--api-token-file", "--token-env"} {
		if !strings.Contains(lsOut.String(), want) {
			t.Errorf("model ls help does not mention %q", want)
		}
	}
	for name, output := range map[string]string{
		"serve": serveOut.String(), "stop": stopOut.String(),
		"status": statusOut.String(), "ls": lsOut.String(),
	} {
		if strings.Contains(output, "--daemon-socket") {
			t.Errorf("model %s help exposes the hidden compatibility flag", name)
		}
	}
}

func TestModelDaemonURLPrecedence(t *testing.T) {
	tests := []struct {
		name string
		env  string
		flag string
		want string
	}{
		{name: "flag overrides environment", env: "https://env.example:4242", flag: "https://flag.example:4242", want: "https://flag.example:4242"},
		{name: "environment overrides default", env: "https://env.example:4242", want: "https://env.example:4242"},
		{name: "loopback default", want: "http://127.0.0.1:4242"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(modelDaemonEnvVar, tt.env)
			c := modelStopCmd()
			if tt.flag != "" {
				if err := c.Flags().Set("daemon", tt.flag); err != nil {
					t.Fatalf("set daemon flag: %v", err)
				}
			}
			resolve(c)
			got, err := modelDaemonURL(c)
			if err != nil {
				t.Fatalf("modelDaemonURL: %v", err)
			}
			if got != tt.want {
				t.Fatalf("modelDaemonURL = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestModelDaemonUnixURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "absolute authority", raw: "unix:///tmp/daemon.sock", want: "/tmp/daemon.sock"},
		{name: "relative authority", raw: "unix://socket/daemon.sock", want: "socket/daemon.sock"},
		{name: "absolute opaque", raw: "unix:/tmp/daemon.sock", want: "/tmp/daemon.sock"},
		{name: "relative opaque", raw: "unix:socket/daemon.sock", want: "socket/daemon.sock"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(modelDaemonEnvVar, "")
			t.Setenv(modelDaemonSocketEnvVar, "")
			c := modelStopCmd()
			if err := c.Flags().Set("daemon", tt.raw); err != nil {
				t.Fatalf("set daemon flag: %v", err)
			}
			resolve(c)
			baseURL, err := modelDaemonURL(c)
			if err != nil {
				t.Fatalf("modelDaemonURL: %v", err)
			}
			if baseURL != daemontransport.LogicalBaseURL {
				t.Fatalf("daemon URL = %q, want logical UDS URL", baseURL)
			}
			socket, err := modelDaemonSocket(c)
			if err != nil {
				t.Fatalf("modelDaemonSocket: %v", err)
			}
			if socket != tt.want {
				t.Fatalf("socket = %q, want %q", socket, tt.want)
			}
		})
	}

	t.Run("environment selects UDS", func(t *testing.T) {
		t.Setenv(modelDaemonEnvVar, "unix://env.sock")
		t.Setenv(modelDaemonSocketEnvVar, "")
		c := modelStopCmd()
		resolve(c)
		socket, err := modelDaemonSocket(c)
		if err != nil || socket != "env.sock" {
			t.Fatalf("socket = %q, %v; want env.sock", socket, err)
		}
	})
}

func TestModelDaemonSocketPrecedence(t *testing.T) {
	t.Run("flag overrides environment", func(t *testing.T) {
		t.Setenv(modelDaemonSocketEnvVar, "env.sock")
		t.Setenv(modelDaemonEnvVar, "")
		c := modelStopCmd()
		if err := c.Flags().Set("daemon-socket", "flag.sock"); err != nil {
			t.Fatal(err)
		}
		resolve(c)
		socket, err := modelDaemonSocket(c)
		if err != nil || socket != "flag.sock" {
			t.Fatalf("socket = %q, %v; want flag.sock", socket, err)
		}
		baseURL, err := modelDaemonURL(c)
		if err != nil || baseURL != daemontransport.LogicalBaseURL {
			t.Fatalf("daemon URL = %q, %v; want logical UDS URL", baseURL, err)
		}
	})

	t.Run("environment selects UDS", func(t *testing.T) {
		t.Setenv(modelDaemonSocketEnvVar, "env.sock")
		t.Setenv(modelDaemonEnvVar, "")
		c := modelStopCmd()
		resolve(c)
		socket, err := modelDaemonSocket(c)
		if err != nil || socket != "env.sock" {
			t.Fatalf("socket = %q, %v; want env.sock", socket, err)
		}
	})
}

func TestModelDaemonSocketConflicts(t *testing.T) {
	t.Run("URL flag with socket environment", func(t *testing.T) {
		t.Setenv(modelDaemonSocketEnvVar, "env.sock")
		t.Setenv(modelDaemonEnvVar, "")
		c := modelStopCmd()
		if err := c.Flags().Set("daemon", "http://127.0.0.1:4242"); err != nil {
			t.Fatal(err)
		}
		resolve(c)
		if _, err := modelDaemonURL(c); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
			t.Fatalf("URL/socket conflict error = %v", err)
		}
	})

	t.Run("URL environment with socket flag", func(t *testing.T) {
		t.Setenv(modelDaemonSocketEnvVar, "")
		t.Setenv(modelDaemonEnvVar, "http://127.0.0.1:4242")
		c := modelStopCmd()
		if err := c.Flags().Set("daemon-socket", "flag.sock"); err != nil {
			t.Fatal(err)
		}
		resolve(c)
		if _, err := modelDaemonURL(c); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
			t.Fatalf("URL/socket conflict error = %v", err)
		}
	})

	t.Run("empty socket flag", func(t *testing.T) {
		t.Setenv(modelDaemonSocketEnvVar, "")
		t.Setenv(modelDaemonEnvVar, "")
		c := modelStopCmd()
		if err := c.Flags().Set("daemon-socket", ""); err != nil {
			t.Fatal(err)
		}
		resolve(c)
		if _, err := modelDaemonSocket(c); err == nil {
			t.Fatal("empty daemon socket was accepted")
		}
	})
}

func TestModelDaemonURLValidation(t *testing.T) {
	for _, raw := range []string{
		"http://example.com:4242",
		"http://user:password@127.0.0.1:4242",
		"http://127.0.0.1:4242?token=secret",
		"ftp://127.0.0.1:4242",
		"unix://",
		"unix:",
		"unix://socket/daemon.sock?token=secret",
		"unix://user@socket/daemon.sock",
		"unix://socket/daemon.sock#fragment",
	} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv(modelDaemonEnvVar, "")
			c := modelStopCmd()
			if err := c.Flags().Set("daemon", raw); err != nil {
				t.Fatalf("set daemon flag: %v", err)
			}
			resolve(c)
			if _, err := modelDaemonURL(c); err == nil {
				t.Fatalf("modelDaemonURL accepted %q", raw)
			}
		})
	}
}

func TestCompleteModelCommands(t *testing.T) {
	isolateConfig(t)
	got, directive := complete(t, "model", "")
	if !hasAll(got, "serve", "stop", "status", "ls") {
		t.Errorf("model completions = %v, want serve, stop, status, and ls", got)
	}
	if directive != directiveNoFile {
		t.Errorf("model completion directive = %q, want %q", directive, directiveNoFile)
	}
}
