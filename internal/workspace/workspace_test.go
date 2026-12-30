package workspace

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// memS3 is an in-memory double for the S3 API the store uses: it answers
// HEAD, GET, PUT and DELETE for one bucket from a map, replying 404 the
// way the wire does, so the store's real marshalling — and its real
// error shapes — run under test. Its bucket stands by default; the deny
// flags answer 403 per operation the way a scoped identity meets them,
// so access probes can be tested against the permission that is actually
// missing.
type memS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	gets    int
	puts    int
	bucket  bool // whether the bucket stands
	creates int  // CreateBucket calls seen
	// denied records the operations answered 403: keyed "head-bucket",
	// "create-bucket", "get", "put" and "delete".
	denied map[string]bool
	// createBody is the CreateBucket request body, for asserting the
	// region constraint rides along.
	createBody string
}

func newMemS3() *memS3 {
	return &memS3{objects: map[string][]byte{}, bucket: true, denied: map[string]bool{}}
}

// deny makes the named operation answer 403, in the wire's shape: a
// Forbidden error where the operation has one, an AccessDenied document
// where the response carries a body.
func (m *memS3) deny(op string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.denied[op] = true
}

func denied403(method string) *http.Response {
	resp := &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
	if method != http.MethodHead {
		resp.Body = io.NopCloser(strings.NewReader(`<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>no access</Message></Error>`))
	}
	return resp
}

func (m *memS3) Do(r *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/")
	if key == "" {
		// Bucket level: HeadBucket answers the bucket's standing,
		// PutBucket is CreateBucket.
		switch r.Method {
		case http.MethodHead:
			switch {
			case m.denied["head-bucket"]:
				return denied403(r.Method), nil
			case m.bucket:
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
			}
		case http.MethodPut:
			if m.denied["create-bucket"] {
				return denied403(r.Method), nil
			}
			var body []byte
			if r.Body != nil {
				body, _ = io.ReadAll(r.Body)
			}
			m.createBody = string(body)
			m.bucket = true
			m.creates++
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return nil, fmt.Errorf("unexpected bucket method %s", r.Method)
	}
	switch r.Method {
	case http.MethodPut:
		if m.denied["put"] {
			return denied403(r.Method), nil
		}
		var body []byte
		if r.Body != nil { // an empty PutObject arrives bodyless
			body, _ = io.ReadAll(r.Body)
		}
		m.objects[key] = body
		m.puts++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	case http.MethodDelete:
		if m.denied["delete"] {
			return denied403(r.Method), nil
		}
		delete(m.objects, key)
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	case http.MethodGet, http.MethodHead:
		if m.denied["get"] {
			return denied403(r.Method), nil
		}
		data, ok := m.objects[key]
		if !ok {
			resp := &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}
			if r.Method == http.MethodGet {
				resp.Body = io.NopCloser(strings.NewReader(`<?xml version="1.0"?><Error><Code>NoSuchKey</Code><Message>no such key</Message></Error>`))
			}
			return resp, nil
		}
		if r.Method == http.MethodHead {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
		}
		m.gets++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: http.Header{}}, nil
	default:
		return nil, fmt.Errorf("unexpected method %s", r.Method)
	}
}

// memStore builds an S3Store whose client talks to an in-memory bucket,
// and hands back the double so tests can assert on it.
func memStore() (*S3Store, *memS3) {
	mem := newMemS3()
	s := NewS3("ws-bucket", "workspaces", nil)
	client := s3ClientOver(mem)
	s.client = func(context.Context) (*s3.Client, error) { return client, nil }
	return s, mem
}

