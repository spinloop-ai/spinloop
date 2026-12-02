package cloud

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go"

	"github.com/spinloop-ai/spinloop/internal/inference"
)

// isolateConfig sandboxes the config file location.
func isolateConfig(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	return home
}

// stubAWSEnv pins the default credential chain to static env credentials so
// signing works offline and no real profile, SSO session or IMDS is consulted.
func stubAWSEnv(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIATESTTESTTESTTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "no-such-file"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "no-such-file"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func noEnv(string) string { return "" }

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestRegionFromURL(t *testing.T) {
	cases := map[string]string{
		"https://abc.lambda-url.eu-west-1.on.aws/": "eu-west-1",
		"https://abc.lambda-url.us-east-2.on.aws":  "us-east-2",
		"https://example.com/":                     "",
		"://bad":                                   "",
	}
	for in, want := range cases {
		if got := regionFromURL(in); got != want {
			t.Errorf("regionFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// The trigger is POSTed once and the control plane carries the start: the
// retryable reply is a wait the record describes, so the caller polls the
// status and reports the record's phase until the node is ready.
func TestStart_RetriesUntilReady(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	var posts, gets int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "AWS4-HMAC-SHA256") {
				t.Errorf("request is not SigV4-signed: %q", auth)
			}
			if r.Header.Get("X-Amz-Content-Sha256") == "" {
				t.Error("X-Amz-Content-Sha256 header missing")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":0}`))
			return
		}
		gets++
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"running","healthy":true,"base_url":"http://198.51.100.1:8000/v1","api_key":"sk-test"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var progress []string
	resp, err := Start(context.Background(), cfg, func(msg string) { progress = append(progress, msg) }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" || resp.BaseURL != "http://198.51.100.1:8000/v1" || resp.APIKey != "sk-test" {
		t.Errorf("unexpected response: %+v", resp)
	}
	if posts != 1 {
		t.Errorf("expected exactly one trigger POST, got %d", posts)
	}
	if gets == 0 {
		t.Error("expected the status to be polled")
	}
}

// The record's phase is what the caller reports while the control plane
// carries the start: the seed is named, and a repeated status poll repeats
// nothing.
func TestStart_NamesTheSeedWhileSeeding(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"seeding","seedId":"llamacpp--org-model--Q4_K_M","retry_after_seconds":0}`))
			return
		}
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"seeding","lifecycle_seed_id":"llamacpp--org-model--Q4_K_M","lifecycle_retry_after_seconds":60}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var phases []Phase
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, cfg, func(string) {}, func(p Phase) { phases = append(phases, p) }, nil)
	if err == nil {
		t.Fatal("expected an error once the deadline passed")
	}
	seeding := 0
	for _, p := range phases {
		if p.State == "seeding" && p.SeedID == "llamacpp--org-model--Q4_K_M" {
			seeding++
		}
	}
	if seeding == 0 {
		t.Errorf("onPhase never saw the seeding phase with the seed id: %v", phases)
	}
}

// A deadline that expires mid-seed is not the generic give-up: the weights
// are still being fetched, and the error carries the seed's follow command
// and the longer-timeout hint.
func TestStart_GiveUpDuringSeedingNamesTheSeed(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"seeding","seedId":"llamacpp--org-model--Q4_K_M","retry_after_seconds":30}`))
			return
		}
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"seeding","lifecycle_seed_id":"llamacpp--org-model--Q4_K_M","lifecycle_retry_after_seconds":30}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, cfg, func(string) {}, nil, nil)
	if err == nil {
		t.Fatal("expected an error when the deadline expires")
	}
	for _, want := range []string{"seeding", "llamacpp--org-model--Q4_K_M", "spinloop cloud seed status", "--timeout"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("give-up error does not name %q: %v", want, err)
		}
	}
}

// The last record was seeding and then the connection dropped: the give-up
// that follows the drop still names the seed, so the state a reply carried
// survives a dropped connection.
func TestStart_GiveUpAfterADroppedConnectionNamesTheSeed(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"seeding","seedId":"llamacpp--org-model--Q4_K_M","retry_after_seconds":0}`))
			return
		}
		// Every status poll kills the connection mid-response.
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, cfg, func(string) {}, nil, nil)
	if err == nil {
		t.Fatal("expected an error once the deadline passed")
	}
	for _, want := range []string{"seeding", "llamacpp--org-model--Q4_K_M", "spinloop cloud seed status"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("give-up error does not name %q: %v", want, err)
		}
	}
}

// A deadline that expires outside seeding keeps the generic give-up.
func TestStart_GiveUpOutsideSeedingIsGeneric(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":30}`))
			return
		}
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"starting","lifecycle_retry_after_seconds":30}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, cfg, func(string) {}, nil, nil)
	if err == nil {
		t.Fatal("expected an error when the deadline expires")
	}
	if want := "gave up waiting for the endpoint: context deadline exceeded"; err.Error() != want {
		t.Errorf("give-up error = %q, want %q", err.Error(), want)
	}
}

