package workspace

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// The contract suite proves what the stores do; this file proves what
// they say when the ground moves under them — an unreadable file, a
// wedged bucket, a snapshot that lies — and covers the plain helpers the
// notes are built from.

func TestFormatBytes(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1023, "1023 B"},
		{1024, "1.0 KB"},
		{4096, "4.0 KB"},
		{5 * 1024 * 1024, "5.0 MB"},
		{3*1024*1024*1024 + 512*1024*1024, "3.5 GB"},
		{1024 * 1024 * 1024 * 1024, "1.0 TB"},
		// A petabyte stays in TB rather than inventing a unit: the note
		// reads large, not absurd.
		{2 * 1024 * 1024 * 1024 * 1024, "2.0 TB"},
	} {
		if got := FormatBytes(tc.in); got != tc.want {
			t.Errorf("FormatBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRetireStore(t *testing.T) {
	t.Run("no store directory retires nothing", func(t *testing.T) {
		ok, err := RetireStore(Scope{ID: "a", Dir: t.TempDir()}, func(string, string) error {
			t.Error("aside ran with nothing to move")
			return nil
		})
		if err != nil || ok {
			t.Fatalf("ok=%v err=%v; want false, nil", ok, err)
		}
	})

	t.Run("an empty store directory retires nothing", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "workspace-store"), 0o755); err != nil {
			t.Fatal(err)
		}
		ok, err := RetireStore(Scope{ID: "a", Dir: dir}, func(string, string) error {
			t.Error("aside ran with nothing to move")
			return nil
		})
		if err != nil || ok {
			t.Fatalf("ok=%v err=%v; want false, nil", ok, err)
		}
	})

	t.Run("a real snapshot is never retired", func(t *testing.T) {
		dir := t.TempDir()
		store := filepath.Join(dir, "workspace-store")
		if err := os.MkdirAll(store, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store, localMarker), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		ok, err := RetireStore(Scope{ID: "a", Dir: dir}, func(string, string) error {
			t.Error("aside ran on a synced store")
			return nil
		})
		if err != nil || ok {
			t.Fatalf("ok=%v err=%v; want false, nil", ok, err)
		}
	})

	t.Run("an unsynced store moves aside whole", func(t *testing.T) {
		dir := t.TempDir()
		store := filepath.Join(dir, "workspace-store")
		if err := os.MkdirAll(filepath.Join(store, "deep"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store, "deep", "file"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		aside := filepath.Join(dir, "relocated-stamp")
		if err := os.MkdirAll(aside, 0o755); err != nil {
			t.Fatal(err)
		}
		ok, err := RetireStore(Scope{ID: "a", Dir: dir}, func(from, name string) error {
			if name != "workspace-store" {
				t.Errorf("aside told name %q; want workspace-store", name)
			}
			return os.Rename(from, filepath.Join(aside, name))
		})
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v; want true, nil", ok, err)
		}
		if _, err := os.Stat(filepath.Join(aside, "workspace-store", "deep", "file")); err != nil {
			t.Fatalf("the store did not move whole: %v", err)
		}
	})

	t.Run("a failing aside fails the retirement", func(t *testing.T) {
		dir := t.TempDir()
		store := filepath.Join(dir, "workspace-store")
		if err := os.MkdirAll(store, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store, "file"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		ok, err := RetireStore(Scope{ID: "a", Dir: dir}, func(string, string) error {
			return errors.New("cross-device link")
		})
		if err == nil || ok {
			t.Fatalf("ok=%v err=%v; want false, an error", ok, err)
		}
		// The store is left standing: a retirement that could not move it
		// must not have destroyed it either.
		if _, err := os.Stat(filepath.Join(store, "file")); err != nil {
			t.Fatalf("the store was damaged by the failed retirement: %v", err)
		}
	})
}

func TestWalkAndTreeSizeFaults(t *testing.T) {
	// treeSize over a directory that does not stand reports the fault —
	// the mirror's byte count never silently reads zero.
	if _, err := treeSize(filepath.Join(t.TempDir(), "nope"), nil); err == nil {
		t.Fatal("treeSize over a missing directory said nothing")
	}

	dir := t.TempDir()
	fifo := filepath.Join(dir, "socket")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "real"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := treeSize(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("treeSize = %d; the fifo was counted, want just the regular file's 5", n)
	}
}

// makeUnreadable chmods a file to nothing and checks the read really
// fails — as root the bit is advisory, and the test says so rather than
// pretending.
func makeUnreadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("the test user can read a 0000 file; the fault cannot be staged here")
	}
}

