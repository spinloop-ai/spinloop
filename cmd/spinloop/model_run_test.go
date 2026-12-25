package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/daemon"
)

func runModelCommandForTest(t *testing.T, c *cobra.Command, args []string, input string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	c.SetOut(&stdout)
	c.SetErr(&stderr)
	c.SetIn(strings.NewReader(input))
	err := execCmd(c, args)
	return stdout.String(), stderr.String(), err
}

func TestModelServeCommand(t *testing.T) {
	starts := make(chan daemon.StartRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/start" {
			http.NotFound(w, r)
			return
		}
		var request daemon.StartRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode start: %v", err)
		}
		starts <- request
		fmt.Fprint(w, "{\"instanceId\":\"engine-1\",\"state\":\"running\"}\n")
	}))
	defer server.Close()

	stdout, stderr, err := runModelCommandForTest(t, modelServeCmd(), []string{
		"--daemon", server.URL, "--runner", "llamacpp", "--model", "org/model",
	}, "")
	if err != nil {
		t.Fatalf("model serve: %v", err)
	}
	if stdout != "{\"instanceId\":\"engine-1\",\"state\":\"running\"}\n" {
		t.Errorf("stdout = %q", stdout)
	}
	if !strings.Contains(stderr, "starting model instance") {
		t.Errorf("stderr = %q", stderr)
	}
	request := <-starts
	if request.DeployConfig.Runner != "llamacpp" || request.DeployConfig.ModelID != "org/model" {
		t.Errorf("start request = %+v", request)
	}
}

func TestModelServeAliasCommand(t *testing.T) {
	for _, tt := range []struct {
		name string
		args func() []string
	}{
		{name: "positional alias", args: func() []string { return []string{"inkling-2-mini"} }},
		{name: "alias flag", args: func() []string { return []string{"--alias", "inkling-2-mini"} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/aliases/inkling-2-mini/start" {
					http.NotFound(w, r)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read alias start body: %v", err)
				}
				if len(bytes.TrimSpace(body)) != 0 {
					t.Errorf("alias start body = %q, want empty", body)
				}
				fmt.Fprint(w, "{\"instanceId\":\"engine-alias\",\"state\":\"running\",\"model\":\"org/inkling\"}\n")
			}))
			defer server.Close()

			args := append([]string{"--daemon", server.URL}, tt.args()...)
			stdout, stderr, err := runModelCommandForTest(t, modelServeCmd(), args, "")
			if err != nil {
				t.Fatalf("model serve alias: %v", err)
			}
			if !strings.Contains(stdout, `"instanceId":"engine-alias"`) || !strings.Contains(stderr, "starting daemon model alias") {
				t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
			}
		})
	}
}

func TestModelServeAliasRejectsConflictsAndInvalidNames(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()

	for _, args := range [][]string{
		{"inkling-2-mini", "--runner", "llamacpp"},
		{"--alias", "inkling-2-mini", "--model", "org/model"},
		{"inkling-2-mini", "--alias", "other"},
		{"--alias="},
		{"https://user:canary@example.com/Spinloop"},
		{"--https://user:canary@example.com/Spinloop"},
		{"-https://user:canary@example.com/Spinloop"},
		{"https%3A%2F%2Fuser%3Acanary%40example.com%2FSpinloop"},
		{"..%2FSpinloop"},
		{"../Spinloop"},
		{"--alias", "one", "--alias", "two"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			args := append([]string{"--daemon", server.URL}, args...)
			stdout, stderr, err := runModelCommandForTest(t, modelServeCmd(), args, "")
			if err == nil {
				t.Fatal("invalid alias start was accepted")
			}
			if strings.Contains(err.Error(), "canary") || strings.Contains(stdout, "canary") || strings.Contains(stderr, "canary") {
				t.Errorf("invalid alias output disclosed input: stdout %q, stderr %q, error %v", stdout, stderr, err)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid alias starts sent %d requests", hits.Load())
	}
}

func TestModelServeAliasRejectsUnsafeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{\"instanceId\":\"engine-alias\",\"state\":\"running\",\"engineApiKey\":\"secret-canary\"}\n")
	}))
	defer server.Close()

	stdout, _, err := runModelCommandForTest(t, modelServeCmd(), []string{
		"--daemon", server.URL, "--alias", "inkling-2-mini",
	}, "")
	if err == nil || stdout != "" || strings.Contains(err.Error(), "secret-canary") {
		t.Fatalf("unsafe alias response: stdout %q, error %v", stdout, err)
	}
}

