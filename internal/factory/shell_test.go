package factory

import (
	"strings"
	"testing"
)

func TestRemoteShellEnvironmentUsesContainerBaseline(t *testing.T) {
	t.Setenv("PATH", "/host/bin")
	t.Setenv("HOME", "/Users/host")
	t.Setenv("TMPDIR", "/var/folders/host")
	env := shellEnvironmentWithOverrides([]string{"SPINLOOP_STEP_INDEX=1"})
	joined := strings.Join(env, "\n")
	for _, unwanted := range []string{"/host/bin", "/Users/host", "/var/folders/host"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("remote shell environment inherited host value %q: %v", unwanted, env)
		}
	}
	for _, wanted := range []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/tmp",
		"TMPDIR=/tmp",
		"AWS_EC2_METADATA_DISABLED=true",
		"SPINLOOP_STEP_INDEX=1",
	} {
		if !strings.Contains(joined, wanted) {
			t.Errorf("remote shell environment missing %q: %v", wanted, env)
		}
	}
}
