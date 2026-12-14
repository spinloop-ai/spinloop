package workspace

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// runSessionScript runs one mirror script the way the session does: the
// interpreter with the script inline and its arguments in the
// environment. A tool the test host does not have skips its round trip
// rather than faking the interpreter.
func runSessionScript(t *testing.T, tool, script string, env map[string]string) {
	t.Helper()
	if _, err := exec.LookPath(tool); err != nil {
		t.Skipf("%s not on PATH", tool)
	}
	var flag string
	switch tool {
	case "node":
		flag = "-e"
	default:
		flag = "-c"
	}
	cmd := exec.Command(tool, flag, script)
	cmd.Env = append(os.Environ(), mapSlice(env)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s script: %v\noutput: %s", tool, err, out)
	}
}

func mapSlice(m map[string]string) []string {
	var s []string
	for k, v := range m {
		s = append(s, k+"="+v)
	}
	return s
}

// seedTree writes a workspace that touches every shape the mirror must
// carry: nested directories, an executable file, a symlink, and an
// excluded directory that must never ride along.
func seedTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string, mode os.FileMode) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", "# work\n", 0o644)
	write("src/main.go", "package main\n", 0o644)
	write("src/util/helper.go", "package util\n", 0o644)
	write("run.sh", "#!/bin/sh\necho hi\n", 0o755)
	write("node_modules/pkg/index.js", "module.exports = 1\n", 0o644)
	write("deep/node_modules/x.js", "nope\n", 0o644)
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("README.md", filepath.Join(root, "link.md")); err != nil {
		t.Fatal(err)
	}
	return root
}

func walkNames(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	return names
}

// sessionPack runs a session packer over seedTree and reads the tarball
// back with the HOST's untarGz: the bytes python3 or node produced must
// be exactly what the factory reads after a sync-back.
func TestSessionPackers_RoundTripThroughTheHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	source := seedTree(t)
	excludes := []string{"node_modules", ".venv"}
	for _, tool := range []string{"python3", "node"} {
		t.Run(tool, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "snapshot.tar.gz")
			runSessionScript(t, tool, SessionPackScript(tool), map[string]string{
				"SPINLOOP_WORKSPACE_ROOT":     source,
				"SPINLOOP_WORKSPACE_OUT":      out,
				"SPINLOOP_WORKSPACE_EXCLUDES": strings.Join(excludes, "\x1f"),
			})
			restore := t.TempDir()
			f, err := os.Open(out)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := untarGz(f, restore); err != nil {
				t.Fatalf("the host could not read %s's archive: %v", tool, err)
			}
			got := walkNames(t, restore)
			want := []string{"README.md", "deep", "empty", "link.md", "run.sh", "src", "src/main.go", "src/util", "src/util/helper.go"}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("restored tree = %v, want %v", got, want)
			}
			body, err := os.ReadFile(filepath.Join(restore, "src", "main.go"))
			if err != nil || string(body) != "package main\n" {
				t.Errorf("src/main.go = %q, %v", body, err)
			}
			if _, err := os.Stat(filepath.Join(restore, "node_modules")); err == nil {
				t.Error("node_modules rode along, excludes missed it")
			}
			if _, err := os.Stat(filepath.Join(restore, "deep", "node_modules")); err == nil {
				t.Error("a nested node_modules rode along")
			}
			fi, err := os.Stat(filepath.Join(restore, "run.sh"))
			if err != nil || fi.Mode()&0o111 == 0 {
				t.Errorf("run.sh lost its executable bit: %v %v", fi, err)
			}
			target, err := os.Readlink(filepath.Join(restore, "link.md"))
			if err != nil || target != "README.md" {
				t.Errorf("the symlink came back wrong: %q, %v", target, err)
			}
		})
	}
}

// The host's own tarGz must read back apart a session that packs with
// tar, python3 or node: the store's snapshots predate the packer probe,
// and any of the three has to be able to pull one.
func TestSessionPackers_UnpackTheHostArchive(t *testing.T) {
	source := seedTree(t)
	var buf bytes.Buffer
	if _, err := tarGz(&buf, source, []string{"node_modules", ".venv"}); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"python3", "node"} {
		t.Run(tool, func(t *testing.T) {
			dir := t.TempDir()
			tb := filepath.Join(t.TempDir(), "snapshot.tar.gz")
			if err := os.WriteFile(tb, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			runSessionScript(t, tool, SessionUnpackScript(tool), map[string]string{
				"SPINLOOP_WORKSPACE_TARBALL": tb,
				"SPINLOOP_WORKSPACE_DIR":     dir,
			})
			got := walkNames(t, dir)
			want := []string{"README.md", "deep", "empty", "link.md", "run.sh", "src", "src/main.go", "src/util", "src/util/helper.go"}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("unpacked tree = %v, want %v", got, want)
			}
			body, err := os.ReadFile(filepath.Join(dir, "README.md"))
			if err != nil || string(body) != "# work\n" {
				t.Errorf("README.md = %q, %v", body, err)
			}
			fi, err := os.Stat(filepath.Join(dir, "run.sh"))
			if err != nil || fi.Mode()&0o111 == 0 {
				t.Errorf("run.sh not executable after %s unpacked it: %v %v", tool, fi, err)
			}
		})
	}
}

// A long name — past what a bare ustar header holds — survives the host
// reader into a session packer's hands and back: pax and GNU long-name
// records are exactly the pathologies the session must not choke on.
func TestSessionPackers_LongNames(t *testing.T) {
	long := strings.Repeat("very-long-directory/", 8) + "target.txt"
	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, filepath.Dir(long)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, filepath.FromSlash(long)), []byte("deep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := tarGz(&buf, source, nil); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"python3", "node"} {
		t.Run(tool, func(t *testing.T) {
			dir := t.TempDir()
			tb := filepath.Join(t.TempDir(), "snapshot.tar.gz")
			if err := os.WriteFile(tb, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			runSessionScript(t, tool, SessionUnpackScript(tool), map[string]string{
				"SPINLOOP_WORKSPACE_TARBALL": tb,
				"SPINLOOP_WORKSPACE_DIR":     dir,
			})
			body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(long)))
			if err != nil || string(body) != "deep\n" {
				t.Errorf("the long name did not survive %s: %q, %v", tool, body, err)
			}
		})
	}
}

func TestSelectSessionTool(t *testing.T) {
	for _, tc := range []struct {
		out     string
		want    string
		wantErr bool
	}{
		{"tar\n", "tar", false},
		{"python3\n", "python3", false},
		{"node\n", "node", false},
		{"", "", true},
		{"\n", "", true},
	} {
		got, err := SelectSessionTool(tc.out)
		if tc.wantErr {
			if err == nil {
				t.Errorf("no packer should be a fault: %q", tc.out)
			}
			continue
		}
		if got != tc.want || err != nil {
			t.Errorf("SelectSessionTool(%q) = %q, %v; want %q", tc.out, got, err, tc.want)
		}
	}
}
