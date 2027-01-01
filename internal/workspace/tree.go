package workspace

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// excluded reports whether a name pattern from the store's excludes set
// matches one path element: the patterns match names, not paths, so
// "node_modules" omits the tree at any depth.
// safeWorkspaceSymlinkTarget is deliberately conservative. Absolute targets
// and any `..` component are rejected rather than cleaned: cleaning can hide a
// chain such as x -> . followed by a -> x/.., whose effective target is outside
// the workspace even though the cleaned string looks local.
func safeWorkspaceSymlinkTarget(target string) bool {
	if target == "" || path.IsAbs(target) || filepath.IsAbs(target) {
		return false
	}
	for _, elem := range strings.Split(strings.ReplaceAll(target, "\\", "/"), "/") {
		if elem == ".." {
			return false
		}
	}
	return true
}

func excluded(excludes []string, elem string) bool {
	for _, pattern := range excludes {
		if ok, err := filepath.Match(pattern, elem); err == nil && ok {
			return true
		}
	}
	return false
}

// checkWorkspaceRoot rejects a symlink or non-directory at the workspace
// root itself. Nested entries are checked separately below; a root link would
// otherwise make a root-side sync read or replace a tree outside the workspace.
func checkWorkspaceRoot(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("workspace root %q is not a real directory", dir)
	}
	return nil
}

// walk visits the tree under dir in a stable order, skipping directories
// the excludes set omits and files that are neither regular nor symlinks.
// rel is the path relative to dir, always with forward slashes so the
// tar entries match whatever host tarred them.
func walk(dir string, excludes []string, fn func(rel string, info os.FileInfo) error) error {
	if err := checkWorkspaceRoot(dir); err != nil {
		return err
	}
	var rec func(cur string) error
	rec = func(cur string) error {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return err
		}
		for _, e := range entries {
			p := filepath.Join(cur, e.Name())
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			info, err := e.Info()
			if err != nil {
				return err
			}
			if e.IsDir() {
				if excluded(excludes, e.Name()) {
					continue
				}
				if err := fn(rel, info); err != nil {
					return err
				}
				if err := rec(p); err != nil {
					return err
				}
				continue
			}
			switch {
			case info.Mode()&os.ModeSymlink != 0:
			case info.Mode().IsRegular():
			default:
				continue // sockets, devices, fifos: not workspace state
			}
			if err := fn(rel, info); err != nil {
				return err
			}
		}
		return nil
	}
	return rec(dir)
}

