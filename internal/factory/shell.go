package factory

import (
	"os"
	"strconv"
)

// shellMetadataEnvironment returns the non-secret identity available to a
// workflow shell step. It deliberately contains no prompt, factory environment,
// provider token, gateway token, AWS credential, or factory credential.
func shellMetadataEnvironment(item Item, workspace, dispatch string) []string {
	return []string{
		"SPINLOOP_WORKFLOW=" + item.Workflow,
		"SPINLOOP_STEP=" + item.Step,
		"SPINLOOP_ITEM_ID=" + item.ID,
		"SPINLOOP_WORKSPACE=" + workspace,
		"SPINLOOP_STEP_INDEX=" + strconv.Itoa(item.StepIndex),
		"SPINLOOP_STEP_COUNT=" + strconv.Itoa(item.StepCount),
		"SPINLOOP_DISPATCH=" + dispatch,
	}
}

// shellBaseEnvironment keeps only the small host baseline needed to find a
// POSIX shell and ordinary tools. It is never the factory's full environment.
func shellBaseEnvironment() []string {
	var env []string
	for _, key := range []string{"PATH", "HOME", "LANG", "LC_ALL", "TMPDIR"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

// shellEnvironment builds a local shell environment from the safe baseline and
// the step's metadata. Lifecycle values may be appended by the caller.
func shellEnvironment(item Item, workspace, dispatch string) []string {
	return append(shellBaseEnvironment(), shellMetadataEnvironment(item, workspace, dispatch)...)
}

// shellRemoteBaseEnvironment is the fixed baseline for Linux containers and
// supervisors. Host paths such as a macOS HOME or TMPDIR are never meaningful
// inside the selected remote environment.
func shellRemoteBaseEnvironment() []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/tmp",
		"TMPDIR=/tmp",
		"LANG=C",
		"LC_ALL=C",
	}
}

// shellEnvironmentWithOverrides builds a remote shell environment from a
// fixed baseline and an explicit allowlist rather than inheriting the
// supervisor's or factory host's environment.
func shellEnvironmentWithOverrides(overrides []string) []string {
	env := append(shellRemoteBaseEnvironment(), overrides...)
	return setFargateEnvironment(env, "AWS_EC2_METADATA_DISABLED", "true")
}