// A seeding record that carries no seed id names nothing: the phase keeps
// the plain form, and a deadline that expires on it keeps the generic give-up
// — a follow command for a seed there is none of would be a lie.
func TestStart_SeedingWithoutASeedIdStaysGeneric(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"seeding","retry_after_seconds":30}`))
			return
		}
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"seeding","lifecycle_retry_after_seconds":30}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var phases []Phase
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, cfg, func(string) {}, func(p Phase) { phases = append(phases, p) }, nil)
	if err == nil {
		t.Fatal("expected an error when the deadline expires")
	}
	if want := "gave up waiting for the endpoint: context deadline exceeded"; err.Error() != want {
		t.Errorf("give-up error = %q, want the generic message with no seed to name", err.Error())
	}
	for _, p := range phases {
		if p.State == "seeding" && p.SeedID != "" {
			t.Errorf("phase names a seed the record did not carry: %+v", p)
		}
	}
}

// onPhase must see the in-flight attempt and each record's phase, and must not
// repeat a phase it has already reported — the transition rule, so a caller's
// progress lines mark the changes rather than the ticks.
func TestStart_ReportsEachTransition(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	var gets int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"no-capacity","retry_after_seconds":0}`))
			return
		}
		gets++
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"no-capacity","lifecycle_retry_after_seconds":120}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var states []string
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, cfg, func(string) {}, func(p Phase) {
		if p.InFlight {
			states = append(states, "in-flight")
		} else {
			states = append(states, p.State)
		}
	}, nil)
	if err == nil {
		t.Fatal("expected a give-up error")
	}
	if len(states) == 0 || states[0] != "in-flight" {
		t.Fatalf("onPhase did not see the in-flight attempt first: %v", states)
	}
	if states[1] != "no-capacity" {
		t.Errorf("onPhase saw %q, want the record's no-capacity phase: %v", states[1], states)
	}
	// The same phase must not be reported twice — the polls repeat it.
	for i := 2; i < len(states); i++ {
		if states[i] != states[1] {
			t.Errorf("onPhase reported a new phase %q mid-wait: %v", states[i], states)
			break
		}
	}
}

// A boot following a capacity wait must not leave the observer holding the
// stale no-capacity phase: the record the status reports moves on, and the
// phase the observer sees moves with it.
func TestStart_ReportsTheRecordMovingOnFromACapacityWait(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	gets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"no-capacity","retry_after_seconds":0}`))
			return
		}
		gets++
		if gets == 1 {
			w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"no-capacity","lifecycle_retry_after_seconds":120}`))
			return
		}
		w.Write([]byte(`{"state":"running","healthy":true,"base_url":"http://198.51.100.1:8000/v1","api_key":"sk-test"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var states []string
	resp, err := Start(context.Background(), cfg, func(string) {}, func(p Phase) {
		if p.InFlight {
			states = append(states, "in-flight")
		} else {
			states = append(states, p.State)
		}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" {
		t.Errorf("unexpected response: %+v", resp)
	}
	if len(states) != 2 || states[0] != "in-flight" || states[1] != "no-capacity" {
		t.Errorf("onPhase saw %v, want in-flight then the no-capacity record", states)
	}
}

// The transition rule also moves when the record's nominal retry time moves:
// a refreshed record is a new situation, not the same one.
func TestStart_ReportsARetryTimeChange(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	gets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"no-capacity","retry_after_seconds":0}`))
			return
		}
		gets++
		if gets == 1 {
			w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"no-capacity","lifecycle_retry_after_seconds":120}`))
			return
		}
		if gets == 2 {
			w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"no-capacity","lifecycle_retry_after_seconds":60}`))
			return
		}
		w.Write([]byte(`{"state":"running","healthy":true,"base_url":"http://198.51.100.1:8000/v1","api_key":"sk-test"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var retryAfters []int
	resp, err := Start(context.Background(), cfg, func(string) {}, func(p Phase) {
		if p.InFlight {
			return
		}
		retryAfters = append(retryAfters, p.RetryAfterSeconds)
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" {
		t.Errorf("unexpected response: %+v", resp)
	}
	if len(retryAfters) != 2 || retryAfters[0] != 120 || retryAfters[1] != 60 {
		t.Errorf("onPhase saw retry times %v, want 120 then 60", retryAfters)
	}
}

// The record's time written rides the phase the CLI reports, so a wait
// counts down from the deadline the record was written against, not from the
// moment a client renders it.
func TestStart_CarriesTheRecordTimeInThePhase(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"no-capacity","retry_after_seconds":0}`))
			return
		}
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"no-capacity","lifecycle_at":"2026-09-03T11:59:00.000Z","lifecycle_retry_after_seconds":120}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var recordedAt time.Time
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := Start(ctx, cfg, func(string) {}, func(p Phase) {
		if !p.InFlight && !p.At.IsZero() {
			recordedAt = p.At
		}
	}, nil)
	if err == nil {
		t.Fatal("expected a give-up error")
	}
	want := time.Date(2026, 9, 3, 11, 59, 0, 0, time.UTC)
	if !recordedAt.Equal(want) {
		t.Errorf("phase At = %s, want %s", recordedAt, want)
	}
}

// A connection dropped mid-attempt is not a reason to re-POST the trigger —
// the wake continues server-side. The caller observes the record instead.
func TestStart_DropsToPollingAfterADroppedConnection(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Fatal(err)
			}
			conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"running","healthy":true,"base_url":"http://198.51.100.1:8000/v1","api_key":"sk-test"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var progress []string
	resp, err := Start(context.Background(), cfg, func(msg string) { progress = append(progress, msg) }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" {
		t.Errorf("unexpected response: %+v", resp)
	}
	if posts != 1 {
		t.Errorf("expected exactly one trigger POST, got %d", posts)
	}
	if len(progress) != 1 || !strings.Contains(progress[0], "connection dropped") {
		t.Errorf("expected a connection-dropped progress line, got %v", progress)
	}
}

func TestStart_DoesNotPollPastTheDeadline(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":60}`))
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Start(ctx, cfg, func(string) {}, nil, nil)
	if err == nil {
		t.Fatal("expected an error once the deadline passed")
	}
}