func TestModelStopCommandTargets(t *testing.T) {
	tests := []struct {
		name string
		args []string
		all  bool
		id   string
	}{
		{name: "one instance", args: []string{"--instance-id", "engine-1", "--yes"}, id: "engine-1"},
		{name: "all instances", args: []string{"--all", "--yes"}, all: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stops := make(chan daemon.StopRequest, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request daemon.StopRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode stop: %v", err)
				}
				stops <- request
				fmt.Fprint(w, "{\"instanceId\":\"engine-1\",\"state\":\"stopped\"}\n")
			}))
			defer server.Close()
			args := append([]string{"--daemon", server.URL}, tt.args...)
			stdout, stderr, err := runModelCommandForTest(t, modelStopCmd(), args, "")
			if err != nil {
				t.Fatalf("model stop: %v", err)
			}
			if !strings.Contains(stdout, "engine-1") || !strings.Contains(stderr, "stopping") {
				t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
			}
			request := <-stops
			if request.All != tt.all || request.InstanceID != tt.id {
				t.Errorf("stop request = %+v, want all=%v id=%q", request, tt.all, tt.id)
			}
		})
	}
}

func TestModelStopConfirmation(t *testing.T) {
	for _, tt := range []struct {
		name  string
		input string
		args  []string
		hits  int32
	}{
		{name: "declined", input: "n\n", args: []string{"--instance-id", "engine-1"}, hits: 0},
		{name: "confirmed", input: "yes\n", args: []string{"--instance-id", "engine-1"}, hits: 1},
		{name: "yes flag", input: "", args: []string{"--instance-id", "engine-1", "--yes"}, hits: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				fmt.Fprint(w, "{\"instanceId\":\"engine-1\",\"state\":\"stopped\"}\n")
			}))
			defer server.Close()
			args := append([]string{"--daemon", server.URL}, tt.args...)
			stdout, stderr, err := runModelCommandForTest(t, modelStopCmd(), args, tt.input)
			if err != nil {
				t.Fatalf("model stop: %v", err)
			}
			if hits.Load() != tt.hits {
				t.Errorf("daemon hits = %d, want %d", hits.Load(), tt.hits)
			}
			if tt.hits == 0 && (stdout != "" || !strings.Contains(stderr, "nothing was done")) {
				t.Errorf("declined stop output = %q, %q", stdout, stderr)
			}
		})
	}
}

func TestModelStopRejectsInvalidTargets(t *testing.T) {
	for _, args := range [][]string{
		{"--yes"},
		{"--instance-id", "engine-1", "--all", "--yes"},
		{"--instance-id", " ", "--yes"},
		{"--all=false", "--yes"},
		{"--instance-id", "one", "--instance-id", "two", "--yes"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				fmt.Fprint(w, "{}")
			}))
			defer server.Close()
			args = append([]string{"--daemon", server.URL}, args...)
			if _, _, err := runModelCommandForTest(t, modelStopCmd(), args, ""); err == nil {
				t.Fatal("invalid stop target was accepted")
			}
			if hits.Load() != 0 {
				t.Errorf("invalid target sent %d requests", hits.Load())
			}
		})
	}
}

type modelFailingWriter struct{}

func (modelFailingWriter) Write([]byte) (int, error) {
	return 0, fmt.Errorf("write failed")
}

func TestWriteModelResultAddsNewline(t *testing.T) {
	c := modelStatusCmd()
	var out bytes.Buffer
	c.SetOut(&out)
	if err := writeModelResult(c, []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("writeModelResult: %v", err)
	}
	if out.String() != "{\"ok\":true}\n" {
		t.Errorf("output = %q", out.String())
	}
}

func TestWriteModelResultReportsWriteError(t *testing.T) {
	c := modelStatusCmd()
	c.SetOut(modelFailingWriter{})
	if err := writeModelResult(c, []byte(`{}`)); err == nil {
		t.Fatal("write error was ignored")
	}
}

func TestModelRequestErrorUncertain(t *testing.T) {
	err := modelRequestError(context.DeadlineExceeded)
	if err == nil || !strings.Contains(err.Error(), "outcome is uncertain") {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestModelDiagnosticsSurviveRootErrorDiscard(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "{\"instances\":[]}\n")
	}))
	defer server.Close()

	for _, tt := range []struct {
		name       string
		args       []string
		input      string
		wantStderr string
		wantHits   int32
	}{
		{
			name:       "status progress",
			args:       []string{"model", "status", "--daemon", server.URL},
			wantStderr: "reading model instances",
			wantHits:   1,
		},
		{
			name:       "stop confirmation",
			args:       []string{"model", "stop", "--instance-id", "engine-1", "--daemon", server.URL},
			input:      "n\n",
			wantStderr: "nothing was done",
			wantHits:   0,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout bytes.Buffer
			var execErr error
			stderr := captureStderr(t, func() {
				root := newRootCmd()
				root.SetOut(&stdout)
				root.SetIn(strings.NewReader(tt.input))
				root.SetArgs(tt.args)
				execErr = root.Execute()
			})
			if execErr != nil {
				t.Fatalf("root command: %v", execErr)
			}
			if !strings.Contains(stderr, tt.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.wantStderr)
			}
			if hits.Load() != tt.wantHits {
				t.Errorf("daemon hits = %d, want %d", hits.Load(), tt.wantHits)
			}
			hits.Store(0)
		})
	}
}
