package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// runtimeNPMInstallArgs keeps installation inside the generated application,
// even when an ancestor AgentCore project declares npm workspaces.
func runtimeNPMInstallArgs() []string {
	return []string{"install", "--ignore-scripts", "--no-audit", "--no-fund", "--workspaces=false", "--prefix", "."}
}

// runRuntimeNPMInstall installs into a fresh dependency tree when it finds
// pnpm-owned artifacts. The old artifacts are restored if installation fails
// and discarded only after npm succeeds.
func runRuntimeNPMInstall(dir string, env []string) error {
	backupDir, _, err := backupRuntimeNPMArtifacts(dir)
	if err != nil {
		return err
	}
	if err := runRuntimeNPM(dir, runtimeNPMInstallArgs(), env); err != nil {
		if backupDir == "" {
			return err
		}
		return errors.Join(err, restoreRuntimeNPMArtifacts(dir, backupDir, []string{"node_modules", "pnpm-lock.yaml", "package-lock.json"}))
	}
	if backupDir != "" {
		if err := os.RemoveAll(backupDir); err != nil {
			return fmt.Errorf("removing the previous pnpm dependency artifacts: %v", err)
		}
	}
	return nil
}

// backupRuntimeNPMArtifacts detects pnpm's dependency tree or lockfile and
// moves those artifacts aside. A normal npm-managed node_modules directory is
// left in place so routine redeploys remain incremental. The npm lockfile is
// copied rather than moved so npm can use it during the fresh install.
func backupRuntimeNPMArtifacts(dir string) (string, []string, error) {
	needsFreshInstall := false
	for _, name := range []string{"node_modules/.pnpm", "pnpm-lock.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			needsFreshInstall = true
		} else if !os.IsNotExist(err) {
			return "", nil, fmt.Errorf("checking for previous pnpm artifacts in %s: %v", dir, err)
		}
	}
	if !needsFreshInstall {
		return "", nil, nil
	}
	backupDir, err := os.MkdirTemp(dir, ".spinloop-npm-backup-")
	if err != nil {
		return "", nil, fmt.Errorf("creating a pnpm artifact backup in %s: %v", dir, err)
	}
	moved := make([]string, 0, 2)
	fail := func(cause error) error {
		restoreErr := restoreRuntimeNPMArtifacts(dir, backupDir, moved)
		if restoreErr == nil {
			if err := os.RemoveAll(backupDir); err != nil {
				restoreErr = err
			}
		}
		return errors.Join(cause, restoreErr)
	}
	for _, name := range []string{"node_modules", "pnpm-lock.yaml"} {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return "", moved, fail(fmt.Errorf("inspecting the previous pnpm artifact %s: %v", path, err))
		}
		if err := os.Rename(path, filepath.Join(backupDir, name)); err != nil {
			return "", moved, fail(fmt.Errorf("moving the previous pnpm artifact %s aside: %v", path, err))
		}
		moved = append(moved, name)
	}
	lockPath := filepath.Join(dir, "package-lock.json")
	if _, err := os.Stat(lockPath); err == nil {
		if err := copyRuntimeNPMFile(lockPath, filepath.Join(backupDir, "package-lock.json")); err != nil {
			return "", moved, fail(fmt.Errorf("backing up the npm lockfile %s: %v", lockPath, err))
		}
	} else if !os.IsNotExist(err) {
		return "", moved, fail(fmt.Errorf("inspecting the npm lockfile %s: %v", lockPath, err))
	}
	return backupDir, moved, nil
}

func copyRuntimeNPMFile(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file")
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(destination, data, info.Mode().Perm())
}

// restoreRuntimeNPMArtifacts removes partial npm output and puts the moved
// pnpm artifacts and lockfile backup back. It is used only for a fresh-install
// migration; ordinary npm installs are not rolled back destructively.
func restoreRuntimeNPMArtifacts(dir, backupDir string, names []string) error {
	var errs []error
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, fmt.Errorf("removing partial npm artifact %s: %v", path, err))
			continue
		}
		backup := filepath.Join(backupDir, name)
		if _, err := os.Lstat(backup); os.IsNotExist(err) {
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("inspecting the npm artifact backup %s: %v", backup, err))
			continue
		}
		if err := os.Rename(backup, path); err != nil {
			errs = append(errs, fmt.Errorf("restoring the npm artifact %s: %v", path, err))
		}
	}
	if len(errs) == 0 && backupDir != "" {
		if err := os.Remove(backupDir); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("removing the empty npm artifact backup %s: %v", backupDir, err))
		}
	}
	return errors.Join(errs...)
}