// A start whose trigger reply is a terminal error (500, not a refusal) is
// reported as it came.
func TestStart_Failure(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"state":"terminated","message":"cannot start"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot start") {
		t.Errorf("expected the server's message in the error, got %v", err)
	}
}

func TestStart_ContextDeadline(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":60}`))
			return
		}
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"starting","lifecycle_retry_after_seconds":60}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Start(ctx, cfg, func(string) {}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "gave up") {
		t.Errorf("expected a gave-up error, got %v", err)
	}
}

// A pre-lock refusal — another start holding the lock — reports the other
// start's phase once and exits with the refusal's reason, without polling.
func TestStart_RefusesAnotherStartInFlight(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	posts, gets := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			posts++
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","message":"another start for node \"a\" is in progress","retry_after_seconds":15}`))
			return
		}
		gets++
		w.Write([]byte(`{"state":"starting","lifecycle_action":"start","lifecycle_state":"no-capacity","lifecycle_retry_after_seconds":120}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var phases []Phase
	_, err := Start(context.Background(), cfg, func(string) {}, func(p Phase) { phases = append(phases, p) }, nil)
	if err == nil || !strings.Contains(err.Error(), "another start") {
		t.Errorf("expected the refusal's reason, got %v", err)
	}
	if posts != 1 {
		t.Errorf("expected exactly one trigger POST, got %d", posts)
	}
	if gets != 1 {
		t.Errorf("expected the status to be read once, got %d", gets)
	}
	// The phase reported is the record's — the other start's situation.
	if len(phases) != 2 || !phases[0].InFlight || phases[1].State != "no-capacity" {
		t.Errorf("phases = %v, want in-flight then the record's phase", phases)
	}
}

// A pre-lock refusal for a stop in flight reports no phase — the record
// names a stop, whose situation this start does not carry — and exits with
// the refusal's reason.
func TestStart_RefusesAStopInFlight(t *testing.T) {
	stubAWSEnv(t)
	posts, gets := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			posts++
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","message":"a stop for node \"a\" is in progress — wait for it or abort the start","retry_after_seconds":15}`))
			return
		}
		gets++
		w.Write([]byte(`{"state":"stopping","lifecycle_action":"stop","lifecycle_state":"stopping"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var phases []Phase
	_, err := Start(context.Background(), cfg, func(string) {}, func(p Phase) { phases = append(phases, p) }, nil)
	if err == nil || !strings.Contains(err.Error(), "a stop") {
		t.Errorf("expected the refusal's reason, got %v", err)
	}
	if posts != 1 || gets != 1 {
		t.Errorf("expected one POST and one status read, got %d posts and %d gets", posts, gets)
	}
	for _, p := range phases {
		if !p.InFlight {
			t.Errorf("a stop's phase must not be reported: %+v", p)
		}
	}
}

// An abort delivered by the trigger's own return: the wake was cancelled at
// the control plane, and the CLI reports the abort.
func TestStart_AbortedByTheWake(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"aborted","environment":"a"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "aborted") {
		t.Errorf("expected an abort error, got %v", err)
	}
}

