//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package modelclient

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func startModelUnixServer(t *testing.T) (string, <-chan string) {
	t.Helper()
	t.Chdir(t.TempDir())
	path := filepath.Join("socket", "api.sock")
	ln, err := daemon.ListenUnix(path, "")
	if err != nil {
		t.Fatal(err)
	}
	auth := make(chan string, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"instances":[]}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return path, auth
}

func TestClientSocketRejectsCustomHTTP(t *testing.T) {
	client := Client{Socket: "api.sock", HTTP: &http.Client{}}
	if _, err := client.Status(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("socket plus custom HTTP error = %v, want a conflict", err)
	}
}

func TestClientUnixSocketBearerRefusesUnsafeSocket(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	client := Client{Socket: filepath.Join("shared", "api.sock"), Token: "token-canary"}
	if _, err := client.Status(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("unsafe bearer socket error = %v, want a 0700 hint", err)
	}
}

func TestClientUnixSocketAuthentication(t *testing.T) {
	t.Run("explicit bearer header", func(t *testing.T) {
		path, auth := startModelUnixServer(t)
		client := Client{Socket: path, Token: "token-canary"}
		if _, err := client.Status(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if got := <-auth; got != "Bearer token-canary" {
			t.Fatalf("Authorization = %q, want explicit bearer header", got)
		}
	})

	t.Run("ambient token is not used", func(t *testing.T) {
		t.Setenv("SPINLOOP_API_TOKEN", "ambient-canary")
		path, auth := startModelUnixServer(t)
		client := Client{Socket: path}
		if _, err := client.Status(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if got := <-auth; got != "" {
			t.Fatalf("ambient token was sent implicitly: %q", got)
		}
	})

	t.Run("unsafe tokenless socket is refused", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if err := os.Mkdir("shared", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod("shared", 0o755); err != nil {
			t.Fatal(err)
		}
		client := Client{Socket: filepath.Join("shared", "api.sock")}
		if _, err := client.Status(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "0700") {
			t.Fatalf("unsafe tokenless error = %v, want a 0700 hint", err)
		}
	})
}