// treeSize is the bytes the tree's regular files hold — what a mirror
// moves, which is what the log note carries.
func treeSize(dir string, excludes []string) (int64, error) {
	var total int64
	err := walk(dir, excludes, func(rel string, info os.FileInfo) error {
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// copyTree copies src into dst exactly — regular files with their mode
// bits, symlinks as links, directories as directories — through a
// temporary sibling directory that takes dst's place in one rename, so a
// copy interrupted mid-way leaves whatever stood at dst whole.
func copyTree(src, dst string) (int64, error) {
	if err := os.MkdirAll(src, 0o755); err != nil {
		return 0, err
	}
	if err := checkWorkspaceRoot(src); err != nil {
		return 0, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp-*")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmp) // a no-op once the rename below has succeeded
	var total int64
	err = walk(src, nil, func(rel string, info os.FileInfo) error {
		p := filepath.Join(tmp, rel)
		switch {
		case info.IsDir():
			return os.MkdirAll(p, info.Mode().Perm()|0o700)
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(filepath.Join(src, rel))
			if err != nil {
				return err
			}
			if !safeWorkspaceSymlinkTarget(target) {
				return fmt.Errorf("the workspace contains an escaping symlink: %q", rel)
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return err
			}
			return os.Symlink(target, p)
		default:
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return err
			}
			data, err := os.ReadFile(filepath.Join(src, rel))
			if err != nil {
				return err
			}
			total += int64(len(data))
			return os.WriteFile(p, data, info.Mode().Perm()|0o600)
		}
	})
	if err != nil {
		return 0, err
	}
	if err := replaceDir(dst, tmp); err != nil {
		return 0, err
	}
	return total, nil
}

// replaceDir puts the tree at src where dst stands, atomically enough for
// an interrupted attempt to have left the old tree whole: the old dst
// moves aside, the new one takes its place, the old one goes.
func replaceDir(dst, src string) error {
	var aside string
	if _, err := os.Stat(dst); err == nil {
		aside = dst + ".old"
		if err := os.RemoveAll(aside); err != nil {
			return err
		}
		if err := os.Rename(dst, aside); err != nil {
			return err
		}
	}
	if err := os.Rename(src, dst); err != nil {
		if aside != "" {
			_ = os.Rename(aside, dst) // restore what the rename could not replace
		}
		return err
	}
	if aside != "" {
		_ = os.RemoveAll(aside)
	}
	return nil
}

// tarGz writes the tree under dir to w as one gzipped tar, omitting the
// excludes set, and returns the bytes the tree's files held.
func tarGz(w io.Writer, dir string, excludes []string) (int64, error) {
	if err := checkWorkspaceRoot(dir); err != nil {
		return 0, err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	var total int64
	err := walk(dir, excludes, func(rel string, info os.FileInfo) error {
		hdr := &tar.Header{
			Name:    rel,
			Mode:    int64(info.Mode().Perm()),
			ModTime: info.ModTime(),
		}
		switch {
		case info.IsDir():
			hdr.Typeflag = tar.TypeDir
			hdr.Name = strings.TrimSuffix(hdr.Name, "/") + "/"
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			if !safeWorkspaceSymlinkTarget(target) {
				return fmt.Errorf("the workspace contains an escaping symlink: %q", rel)
			}
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = target
		default:
			data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			total += int64(len(data))
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(data))
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			_, err = tw.Write(data)
			return err
		}
		return tw.WriteHeader(hdr)
	})
	if err != nil {
		return 0, err
	}
	if err := tw.Close(); err != nil {
		return 0, err
	}
	if err := gz.Close(); err != nil {
		return 0, err
	}
	return total, nil
}

// snapshotDirs creates the parent directories of a snapshot entry without
// ever following a symlink. A snapshot is untrusted input: MkdirAll alone is
// insufficient because an earlier tar entry may have created a link at any
// parent component.
func snapshotDirs(root, rel string) error {
	if rel == "." || rel == "" {
		return nil
	}
	current := root
	for _, elem := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		if elem == "" || elem == "." {
			continue
		}
		current = filepath.Join(current, elem)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0o700); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("the snapshot path crosses a non-directory or symlink: %q", rel)
		}
	}
	return nil
}

// snapshotEntryPath validates and returns one entry path, creating only its
// safe parent directories. The final component is checked by the caller because
// regular files, directories and links have different existing-path rules.
func snapshotEntryPath(root, rel string) (string, error) {
	rel = filepath.Clean(filepath.FromSlash(rel))
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("the snapshot escapes its directory: %q", rel)
	}
	if err := snapshotDirs(root, filepath.Dir(rel)); err != nil {
		return "", err
	}
	return filepath.Join(root, rel), nil
}

func snapshotRejectSymlink(p string) error {
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("the snapshot path crosses a symlink: %q", p)
	}
	return nil
}

// untarGz reads one gzipped tar into dir — which it wipes first, the way
// every mirror wipes its scratch — and returns the bytes its files hold.
func untarGz(r io.Reader, dir string) (int64, error) {
	if err := os.RemoveAll(dir); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		// Confine every entry under dir: a snapshot is read, not trusted.
		p, err := snapshotEntryPath(dir, hdr.Name)
		if err != nil {
			return 0, err
		}
		rel := filepath.Clean(filepath.FromSlash(hdr.Name))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := snapshotRejectSymlink(p); err != nil {
				return 0, err
			}
			info, err := os.Lstat(p)
			if os.IsNotExist(err) {
				if err := os.Mkdir(p, os.FileMode(hdr.Mode)|0o700); err != nil {
					return 0, err
				}
			} else if err != nil {
				return 0, err
			} else if !info.IsDir() {
				return 0, fmt.Errorf("the snapshot directory entry is not a directory: %q", rel)
			}
		case tar.TypeSymlink:
			if err := snapshotRejectSymlink(p); err != nil {
				return 0, err
			}
			if !safeWorkspaceSymlinkTarget(hdr.Linkname) {
				continue // a link out of the workspace is not workspace state
			}
			if err := os.Symlink(hdr.Linkname, p); err != nil {
				return 0, err
			}
		case tar.TypeReg:
			if err := snapshotRejectSymlink(p); err != nil {
				return 0, err
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return 0, err
			}
			total += int64(len(data))
			if err := os.WriteFile(p, data, os.FileMode(hdr.Mode)|0o600); err != nil {
				return 0, err
			}
		}
	}
	return total, nil
}