// A record that is gone while the start is being watched — an abort, a
// scheduled stop, a lost retry — ends the wait: nothing will carry the start
// to ready, so the caller reports the end rather than watch until the deadline.
func TestStart_EndsWhenTheRecordIsGone(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":30}`))
			return
		}
		w.Write([]byte(`{"state":"stopped"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "the start ended") {
		t.Errorf("expected the start-ended error, got %v", err)
	}
}

// A running node whose engine is not yet answering is not ready: the start
// is not done until the engine is serving — the same gate the wake's own ready
// reply carries — so a running-but-unhealthy reply is polled past, and only a
// healthy one ends the start.
func TestStart_WaitsForARunningNodeToAnswer(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	gets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":30}`))
			return
		}
		gets++
		if gets < 3 {
			w.Write([]byte(`{"state":"running","healthy":false,"base_url":"http://198.51.100.1:8000/v1"}`))
			return
		}
		w.Write([]byte(`{"state":"running","healthy":true,"base_url":"http://198.51.100.1:8000/v1"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	resp, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" {
		t.Errorf("unexpected state: %q", resp.State)
	}
	if gets < 3 {
		t.Errorf("expected the status to be polled past the unhealthy running reply, got %d reads", gets)
	}
}

// An older plane that carries no healthy reading at all falls back to the TCP
// probe on the base URL — the rule the fleet's wake path uses for the same
// case — so a running node with no reading still ends the start when it
// answers.
func TestStart_FallsBackToTheProbeWhenThePlaneCarriesNoReading(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	// A real listening port, so the probe succeeds.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Close()
		}
	}()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":30}`))
			return
		}
		// No healthy reading at all — an older plane.
		w.Write([]byte(`{"state":"running","base_url":"http://127.0.0.1:` + fmt.Sprintf("%d", port) + `/v1"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	resp, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" {
		t.Errorf("unexpected state: %q", resp.State)
	}
}

// A start whose record write failed is still the start's own: the reply's own
// start_in_progress flag says a start is in progress, and the poll watches it
// rather than reporting the start ended.
func TestStart_WatchesAStartWhoseRecordIsMissing(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	gets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":30}`))
			return
		}
		gets++
		if gets < 3 {
			// The lock holds but the record write failed: no lifecycle fields,
			// the reply's own flag saying a start is in progress.
			w.Write([]byte(`{"state":"starting","start_in_progress":true}`))
			return
		}
		w.Write([]byte(`{"state":"running","healthy":true,"base_url":"http://198.51.100.1:8000/v1"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	resp, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" {
		t.Errorf("unexpected state: %q", resp.State)
	}
	if gets < 3 {
		t.Errorf("expected the status to be polled past the record-less reply, got %d reads", gets)
	}
}

// A scheduled stop clearing the record while the start is watched is the same
// ending — the stop's own phase is reported by the status until it lands, and
// the record's absence ends the wait.
func TestStart_EndsOnAStopLanding(t *testing.T) {
	stubAWSEnv(t)
	origPoll := startPollEvery
	startPollEvery = time.Millisecond
	t.Cleanup(func() { startPollEvery = origPoll })

	gets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"state":"starting","retry_after_seconds":30}`))
			return
		}
		gets++
		if gets == 1 {
			w.Write([]byte(`{"state":"stopping","lifecycle_action":"stop","lifecycle_state":"stopping"}`))
			return
		}
		w.Write([]byte(`{"state":"stopped"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "a stop is in progress") {
		t.Errorf("expected the stop-in-progress error, got %v", err)
	}
}

// The abort is one POST carrying the action — the control plane is asked to
// cancel a start in progress, and its reply carries the outcome.
func TestAbort_SendsTheAbortAction(t *testing.T) {
	stubAWSEnv(t)
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "AWS4-HMAC-SHA256") {
			t.Errorf("request is not SigV4-signed: %q", auth)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"aborted","environment":"a"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	resp, err := Abort(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "aborted" {
		t.Errorf("state = %q, want aborted", resp.State)
	}
	if !strings.Contains(gotQuery, "action=abort") {
		t.Errorf("query = %q, want the abort action", gotQuery)
	}
}

// A non-OK abort reply is an error naming the control plane's reason.
func TestAbort_ErrorOnNon200(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"message":"the record is gone"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Abort(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "the record is gone") {
		t.Errorf("expected the control plane's reason, got %v", err)
	}
}

// A record's phase renders as one status line: each state has its own wording,
// and the nominal wait rides on the tail.
func TestRecordPhaseLine(t *testing.T) {
	cases := []struct {
		phase Phase
		want  string
	}{
		{Phase{InFlight: true}, "waking the instance…"},
		{Phase{State: "no-capacity", RetryAfterSeconds: 120}, "waiting for capacity — retrying in 2m 0s"},
		{Phase{State: "seeding", SeedID: "s-1", RetryAfterSeconds: 60}, "seeding the weights (seed s-1) — retrying in 1m 0s"},
		{Phase{State: "seeding", RetryAfterSeconds: 0}, "seeding the weights"},
		{Phase{State: "quota-exceeded", RetryAfterSeconds: 60}, "quota exceeded — retrying in 1m 0s"},
		{Phase{State: "no-ami", RetryAfterSeconds: 300}, "no AMI available — retrying in 5m 0s"},
		{Phase{State: "stopping"}, "stopping"},
		{Phase{State: "starting", RetryAfterSeconds: 15}, "starting — retrying in 15s"},
		{Phase{State: ""}, ""},
	}
	for _, c := range cases {
		if got := recordPhaseLine(c.phase); got != c.want {
			t.Errorf("recordPhaseLine(%+v) = %q, want %q", c.phase, got, c.want)
		}
	}
}

// The retry suffix and the duration rendering, at their own level.
func TestRetrySuffixAndFormatDuration(t *testing.T) {
	if got := retrySuffix(0); got != "" {
		t.Errorf("retrySuffix(0) = %q, want empty", got)
	}
	if got := retrySuffix(15); got != " — retrying in 15s" {
		t.Errorf("retrySuffix(15) = %q", got)
	}
	cases := []struct {
		secs int
		want string
	}{
		{5, "5s"},
		{75, "1m 15s"},
		{3600, "1h 0m 0s"},
		{3661, "1h 1m 1s"},
	}
	for _, c := range cases {
		if got := formatDuration(c.secs); got != c.want {
			t.Errorf("formatDuration(%d) = %q, want %q", c.secs, got, c.want)
		}
	}
}

func TestStatusAndStop(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"state":"running","healthy":true,"base_url":"http://198.51.100.1:8000/v1"}`))
			return
		}
		w.Write([]byte(`{"state":"stopping"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	status, err := Status(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "running" || status.Healthy == nil || !*status.Healthy {
		t.Errorf("unexpected status: %+v", status)
	}

	stop, err := Stop(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if stop.State != "stopping" {
		t.Errorf("unexpected stop response: %+v", stop)
	}
}

func TestPause(t *testing.T) {
	stubAWSEnv(t)
	var gotAction, gotMethod string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAction = r.URL.Query().Get("action")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"stopping"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	pause, err := Pause(context.Background(), cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if pause.State != "stopping" {
		t.Errorf("unexpected pause response: %+v", pause)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("pause should POST, got %s", gotMethod)
	}
	// The pause speaks to the stop Lambda in pause mode: same URL, an action
	// parameter — nothing new to configure.
	if gotAction != "pause" {
		t.Errorf("pause must select the stop Lambda's pause mode, got action=%q", gotAction)
	}
}

// pauseURL keeps the pause mode (action on the stop URL) and, only when asked
// for, marks the stop forced; a URL the parser rejects is handed back as-is,
// so a malformed config fails later where it always failed.
func TestPauseURL(t *testing.T) {
	if got := pauseURL("https://stop.example/", false); got != "https://stop.example/?action=pause" {
		t.Errorf("unforced pause URL = %q, want the pause mode and nothing else", got)
	}
	if got := pauseURL("https://stop.example/", true); got != "https://stop.example/?action=pause&force=true" {
		t.Errorf("forced pause URL = %q, want action and force", got)
	}
	if got := pauseURL("://bad", true); got != "://bad" {
		t.Errorf("unparseable URL should be returned as-is, got %q", got)
	}
}

// A forced pause marks the stop forced on the way over (force=true beside
// action=pause) so the control plane can skip the graceful engine stop; an
// unforced one sends nothing, so an old control plane sees exactly what it
// always saw.
func TestPause_ForceParameter(t *testing.T) {
	stubAWSEnv(t)
	var gotAction, gotForce [2]string
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAction[calls] = r.URL.Query().Get("action")
		gotForce[calls] = r.URL.Query().Get("force")
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"stopping"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	if _, err := Pause(context.Background(), cfg, true); err != nil {
		t.Fatal(err)
	}
	if gotAction[0] != "pause" || gotForce[0] != "true" {
		t.Errorf("forced pause must send action=pause&force=true, got action=%q force=%q", gotAction[0], gotForce[0])
	}
	if _, err := Pause(context.Background(), cfg, false); err != nil {
		t.Fatal(err)
	}
	if gotAction[1] != "pause" {
		t.Errorf("unforced pause must still select the stop Lambda's pause mode, got action=%q", gotAction[1])
	}
	if gotForce[1] != "" {
		t.Errorf("unforced pause must not send a force parameter, got force=%q", gotForce[1])
	}
}

// A restart is a pause-style stop followed by the wake, in that order: the
// stop keeps the boot disk (action=pause), and the wake blocks until ready.
func TestRestart_StopsThenWakes(t *testing.T) {
	stubAWSEnv(t)
	var order []string
	var stopQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") == "pause" {
			order = append(order, "stop")
			stopQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"state":"stopping"}`))
			return
		}
		order = append(order, "wake")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"ready","base_url":"http://198.51.100.1:8000/v1","api_key":"sk-test"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	var progress []string
	resp, err := Restart(context.Background(), cfg, false, func(msg string) { progress = append(progress, msg) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "ready" || resp.BaseURL != "http://198.51.100.1:8000/v1" {
		t.Errorf("unexpected response: %+v", resp)
	}
	if len(order) != 2 || order[0] != "stop" || order[1] != "wake" {
		t.Fatalf("expected the stop before the wake, got %v", order)
	}
	// The stop is pause-style and unforced: the boot disk survives, the engine
	// is stopped politely.
	if !strings.Contains(stopQuery, "action=pause") || strings.Contains(stopQuery, "force=") {
		t.Errorf("unforced restart must stop in pause mode without force, got %q", stopQuery)
	}
	if len(progress) == 0 || !strings.Contains(progress[0], "stopped; waking") {
		t.Errorf("expected a stop-phase progress line, got %v", progress)
	}
}

func TestRestart_ForceMarksTheStop(t *testing.T) {
	stubAWSEnv(t)
	var stopQuery string
	var woke bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") == "pause" {
			stopQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"state":"stopping"}`))
			return
		}
		woke = true
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"ready","base_url":"http://198.51.100.1:8000/v1","api_key":"sk-test"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	if _, err := Restart(context.Background(), cfg, true, func(string) {}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stopQuery, "action=pause") || !strings.Contains(stopQuery, "force=true") {
		t.Errorf("forced restart must stop in pause mode with force=true, got %q", stopQuery)
	}
	if !woke {
		t.Error("forced restart must still wake the instance")
	}
}

// A failed stop never reaches the wake: the instance may still be running, so
// starting it again is pointless and the error is the stop's.
func TestRestart_StopFailureNeverWakes(t *testing.T) {
	stubAWSEnv(t)
	woke := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") != "pause" {
			woke = true
		}
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"state":"terminated","message":"cannot stop"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Restart(context.Background(), cfg, false, func(string) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot stop") {
		t.Errorf("expected the stop's error, got %v", err)
	}
	if woke {
		t.Error("a failed stop must not wake the instance")
	}
}

// When the stop took effect but the wake then fails, the error says the
// instance is stopped and names the command that recovers it.
func TestRestart_WakeFailureNamesRecovery(t *testing.T) {
	stubAWSEnv(t)
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") == "pause" {
			calls = append(calls, "stop")
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"state":"stopping"}`))
			return
		}
		calls = append(calls, "wake")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"state":"terminated","message":"cannot start"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Restart(context.Background(), cfg, false, func(string) {}, nil)
	if err == nil {
		t.Fatal("expected a wake failure")
	}
	if !strings.Contains(err.Error(), "stopped") ||
		!strings.Contains(err.Error(), "spinloop cloud start") {
		t.Errorf("expected the recovery hint in the error, got %v", err)
	}
	if len(calls) != 2 || calls[0] != "stop" || calls[1] != "wake" {
		t.Fatalf("expected the wake to be attempted after the stop, got %v", calls)
	}
}

