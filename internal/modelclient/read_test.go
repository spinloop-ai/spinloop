package modelclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientStatusReadsListAndInstance(t *testing.T) {
	paths := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		switch r.URL.Path {
		case "/v1/engines":
			fmt.Fprint(w, "{\"instances\":[{\"instanceId\":\"engine-1\",\"state\":\"running\"}]}\n")
		case "/v1/engines/engine-1":
			fmt.Fprint(w, "{\"instanceId\":\"engine-1\",\"state\":\"running\"}\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	if _, err := client.Status(context.Background(), ""); err != nil {
		t.Fatalf("Status list: %v", err)
	}
	if _, err := client.Status(context.Background(), "engine-1"); err != nil {
		t.Fatalf("Status instance: %v", err)
	}
	if got := <-paths; got != "/v1/engines" {
		t.Errorf("list path = %q", got)
	}
	if got := <-paths; got != "/v1/engines/engine-1" {
		t.Errorf("instance path = %q", got)
	}
}

func TestClientStatusRejectsMismatchedInstance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{\"instanceId\":\"other\",\"state\":\"running\"}\n")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	if _, err := client.Status(context.Background(), "engine-1"); err == nil || !strings.Contains(err.Error(), "different instance") {
		t.Fatalf("mismatched status error = %v", err)
	}
}

func TestClientStatusRejectsInvalidList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{}\n")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	if _, err := client.Status(context.Background(), ""); err == nil {
		t.Fatal("invalid instance list was accepted")
	}
}

func TestClientListAliases(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/aliases" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "{\"aliases\":[{\"alias\":\"friendly\",\"status\":\"ok\",\"sourceKind\":\"local\",\"provider\":\"llamacpp\",\"model\":\"org/model\"},{\"alias\":\"broken\",\"status\":\"missing\"}]}\n")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	data, err := client.ListAliases(context.Background())
	if err != nil {
		t.Fatalf("ListAliases: %v", err)
	}
	if !strings.Contains(string(data), `"alias":"friendly"`) || !strings.Contains(string(data), `"status":"ok"`) || !strings.Contains(string(data), `"status":"missing"`) {
		t.Errorf("alias response = %q", data)
	}
}

func TestClientListAliasesRejectsUnknownFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{\"aliases\":[{\"alias\":\"friendly\",\"apiKey\":\"secret-canary\"}]}\n")
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL}
	_, err := client.ListAliases(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret-canary") {
		t.Fatalf("unknown alias field error = %v", err)
	}
}