// s3ClientOver wires an s3 client to an in-memory double: no network,
// the SDK's real request marshalling and error shapes.
func s3ClientOver(mem *memS3) *s3.Client {
	return s3.New(s3.Options{
		Region:      "eu-west-2",
		Credentials: credentials.NewStaticCredentialsProvider("AKIDTEST", "SECRET", ""),
		HTTPClient:  doerFunc(mem.Do),
	})
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = string(body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// contract is the mirror semantics every store must satisfy — the same
// suite runs against the host directory and the in-memory bucket, so a
// store cannot quietly mean something slightly different.
func contract(t *testing.T, mk func(t *testing.T) (Store, Scope, string)) {
	t.Helper()
	ctx := context.Background()
	store, scope, scratch := mk(t)

	// A new item starts clean: no snapshot, an empty mirror, not a fault.
	if has, err := store.HasSnapshot(ctx, scope); err != nil || has {
		t.Fatalf("HasSnapshot on a new item = %v, %v; want false, nil", has, err)
	}
	if err := writeTreeScratch(t, scratch, map[string]string{"stale": "operator's checkout"}); err != nil {
		t.Fatal(err)
	}
	if n, err := store.MirrorIn(ctx, scope, scratch); err != nil || n != 0 {
		t.Fatalf("first MirrorIn = %d, %v; want 0 bytes, nil", n, err)
	}
	if got := readTree(t, scratch); len(got) != 0 {
		t.Fatalf("clean start mirrored %v; want an empty scratch", got)
	}

	// A successful attempt syncs its files back, exactly.
	if err := writeTreeScratch(t, scratch, map[string]string{
		"DESIGN.md":      "retry support, designed",
		"src/parser.go":  "package parser",
		"src/util/helpt": "package util",
	}); err != nil {
		t.Fatal(err)
	}
	want := int64(len("retry support, designed") + len("package parser") + len("package util"))
	n, err := store.SyncBack(ctx, scope, scratch)
	if err != nil || n != want {
		t.Fatalf("SyncBack = %d, %v; want %d bytes, nil", n, err, want)
	}
	if has, err := store.HasSnapshot(ctx, scope); err != nil || !has {
		t.Fatalf("HasSnapshot after a sync = %v, %v; want true, nil", has, err)
	}

	// The next attempt mirrors clean: the wreck's litter is gone, a file
	// the wreck deleted stands again, contents are the store's.
	if err := writeTreeScratch(t, scratch, map[string]string{"wreck": "half-written", "DESIGN.md": "clobbered"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(scratch, "src", "parser.go")); err != nil {
		t.Fatal(err)
	}
	if n, err := store.MirrorIn(ctx, scope, scratch); err != nil || n != want {
		t.Fatalf("second MirrorIn = %d, %v; want %d bytes, nil", n, err, want)
	}
	got := readTree(t, scratch)
	if got["DESIGN.md"] != "retry support, designed" || got["src/parser.go"] != "package parser" {
		t.Fatalf("mirror is not the store's tree exactly: %v", got)
	}
	if _, leaked := got["wreck"]; leaked {
		t.Fatalf("the failed attempt's litter survived the mirror: %v", got)
	}

	// A deleted file stays deleted across the sync-back.
	if err := os.Remove(filepath.Join(scratch, "src", "util", "helpt")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SyncBack(ctx, scope, scratch); err != nil {
		t.Fatal(err)
	}
	if err := writeTreeScratch(t, scratch, map[string]string{"filler": "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MirrorIn(ctx, scope, scratch); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, scratch); len(got["src/util/helpt"]) != 0 {
		if _, ok := got["src/util/helpt"]; ok {
			t.Fatalf("a deleted file came back: %v", got)
		}
	}
}

func writeTreeScratch(t *testing.T, dir string, files map[string]string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	writeTree(t, dir, files)
	return nil
}

func TestLocalStoreContract(t *testing.T) {
	contract(t, func(t *testing.T) (Store, Scope, string) {
		dir := t.TempDir()
		s := Scope{ID: "item-a", Dir: dir}
		return &LocalStore{}, s, filepath.Join(dir, "workspace")
	})
}

func TestS3StoreContract(t *testing.T) {
	contract(t, func(t *testing.T) (Store, Scope, string) {
		s, _ := memStore()
		return s, Scope{ID: "item-a", Dir: t.TempDir()}, filepath.Join(t.TempDir(), "workspace")
	})
}

// TestInterruptedSwapLeavesStoreWhole: the swap is where a sync could
// strand a half tree — the old store moves aside, the new one takes its
// place. A swap that cannot complete must leave the old store standing,
// whole.
func TestInterruptedSwapLeavesStoreWhole(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "workspace-store")
	writeTree(t, dst, map[string]string{"keep": "the durable version"})
	err := replaceDir(dst, filepath.Join(dir, "no-such-new-tree"))
	if err == nil {
		t.Fatal("replaceDir onto a missing source succeeded; want an error")
	}
	if got := readTree(t, dst); got["keep"] != "the durable version" {
		t.Fatalf("the store changed across a failed swap: %v", got)
	}
}

func TestLocalStoreNeverLeavesTheMarkerInTheScratch(t *testing.T) {
	dir := t.TempDir()
	s := &LocalStore{}
	scope := Scope{ID: "item-a", Dir: dir}
	scratch := filepath.Join(dir, "workspace")
	ctx := context.Background()
	writeTreeScratch(t, scratch, map[string]string{"a": "1"})
	if _, err := s.SyncBack(ctx, scope, scratch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MirrorIn(ctx, scope, scratch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(scratch, ".spinloop-synced")); !os.IsNotExist(err) {
		t.Fatalf("the store's marker stood in the scratch: %v", err)
	}
}

// TestLocalStorePreSeededStoreNeedsTheMarker: a workspace-store directory
// an operator placed by hand was never the item's durable workspace —
// HasSnapshot says no, and the mirror starts clean.
func TestLocalStorePreSeededStoreNeedsTheMarker(t *testing.T) {
	dir := t.TempDir()
	s := &LocalStore{}
	scope := Scope{ID: "item-a", Dir: dir}
	scratch := filepath.Join(dir, "workspace")
	writeTree(t, filepath.Join(dir, "workspace-store"), map[string]string{"operator": "stuff"})
	ctx := context.Background()
	if has, err := s.HasSnapshot(ctx, scope); err != nil || has {
		t.Fatalf("HasSnapshot over an unsynced directory = %v, %v; want false, nil", has, err)
	}
	n, err := s.MirrorIn(ctx, scope, scratch)
	if err != nil || n != 0 {
		t.Fatalf("MirrorIn over an unsynced directory = %d, %v; want 0, nil", n, err)
	}
	if got := readTree(t, scratch); len(got) != 0 {
		t.Fatalf("an unsynced directory mirrored into the scratch: %v", got)
	}
}

func TestRoundTripPreservesModesAndLinks(t *testing.T) {
	mk := []func(t *testing.T) (Store, Scope, string){
		func(t *testing.T) (Store, Scope, string) {
			dir := t.TempDir()
			return &LocalStore{}, Scope{ID: "a", Dir: dir}, filepath.Join(dir, "workspace")
		},
		func(t *testing.T) (Store, Scope, string) {
			s, _ := memStore()
			dir := t.TempDir()
			return s, Scope{ID: "roundtrip", Dir: dir}, filepath.Join(dir, "workspace")
		},
	}
	ctx := context.Background()
	for _, newFixture := range mk {
		store, scope, scratch := newFixture(t)
		if err := os.MkdirAll(scratch, 0o755); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(scratch, "build.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(scratch, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scratch, "src", "main.go"), []byte("package main"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("src/main.go", filepath.Join(scratch, "link.go")); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncBack(ctx, scope, scratch); err != nil {
			t.Fatal(err)
		}
		if _, err := store.MirrorIn(ctx, scope, scratch); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(script)
		if err != nil || fi.Mode().Perm()&0o100 == 0 {
			t.Fatalf("the executable bit did not survive: %v %v", fi, err)
		}
		target, err := os.Readlink(filepath.Join(scratch, "link.go"))
		if err != nil || target != "src/main.go" {
			t.Fatalf("the symlink did not survive: %q %v", target, err)
		}
	}
}

func TestS3Excludes(t *testing.T) {
	s, mem := memStore()
	dir := t.TempDir()
	scratch := filepath.Join(dir, "workspace")
	writeTreeScratch(t, scratch, map[string]string{
		"src/app.go":              "package main",
		"node_modules/left-pad/x": "unneeded",
		"deep/pkg/node_modules/y": "also unneeded",
		".venv/lib/sitecustomize": "unneeded",
		".git/objects/ab/cdef":    "git history is workspace state",
		"src/node_modules-not/z":  "kept: the pattern matches names, not substrings",
	})
	want := int64(len("package main") + len("git history is workspace state") + len("kept: the pattern matches names, not substrings"))
	n, err := s.SyncBack(context.Background(), Scope{ID: "a", Dir: dir}, scratch)
	if err != nil || n != want {
		t.Fatalf("SyncBack with excludes = %d, %v; want %d, nil", n, err, want)
	}
	obj := mem.objects["workspaces/items/a.tar.gz"]
	if len(obj) == 0 {
		t.Fatal("no snapshot stands in the bucket")
	}
	files := gunzipTarNames(t, obj)
	for _, want := range []string{"src/app.go", ".git/objects/ab/cdef", "src/node_modules-not/z"} {
		if !files[want] {
			t.Errorf("the snapshot omitted %q, which it should carry: %v", want, keys(files))
		}
	}
	for _, skip := range []string{"node_modules/left-pad/x", "deep/pkg/node_modules/y", ".venv/lib/sitecustomize"} {
		if files[skip] {
			t.Errorf("the snapshot carries %q, which the excludes omit: %v", skip, keys(files))
		}
	}
}

func gunzipTarNames(t *testing.T, data []byte) map[string]bool {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			out[hdr.Name] = true
		}
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestS3SnapshotEscapeIsRefused(t *testing.T) {
	s, mem := memStore()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := "escaped"
	tw.WriteHeader(&tar.Header{Name: "../evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
	tw.Write([]byte(body))
	tw.Close()
	gz.Close()
	mem.objects["workspaces/items/a.tar.gz"] = buf.Bytes()
	dir := t.TempDir()
	scratch := filepath.Join(dir, "workspace")
	if _, err := s.MirrorIn(context.Background(), Scope{ID: "a", Dir: dir}, scratch); err == nil {
		t.Fatal("a snapshot with an escaping entry mirrored; want it refused")
	}
	if _, err := os.Stat(filepath.Join(dir, "evil")); !os.IsNotExist(err) {
		t.Fatal("the escaping entry landed on disk")
	}
}

func TestS3MissingBucketIsNotAnEmptySnapshot(t *testing.T) {
	err := &smithy.GenericAPIError{Code: "NoSuchBucket"}
	if isMissingObject(err) {
		t.Fatal("a missing bucket was treated as a missing snapshot")
	}
	if !isNotFound(err) {
		t.Fatal("bucket-level not-found classification changed")
	}
}

func TestS3KeyPreservesAuthoredTrailingSlashPrefix(t *testing.T) {
	s := NewS3("ws-bucket", "workspaces/", nil)
	if got, want := s.Key("a"), "workspaces//items/a.tar.gz"; got != want {
		t.Fatalf("Key = %q; want legacy key %q", got, want)
	}
	if got, want := s.accessProbeKey(), "workspaces//.access-probe"; got != want {
		t.Fatalf("access probe = %q; want %q", got, want)
	}
}

func TestS3KeyShapeAndPresign(t *testing.T) {
	s := NewS3("ws-bucket", "workspaces", nil)
	if got, want := s.Key("add-retry"), "workspaces/items/add-retry.tar.gz"; got != want {
		t.Fatalf("Key = %q; want %q", got, want)
	}
	s.client = func(context.Context) (*s3.Client, error) { return staticS3Client("eu-west-2"), nil }
	ctx := context.Background()
	getURL, err := s.PresignGet(ctx, "add-retry")
	if err != nil {
		t.Fatal(err)
	}
	// The presigner signed without a network: the URL carries the bucket,
	// the key, and a real SigV4 signature with the store's TTL.
	for _, want := range []string{
		"ws-bucket.s3.eu-west-2.amazonaws.com",
		"/workspaces/items/add-retry.tar.gz",
		"X-Amz-Algorithm=AWS4-HMAC-SHA256",
		"X-Amz-Signature=",
		"X-Amz-Expires=300",
	} {
		if !strings.Contains(getURL, want) {
			t.Errorf("the GET url %s lacks %q", getURL, want)
		}
	}
	putURL, err := s.PresignPut(ctx, "add-retry")
	if err != nil {
		t.Fatal(err)
	}
	if putURL == getURL {
		t.Fatal("the PUT url is the GET url")
	}
	if !strings.Contains(putURL, "X-Amz-Signature=") {
		t.Errorf("the PUT url %s carries no signature", putURL)
	}
	if PresignTTL().Seconds() != 300 {
		t.Fatalf("the presign TTL is %v; want five minutes", PresignTTL())
	}
}

func TestMaskURLs(t *testing.T) {
	in := "curl -fsSL https://ws-bucket.s3.eu-west-2.amazonaws.com/items/a.tar.gz?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKID%2F20260101&X-Amz-Signature=deadbeef -o x"
	out := MaskURLs(in)
	if strings.Contains(out, "deadbeef") || strings.Contains(out, "AKID") {
		t.Fatalf("the mask left credentials standing: %s", out)
	}
	if !strings.Contains(out, "/[presigned]") || !strings.Contains(out, "curl") {
		t.Fatalf("the mask did not erase the URL whole: %s", out)
	}
	lone := "failed with X-Amz-Signature=deadbeef&other=1"
	if out := MaskURLs(lone); strings.Contains(out, "deadbeef") {
		t.Fatalf("the mask left a lone signature: %s", out)
	}
	plain := "https://example.test/v1/chat works, no signature there"
	if got := MaskURLs(plain); got != plain {
		t.Fatalf("the mask erased an ordinary URL: %s", got)
	}
	if MaskURLsErr(nil) != nil {
		t.Fatal("MaskURLsErr(nil) is not nil")
	}
}

func TestNewStoreFromConfig(t *testing.T) {
	if _, err := New(Config{}); err != nil {
		t.Fatalf("the absent section defaults to the local store: %v", err)
	}
	s, err := New(Config{Store: "s3", Bucket: "b"})
	if err != nil {
		t.Fatal(err)
	}
	s3s, ok := s.(*S3Store)
	if !ok || s3s.Prefix != DefaultPrefix || len(s3s.Excludes) == 0 {
		t.Fatalf("the s3 store did not resolve its defaults: %+v", s)
	}
	if _, err := New(Config{Store: "s3"}); err == nil {
		t.Fatal("an s3 store without a bucket was accepted")
	}
	if _, err := New(Config{Store: "nfs"}); err == nil {
		t.Fatal("an unknown store kind was accepted")
	}
}