func TestPause_NonSuccess(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"state":"stopped","message":"cannot stop"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Pause(context.Background(), cfg, false)
	if err == nil || !strings.Contains(err.Error(), "pause") ||
		!strings.Contains(err.Error(), "cannot stop") {
		t.Errorf("expected a pause error with the reply's detail, got %v", err)
	}
}

func TestCall_NonJSONError(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("Forbidden"))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Status(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "403") ||
		!strings.Contains(err.Error(), "lambda:InvokeFunctionUrl") {
		t.Errorf("expected a 403 error with the IAM hint, got %v", err)
	}
}

// expiredTokenBody is the shape a Function URL authorizer returns when the
// signed request carries an expired token: valid JSON, so it parses cleanly
// into a Response with an empty state.
const expiredTokenBody = `{"Message":"The security token included in the request is expired"}`

func TestStatus_ExpiredCredentials(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(expiredTokenBody))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	resp, err := Status(context.Background(), cfg)
	if err == nil {
		t.Fatalf("expected an error for expired credentials, got a response: %+v", resp)
	}
	if !strings.Contains(err.Error(), "expired or invalid") ||
		!strings.Contains(err.Error(), refreshCredsHint) {
		t.Errorf("expected an expired-credentials error telling the user to refresh, got %v", err)
	}
	if strings.Contains(err.Error(), "lambda:InvokeFunctionUrl") {
		t.Errorf("expired credentials should not be reported as a permissions problem: %v", err)
	}
}

