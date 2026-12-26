//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func unixStatus(t *testing.T, socketPath, token string) int {
	t.Helper()
	return unixRequestStatus(t, socketPath, token, "/v1/engines")
}

func unixRequestStatus(t *testing.T, socketPath, token, path string) int {
	t.Helper()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	req, err := http.NewRequest(http.MethodGet, "http://localhost"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestListenUnixPrivateTokenless(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join("socket", "api.sock")
	ln, err := ListenUnix(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := CheckSocketOwnerOnly(path); err != nil {
		t.Fatalf("private socket failed ownership check: %v", err)
	}
	for _, want := range []struct {
		path string
		mode os.FileMode
	}{
		{path: filepath.Dir(path), mode: 0o700},
		{path: path, mode: 0o600},
	} {
		info, err := os.Stat(want.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want.mode {
			t.Errorf("%s mode = %o, want %o", want.path, info.Mode().Perm(), want.mode)
		}
	}

	d := multiEngineTestDaemon(t)
	srv := &http.Server{Handler: d.Handler("")}
	go srv.Serve(ln)
	defer srv.Close()
	if code := unixStatus(t, path, ""); code != http.StatusOK {
		t.Fatalf("private tokenless request = %d, want 200", code)
	}
}

func TestListenUnixRefusesUnsafeTokenlessParent(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := ListenUnix(filepath.Join("shared", "api.sock"), "")
	if ln != nil {
		ln.Close()
		t.Fatal("unsafe tokenless socket opened")
	}
	if err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("unsafe tokenless error = %v, want a 0700 permission hint", err)
	}
}

func TestUnixSocketBearerAuthentication(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join("socket", "api.sock")
	ln, err := ListenUnix(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	d := multiEngineTestDaemon(t)
	srv := &http.Server{Handler: d.Handler("tok")}
	go srv.Serve(ln)
	defer srv.Close()

	for _, token := range []string{"", "wrong"} {
		if code := unixStatus(t, path, token); code != http.StatusUnauthorized {
			t.Errorf("token %q request = %d, want 401", token, code)
		}
	}
	if code := unixStatus(t, path, "tok"); code != http.StatusOK {
		t.Fatalf("correct token request = %d, want 200", code)
	}
}

func TestUnixPing(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join("socket", "api.sock")
	ln, err := ListenUnix(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	d := multiEngineTestDaemon(t)
	srv := &http.Server{Handler: d.Handler("tok")}
	go srv.Serve(ln)
	defer srv.Close()

	if code := unixRequestStatus(t, path, "tok", "/v1/ping"); code != http.StatusOK {
		t.Fatalf("authenticated UDS ping = %d, want 200", code)
	}
	if code := unixRequestStatus(t, path, "", "/v1/ping"); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated UDS ping = %d, want 401", code)
	}
}

func TestUnixAliasTransportUsesConnectionMarker(t *testing.T) {
	d := multiEngineTestDaemon(t)
	calls := 0
	d.ListAliases = func() ([]string, error) {
		calls++
		return []string{}, nil
	}
	handler := d.Handler("")
	newRequest := func(remote string, unix bool) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/v1/aliases", nil)
		req.RemoteAddr = remote
		if unix {
			req = req.WithContext(UnixConnContext(req.Context(), nil))
		}
		return req
	}

	spoofed := newRequest("127.0.0.1:1234", true)
	if requestLoopback(spoofed) {
		t.Error("a UDS peer name was treated as TCP loopback")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, spoofed)
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("permitted UDS alias request = %d, resolver calls %d; want 200 and one", rec.Code, calls)
	}

	remote := newRequest("192.0.2.1:1234", false)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, remote)
	if rec.Code != http.StatusUnauthorized || calls != 1 {
		t.Fatalf("remote tokenless alias request = %d, resolver calls %d; want 401 and no new call", rec.Code, calls)
	}
}

func TestUnixRequestLogUsesFixedRemoteLabel(t *testing.T) {
	var buf bytes.Buffer
	logger := NewLogger(&buf, slog.LevelDebug)
	handler := summarize(logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "http://localhost/v1/engines?token=secret", nil)
	req.RemoteAddr = "sensitive-peer"
	req.Header.Set("Authorization", "Bearer secret")
	req = req.WithContext(UnixConnContext(req.Context(), nil))
	handler.ServeHTTP(httptest.NewRecorder(), req)

	log := buf.String()
	if !strings.Contains(log, "remote=unix") {
		t.Fatalf("UDS log does not carry fixed transport label: %s", log)
	}
	for _, forbidden := range []string{"sensitive-peer", "secret", "Bearer"} {
		if strings.Contains(log, forbidden) {
			t.Errorf("UDS log contains %q: %s", forbidden, log)
		}
	}
}

func TestEnsurePrivateDirRefusesSymlink(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("target", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("target", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", "link"); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir("link"); err == nil {
		t.Fatal("symlink was accepted as a private directory")
	}
	info, err := os.Stat("target")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("symlink target mode changed to %o", info.Mode().Perm())
	}
}

func TestAcquireDaemonLockRefusesSharedStateDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("state", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("state", 0o755); err != nil {
		t.Fatal(err)
	}
	if release, err := AcquireDaemonLock("state"); err == nil {
		release()
		t.Fatal("shared state directory was locked")
	} else if !strings.Contains(err.Error(), "private") {
		t.Fatalf("shared state directory error = %v, want a privacy hint", err)
	}
}

func TestListenUnixRefusesExistingPaths(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("socket", 0o700); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join("socket", "api.sock")
	if err := os.WriteFile(regular, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ln, err := ListenUnix(regular, ""); ln != nil {
		ln.Close()
		t.Fatal("regular file was accepted as a socket")
	} else if err == nil {
		t.Fatal("regular file was accepted as a socket")
	}
	if data, err := os.ReadFile(regular); err != nil || string(data) != "keep" {
		t.Fatalf("regular file was changed: %q, %v", data, err)
	}

	target := filepath.Join("socket", "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join("socket", "link.sock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if ln, err := ListenUnix(link, ""); ln != nil {
		ln.Close()
		t.Fatal("symlink was accepted as a socket")
	} else if err == nil {
		t.Fatal("symlink was accepted as a socket")
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was removed or replaced: %v, %v", info, err)
	}

	stale := filepath.Join("socket", "stale.sock")
	staleLn, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	staleLn.(*net.UnixListener).SetUnlinkOnClose(false)
	staleLn.Close()
	if ln, err := ListenUnix(stale, ""); ln != nil {
		ln.Close()
		t.Fatal("pre-existing socket was accepted")
	} else if err == nil {
		t.Fatal("pre-existing socket was accepted")
	}
}
