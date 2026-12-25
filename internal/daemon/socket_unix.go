//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package daemon

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// UnixSocketSupported reports whether this platform provides filesystem Unix
// sockets for listeners and clients.
func UnixSocketSupported() bool { return true }

// ListenUnix opens a filesystem Unix socket for the control API. The initial
// mode is owner-only even when a bearer token is configured; tokenless access
// therefore never relies on a shared directory or a permissive umask.
func ListenUnix(path, _ string) (net.Listener, error) {
	if err := ValidateSocketPath(path); err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating socket parent directory %s: %w", dir, err)
	}
	if err := checkOwnerOnlyDir(dir); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); err == nil {
		return nil, fmt.Errorf("socket path %q already exists; remove it only after confirming that no daemon is using it", path)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("checking socket path %q: %w", path, err)
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listening on Unix socket %q (use a shorter path if the platform rejects it): %w", path, err)
	}
	if unixLn, ok := ln.(*net.UnixListener); ok {
		unixLn.SetUnlinkOnClose(true)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, fmt.Errorf("setting Unix socket %q to 0600: %w", path, err)
	}
	if err := CheckSocketOwnerOnly(path); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// CheckSocketOwnerOnly verifies the filesystem boundary used by UDS. It also
// gives clients the same check before they dial a socket, including clients
// that will send an explicit bearer token.
func CheckSocketOwnerOnly(path string) error {
	if err := ValidateSocketPath(path); err != nil {
		return err
	}
	if err := checkOwnerOnlyDir(filepath.Dir(path)); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("checking Unix socket %q: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("Unix socket path %q is not a socket", path)
	}
	if !ownerOnly(info) {
		return fmt.Errorf("Unix socket %q and its parent must be owned by the current user and have no group or other permissions", path)
	}
	return nil
}

func checkOwnerOnlyDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("checking socket parent directory %q: %w", path, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("socket parent %q is not a real directory", path)
	}
	if !ownerOnly(info) {
		return fmt.Errorf("socket parent directory %q must be owned by the current user and have mode 0700", path)
	}
	return nil
}

func ownerOnly(info os.FileInfo) bool {
	if info.Mode().Perm()&0o077 != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

// AcquireDaemonLock enforces the one-daemon-per-state-directory policy for
// UDS mode. The directory must be private so another user cannot replace the
// lock inode; no-follow opens and inode checks close the remaining replacement
// race. The lock is released by process exit as well as by the returned
// function, so a crash does not leave a permanent stale lock.
func AcquireDaemonLock(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating daemon state directory %s: %w", dir, err)
	}
	if err := checkOwnerOnlyDir(dir); err != nil {
		return nil, fmt.Errorf("daemon state directory %s must be private: %w", dir, err)
	}
	lockPath := filepath.Join(dir, "daemon.lock")
	if info, err := os.Lstat(lockPath); err == nil {
		if !info.Mode().IsRegular() || !ownerOnly(info) {
			return nil, fmt.Errorf("daemon lock path %q is not a private regular file", lockPath)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("checking daemon lock path %q: %w", lockPath, err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening daemon lock %q: %w", lockPath, err)
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !ownerOnly(info) {
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("checking opened daemon lock %q: %w", lockPath, err)
		}
		return nil, fmt.Errorf("daemon lock path %q is not a private regular file", lockPath)
	}
	pathInfo, err := os.Lstat(lockPath)
	if err != nil || !os.SameFile(info, pathInfo) {
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("checking daemon lock path %q: %w", lockPath, err)
		}
		return nil, fmt.Errorf("daemon lock path %q changed while it was being opened", lockPath)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, fmt.Errorf("daemon state directory %s is already in use; stop the other daemon or choose a different SPINLOOP_CONFIG_DIR", dir)
		}
		return nil, fmt.Errorf("locking daemon state directory %s: %w", dir, err)
	}
	pathInfo, err = os.Lstat(lockPath)
	if err != nil || !os.SameFile(info, pathInfo) {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("checking daemon lock path %q after locking: %w", lockPath, err)
		}
		return nil, fmt.Errorf("daemon lock path %q changed after locking", lockPath)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