func TestStop_ExpiredCredentials(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(expiredTokenBody))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	if _, err := Stop(context.Background(), cfg); err == nil ||
		!strings.Contains(err.Error(), "expired or invalid") {
		t.Errorf("expected stop to fail with an expired-credentials error, got %v", err)
	}
}

// noExplicitAmbient keeps explicitAmbientCreds false regardless of the
// machine the tests run on: no env credential, no profile, IMDS off.
func noExplicitAmbient(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func TestCredsRefreshHintVariants(t *testing.T) {
	const region = "ap-southeast-2"

	t.Run("no stored key names the ambient credentials", func(t *testing.T) {
		noExplicitAmbient(t)
		storeCredForTest(t, testCred("eu-west-1"))
		if got := credsRefreshHint(region); got != refreshCredsHint {
			t.Fatalf("hint = %q; want the ambient hint", got)
		}
	})

	t.Run("a stored key in use names the store command", func(t *testing.T) {
		noExplicitAmbient(t)
		storeCredForTest(t, testCred(region))
		if got := credsRefreshHint(region); got != storedCredsHint {
			t.Fatalf("hint = %q; want the stored-key hint", got)
		}
	})

	t.Run("explicit ambient credentials win over the stored key", func(t *testing.T) {
		noExplicitAmbient(t)
		t.Setenv("AWS_ACCESS_KEY_ID", "AKIAENVENVENVENVENV")
		storeCredForTest(t, testCred(region))
		if got := credsRefreshHint(region); got != refreshCredsHint {
			t.Fatalf("hint = %q; want the ambient hint", got)
		}
	})
}

// A rejected request signed with the stored key must point at the store
// command, not at ambient credentials that play no part.
func TestStatus_ExpiredStoredCredentials(t *testing.T) {
	const region = "eu-west-1"
	noExplicitAmbient(t)
	storeCredForTest(t, testCred(region))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(expiredTokenBody))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: region}
	_, err := Status(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected an error for expired credentials")
	}
	if !strings.Contains(err.Error(), "expired or invalid") ||
		!strings.Contains(err.Error(), storedCredsHint) {
		t.Errorf("expected the stored-key refresh hint, got %v", err)
	}
	if strings.Contains(err.Error(), refreshCredsHint) {
		t.Errorf("the ambient hint must not appear for a stored-key rejection: %v", err)
	}
}

// A JSON-parseable 403 that is not a credential problem keeps the IAM hint —
// the parse-success path must classify the same way as the non-JSON one.
func TestStatus_ForbiddenKeepsPermissionHint(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"message":"AccessDeniedException: not authorized"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, Region: "eu-west-1"}
	_, err := Status(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "403") ||
		!strings.Contains(err.Error(), "lambda:InvokeFunctionUrl") {
		t.Errorf("expected a 403 error with the IAM hint, got %v", err)
	}
}

func TestStats_ExpiredCredentials(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(expiredTokenBody))
	}))
	defer server.Close()

	cfg := Config{StatsURL: server.URL, Region: "eu-west-1"}
	if _, err := Stats(context.Background(), cfg); err == nil ||
		!strings.Contains(err.Error(), "expired or invalid") {
		t.Errorf("expected stats to fail with an expired-credentials error, got %v", err)
	}
}

func TestCredentialError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"typed api error", &smithy.GenericAPIError{Code: "ExpiredToken", Message: "the token expired"}, true},
		{"typed invalid client", &smithy.GenericAPIError{Code: "InvalidClientTokenId"}, true},
		{"typed permission error", &smithy.GenericAPIError{Code: "AccessDenied"}, false},
		{"string marker", errors.New("get credentials: RequestExpired: signature no longer valid"), true},
		{"security token phrase", errors.New("the security token included in the request is expired"), true},
		{"unrelated error", errors.New("no EC2 IMDS role found"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := credentialError(tc.err); got != tc.want {
				t.Errorf("credentialError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestDeploy_Success(t *testing.T) {
	stubAWSEnv(t)
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"state":"deployed","deployed":true}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	dc := inference.DeployConfig{Runner: "vllm", ModelID: "org/model"}
	resp, err := Deploy(context.Background(), cfg, dc, "203.0.113.0/24", false, "")
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Deployed {
		t.Errorf("expected a deployed response, got %+v", resp)
	}
	// The deploy body is signed over, so it must actually reach the endpoint.
	if !strings.Contains(string(gotBody), `"runner":"vllm"`) ||
		!strings.Contains(string(gotBody), `"allowedCidr":"203.0.113.0/24"`) {
		t.Errorf("deploy did not send the expected body: %s", gotBody)
	}
	// Omitted entirely when not asked for, so an older control plane sees the
	// body it always saw.
	for _, field := range []string{"reseed", "apiKey"} {
		if strings.Contains(string(gotBody), field) {
			t.Errorf("%s should be omitted when unset: %s", field, gotBody)
		}
	}
}

func TestDeploy_SpinloopVersionReachesTheRequest(t *testing.T) {
	stubAWSEnv(t)
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"state":"deployed","deployed":true}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	dc := inference.DeployConfig{Runner: "vllm", ModelID: "org/model", SpinloopVersion: "1.26.1"}
	if _, err := Deploy(context.Background(), cfg, dc, "", false, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotBody), `"spinloopVersion":"1.26.1"`) {
		t.Errorf("spinloopVersion did not reach the request body: %s", gotBody)
	}
}

