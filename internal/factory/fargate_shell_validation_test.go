package factory

import (
	"strings"
	"testing"
)

func TestFargateShellLaunchRequiresKindRunAndMatchingCommand(t *testing.T) {
	spec := newFargateShellSpec(
		FactoryConfig{},
		Item{ID: "wf", Run: "printf ok", Step: "prepare", StepIndex: 1, StepCount: 1},
		"att_shell", "/item", "/item/workspace", "", "wf.log", "", "", "",
	)
	if err := validateFargateLaunchSpec(&spec); err != nil {
		t.Fatalf("a valid shell launch was refused: %v", err)
	}

	missingRun := spec
	missingRun.Run = ""
	if err := validateFargateLaunchSpec(&missingRun); err == nil || !strings.Contains(err.Error(), "non-empty run") {
		t.Fatalf("a shell launch without run was accepted: %v", err)
	}
	missingKind := spec
	missingKind.Kind = ""
	if err := validateFargateLaunchSpec(&missingKind); err == nil || !strings.Contains(err.Error(), "explicit kind") {
		t.Fatalf("a shell launch without kind was accepted: %v", err)
	}
	mismatched := spec
	mismatched.Command = []string{"/bin/sh", "-c", "printf other"}
	if err := validateFargateLaunchSpec(&mismatched); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a command detached from run was accepted: %v", err)
	}
}

func TestFargateAgentLaunchRejectsShellShapedCommands(t *testing.T) {
	base := fargateLaunchSpec{
		Kind: fargateLaunchKindAgent, Harness: "opencode",
		Command: []string{"/bin/echo", "agent"},
	}
	if err := validateFargateLaunchSpec(&base); err != nil {
		t.Fatalf("a normal agent launch was refused: %v", err)
	}

	for _, test := range []struct {
		name    string
		kind    string
		harness string
		command []string
	}{
		{name: "missing kind", command: []string{"/bin/sh", "-c", "printf bad"}},
		{name: "missing kind bash", command: []string{"/bin/bash", "-c", "printf bad"}},
		{name: "missing kind dash", command: []string{"/bin/dash", "-c", "printf bad"}},
		{name: "missing kind busybox sh", command: []string{"/bin/busybox", "sh", "-c", "printf bad"}},
		{name: "missing kind env sh", command: []string{"/usr/bin/env", "sh", "-c", "printf bad"}},
		{name: "missing kind env assignment bash", command: []string{"/usr/bin/env", "SPINLOOP_TEST=1", "bash", "-c", "printf bad"}},
		{name: "missing kind env option dash", command: []string{"/usr/bin/env", "-i", "dash", "-c", "printf bad"}},
		{name: "agent with harness", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/sh", "-c", "printf bad"}},
		{name: "agent with bash", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/bash", "-c", "printf bad"}},
		{name: "agent with dash", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/dash", "-c", "printf bad"}},
		{name: "agent with busybox sh", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/busybox", "sh", "-c", "printf bad"}},
		{name: "agent with env sh", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/env", "sh", "-c", "printf bad"}},
		{name: "agent with env assignment bash", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/env", "SPINLOOP_TEST=1", "bash", "-c", "printf bad"}},
		{name: "agent with env double-dash assignment sh", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/env", "--", "SPINLOOP_TEST=1", "sh", "-c", "printf bad"}},
		{name: "agent with nested env double-dash assignment bash", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/env", "--", "SPINLOOP_TEST=1", "/usr/bin/env", "OTHER=2", "bash", "-c", "printf bad"}},
		{name: "agent with env double-dash assignment only", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/env", "--", "SPINLOOP_TEST=1"}},
		{name: "agent with ash", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/ash", "-c", "printf bad"}},
		{name: "agent with nsenter sh", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/nsenter", "sh", "-c", "printf bad"}},
		{name: "agent with unknown exec wrapper", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/custom-exec", "sh", "-c", "printf bad"}},
		{name: "agent with env option dash", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/env", "-i", "dash", "-c", "printf bad"}},
		{name: "agent with env busybox sh", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/env", "busybox", "sh", "-c", "printf bad"}},
		{name: "agent with timeout sh", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/timeout", "5", "sh", "-c", "printf bad"}},
		{name: "agent with setpriv sh", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/usr/bin/setpriv", "sh", "-c", "printf bad"}},
		{name: "shell inside lifecycle wrapper", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/bin/sh", "-c", "printf bad"}},
		{name: "bash inside lifecycle wrapper", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/bin/bash", "-c", "printf bad"}},
		{name: "busybox shell inside lifecycle wrapper", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/bin/busybox", "sh", "-c", "printf bad"}},
		{name: "env shell inside lifecycle wrapper", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/usr/bin/env", "sh", "-c", "printf bad"}},
		{name: "env double-dash assignment inside lifecycle wrapper", kind: fargateLaunchKindAgent, harness: "opencode", command: []string{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/usr/bin/env", "--", "SPINLOOP_TEST=1", "sh", "-c", "printf bad"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			spec := base
			spec.Kind = test.kind
			spec.Harness = test.harness
			spec.Command = test.command
			if err := validateFargateLaunchSpec(&spec); err == nil {
				t.Fatal("a shell-shaped agent launch was accepted")
			}
		})
	}

	wrappedAgent := base
	wrappedAgent.Command = []string{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/bin/echo", "agent"}
	if err := validateFargateLaunchSpec(&wrappedAgent); err != nil {
		t.Fatalf("the known agent lifecycle wrapper was refused: %v", err)
	}

	for _, command := range [][]string{
		{"/usr/bin/env", "SPINLOOP_TEST=1", "/bin/echo", "agent"},
		{"/usr/bin/env", "--", "SPINLOOP_TEST=1", "/bin/echo", "agent"},
		{"/usr/bin/env", "--", "SPINLOOP_TEST=1", "/usr/bin/env", "OTHER=2", "/bin/echo", "agent"},
		{"/usr/bin/env", "-i", "--", "/bin/echo", "agent"},
		{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/usr/bin/env", "SPINLOOP_TEST=1", "/bin/echo", "agent"},
	} {
		candidate := base
		candidate.Command = command
		if err := validateFargateLaunchSpec(&candidate); err != nil {
			t.Fatalf("a non-shell command wrapped in env was refused: %v", err)
		}
	}
}

func TestFargateShellLaunchRejectsHarnessConfiguration(t *testing.T) {
	spec := newFargateShellSpec(
		FactoryConfig{}, Item{ID: "wf", Run: "printf ok"}, "att_shell", "/item", "/item/workspace", "", "wf.log", "", "", "",
	)
	spec.ConfigFile = "/item/config/opencode.json"
	if err := validateFargateLaunchSpec(&spec); err == nil || !strings.Contains(err.Error(), "harness configuration") {
		t.Fatalf("a shell launch with harness config was accepted: %v", err)
	}
}

func TestFargateShellEnvironmentDisablesMetadataAndDropsCredentials(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "host-secret")
	env := fargateShellCommandEnvironment([]string{
		"SPINLOOP_STEP=prepare",
		"AWS_SECRET_ACCESS_KEY=override-secret",
		"PATH=/host/bin",
	})
	joined := strings.Join(env, "\n")
	for _, unwanted := range []string{"host-secret", "override-secret", "/host/bin"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("shell environment contains %q: %v", unwanted, env)
		}
	}
	for _, wanted := range []string{"SPINLOOP_STEP=prepare", "AWS_EC2_METADATA_DISABLED=true"} {
		if !strings.Contains(joined, wanted) {
			t.Errorf("shell environment missing %q: %v", wanted, env)
		}
	}
}
