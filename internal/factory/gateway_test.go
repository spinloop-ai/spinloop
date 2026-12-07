package factory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGatewayHealth_ChecksTheHealthEndpointWithTheToken(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	err := NewGatewayHealth(srv.URL, "the-token").Healthy(context.Background())
	if err != nil {
		t.Fatalf("an answering gateway is healthy: %v", err)
	}
	if gotAuth != "Bearer the-token" {
		t.Errorf("the check should present the token as a bearer, got %q", gotAuth)
	}
	if gotPath != "/health" {
		t.Errorf("the check should ask the health endpoint, got %q", gotPath)
	}
}

func TestGatewayHealth_AGatewayThatDoesNotAnswerNamesIt(t *testing.T) {
	// A port nothing listens on: the check fails, and the run's contract
	// ends on it, naming the gateway.
	err := NewGatewayHealth("http://127.0.0.1:1", "the-token").Healthy(context.Background())
	if err == nil {
		t.Fatal("a gateway that does not answer should fail the check")
	}
	if !strings.Contains(err.Error(), "http://127.0.0.1:1") {
		t.Errorf("the failure should name the gateway, got %v", err)
	}
}

func TestGatewayHealth_AnAddressThatIsNotOneIsNamed(t *testing.T) {
	// A URL that does not parse: the check fails naming the gateway, before
	// a request is even made.
	err := NewGatewayHealth("http://[::1", "the-token").Healthy(context.Background())
	if err == nil || !strings.Contains(err.Error(), "http://[::1") {
		t.Errorf("an address that is not one should fail the check naming it, got %v", err)
	}
}

func TestGatewayHealth_AGatewayThatRefusesTheTokenNamesIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"missing or invalid bearer token"}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()

	err := NewGatewayHealth(srv.URL, "the-wrong-token").Healthy(context.Background())
	if err == nil {
		t.Fatal("a gateway that refuses the token should fail the check")
	}
	if !strings.Contains(err.Error(), srv.URL) || !strings.Contains(err.Error(), "401") {
		t.Errorf("the failure should name the gateway and its answer, got %v", err)
	}
	if strings.Contains(err.Error(), "the-wrong-token") {
		t.Errorf("the failure must not echo the token, got %v", err)
	}
}

func TestGatewayHealth_AReplyThatIsNotHealthyFailsTheCheck(t *testing.T) {
	// The gateway alive but its health endpoint down: the run treats the
	// gateway as not answering, and the run's contract ends on it.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unhealthy", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	err := NewGatewayHealth(srv.URL, "the-token").Healthy(context.Background())
	if err == nil {
		t.Fatal("an unhealthy answer should fail the check")
	}
	if !strings.Contains(err.Error(), srv.URL) {
		t.Errorf("the failure should name the gateway, got %v", err)
	}
}