// An unpinned deploy sends exactly the body a control plane predating the pin
// expects — the field is absent, not null or "latest".
func TestDeploy_SpinloopVersionOmittedWhenUnpinned(t *testing.T) {
	stubAWSEnv(t)
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"state":"deployed","deployed":true}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	dc := inference.DeployConfig{Runner: "vllm", ModelID: "org/model"}
	if _, err := Deploy(context.Background(), cfg, dc, "", false, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gotBody), "spinloopVersion") {
		t.Errorf("spinloopVersion should be omitted when empty: %s", gotBody)
	}
}

func TestDeploy_InstanceTypeReachesTheRequest(t *testing.T) {
	stubAWSEnv(t)
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"state":"deployed","deployed":true}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	dc := inference.DeployConfig{Runner: "vllm", ModelID: "org/model", InstanceType: "g6e.2xlarge"}
	if _, err := Deploy(context.Background(), cfg, dc, "", false, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotBody), `"instanceType":"g6e.2xlarge"`) {
		t.Errorf("instanceType did not reach the request body: %s", gotBody)
	}
}

// An untyped deploy sends exactly the body a control plane predating the field
// expects — the key is absent, not null or empty.
func TestDeploy_InstanceTypeOmittedWhenUntyped(t *testing.T) {
	stubAWSEnv(t)
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"state":"deployed","deployed":true}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	dc := inference.DeployConfig{Runner: "vllm", ModelID: "org/model"}
	if _, err := Deploy(context.Background(), cfg, dc, "", false, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gotBody), "instanceType") {
		t.Errorf("instanceType should be omitted when empty: %s", gotBody)
	}
}

// TestIsInstanceType pins the shape guard a deploy runs before sending a type
// the control plane would otherwise reject at launch.
func TestIsInstanceType(t *testing.T) {
	for _, ok := range []string{
		"g6e.xlarge", "g6e.2xlarge", "g5.2xlarge", "trn1.2xlarge",
		"inf2.xlarge", "c7g.large", "m5.xlarge", "u7i-6tb.112xlarge",
		"mac2-m2.2xlarge", "p4d.24xlarge", "g6e.metal",
	} {
		if !IsInstanceType(ok) {
			t.Errorf("IsInstanceType(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{
		"", "g6exlarge", "G6E.xlarge", "g6e.xlarge.extra", "g6e.", ".xlarge",
		"g6e.xlarge ", " g6e.xlarge", "g6e_xlarge", "g6e..xlarge",
	} {
		if IsInstanceType(bad) {
			t.Errorf("IsInstanceType(%q) = true, want false", bad)
		}
	}
}

func TestDeploy_ReseedReachesTheRequest(t *testing.T) {
	stubAWSEnv(t)
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"state":"deployed","deployed":true,"seeding":true}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	dc := inference.DeployConfig{Runner: "vllm", ModelID: "org/model"}
	if _, err := Deploy(context.Background(), cfg, dc, "", true, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotBody), `"reseed":true`) {
		t.Errorf("reseed did not reach the request body: %s", gotBody)
	}
}

// The daemon token's action is carried back without the value, like the key's.
func TestDeploy_DaemonTokenActionReachesTheReply(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"deployed":true,"daemonTokenAction":"created"}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	resp, err := Deploy(context.Background(), cfg, inference.DeployConfig{Runner: "vllm"}, "", false, "")
	if err != nil {
		t.Fatal(err)
	}
	if resp.DaemonTokenAction != "created" {
		t.Errorf("DaemonTokenAction = %q, want created", resp.DaemonTokenAction)
	}
}

