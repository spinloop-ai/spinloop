package modelclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/inference"
)

type capturedRequest struct {
	path  string
	token string
	start daemon.StartRequest
	stop  daemon.StopRequest
}

func TestClientStartAndStop(t *testing.T) {
	requests := make(chan capturedRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured := capturedRequest{path: r.URL.Path, token: r.Header.Get("Authorization")}
		switch r.URL.Path {
		case "/v1/start":
			if err := json.NewDecoder(r.Body).Decode(&captured.start); err != nil {
				t.Errorf("decode start: %v", err)
			}
			fmt.Fprint(w, "{\"instanceId\":\"engine-1\",\"state\":\"running\"}\n")
		case "/v1/stop":
			if err := json.NewDecoder(r.Body).Decode(&captured.stop); err != nil {
				t.Errorf("decode stop: %v", err)
			}
			fmt.Fprint(w, "{\"all\":true,\"instances\":[]}\n")
		default:
			http.NotFound(w, r)
		}
		requests <- captured
	}))
	defer server.Close()

	client := Client{BaseURL: server.URL, Token: "token-canary"}
	start, err := client.Start(context.Background(), daemon.StartRequest{DeployConfig: inference.DeployConfig{Runner: "llamacpp", ModelID: "org/model"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if string(start) != "{\"instanceId\":\"engine-1\",\"state\":\"running\"}\n" {
		t.Errorf("Start response was not preserved: %q", start)
	}
	stop, err := client.Stop(context.Background(), daemon.StopRequest{All: true})
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if string(stop) != "{\"all\":true,\"instances\":[]}\n" {
		t.Errorf("Stop response was not preserved: %q", stop)
	}

	first := <-requests
	if first.path != "/v1/start" || first.token != "Bearer token-canary" || first.start.DeployConfig.ModelID != "org/model" {
		t.Errorf("unexpected start request: %+v", first)
	}
	second := <-requests
	if second.path != "/v1/stop" || !second.stop.All {
		t.Errorf("unexpected stop request: %+v", second)
	}
}

func TestClientStartAlias(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/aliases/inkling-2-mini/start" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read alias start body: %v", err)
		}
		if len(body) != 0 {
			t.Errorf("alias start body = %q, want empty", body)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token-canary" {
			t.Errorf("Authorization = %q", got)
		}
		fmt.Fprint(w, "{\"instanceId\":\"engine-alias\",\"state\":\"running\"}\n")
	}))
	defer server.Close()

	client := Client{BaseURL: server.URL, Token: "token-canary"}
	data, err := client.StartAlias(context.Background(), "inkling-2-mini")
	if err != nil {
		t.Fatalf("StartAlias: %v", err)
	}
	if !strings.Contains(string(data), `"instanceId":"engine-alias"`) {
		t.Errorf("StartAlias response = %q", data)
	}
}

func TestClientStartAliasRejectsInvalidNamesBeforeTransport(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	for _, name := range []string{
		"", " ", "../Spinloop", "https://user:canary@example.com/Spinloop",
		"https%3A%2F%2Fuser%3Acanary%40example.com%2FSpinloop", "..%2FSpinloop", "bad%zz",
	} {
		if _, err := client.StartAlias(context.Background(), name); err == nil {
			t.Errorf("StartAlias accepted %q", name)
		} else if strings.Contains(err.Error(), "canary") {
			t.Errorf("StartAlias error disclosed input: %v", err)
		}
	}
	if hits != 0 {
		t.Fatalf("invalid alias names sent %d requests", hits)
	}
}

func TestClientStartAliasRejectsUnknownResponseFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{\"instanceId\":\"engine-alias\",\"state\":\"running\",\"engineApiKey\":\"secret-canary\"}\n")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	data, err := client.StartAlias(context.Background(), "inkling-2-mini")
	if err == nil || data != nil || strings.Contains(err.Error(), "secret-canary") {
		t.Fatalf("unsafe alias response: data %q, error %v", data, err)
	}
}

func TestClientRefusesRedirects(t *testing.T) {
	targetHits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits++
		fmt.Fprint(w, "{}")
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()

	client := Client{BaseURL: redirect.URL, Token: "token-canary"}
	if _, err := client.Start(context.Background(), daemon.StartRequest{}); err == nil {
		t.Fatal("redirect was accepted")
	}
	if targetHits != 0 {
		t.Fatalf("redirect target received %d requests", targetHits)
	}
}

func TestClientBoundsResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat(" ", MaxResponseBytes+1))
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	if _, err := client.Start(context.Background(), daemon.StartRequest{}); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized response error = %v", err)
	}
}

func TestClientSanitisesErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "{\"error\":\"response-canary\"}")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL, Token: "token-canary"}
	_, err := client.Start(context.Background(), daemon.StartRequest{})
	if err == nil {
		t.Fatal("server error was accepted")
	}
	if strings.Contains(err.Error(), "response-canary") || strings.Contains(err.Error(), "token-canary") {
		t.Errorf("error disclosed a credential or response body: %v", err)
	}
}

func TestClientRejectsInvalidURLs(t *testing.T) {
	for _, raw := range []string{
		"http://example.com:4242",
		"http://user:password@127.0.0.1:4242",
		"http://127.0.0.1:4242?token=secret",
		"ftp://127.0.0.1:4242",
	} {
		t.Run(raw, func(t *testing.T) {
			client := Client{BaseURL: raw}
			if _, err := client.Start(context.Background(), daemon.StartRequest{}); err == nil {
				t.Fatalf("accepted invalid URL %q", raw)
			}
		})
	}
}

func TestClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(100 * time.Millisecond)
		fmt.Fprint(w, "{}")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL, Timeout: 10 * time.Millisecond}
	started := time.Now()
	if _, err := client.Start(context.Background(), daemon.StartRequest{}); err == nil {
		t.Fatal("timeout was accepted")
	}
	if time.Since(started) > time.Second {
		t.Fatal("client did not honour its timeout")
	}
}

func TestClientStopValidation(t *testing.T) {
	client := Client{BaseURL: "http://127.0.0.1:1"}
	for _, request := range []daemon.StopRequest{
		{},
		{InstanceID: " "},
		{InstanceID: "engine-1", All: true},
	} {
		if _, err := client.Stop(context.Background(), request); err == nil {
			t.Errorf("accepted invalid stop request %+v", request)
		}
	}
}
