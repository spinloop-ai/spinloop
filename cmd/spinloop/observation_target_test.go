package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestObservationCommandsRegisterDaemonTargetFlags(t *testing.T) {
	commands := []struct {
		name string
		cmd  *cobra.Command
	}{
		{name: "logs", cmd: logsCmd()},
		{name: "status", cmd: statusCmd()},
		{name: "metrics", cmd: metricsCmd()},
	}
	for _, tt := range commands {
		t.Run(tt.name, func(t *testing.T) {
			for _, name := range []string{"daemon", "daemon-socket", "api-token-file", "token-env"} {
				if tt.cmd.Flags().Lookup(name) == nil {
					t.Errorf("missing --%s flag", name)
				}
			}
		})
	}
}

func TestDirectDaemonRequestedRequiresExplicitFlag(t *testing.T) {
	t.Setenv(modelDaemonEnvVar, "http://127.0.0.1:4242")
	for _, tt := range []struct {
		name string
		cmd  *cobra.Command
	}{
		{name: "logs", cmd: logsCmd()},
		{name: "status", cmd: statusCmd()},
		{name: "metrics", cmd: metricsCmd()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if directDaemonRequested(tt.cmd) {
				t.Fatal("ambient daemon URL enabled direct mode")
			}
			if err := tt.cmd.Flags().Set("daemon", "http://127.0.0.1:4242"); err != nil {
				t.Fatal(err)
			}
			if !directDaemonRequested(tt.cmd) {
				t.Fatal("explicit daemon flag did not enable direct mode")
			}
		})
	}
}

func TestDirectDaemonSocketFlagSelectsDirectMode(t *testing.T) {
	t.Setenv(modelDaemonSocketEnvVar, "")
	for _, tt := range []struct {
		name string
		cmd  *cobra.Command
	}{
		{name: "logs", cmd: logsCmd()},
		{name: "status", cmd: statusCmd()},
		{name: "metrics", cmd: metricsCmd()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cmd.Flags().Set("daemon-socket", "socket/api.sock"); err != nil {
				t.Fatal(err)
			}
			if !directDaemonRequested(tt.cmd) {
				t.Fatal("explicit daemon socket flag did not enable direct mode")
			}
		})
	}
}

func TestValidateDirectDaemonTargetRejectsConflicts(t *testing.T) {
	tests := []struct {
		name     string
		cmd      *cobra.Command
		nodeName string
		args     []string
		flags    map[string]string
		want     string
	}{
		{name: "logs node", cmd: logsCmd(), flags: map[string]string{"node": "box"}, want: "--node"},
		{name: "logs positional", cmd: logsCmd(), args: []string{"box"}, want: "positional node"},
		{name: "logs fleet", cmd: logsCmd(), flags: map[string]string{"fleet": "fleet.yaml"}, want: "--fleet"},
		{name: "status node", cmd: statusCmd(), flags: map[string]string{"node": "box"}, want: "--node"},
		{name: "status fleet", cmd: statusCmd(), flags: map[string]string{"fleet": "fleet.yaml"}, want: "--fleet"},
		{name: "metrics node", cmd: metricsCmd(), flags: map[string]string{"node": "box"}, want: "--node"},
		{name: "metrics fleet", cmd: metricsCmd(), flags: map[string]string{"fleet": "fleet.yaml"}, want: "--fleet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cmd.Flags().Set("daemon", "http://127.0.0.1:4242"); err != nil {
				t.Fatal(err)
			}
			for name, value := range tt.flags {
				if err := tt.cmd.Flags().Set(name, value); err != nil {
					t.Fatal(err)
				}
			}
			err := validateDirectDaemonTarget(tt.cmd, tt.nodeName, tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want it to name %q", err, tt.want)
			}
		})
	}
}

func TestObservationCommandsRejectDirectTargetConflictsBeforeFleetResolution(t *testing.T) {
	tests := []struct {
		name string
		run  func() error
		want string
	}{
		{name: "logs", run: func() error { return cmdLogs([]string{"--daemon", "http://127.0.0.1:4242", "box"}) }, want: "positional node"},
		{name: "status", run: func() error { return cmdStatus([]string{"--daemon", "http://127.0.0.1:4242", "--node", "box"}) }, want: "--node"},
		{name: "metrics", run: func() error {
			return cmdMetrics([]string{"--daemon", "http://127.0.0.1:4242", "--fleet", "fleet.yaml"})
		}, want: "--fleet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			err := tt.run()
			if err == nil || !strings.Contains(err.Error(), "--daemon cannot be combined") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want a direct-target conflict naming %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "fleet file") {
				t.Fatalf("conflict was resolved through the fleet file: %v", err)
			}
		})
	}
}

func TestObservationDaemonConfigUsesSharedValidation(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "daemon-token")
	if err := os.WriteFile(tokenFile, []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		cmd  *cobra.Command
	}{
		{name: "logs", cmd: logsCmd()},
		{name: "status", cmd: statusCmd()},
		{name: "metrics", cmd: metricsCmd()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cmd.Flags().Set("daemon", "https://example.com"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := daemonClientConfig(tt.cmd, "", ""); err == nil {
				t.Fatal("remote daemon without an explicit token was accepted")
			}
			baseURL, token, err := daemonClientConfig(tt.cmd, tokenFile, "")
			if err != nil {
				t.Fatal(err)
			}
			if baseURL != "https://example.com" || token != "file-token" {
				t.Fatalf("config = %q, %q; want URL and file token", baseURL, token)
			}
		})
	}
}
