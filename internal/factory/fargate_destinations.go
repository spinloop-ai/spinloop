package factory

import (
	"fmt"
	"path"
	"strings"
)

// validateFactoryConfigDestinations canonicalizes the S3 destinations before a
// launcher or supervisor uses them. It deliberately does not require a bucket
// for a local/test workspace; the real workspace constructor remains the
// authority for that configuration error.
func validateFactoryConfigDestinations(hc FactoryConfig) error {
	if hc.Workspace != nil {
		if hc.Workspace.Bucket != "" {
			if err := validateFactoryS3Bucket(hc.Workspace.Bucket); err != nil {
				return fmt.Errorf("workspace.bucket is invalid: %v", err)
			}
		}
		if hc.Workspace.StoreName() == "s3" || hc.Workspace.Prefix != "" {
			prefix, err := normalizeFactoryS3Prefix(hc.Workspace.Prefix, "workspaces")
			if err != nil {
				return fmt.Errorf("workspace.prefix is unsafe: %v", err)
			}
			hc.Workspace.Prefix = prefix
		}
	}
	if hc.State != nil {
		if hc.State.LogsBucket != "" {
			if err := validateFactoryS3Bucket(hc.State.LogsBucket); err != nil {
				return fmt.Errorf("state.logs-bucket is invalid: %v", err)
			}
		}
		if hc.State.LogsBucket != "" || hc.State.LogsPrefix != "" {
			prefix, err := normalizeFactoryS3Prefix(hc.State.LogsPrefix, DefaultLogPrefix)
			if err != nil {
				return fmt.Errorf("state.logs-prefix is unsafe: %v", err)
			}
			hc.State.LogsPrefix = prefix
		}
	}
	return nil
}

func sameFargateCommand(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// fargateShellInterpreter reports whether command starts with a shell
// interpreter. Busybox is included because its applets can hide the same
// interpreter behind a different executable name. Any shell-shaped command is
// ambiguous for an agent launch, even when it does not use `-c`.
func fargateShellInterpreter(command []string) bool {
	if len(command) == 0 {
		return false
	}
	switch path.Base(command[0]) {
	case "sh", "ash", "bash", "dash", "ksh", "zsh", "fish", "csh", "tcsh":
		return true
	case "busybox":
		if len(command) > 1 {
			switch command[1] {
			case "sh", "ash", "bash", "dash", "ksh", "zsh":
				return true
			}
		}
	}
	return false
}

// fargateEnvCommand unwraps the options that can be inspected without
// evaluating a shell string. Anything that needs shell splitting or an
// unfamiliar option is ambiguous and is refused rather than guessed about.
func fargateEnvCommand(args []string) ([]string, bool) {
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			args = args[1:]
			// GNU env still treats NAME=VALUE operands after -- as
			// assignments. Consume them before selecting the executable;
			// otherwise an assignment can masquerade as a harmless command.
			for len(args) > 0 && !strings.HasPrefix(args[0], "-") && strings.Contains(args[0], "=") {
				args = args[1:]
			}
			if len(args) == 0 || strings.HasPrefix(args[0], "-") {
				return nil, false
			}
			break
		}
		if arg == "-" || arg == "-i" || arg == "--ignore-environment" || arg == "-0" || arg == "--null" {
			args = args[1:]
			continue
		}
		if arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir" {
			if len(args) < 2 {
				return nil, false
			}
			args = args[2:]
			continue
		}
		if strings.HasPrefix(arg, "--unset=") || strings.HasPrefix(arg, "--chdir=") {
			args = args[1:]
			continue
		}
		if !strings.HasPrefix(arg, "-") && strings.Contains(arg, "=") {
			args = args[1:]
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return nil, false
		}
		break
	}
	if len(args) == 0 {
		return nil, false
	}
	return args, true
}

// fargateCommandShellShape identifies a shell command without confusing the
// lifecycle wrapper around a normal agent with a direct shell launch. Exec
// wrappers are inspected recursively where their arguments are unambiguous;
// unknown privilege/exec wrappers are shell-shaped for validation purposes so
// they cannot silently select the credential-bearing agent environment.
func fargateCommandShellShape(command []string) (shell, lifecycleWrapper bool) {
	if len(command) == 0 {
		return false, false
	}
	if fargateShellInterpreter(command) {
		if len(command) >= 5 && command[1] == "-c" && command[2] == wrapperScript && command[3] == "spinloop-wrapper" {
			wrappedShell, _ := fargateCommandShellShape(command[4:])
			return true, !wrappedShell
		}
		return true, false
	}
	executable := path.Base(command[0])
	switch executable {
	case "env":
		wrapped, ok := fargateEnvCommand(command[1:])
		if !ok {
			return true, false
		}
		return fargateCommandShellShape(wrapped)
	case "nohup", "setsid", "command", "exec", "nsenter", "pkexec":
		if len(command) > 1 {
			wrapped := command[1:]
			if wrapped[0] == "--" {
				wrapped = wrapped[1:]
			}
			if len(wrapped) > 0 && !strings.HasPrefix(wrapped[0], "-") {
				return fargateCommandShellShape(wrapped)
			}
		}
		return true, false
	case "nice":
		// Only the no-option form is unambiguous. Options can change the
		// executable or environment and are refused for legacy agent rows.
		if len(command) > 1 && !strings.HasPrefix(command[1], "-") {
			return fargateCommandShellShape(command[1:])
		}
		return true, false
	case "busybox", "xargs", "timeout", "stdbuf", "sudo", "doas", "runuser", "su", "chroot", "setpriv", "unshare", "capsh", "chrt", "ionice", "taskset", "flock":
		return true, false
	}
	// Do not let an unrecognised exec/wrapper-shaped executable select the
	// credential-bearing agent environment. Ordinary harness names remain
	// allowed; ambiguous wrapper-like names fail closed.
	if strings.Contains(executable, "exec") || strings.Contains(executable, "wrapper") {
		return true, false
	}
	return false, false
}

