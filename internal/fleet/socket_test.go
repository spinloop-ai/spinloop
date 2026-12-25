//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package fleet

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func TestLoadAPISocket(t *testing.T) {
	path := writeFleet(t, `
nodes:
  - name: local
    host: 127.0.0.1
    apiSocket: socket/api.sock
`, "")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := cfg.Nodes[0]
	if !entry.hasAPISocket() || entry.APISocket == nil {
		t.Fatal("apiSocket was not parsed")
	}
	want := filepath.Join(filepath.Dir(path), "socket", "api.sock")
	if *entry.APISocket != want {
		t.Fatalf("apiSocket = %q, want %q", *entry.APISocket, want)
	}
	if got := entry.BaseURL(); got != "http://127.0.0.1:4242" {
		t.Fatalf("inference/control BaseURL changed to %q", got)
	}
}

func TestFleetUDSExampleConfig(t *testing.T) {
	path := filepath.Join("..", "..", "examples", "fleet-local", "fleet-uds.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := cfg.Nodes[0]
	if !entry.hasAPISocket() || entry.APISocket == nil {
		t.Fatal("example apiSocket was not parsed")
	}
	want := filepath.Join(filepath.Dir(path), ".socket", "api.sock")
	if *entry.APISocket != want {
		t.Fatalf("example apiSocket = %q, want %q", *entry.APISocket, want)
	}
}

func TestLoadAPISocketValidation(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want string
	}{
		{name: "empty", body: "nodes:\n  - name: local\n    host: 127.0.0.1\n    apiSocket: \"\"\n", want: "empty apiSocket"},
		{name: "implicit empty", body: "nodes:\n  - name: local\n    host: 127.0.0.1\n    apiSocket:\n", want: "empty apiSocket"},
		{name: "null", body: "nodes:\n  - name: local\n    host: 127.0.0.1\n    apiSocket: null\n", want: "empty apiSocket"},
		{name: "merged null", body: "defaults: &defaults\n  apiSocket: null\nnodes:\n  - <<: *defaults\n    name: local\n    host: 127.0.0.1\n", want: "empty apiSocket"},
		{name: "aliased null", body: "defaultNode: &defaultNode\n  name: local\n  host: 127.0.0.1\n  apiSocket: null\nnodes:\n  - *defaultNode\n", want: "empty apiSocket"},
		{name: "missing host", body: "nodes:\n  - name: local\n    apiSocket: socket/api.sock\n", want: "no host"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Load(writeFleet(t, tt.body, "")); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Load error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestClientSocketRejectsCustomHTTP(t *testing.T) {
	client := Client{Socket: "api.sock", HTTP: &http.Client{}}
	if _, err := client.ListInstances(context.Background()); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("socket plus custom HTTP error = %v, want a conflict", err)
	}
}

func TestClientSocketMissingBearerIsUnreachable(t *testing.T) {
	t.Chdir(t.TempDir())
	client := Client{Socket: filepath.Join("socket", "missing.sock"), Token: "tok"}
	_, err := client.ListInstances(context.Background())
	if classify(err) != OutcomeUnreachable {
		t.Fatalf("missing bearer socket outcome = %q, want unreachable (%v)", classify(err), err)
	}
}

func TestClientSocketBearerUnsafeIsConfigError(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	client := Client{Socket: filepath.Join("shared", "api.sock"), Token: "tok"}
	_, err := client.ListInstances(context.Background())
	if classify(err) != OutcomeConfigError {
		t.Fatalf("unsafe bearer socket outcome = %q, want config-error (%v)", classify(err), err)
	}
}

func TestFleetNodeUnixSocket(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join("socket", "api.sock")
	ln, err := daemon.ListenUnix(path, "")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: (&daemon.Daemon{}).Handler("")}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	if err := os.WriteFile("fleet.yaml", []byte("nodes:\n  - name: local\n    host: 127.0.0.1\n    apiSocket: socket/api.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("fleet.yaml")
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := cfg.Node("local")
	node, err := cfg.NewNode(context.Background(), entry)
	if err != nil {
		t.Fatal(err)
	}
	status, err := node.Status(context.Background())
	if err != nil || status.State != string(daemon.StateIdle) {
		t.Fatalf("UDS node status = %+v, %v; want idle", status, err)
	}
}

func TestFleetNodeUnixSocketAuthentication(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join("socket", "api.sock")
	ln, err := daemon.ListenUnix(path, "tok")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: (&daemon.Daemon{}).Handler("tok")}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	if err := os.WriteFile("fleet.yaml", []byte("nodes:\n  - name: local\n    host: 127.0.0.1\n    apiSocket: socket/api.sock\n    tokenEnv: BOX_TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("fleet.yaml")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOX_TOKEN", "tok")
	if got := cfg.FanOut(context.Background(), StatusCall)[0].Outcome; got != OutcomeOK {
		t.Fatalf("authenticated UDS outcome = %q, want ok", got)
	}
	t.Setenv("BOX_TOKEN", "wrong")
	if got := cfg.FanOut(context.Background(), StatusCall)[0].Outcome; got != OutcomeUnauthorized {
		t.Fatalf("wrong-token UDS outcome = %q, want unauthorized", got)
	}
}

func TestFleetNodeUnixSocketDoesNotFallBackToTCP(t *testing.T) {
	t.Chdir(t.TempDir())
	var hits atomic.Int32
	tcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"instances":[]}`)
	}))
	defer tcp.Close()
	u, err := url.Parse(tcp.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	body := fmt.Sprintf("nodes:\n  - name: local\n    host: %s\n    port: %d\n    apiSocket: socket/missing.sock\n", u.Hostname(), port)
	if err := os.WriteFile("fleet.yaml", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("fleet.yaml")
	if err != nil {
		t.Fatal(err)
	}
	result := cfg.FanOut(context.Background(), StatusCall)[0]
	if result.Outcome != OutcomeUnreachable {
		t.Fatalf("missing socket outcome = %q, want unreachable (%v)", result.Outcome, result.Err)
	}
	if hits.Load() != 0 {
		t.Fatalf("TCP fallback received %d requests", hits.Load())
	}
}

func TestFleetNodeUnixSocketUnsafeTokenlessIsConfigError(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod("shared", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("fleet.yaml", []byte("nodes:\n  - name: local\n    host: 127.0.0.1\n    apiSocket: shared/api.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("fleet.yaml")
	if err != nil {
		t.Fatal(err)
	}
	result := cfg.FanOut(context.Background(), StatusCall)[0]
	if result.Outcome != OutcomeConfigError {
		t.Fatalf("unsafe tokenless outcome = %q, want config-error (%v)", result.Outcome, result.Err)
	}
}