// A supplied key rides the signed body beside the other request-scoped fields
// — never on inference.DeployConfig, so it is never persisted or read back.
func TestDeploy_APIKeyReachesTheRequest(t *testing.T) {
	stubAWSEnv(t)
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"deployed":true,"apiKeyAction":"rotated"}`))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	dc := inference.DeployConfig{Runner: "vllm", ModelID: "org/model"}
	resp, err := Deploy(context.Background(), cfg, dc, "", false, "sk-supplied")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotBody), `"apiKey":"sk-supplied"`) {
		t.Errorf("the key did not reach the request body: %s", gotBody)
	}
	// The action comes back without the value.
	if resp.APIKeyAction != "rotated" {
		t.Errorf("APIKeyAction = %q, want rotated", resp.APIKeyAction)
	}
}

func TestDeploy_ExpiredCredentials(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(expiredTokenBody))
	}))
	defer server.Close()

	cfg := Config{DeployURL: server.URL, Region: "eu-west-1"}
	if _, err := Deploy(context.Background(), cfg, inference.DeployConfig{Runner: "vllm"}, "", false, ""); err == nil ||
		!strings.Contains(err.Error(), "expired or invalid") {
		t.Errorf("expected deploy to fail with an expired-credentials error, got %v", err)
	}
}

func TestDeploy_MissingURL(t *testing.T) {
	if _, err := Deploy(context.Background(), Config{}, inference.DeployConfig{}, "", false, ""); err == nil ||
		!strings.Contains(err.Error(), "no deploy_url") {
		t.Errorf("expected a missing-URL error, got %v", err)
	}
}

// A non-retryable start failure (an expired-credentials 403) returns at once via
// the default case, classified, rather than looping until the deadline.
func TestStart_ExpiredCredentials(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(expiredTokenBody))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, Region: "eu-west-1"}
	if _, err := Start(context.Background(), cfg, func(string) {}, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "expired or invalid") {
		t.Errorf("expected start to fail with an expired-credentials error, got %v", err)
	}
}

func TestProbeReachability_Success(t *testing.T) {
	// Listen on a local address to simulate a reachable endpoint.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	// Accept and close connections so the probe doesn't hang.
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Close()
		}
	}()
	defer l.Close()

	if err := ProbeReachability(fmt.Sprintf("http://127.0.0.1:%d/v1", port)); err != nil {
		t.Errorf("probe should succeed on a listening port, got %v", err)
	}
}

func TestProbeReachability_Refused(t *testing.T) {
	origTimeout := ProbeTimeout
	ProbeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { ProbeTimeout = origTimeout })

	// Pick a port that nothing is listening on.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listening now

	if err := ProbeReachability(fmt.Sprintf("http://127.0.0.1:%d/v1", port)); err == nil {
		t.Error("probe should fail on a closed port")
	}
}

func TestProbeReachability_BadURL(t *testing.T) {
	err := ProbeReachability("://not-a-url")
	if err == nil {
		t.Error("probe should fail on an unparseable URL")
	}
}

func TestKeep(t *testing.T) {
	stubAWSEnv(t)
	var gotCmd, gotRetainUntil, gotMethod string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCmd = r.URL.Query().Get("cmd")
		gotRetainUntil = r.URL.Query().Get("retainUntil")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"environment":"test","retainUntil":"2025-01-01T00:00:00Z"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, UpdateURL: server.URL, Region: "eu-west-1"}
	retainUntil := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	resp, err := Keep(context.Background(), cfg, retainUntil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.RetainUntil != "2025-01-01T00:00:00Z" {
		t.Errorf("unexpected retainUntil: %q", resp.RetainUntil)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("keep should POST, got %s", gotMethod)
	}
	if gotCmd != "set-keep" {
		t.Errorf("keep should send cmd=set-keep, got %q", gotCmd)
	}
	if gotRetainUntil != "2025-01-01T00:00:00Z" {
		t.Errorf("keep should send retainUntil as ISO-8601, got %q", gotRetainUntil)
	}
}

func TestKeep_NoUpdateURL(t *testing.T) {
	stubAWSEnv(t)
	cfg := Config{StartURL: "https://start/", StopURL: "https://stop/", Region: "eu-west-1"}
	_, err := Keep(context.Background(), cfg, time.Now())
	if err == nil || !strings.Contains(err.Error(), "no update_url") {
		t.Errorf("expected a no-update-url error, got %v", err)
	}
}

func TestKeep_NonSuccess(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"no running instance"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, UpdateURL: server.URL, Region: "eu-west-1"}
	_, err := Keep(context.Background(), cfg, time.Now())
	if err == nil || !strings.Contains(err.Error(), "keep") ||
		!strings.Contains(err.Error(), "no running instance") {
		t.Errorf("expected a keep error with the reply's detail, got %v", err)
	}
}

func TestStart_RetainUntil(t *testing.T) {
	stubAWSEnv(t)
	var gotRetainUntil string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRetainUntil = r.URL.Query().Get("retainUntil")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"ready","retainUntil":"2025-01-01T04:00:00Z"}`))
	}))
	defer server.Close()

	retainUntil := time.Date(2025, 1, 1, 4, 0, 0, 0, time.UTC)
	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	resp, err := Start(context.Background(), cfg, func(string) {}, nil, &retainUntil)
	if err != nil {
		t.Fatal(err)
	}
	if gotRetainUntil != "2025-01-01T04:00:00Z" {
		t.Errorf("start should send retainUntil as ISO-8601, got %q", gotRetainUntil)
	}
	if resp.RetainUntil != "2025-01-01T04:00:00Z" {
		t.Errorf("unexpected retainUntil in response: %q", resp.RetainUntil)
	}
}

func TestStart_NoRetainUntil(t *testing.T) {
	stubAWSEnv(t)
	var gotRetainUntil string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRetainUntil = r.URL.Query().Get("retainUntil")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"state":"ready"}`))
	}))
	defer server.Close()

	cfg := Config{StartURL: server.URL, StopURL: server.URL, Region: "eu-west-1"}
	_, err := Start(context.Background(), cfg, func(string) {}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotRetainUntil != "" {
		t.Errorf("start without retainUntil should not send the parameter, got %q", gotRetainUntil)
	}
}

// The env Lambda gives its reason under `error`, not `message`; a failed env
// read carries that reason rather than an empty one.
func TestEnv_FailureCarriesThePlanesReason(t *testing.T) {
	stubAWSEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"failed to retrieve endpoint node: AccessDeniedException"}`))
	}))
	defer server.Close()

	_, err := Env(context.Background(), Config{EnvURL: server.URL, Region: "eu-west-1", Node: "dev-1"})
	if err == nil || !strings.Contains(err.Error(), "AccessDeniedException") {
		t.Errorf("err = %v; want it to carry the plane's reason", err)
	}
}