// fargateShellCommandShape identifies a shell command without confusing the
// lifecycle wrapper around a normal agent with a direct shell launch. The
// second result is true only for the exact wrapper prefix emitted by
// wrapCommand; a nested shell as the wrapped command is still shell-shaped.
func fargateShellCommandShape(command []string) (shell, lifecycleWrapper bool) {
	return fargateCommandShellShape(command)
}

// fargateAgentCommandAllowed permits a normal agent command and the known
// lifecycle wrapper around a non-shell harness. Any other shell shape is
// ambiguous and must not fall back to the harness environment.
func fargateAgentCommandAllowed(spec fargateLaunchSpec) bool {
	shell, nonShellWrapper := fargateShellCommandShape(spec.Command)
	if !shell {
		return true
	}
	return nonShellWrapper && spec.Harness != "" && spec.Harness != fargateLaunchKindShell
}

// validateFargateLaunchSpec is the final destination check for both the host
// launcher and the supervisor. Log keys are relative object keys, not full S3
// URIs; full locations are checked by the attempt store instead.
func validateFargateLaunchSpec(spec *fargateLaunchSpec) error {
	if spec == nil {
		return fmt.Errorf("the fargate launch specification is missing")
	}
	if spec.Kind == "" {
		if spec.Harness == fargateLaunchKindShell || spec.Run != "" {
			return fmt.Errorf("the fargate shell launch has no explicit kind")
		}
		if !fargateAgentCommandAllowed(*spec) {
			return fmt.Errorf("the fargate launch has an ambiguous shell command; set an explicit agent kind and non-shell harness")
		}
		// Agent documents written before the kind field remain readable;
		// shell documents never receive this compatibility default.
		spec.Kind = fargateLaunchKindAgent
	}
	switch spec.Kind {
	case fargateLaunchKindAgent:
		if spec.Run != "" || spec.Harness == fargateLaunchKindShell {
			return fmt.Errorf("the fargate agent launch carries shell input")
		}
		if !fargateAgentCommandAllowed(*spec) {
			return fmt.Errorf("the fargate agent launch carries a shell-shaped command; use an explicit shell kind and run input")
		}
	case fargateLaunchKindShell:
		if spec.Harness != fargateLaunchKindShell || spec.Run == "" {
			return fmt.Errorf("the fargate shell launch must carry a non-empty run command")
		}
		if spec.ConfigDir != "" || spec.ConfigFile != "" || spec.Config != "" {
			return fmt.Errorf("the fargate shell launch carries harness configuration")
		}
		direct := []string{"/bin/sh", "-c", spec.Run}
		wrapped := []string{"/bin/sh", "-c", wrapperScript, "spinloop-wrapper", "/bin/sh", "-c", spec.Run}
		if !sameFargateCommand(spec.Command, direct) && !sameFargateCommand(spec.Command, wrapped) {
			return fmt.Errorf("the fargate shell launch command does not match its run input")
		}
	default:
		return fmt.Errorf("the fargate launch has unknown kind %q", spec.Kind)
	}
	if spec.LogBucket != "" {
		if err := validateFactoryS3Bucket(spec.LogBucket); err != nil {
			return fmt.Errorf("the fargate log bucket is invalid: %v", err)
		}
		prefix, err := normalizeFactoryS3Prefix(spec.LogPrefix, DefaultLogPrefix)
		if err != nil {
			return fmt.Errorf("the fargate log prefix is unsafe: %v", err)
		}
		spec.LogPrefix = prefix
	} else if spec.LogPrefix != "" {
		// A prefix without a bucket is not an AWS destination. Normalize it to
		// reject ambiguous input, but leave bucket validation to the caller.
		prefix, err := normalizeFactoryS3Prefix(spec.LogPrefix, DefaultLogPrefix)
		if err != nil {
			return fmt.Errorf("the fargate log prefix is unsafe: %v", err)
		}
		spec.LogPrefix = prefix
	}
	for _, key := range []string{spec.LogKey, spec.LatestLogKey} {
		if key == "" {
			continue
		}
		if err := validateFactoryS3Key(key); err != nil {
			return fmt.Errorf("the fargate log key %q is unsafe: %v", key, err)
		}
	}
	if spec.WorkspaceBucket != "" {
		if err := validateFactoryS3Bucket(spec.WorkspaceBucket); err != nil {
			return fmt.Errorf("the fargate workspace bucket is invalid: %v", err)
		}
	}
	if spec.WorkspaceStore == "s3" || spec.WorkspacePrefix != "" {
		prefix, err := normalizeFactoryS3Prefix(spec.WorkspacePrefix, "workspaces")
		if err != nil {
			return fmt.Errorf("the fargate workspace prefix is unsafe: %v", err)
		}
		spec.WorkspacePrefix = prefix
	}
	return nil
}
