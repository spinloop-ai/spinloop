package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultAPISocketName is the socket created when --api-socket is bare.
const DefaultAPISocketName = "spinloop.sock"

// DefaultAPISocketPath returns the default socket beside the daemon's state.
// StateDir applies the normal SPINLOOP_CONFIG_DIR and XDG_CONFIG_HOME rules.
func DefaultAPISocketPath() (string, error) {
	dir, err := StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, DefaultAPISocketName), nil
}

// EnsurePrivateDir creates or repairs a daemon-owned private directory.
// It is used only for the default state directory, never for an arbitrary
// operator-supplied parent.
func EnsurePrivateDir(path string) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("private daemon directory %s is not a real directory", path)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("checking private daemon directory %s: %w", path, err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("creating private daemon directory %s: %w", path, err)
	}
	// MkdirAll follows symlinks. Check the final path again before chmod so a
	// symlink can never turn setup into a chmod of an unrelated target.
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("checking private daemon directory %s: %w", path, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("private daemon directory %s is not a real directory", path)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("setting private daemon directory %s to 0700: %w", path, err)
	}
	return nil
}

// ValidateSocketPath rejects empty, NUL-containing, and abstract socket paths.
func ValidateSocketPath(path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("socket path must not be empty")
	}
	if strings.ContainsRune(path, '\x00') {
		return fmt.Errorf("socket path must not contain a NUL byte")
	}
	if strings.HasPrefix(path, "@") {
		return fmt.Errorf("abstract Unix sockets are not supported; use a filesystem socket path")
	}
	return nil
}
