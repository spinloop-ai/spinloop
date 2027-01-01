//go:build linux

package factory

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

func fargateCredential(uid, gid uint32) *syscall.Credential {
	return &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}, NoSetGroups: false}
}

// fargateChildCredential returns the unprivileged identity used for a child of
// a root supervisor. An empty supplementary-group list with NoSetGroups false
// explicitly clears groups inherited from the root supervisor.
func fargateChildCredential() (*syscall.Credential, error) {
	if os.Geteuid() != 0 || os.Getenv("SPINLOOP_FACTORY_SUPERVISOR") == "" {
		return nil, nil
	}
	account, err := user.Lookup("agent")
	if err != nil {
		return nil, fmt.Errorf("looking up the Fargate agent user: %w", err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("parsing the Fargate agent uid: %w", err)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("parsing the Fargate agent gid: %w", err)
	}
	return fargateCredential(uint32(uid), uint32(gid)), nil
}

// configureFargateCommand drops a root supervisor's child to the image's
// unprivileged agent user. The supervisor needs root only for this transition;
// the child cannot read the supervisor's same-UID /proc environment afterwards.
func configureFargateCommand(cmd *exec.Cmd) error {
	credential, err := fargateChildCredential()
	if err != nil || credential == nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = credential
	return nil
}

// chownFargatePath makes a root-materialised config or workspace usable by the
// dropped child without following symbolic links out of that tree.
func chownFargatePath(root string, uid, gid uint32) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to follow symbolic link %s", root)
	}
	return filepath.WalkDir(root, func(path string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return syscall.Lchown(path, int(uid), int(gid))
	})
}

// prepareFargateChildAccess repairs ownership after the supervisor has written
// config and mirrored the workspace as root. SyncBack still runs as root, so
// it can read files created by the child after the attempt.
func prepareFargateChildAccess(paths ...string) error {
	credential, err := fargateChildCredential()
	if err != nil || credential == nil {
		return err
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := chownFargatePath(path, credential.Uid, credential.Gid); err != nil {
			return fmt.Errorf("preparing Fargate child access to %s: %w", path, err)
		}
	}
	return nil
}
