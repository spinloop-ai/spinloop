//go:build !windows

package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

func TestStopWaitsForBlockingInstanceStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(*Daemon, string) error
	}{
		{
			name: "instance",
			stop: func(d *Daemon, id string) error {
				_, err := d.StopInstance(id)
				return err
			},
		},
		{
			name: "all",
			stop: func(d *Daemon, _ string) error {
				_, err := d.StopAll()
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := multiEngineTestDaemon(t)
			entered := make(chan struct{})
			release := make(chan struct{})
			var enteredOnce, releaseOnce sync.Once
			releaseStart := func() { releaseOnce.Do(func() { close(release) }) }
			defer func() {
				releaseStart()
				_, _ = d.StopAll()
			}()
			d.EngineKeyArgs = func(_ *inference.DeployConfig, path string) ([]string, error) {
				// Validation uses the manager directory; the real key-file
				// argument uses the newly allocated instance directory.
				if filepath.Dir(path) == d.Dir {
					return []string{"--api-key-file", path}, nil
				}
				enteredOnce.Do(func() { close(entered) })
				<-release
				return []string{"--api-key-file", path}, nil
			}

			startDone := make(chan error, 1)
			go func() {
				_, err := d.StartInstance(StartRequest{
					DeployConfig: inference.DeployConfig{
						Runner: "llamacpp", ModelID: "org/blocking", ServeArgs: []string{},
					},
					EngineAPIKey: "sk-blocking-start",
				})
				startDone <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("start did not reach the blocking key-file derivation")
			}

			ids := d.InstanceIDs()
			if len(ids) != 1 {
				t.Fatalf("allocated instance IDs = %v, want one", ids)
			}
			id := ids[0]
			stopDone := make(chan error, 1)
			go func() { stopDone <- tc.stop(d, id) }()

			early := false
			select {
			case err := <-stopDone:
				early = true
				if err != nil {
					t.Errorf("stop returned an error while start was blocked: %v", err)
				}
			case <-time.After(100 * time.Millisecond):
			}
			releaseStart()

			select {
			case err := <-startDone:
				if err != nil {
					t.Fatalf("blocked start failed: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("blocked start did not finish")
			}
			if !early {
				select {
				case err := <-stopDone:
					if err != nil {
						t.Fatalf("stop failed after start finished: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("stop did not finish after start finished")
				}
			}
			if early {
				t.Error("stop returned before the in-flight start completed")
			}
			status, err := d.StatusFor(id)
			if err != nil {
				t.Fatal(err)
			}
			if status.State != string(StateStopped) {
				t.Errorf("state after stop = %q, want stopped", status.State)
			}
		})
	}
}

func TestInstanceStateIsFreshAfterDaemonRestart(t *testing.T) {
	stateDir := t.TempDir()
	engine := stubEngine(t, `echo "boot $1"
trap 'exit 0' TERM
while true; do sleep 0.05; done`)
	newManager := func() *Daemon {
		return &Daemon{
			Dir: stateDir,
			BuildArgv: func(dc *inference.DeployConfig) ([]string, error) {
				return []string{engine, dc.ModelID}, nil
			},
			EngineKeyArgs: func(_ *inference.DeployConfig, path string) ([]string, error) {
				return []string{"--api-key-file", path}, nil
			},
		}
	}

	first := newManager()
	defer func() { _, _ = first.StopAll() }()
	firstStatus, err := first.StartInstance(StartRequest{
		DeployConfig: inference.DeployConfig{Runner: "llamacpp", ModelID: "old", ServeArgs: []string{}},
		EngineAPIKey: "sk-old-instance",
	})
	if err != nil {
		t.Fatal(err)
	}
	if firstStatus.InstanceID != "engine-1" {
		t.Errorf("first instance ID = %q, want engine-1", firstStatus.InstanceID)
	}
	firstInstance, _ := first.instance(firstStatus.InstanceID)
	waitForRemediationLog(t, firstInstance.daemon.Sup.LogPath, "boot old")
	if _, err := first.StopInstance(firstStatus.InstanceID); err != nil {
		t.Fatal(err)
	}

	// A new manager has an empty in-memory counter, just like a daemon restart.
	second := newManager()
	defer func() { _, _ = second.StopAll() }()
	secondStatus, err := second.StartInstance(StartRequest{
		DeployConfig: inference.DeployConfig{Runner: "llamacpp", ModelID: "new", ServeArgs: []string{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if secondStatus.InstanceID != "engine-2" {
		t.Errorf("instance after restart = %q, want engine-2", secondStatus.InstanceID)
	}
	secondInstance, _ := second.instance(secondStatus.InstanceID)
	if secondInstance.daemon.storedEngineKeyPath() != "" {
		t.Error("keyless instance after restart inherited the old key file")
	}
	log := waitForRemediationLog(t, secondInstance.daemon.Sup.LogPath, "boot new")
	if strings.Contains(log, "boot old") {
		t.Errorf("new instance log inherited old output: %s", log)
	}
}

func waitForRemediationLog(t *testing.T, path, want string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), want) {
			return string(data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	data, _ := os.ReadFile(path)
	t.Fatalf("log %s did not contain %q: %s", path, want, data)
	return ""
}

func TestSetEngineKeyRepairsExistingPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "instance")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{Dir: dir}
	keyPath := d.engineKeyFile()
	if err := os.WriteFile(keyPath, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A read-only old file must be repairable before it is overwritten.
	if err := os.Chmod(keyPath, 0o400); err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"first-overwrite", "second-overwrite"} {
		if err := d.SetEngineKey(key); err != nil {
			t.Fatal(err)
		}
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Errorf("instance directory mode = %o, want 700", got)
		}
		keyInfo, err := os.Stat(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := keyInfo.Mode().Perm(); got != 0o600 {
			t.Errorf("key file mode = %o, want 600", got)
		}
		data, err := os.ReadFile(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != key {
			t.Errorf("key file holds %q, want %q", data, key)
		}
		// Make both modes broad again to prove every overwrite repairs them,
		// rather than only the creation path.
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(keyPath, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSupervisorDebugLogOmitsCredentialArgv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		secrets []string
	}{
		{name: "separate value", args: []string{"--api-key", "sk-separate-canary"}, secrets: []string{"sk-separate-canary"}},
		{name: "equals value", args: []string{"--api-key=sk-equals-canary"}, secrets: []string{"sk-equals-canary"}},
		{name: "other credential", args: []string{"--token", "sk-token-canary"}, secrets: []string{"sk-token-canary"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf syncBuffer
			s := NewSupervisor(filepath.Join(t.TempDir(), "engine.log"))
			s.Logger = captureLogger(&buf, slog.LevelDebug)
			engine := stubEngine(t, "exit 0")
			argv := append([]string{engine, "--port", "9931"}, tc.args...)
			if err := s.Start(argv); err != nil {
				t.Fatal(err)
			}
			waitForState(t, s, StateStopped)
			out := buf.String()
			for _, secret := range tc.secrets {
				if strings.Contains(out, secret) {
					t.Errorf("debug log disclosed %q: %s", secret, out)
				}
			}
			if !strings.Contains(out, "engine command") || !strings.Contains(out, engine) {
				t.Errorf("useful lifecycle diagnostics were lost: %s", out)
			}
		})
	}
}

func TestStartEngineDerivesGatedObservationAfterKeyArgs(t *testing.T) {
	d := multiEngineTestDaemon(t)
	const key = "sk-gated-scrape"
	var scrape metrics.ScrapeTarget
	var endpoint *EngineEndpoint
	var derivationErr error
	readKey := func(argv []string) string {
		for i, arg := range argv {
			if arg != "--api-key-file" || i+1 >= len(argv) {
				continue
			}
			data, err := os.ReadFile(argv[i+1])
			if err != nil {
				derivationErr = err
				return ""
			}
			return strings.TrimSpace(string(data))
		}
		return ""
	}
	d.EngineKeyArgs = func(_ *inference.DeployConfig, path string) ([]string, error) {
		return []string{"--api-key-file", path}, nil
	}
	d.ScrapeFor = func(_ *inference.DeployConfig, argv []string) metrics.ScrapeTarget {
		scrape = metrics.ScrapeTarget{
			BaseURL: "http://127.0.0.1:9931", Engine: "llamacpp", APIKey: readKey(argv),
		}
		return scrape
	}
	d.EndpointFor = func(_ *inference.DeployConfig, argv []string) *EngineEndpoint {
		endpoint = &EngineEndpoint{Port: 9931, RequiresKey: readKey(argv) != ""}
		return endpoint
	}

	status, err := d.StartInstance(StartRequest{
		DeployConfig: inference.DeployConfig{Runner: "llamacpp", ModelID: "org/gated", ServeArgs: []string{}},
		EngineAPIKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = d.StopAll() }()
	if derivationErr != nil {
		t.Fatal(derivationErr)
	}
	if scrape.APIKey != key {
		t.Errorf("scrape target key = %q, want %q", scrape.APIKey, key)
	}
	if endpoint == nil || !endpoint.RequiresKey || endpoint.Port != 9931 {
		t.Errorf("derived endpoint = %+v, want port 9931 and requiresKey", endpoint)
	}
	instance, _ := d.instance(status.InstanceID)
	if got := instance.daemon.engineEndpoint(); got == nil || got.Port != 9931 || !got.RequiresKey {
		t.Errorf("stored endpoint = %+v, want the gated derived endpoint", got)
	}
	if status.Engine == nil || status.Engine.Port != 9931 || !status.Engine.RequiresKey {
		t.Errorf("status endpoint = %+v, want port 9931 and requiresKey", status.Engine)
	}
}
