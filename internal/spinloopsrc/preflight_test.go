package spinloopsrc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type preflightRoundTripFunc func(*http.Request) (*http.Response, error)

func (f preflightRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFetchRejectsUnsafeReferencesBeforeNetwork(t *testing.T) {
	const canary = "canary-secret-do-not-disclose"
	oldClient := client
	t.Cleanup(func() { client = oldClient })
	var requests atomic.Int32
	client = &http.Client{Transport: preflightRoundTripFunc(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, errors.New("unexpected network request")
	})}

	refs := []string{
		"http://user:" + canary + "@example.com/Spinloop",
		"https://example.com/Spinloop?token=" + canary,
		"https://example.com/Spinloop#" + canary,
		"//user:" + canary + "@example.com/Spinloop",
		"user:" + canary + "@example.com/Spinloop",
		"https%3A%2F%2Fuser%3A" + canary + "%40example.com%2FSpinloop",
		"https:%2F%2Fuser:" + canary + "@example.com/Spinloop",
		"file:///tmp/" + canary,
		"https://example.com/$CANARY_SECRET",
		"https://example.com/%40" + canary,
		"http://example.com:bad/" + canary,
		"http://example.com:65536/" + canary,
		"http://example.com/%zz" + canary,
		"http://example.com/%00" + canary,
		"http://example.com/%3Ftoken=" + canary,
		"http://example.com/%23" + canary,
		"HTTPS://example.com/" + canary,
	}
	for _, ref := range refs {
		t.Run(ref, func(t *testing.T) {
			_, err := Fetch(ref)
			if err == nil {
				t.Fatal("Fetch accepted an unsafe reference")
			}
			if !errors.Is(err, ErrUnsafeReference) {
				t.Fatalf("Fetch error = %v, want ErrUnsafeReference", err)
			}
			if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), ref) {
				t.Fatalf("Fetch error disclosed the reference: %q", err)
			}
		})
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("network requests = %d, want zero", got)
	}
}

func TestValidateReferenceAllowsOrdinaryEncodedPaths(t *testing.T) {
	for _, ref := range []string{
		"https://example.com/Spinloop%20file",
		"https://example.com/%25",
		"https://example.com/%2525",
	} {
		if err := ValidateReference(ref); err != nil {
			t.Errorf("ValidateReference(%q) = %v, want a valid reference", ref, err)
		}
	}
}

func TestFetchRejectsRedirectWithoutFollowing(t *testing.T) {
	const canary = "canary-secret-in-redirect"
	var initialRequests, redirectedRequests atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			initialRequests.Add(1)
			w.Header().Set("Location", server.URL+"/final?token="+canary)
			w.WriteHeader(http.StatusFound)
			return
		}
		redirectedRequests.Add(1)
		_, _ = w.Write([]byte("PROVIDER llamacpp\n"))
	}))
	defer server.Close()

	_, err := Fetch(server.URL + "/start")
	if err == nil {
		t.Fatal("Fetch followed a redirect")
	}
	if !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("Fetch error = %q, want a redirect diagnostic", err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("Fetch error disclosed the redirect credential: %q", err)
	}
	if got := initialRequests.Load(); got != 1 {
		t.Fatalf("initial requests = %d, want one", got)
	}
	if got := redirectedRequests.Load(); got != 0 {
		t.Fatalf("redirect requests = %d, want zero", got)
	}
}

func TestFetchTimeoutIsBoundedAndSanitised(t *testing.T) {
	const canary = "canary-secret-in-path"
	oldClient := client
	t.Cleanup(func() { client = oldClient })
	client = &http.Client{
		Timeout: 20 * time.Millisecond,
		Transport: preflightRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}),
	}

	start := time.Now()
	_, err := Fetch("http://example.com/" + canary)
	if err == nil {
		t.Fatal("Fetch did not time out")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch error = %v, want context deadline exceeded", err)
	}
	if !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("Fetch error = %q, want a timeout diagnostic", err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("Fetch error disclosed the URL path: %q", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Fetch took %s, want a bounded timeout", elapsed)
	}
}

func TestFetchRejectsOversizedResponseWithoutEchoingBody(t *testing.T) {
	const canary = "canary-secret-in-response"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(maxFetchSize+1))
		_, _ = w.Write([]byte(canary))
	}))
	defer server.Close()

	_, err := Fetch(server.URL)
	if err == nil {
		t.Fatal("Fetch accepted an oversized response")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("Fetch error = %q, want a size diagnostic", err)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("Fetch error disclosed the response body: %q", err)
	}
}
