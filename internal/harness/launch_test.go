package harness

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func stubOpencodeVersion(t *testing.T, out string) {
	t.Helper()
	orig := opencodeVersion
	opencodeVersion = func(string) string { return out }
	t.Cleanup(func() { opencodeVersion = orig })
}

func TestOpencodeLaunchArgs(t *testing.T) {
	h := opencodeHarness{}
	for _, tc := range []struct {
		name      string
		version   string
		forwarded []string
		want      []string
	}{
		{"v2 gets a private server", "opencode v2.4.4\n", []string{"run", "hi"}, []string{"--standalone", "run", "hi"}},
		{"v2 with no forwarded args", "2.0.0", nil, []string{"--standalone"}},
		{"v1 has no background service", "opencode v1.9.2", []string{"run"}, []string{"run"}},
		{"unreadable version", "", []string{"run"}, []string{"run"}},
		{"already standalone", "v2.4.4", []string{"--standalone", "run"}, []string{"--standalone", "run"}},
		{"server chosen", "v2.4.4", []string{"--server", "http://x"}, []string{"--server", "http://x"}},
		{"server chosen inline", "v2.4.4", []string{"--server=http://x"}, []string{"--server=http://x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubOpencodeVersion(t, tc.version)
			if got := h.LaunchArgs("opencode", tc.forwarded); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("LaunchArgs = %q, want %q", got, tc.want)
			}
		})
	}
}

// The other harnesses take their forwarded arguments unchanged.
func TestOnlyOpencodeAddsLaunchArgs(t *testing.T) {
	for _, name := range []string{"pi", "lucinate", "strands"} {
		h, _ := Lookup(name)
		if _, ok := h.(LaunchArgser); ok {
			t.Errorf("%s should not add launch arguments", name)
		}
	}
	h, _ := Lookup("opencode")
	if _, ok := h.(LaunchArgser); !ok {
		t.Error("opencode should add launch arguments")
	}
}

func TestOpencodeVersionRunsTheBinary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "opencode")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"opencode v2.4.4\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := opencodeVersion(bin); got != "opencode v2.4.4\n" {
		t.Errorf("opencodeVersion = %q", got)
	}
	if got := opencodeVersion(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Errorf("opencodeVersion of a missing binary = %q, want empty", got)
	}
}