func TestCopyTreeFaults(t *testing.T) {
	t.Run("an unreadable file fails the copy", func(t *testing.T) {
		root := t.TempDir()
		src := filepath.Join(root, "src")
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(src, "secret")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		makeUnreadable(t, f)
		if _, err := copyTree(src, filepath.Join(root, "dst")); err == nil {
			t.Fatal("copyTree read past an unreadable file in silence")
		}
	})

	t.Run("an unwritable destination fails the copy", func(t *testing.T) {
		root := t.TempDir()
		src := filepath.Join(root, "src")
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		ro := filepath.Join(root, "ro")
		if err := os.MkdirAll(ro, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
		if _, err := copyTree(src, filepath.Join(ro, "dst")); err == nil {
			t.Fatal("copyTree wrote into an unwritable parent in silence")
		}
	})
}

func TestReplaceDirFaultsLeaveTheOldTreeStanding(t *testing.T) {
	// dst stands in a read-only parent: the swap's first rename cannot
	// even move it aside, and the old tree must stand untouched — an
	// interrupted sync never loses what the store already held.
	root := t.TempDir()
	ro := filepath.Join(root, "ro")
	dst := filepath.Join(ro, "target")
	if err := os.MkdirAll(filepath.Join(dst, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "keep"), []byte("the old tree"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "fresh")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })

	if err := replaceDir(dst, src); err == nil {
		t.Fatal("the swap into an unwritable parent ended clean")
	}
	if _, err := os.Stat(filepath.Join(ro, "target.old")); !os.IsNotExist(err) {
		t.Fatalf("a .old directory was left behind: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dst, "keep"))
	if err != nil || string(data) != "the old tree" {
		t.Fatalf("the failed swap damaged the old dst: %q %v", data, err)
	}
}

func TestTarGzFaults(t *testing.T) {
	t.Run("an unreadable file fails the pack", func(t *testing.T) {
		dir := t.TempDir()
		f := filepath.Join(dir, "secret")
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		makeUnreadable(t, f)
		if _, err := tarGz(io.Discard, dir, nil); err == nil {
			t.Fatal("tarGz packed past an unreadable file in silence")
		}
	})
}

func TestUntarGzFaults(t *testing.T) {
	t.Run("garbage is not a snapshot", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := untarGz(strings.NewReader("not gzip at all"), filepath.Join(dir, "scratch")); err == nil {
			t.Fatal("a snapshot of garbage unpacked clean")
		}
	})

	t.Run("a link out of the workspace is dropped, the rest lands", func(t *testing.T) {
		dir := t.TempDir()
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		body := []byte("kept")
		if err := tw.WriteHeader(&tar.Header{Name: "escape", Typeflag: tar.TypeSymlink, Linkname: "../outside", Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: "real", Typeflag: tar.TypeReg, Size: int64(len(body)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
		// A fifo entry: nothing the workspace can meaningfully store,
		// skipped without failing the whole snapshot.
		if err := tw.WriteHeader(&tar.Header{Name: "pipe", Typeflag: tar.TypeFifo, Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		scratch := filepath.Join(dir, "scratch")
		total, err := untarGz(bytes.NewReader(buf.Bytes()), scratch)
		if err != nil {
			t.Fatalf("untarGz: %v", err)
		}
		if total != int64(len(body)) {
			t.Errorf("total = %d; want %d", total, len(body))
		}
		if _, err := os.Lstat(filepath.Join(scratch, "escape")); err == nil {
			t.Fatal("the escaping link stood in the scratch")
		}
		data, err := os.ReadFile(filepath.Join(scratch, "real"))
		if err != nil || string(data) != "kept" {
			t.Fatalf("the ordinary file did not land: %q %v", data, err)
		}
		if _, err := os.Lstat(filepath.Join(scratch, "pipe")); err == nil {
			t.Fatal("the fifo entry was created")
		}
	})
}

func TestUntarGzDoesNotWriteThroughSnapshotSymlinks(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "nested", Mode: 0o777}); err != nil {
		t.Fatal(err)
	}
	body := []byte("must not escape")
	if err := tw.WriteHeader(&tar.Header{Name: "link/escaped", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(dir, "scratch")
	if _, err := untarGz(bytes.NewReader(buf.Bytes()), scratch); err == nil {
		t.Fatal("a file entry followed a snapshot symlink")
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped")); !os.IsNotExist(err) {
		t.Fatal("the snapshot wrote outside its scratch directory")
	}

	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "outside"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := snapshotDirs(root, "link"); err == nil {
		t.Fatal("snapshotDirs followed a symlink parent")
	}
}

func TestWorkspaceRejectsChainedEscapingSymlinks(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, header := range []*tar.Header{
		{Name: "x", Typeflag: tar.TypeSymlink, Linkname: ".", Mode: 0o777},
		{Name: "a", Typeflag: tar.TypeSymlink, Linkname: "x/..", Mode: 0o777},
	} {
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(dir, "scratch")
	if _, err := untarGz(bytes.NewReader(buf.Bytes()), scratch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(scratch, "a")); !os.IsNotExist(err) {
		t.Fatal("a chained escaping symlink survived extraction")
	}

	source := filepath.Join(dir, "source")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("x/..", filepath.Join(source, "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := copyTree(source, filepath.Join(dir, "copy")); err == nil {
		t.Fatal("copyTree preserved an escaping symlink")
	}
	if _, err := tarGz(io.Discard, source, nil); err == nil {
		t.Fatal("tarGz archived an escaping symlink")
	}
}

// failingMem answers every verb with a plain server fault, the way a
// bucket under an outage answers.
type failingMem struct{ status int }

func (f failingMem) Do(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: f.status,
		Body:       io.NopCloser(strings.NewReader(`<?xml version="1.0"?><Error><Code>InternalError</Code><Message>buckets do this</Message></Error>`)),
		Header:     http.Header{},
	}, nil
}

func faultStore(status int) *S3Store {
	s := NewS3("ws-bucket", "workspaces", nil)
	client := s3.New(s3.Options{
		Region:      "eu-west-2",
		Credentials: credentials.NewStaticCredentialsProvider("AKIDTEST", "SECRET", ""),
		HTTPClient:  doerFunc(failingMem{status: status}.Do),
	})
	s.client = func(context.Context) (*s3.Client, error) { return client, nil }
	return s
}

// A wedged bucket is a fault, never a clean start: the store must not
// answer "no snapshot" when the truth is "I could not look".
func TestS3FaultIsNotAMiss(t *testing.T) {
	ctx := context.Background()
	s := faultStore(http.StatusInternalServerError)
	scope := Scope{ID: "a"}

	if has, err := s.HasSnapshot(ctx, scope); err == nil || has {
		t.Fatalf("HasSnapshot over a 500 said has=%v err=%v; want false and a fault", has, err)
	}
	dir := t.TempDir()
	scratch := filepath.Join(dir, "workspace")
	if _, err := s.MirrorIn(ctx, scope, scratch); err == nil {
		t.Fatal("MirrorIn over a 500 fetched an empty scratch in silence — a clean start the bucket never granted")
	}
	if err := os.WriteFile(filepath.Join(scratch, "work"), []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SyncBack(ctx, scope, scratch); err == nil {
		t.Fatal("SyncBack over a 500 ended clean")
	}
}

// clientErr stands in for a chain that cannot resolve at all.
func TestS3ClientFaultSurfaces(t *testing.T) {
	ctx := context.Background()
	s := NewS3("ws-bucket", "workspaces", nil)
	s.client = func(context.Context) (*s3.Client, error) {
		return nil, errors.New("no credentials in the environment")
	}
	scope := Scope{ID: "a"}
	if _, err := s.HasSnapshot(ctx, scope); err == nil || !strings.Contains(err.Error(), "no credentials") {
		t.Fatalf("HasSnapshot hid the chain's fault: %v", err)
	}
	if _, err := s.MirrorIn(ctx, scope, filepath.Join(t.TempDir(), "ws")); err == nil {
		t.Fatal("MirrorIn ended clean with no client")
	}
	if _, err := s.SyncBack(ctx, scope, t.TempDir()); err == nil {
		t.Fatal("SyncBack ended clean with no client")
	}
}

func TestMaskURLsErrCoversWrappedFaults(t *testing.T) {
	url := "https://ws.s3.test/ws/items/a.tar.gz?X-Amz-Signature=deadbeef&X-Amz-Credential=AKID"
	inner := errors.New("curl failed against " + url)
	got := MaskURLsErr(fmt.Errorf("uploading: %w", inner))
	if strings.Contains(got.Error(), "deadbeef") || strings.Contains(got.Error(), "AKID") {
		t.Fatalf("the signature survived the masking: %v", got)
	}
	if !strings.Contains(got.Error(), "curl failed") {
		t.Fatalf("the fault's own words were lost: %v", got)
	}
	if MaskURLsErr(nil) != nil {
		t.Error("MaskURLsErr(nil) is not nil")
	}
	plain := errors.New("disk full")
	if MaskURLsErr(plain).Error() != "disk full" {
		t.Error("an ordinary fault was rewritten")
	}
	if (&ResponseStatus{}).Error() == "" {
		t.Error("the status seam carries no message")
	}
}

func TestSnapshotExcludes(t *testing.T) {
	def := NewS3("b", "", nil)
	if got := def.SnapshotExcludes(); len(got) != len(DefaultExcludes) || got[0] != DefaultExcludes[0] {
		t.Errorf("the default excludes did not stand: %v", got)
	}
	custom := NewS3("b", "p", []string{"target"})
	if got := custom.SnapshotExcludes(); len(got) != 1 || got[0] != "target" {
		t.Errorf("custom excludes did not stand: %v", got)
	}
	if def.Prefix != DefaultPrefix {
		t.Errorf("the empty prefix did not take the default: %q", def.Prefix)
	}
}

// The real client constructors run offline — no network, no resolved
// credentials — and the chain-less default still names a region, because
// a presigned URL without one is unsigned nonsense.
func TestClientConstructionSmoke(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	ctx := context.Background()

	c, err := defaultS3Client(ctx)
	if err != nil || c == nil {
		t.Fatalf("defaultS3Client without a region: %v", err)
	}
	if got := c.Options().Region; got == "" {
		t.Error("the client resolved no region — a presign would be nonsense")
	}
	if c := staticS3Client("eu-west-2"); c == nil || c.Options().Region != "eu-west-2" {
		t.Error("staticS3Client built no client for the named region")
	}
}
