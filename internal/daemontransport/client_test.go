//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package daemontransport

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func startUnixServer(t *testing.T) string {
	t.Helper()
	t.Chdir(t.TempDir())
	path := filepath.Join("socket", "api.sock")
	ln, err := daemon.ListenUnix(path, "")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Logical-Host", r.Host)
		switch r.URL.Path {
		case "/slow":
			time.Sleep(100 * time.Millisecond)
		case "/redirect":
			http.Redirect(w, r, "http://127.0.0.1:1/target", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "{}")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return path
}

func TestUnixClientUsesLogicalURLWithoutProxy(t *testing.T) {
	path := startUnixServer(t)
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	client, err := NewUnixClient(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(LogicalBaseURL + "/v1/engines")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if host := resp.Header.Get("X-Logical-Host"); host != "localhost" {
		t.Errorf("logical request host = %q, want localhost", host)
	}
}

func TestUnixClientPermissionCheck(t *testing.T) {
	path := startUnixServer(t)
	if _, err := NewUnixClient(path, time.Second); err != nil {
		t.Fatalf("private client was refused: %v", err)
	}

	// Keep the working directory unchanged while the relative socket server is
	// alive; changing it would make subsequent dials name a different socket.
	if err := os.Mkdir("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	unsafe := filepath.Join("shared", "api.sock")
	if _, err := NewUnixClient(unsafe, time.Second); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("unsafe client error = %v, want a 0700 hint", err)
	}
}

func TestUnixClientRejectsInvalidConfiguration(t *testing.T) {
	path := startUnixServer(t)
	if _, err := NewUnixClient(path, 0); err == nil || !strings.Contains(err.Error(), "positive") {
		t.Fatalf("zero timeout error = %v, want a positive-timeout hint", err)
	}
	if _, err := NewUnixClient("@abstract", time.Second); err == nil || !strings.Contains(err.Error(), "abstract") {
		t.Fatalf("abstract socket error = %v, want an abstract-socket hint", err)
	}
}

func TestUnixClientTimeoutAndRedirect(t *testing.T) {
	path := startUnixServer(t)
	client, err := NewUnixClient(path, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Get(LogicalBaseURL + "/slow"); err == nil {
		t.Fatal("timeout was not honoured")
	}

	client, err = NewUnixClient(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(LogicalBaseURL + "/redirect")
	if err != nil {
		t.Fatalf("redirect was followed instead of returned: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302", resp.StatusCode)
	}
}
