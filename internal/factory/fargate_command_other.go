//go:build !linux

package factory

import "os/exec"

// Fargate runs Linux containers; other platforms have no credential transition
// or root-owned child paths to prepare in the supervisor.
func configureFargateCommand(_ *exec.Cmd) error { return nil }

func prepareFargateChildAccess(_ ...string) error { return nil }
