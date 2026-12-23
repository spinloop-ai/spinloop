// Package cloud controls the scale-to-zero GPU inference instance defined by
// this repository's remote/ subproject, by calling its Lambdas through their
// Function URLs. The URLs use IAM auth, so every request is SigV4-signed
// (service "lambda") with the caller's AWS credentials.
package cloud

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/smithy-go"

	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/metrics"
)

// httpClient is a package variable so tests can substitute it. The long
// timeout matters: a start call blocks while the instance boots and loads the
// model into VRAM, which takes minutes.
var httpClient = &http.Client{Timeout: 10 * time.Minute}

// Config holds the connection details for one cloud node on one control
// plane: the plane's endpoints and region, resolved from its stack outputs (or
// stated outright by SPINLOOP_CLOUD_*), plus the node's own name and
// address. It is an in-memory value only — nothing writes it, because every
// field is something the plane already records.
type Config struct {
	StartURL  string `json:"start_url"`
	StopURL   string `json:"stop_url"`
	DeployURL string `json:"deploy_url"`
	StatsURL  string `json:"stats_url"`
	// EnvURL is the Lambda that returns environment variables for a running
	// endpoint without starting it. Optional — a plane deployed before the env
	// Lambda existed lacks the output, and only the env subcommand names it.
	EnvURL string `json:"env_url"`
	// SeedURL is the Lambda that starts, reports on, lists and stops model
	// weight seeds. Optional in the same way as EnvURL.
	SeedURL string `json:"seed_url"`
	// UpdateURL is the Lambda for arbitrary post-provision instance commands
	// (currently: set-keep). Optional in the same way.
	UpdateURL string `json:"update_url"`
	// ScheduleURL is the Lambda that sets, reads and clears a node's
	// start/stop schedules. Optional in the same way.
	ScheduleURL string `json:"schedule_url"`
	Region      string `json:"region"`
	// BaseURL is the endpoint's own address (the node's Elastic IP), as
	// the plane reports it rather than as this machine last saw it: the control
	// calls carry it, and the inventory lists it, so a stopped node's
	// address is known without starting anything. It belongs to the deployment,
	// not to the Spinloop, which is why `apply` reads it from here for a
	// Spinloop that states no BASEURL.
	BaseURL string `json:"base_url"`
	// Node names which cloud node's instance the shared lifecycle
	// Lambdas act on. The control URLs are shared across nodes, so this
	// travels with every control call; the Lambdas reject a call without one.
	// It is the node's name on the resolved plane — a plain identifier,
	// and the only thing that identifies it. On the way out it travels as the
	// `env` query parameter; the parameter name itself is legacy.
	Node string
}

// regionFromURL extracts the region from a Lambda Function URL host
// (<id>.lambda-url.<region>.on.aws). It is how a plane stated entirely by
// SPINLOOP_CLOUD_* variables can be signed for without the caller also naming
// the region its endpoints happen to live in.
func regionFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(u.Hostname(), ".")
	for i, part := range parts {
		if part == "lambda-url" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

// Response is the control Lambdas' JSON reply.
type Response struct {
	StatusCode int    `json:"-"`
	State      string `json:"state"`
	Healthy    *bool  `json:"healthy"`
	BaseURL    string `json:"base_url"`
	// PrivateIP is the instance's private address in the control plane's VPC —
	// what a caller running inside that VPC (the Lambda-hosted gateway) reaches
	// the engine at, in place of the public address base_url carries. Absent
	// for an environment with no running instance.
	PrivateIP string `json:"private_ip,omitempty"`
	// EngineInstances are daemon engine statuses, not EC2 instances. They are
	// present only when the control plane can read the on-host instance API.
	EngineInstances []daemon.StatusResponse `json:"engineInstances,omitempty"`
	// EngineInstanceID and Stopped belong to the daemon-stop relay reply.
	EngineInstanceID string `json:"engineInstanceId,omitempty"`
	Stopped          *bool  `json:"stopped,omitempty"`
	APIKey           string `json:"api_key"`
	// Node names the cloud node the reply is about. The wire key stays
	// `environment`: already-deployed planes answer with it.
	Node              string `json:"environment"`
	Message           string `json:"message"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
	// The on-instance daemon's activity record, relayed by the status branch of
	// the start Lambda: when the engine last did work, and how long ago.
	// camelCase to match the daemon's own names — this struct is already mixed
	// (see modelId, contextSize below). Absent when the instance is not
	// running, when its daemon could not be reached, or when no engine has yet
	// done any work.
	LastActiveAt string `json:"lastActiveAt"`
	IdleSeconds  int    `json:"idleSeconds"`
	// Deploy-specific fields. Runner, ModelID and ServedName are also relayed
	// by the status reply, which reads them from the node's deploy
	// config — the same source the stats reply reads.
	Deployed bool `json:"deployed"`
	Seeding  bool `json:"seeding"`
	// SeedID identifies the seed a deploy started, so it can be followed with
	// `spinloop cloud seed status`. The instance id it replaces was an
	// implementation detail that changes if the seed is relaunched.
	SeedID string `json:"seedId"`
	// ServedName is the name the engine answers to beside the model id — the
	// served name the deploy gave it — relayed by the status reply from the
	// node's deploy config, so a caller may know the engine by either
	// name.
	ServedName    string `json:"servedName"`
	Runner        string `json:"runner"`
	ModelID       string `json:"modelId"`
	ContextSize   int    `json:"contextSize"`
	WeightsPrefix string `json:"weightsPrefix"`
	// APIKeyAction is what the deploy did to the node's key secret,
	// present only when the deploy supplied a key: "created" (a new secret)
	// or "rotated" (an existing secret set to a new value, invalidating the
	// old key). It carries the action, never the value — a deploy never
	// returns the key itself.
	APIKeyAction string `json:"apiKeyAction"`
	// DaemonTokenAction is what the deploy did to the node's daemon-token
	// secret: "created" (a new secret) or "unchanged" (an existing one —
	// the daemon token is never regenerated). Present on every deploy. It
	// carries the action, never the value.
	DaemonTokenAction string `json:"daemonTokenAction"`
	// RetainUntil is the instance's retention deadline, returned when the
	// Retain-Until tag is present (set-keep or start --keep). camelCase to
	// match the Lambda's JSON.
	RetainUntil string `json:"retainUntil"`
	// Released lists what an undeploy released, by kind — instance, address,
	// security group, secret, schedules, deploy config. Undeploy-reply-only,
	// like the deploy fields above; under a dry run it names what would go.
	Released []string `json:"released"`
	// Undeployed names the node an undeploy released. The undeploy reply is
	// new, so it names the node under the new word — `node` — where the
	// already-deployed replies still say `environment` (Node above).
	// Undeploy-reply-only, like Released.
	Undeployed string `json:"node"`
	// DryRun is the plane's own confirmation that the undeploy it just
	// answered released nothing. A pointer because absence is meaningful: a
	// reply without it predates the flag, and the request is then the only
	// evidence. Undeploy-reply-only.
	DryRun *bool  `json:"dryRun"`
	Error  string `json:"error"`
	// LifecycleAction names the action the lifecycle record carries while a start or stop is in flight — "start" or "stop". Empty when no lifecycle action is in progress.
	LifecycleAction string `json:"lifecycle_action"`
	// LifecycleState is the record's phase, carried verbatim — e.g. "starting", "no-capacity", "seeding", "stopping". Empty when no lifecycle action is in progress.
	LifecycleState string `json:"lifecycle_state"`
	// LifecycleAt is the time the record was written, RFC 3339, carried only while a lifecycle action is in flight.
	LifecycleAt string `json:"lifecycle_at"`
	// LifecycleRetryAfterSeconds is the record's nominal wait in seconds, carried only while the record names one.
	LifecycleRetryAfterSeconds int `json:"lifecycle_retry_after_seconds,omitempty"`
	// LifecycleSeedID is the seed id the record names while the weights seed. Empty otherwise.
	LifecycleSeedID string `json:"lifecycle_seed_id"`
	// StartInProgress is the control plane's own flag: a start is in progress — the wake lock held or the record fresh and naming a start.
	StartInProgress bool `json:"start_in_progress"`
}

// instanceTypePattern is the shape of an EC2 instance type: a lowercase family
// and size separated by a single dot. The family may be hyphenated, as in
// u7i-6tb and mac2-m2; the size is lowercase alphanumerics (xlarge, 112xlarge,
// metal). Deliberately permissive to every current EC2 family while rejecting
// obvious junk before it reaches a RunInstances call.
var instanceTypePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*\.[a-z0-9]+$`)

// IsInstanceType reports whether value is shaped like an EC2 instance type.
// It is the guard a deploy (flag or fleet file) runs before sending a type the
// control plane would otherwise reject at launch; a name that fails it is
// reported by its caller, which has the value to name.
func IsInstanceType(value string) bool {
	return instanceTypePattern.MatchString(value)
}

// Deploy creates (or updates) cfg.Node on the control plane and sets
// what its next wake will serve. The Lambda validates the config, provisions
// the node's own resources if absent, seeds the weights into S3 if they
// are absent, and stores the config; deploying does not start the instance.
// allowedCidr scopes who may reach this node's instance; it is required
// the first time and optional afterwards (empty leaves ingress alone).
// reseed asks the control plane to fetch the weights even when they are
// already in S3. Both are properties of this request, not of what the
// node serves, so they ride beside each other rather than on
// DeployConfig — which is persisted verbatim, and would re-seed on every wake
// that read it back.
//
// apiKey is an externally provided key to store as the node's key,
// riding the same way: a property of this request, never persisted, and
// omitted entirely when empty, so a control plane that predates it sees the
// body it always saw. The reply's APIKeyAction says what happened to the
// secret — the action, never the value.
func Deploy(ctx context.Context, cfg Config, dc inference.DeployConfig, allowedCidr string, reseed bool, apiKey string) (*Response, error) {
	if cfg.DeployURL == "" {
		return nil, fmt.Errorf(
			"no deploy_url configured: add the remote/ deployment's DeployUrl output to the cloud config (or set SPINLOOP_CLOUD_DEPLOY_URL)")
	}
	body, err := json.Marshal(struct {
		inference.DeployConfig
		AllowedCidr string `json:"allowedCidr,omitempty"`
		Reseed      bool   `json:"reseed,omitempty"`
		APIKey      string `json:"apiKey,omitempty"`
	}{dc, allowedCidr, reseed, apiKey})
	if err != nil {
		return nil, err
	}
	resp, err := call(ctx, cfg, http.MethodPost, cfg.DeployURL, body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		detail := resp.Error
		if detail == "" {
			detail = resp.Message
		}
		hint := ""
		if resp.StatusCode == http.StatusForbidden {
			hint = forbiddenHint(cfg.Region, detail)
		}
		return nil, fmt.Errorf("deploy failed (HTTP %d)%s: %s", resp.StatusCode, hint, detail)
	}
	return resp, nil
}

// startPollEvery is how often the status is re-read while a start waits between attempts. A variable so tests can shorten it.
var startPollEvery = 2 * time.Second

// Phase is a start's current situation as the caller reports it: the local
// attempt (the trigger blocked on its own request), or the record's account of
// the environment — its state, nominal retry time and seed id. The control
// plane carries the record, so a second session's start is reported as the
// same situation the triggering session sees.
type Phase struct {
	// InFlight marks the trigger's own attempt: no reply has come back.
	InFlight bool
	// State is the record's phase — e.g. "starting", "no-capacity", "seeding", "stopping".
	State string
	// RetryAfterSeconds is the record's nominal wait, in seconds; zero when the record names none.
	RetryAfterSeconds int
	// SeedID is the seed id the record names while the weights seed.
	SeedID string
	// At is the time the record was written, so a wait counts down from the
	// deadline the record was written against rather than from the moment a
	// client renders it. Zero for the trigger's own attempt and for any
	// record that carried no time.
	At time.Time
}

// parseLifecycleAt parses the record's time written. An absent or unparseable
// value yields the zero time, so a caller that has no clock on the record
// falls back to its own now.
func parseLifecycleAt(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// StateInFlightPhase is the phase Start reports while the trigger is blocked
// on its own attempt.
var StateInFlightPhase = Phase{InFlight: true}

// stateSeeding is the control plane's word for "the weights are still being
// fetched" — no instance has been launched yet, so there is no boot to wait
// on, and the reply's seedId is what an operator follows to see how far the
// fetch has got.
const stateSeeding = "seeding"

// giveUpWaiting is Start's error when the caller's deadline expires mid-wait.
// When the last record was the seeding state, the useful next steps are
// following the seed and resuming the wait, so the error carries both.
func giveUpWaiting(ctx context.Context, state, seedID string) error {
	if state == stateSeeding && seedID != "" {
		return fmt.Errorf("gave up waiting for the endpoint: the weights are still seeding (seed %s) — follow it with `spinloop cloud seed status %s`, and re-run start with a longer --timeout: %w",
			seedID, seedID, ctx.Err())
	}
	return fmt.Errorf("gave up waiting for the endpoint: %w", ctx.Err())
}

// recordPhaseLine renders a record's phase as one status line — the line a
// caller prints while the control plane carries a start or stop, and the line
// the dashboard tile draws.
func recordPhaseLine(phase Phase) string {
	if phase.InFlight {
		return "waking the instance…"
	}
	switch phase.State {
	case "no-capacity":
		line := "waiting for capacity"
		return line + retrySuffix(phase.RetryAfterSeconds)
	case "seeding":
		line := "seeding the weights"
		if phase.SeedID != "" {
			line += " (seed " + phase.SeedID + ")"
		}
		return line + retrySuffix(phase.RetryAfterSeconds)
	case "quota-exceeded":
		return "quota exceeded" + retrySuffix(phase.RetryAfterSeconds)
	case "no-ami":
		return "no AMI available" + retrySuffix(phase.RetryAfterSeconds)
	case "stopping":
		return "stopping"
	default:
		if phase.State == "" {
			return ""
		}
		return phase.State + retrySuffix(phase.RetryAfterSeconds)
	}
}

// retrySuffix renders the nominal wait as " — retrying in N", or "" when the
// record names no wait.
func retrySuffix(retryAfterSeconds int) string {
	if retryAfterSeconds <= 0 {
		return ""
	}
	return fmt.Sprintf(" — retrying in %s", formatDuration(retryAfterSeconds))
}

// formatDuration renders a whole number of seconds in the shape the fleet
// surfaces already print an uptime in.
func formatDuration(secs int) string {
	h, m, s := secs/3600, (secs/60)%60, secs%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

// preLockRefusal reports whether the wake's reply was a refusal made before
// it took the lock — an unconfigured or undeployed node, a stop in flight,
// or another start holding the lock. Such a reply carries no record: it is
// not a wait this start is in, and a caller should report it once and exit.
func preLockRefusal(resp *Response) bool {
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		return false
	}
	switch resp.State {
	case "unconfigured", "undeployed":
		return true
	case "starting":
		// The deadline reply carries no message; the pre-lock refusals do.
		return resp.Message != ""
	}
	return false
}

// Start boots the instance and blocks until the model is serving. The trigger
// is POSTed once: the control plane owns the retry loop — the record and the
// one-shot schedule continue the start after this call returns, whatever
// happens to this process, so a CLI session that dies mid-attempt does not
// strand the start.
//
// On a ready reply Start returns the response. On a retryable reply — the
// wake's own wait, carrying a fresh record — Start polls the status, reporting
// the record's phase each time, until the node is ready or the caller's
// deadline expires. On a pre-lock refusal — another start in flight, a stop in
// flight, an unconfigured or undeployed node — Start reads the status once,
// reports the phase once and exits with the refusal's reason. A connection
// dropped mid-attempt is handled the same way as a retryable reply: the wake
// continues server-side, so the caller observes it rather than re-POSTing the
// trigger.
//
// progress is called with the rendered phase line; onPhase is called with the
// phase behind it — the local attempt, or the record's account of the
// environment — so a caller can render or discard either. Both may be nil.
//
// When retainUntil is non-nil, the instance's Retain-Until tag is set so the
// idle sweep does not terminate it before the stated deadline; the parameter
// rides on the one trigger, since the trigger is the one start.
func Start(ctx context.Context, cfg Config, progress func(string), onPhase func(Phase), retainUntil *time.Time) (*Response, error) {
	startURL := cfg.StartURL
	if retainUntil != nil {
		u, err := url.Parse(startURL)
		if err == nil {
			q := u.Query()
			q.Set("retainUntil", retainUntil.UTC().Format(time.RFC3339))
			u.RawQuery = q.Encode()
			startURL = u.String()
		}
	}
	// The last record's phase and seed id, for the give-up error: a deadline
	// that expires mid-seed is not the same situation as one that expires
	// mid-boot, and the operator should be told which.
	lastState := ""
	lastSeedID := ""
	// The phase this start last reported — the transition rule. The status
	// polls repeat the same phase; only a move between situations is reported,
	// so a caller's progress lines mark the changes rather than the ticks.
	lastReported := Phase{InFlight: true}
	report := func(phase Phase) {
		lastState, lastSeedID = phase.State, phase.SeedID
		lastReported = phase
		if onPhase != nil {
			onPhase(phase)
		}
	}
	report(StateInFlightPhase)
	resp, err := call(ctx, cfg, http.MethodPost, startURL, nil)
	if err != nil {
		// The connection dropped mid-attempt. The wake continues server-side,
		// so observe it rather than re-POSTing the trigger.
		if progress != nil {
			progress("connection dropped; the start continues — watching it")
		}
		return pollStart(ctx, cfg, report, &lastState, &lastSeedID, &lastReported)
	}
	switch {
	case resp.StatusCode == http.StatusOK && resp.State == "ready":
		return resp, nil
	case resp.StatusCode == http.StatusOK && resp.State == "aborted":
		return nil, errors.New("the start was aborted")
	case resp.StatusCode == http.StatusServiceUnavailable && preLockRefusal(resp):
		// Another session's start, a stop in flight, or an unconfigured or
		// undeployed node: report the phase once and exit. The report carries the
		// other start's situation — the record names a start — and is skipped
		// for a stop, whose phase this start does not carry.
		if status, serr := Status(ctx, cfg); serr == nil && status != nil && status.LifecycleAction == "start" {
			report(Phase{State: status.LifecycleState, RetryAfterSeconds: status.LifecycleRetryAfterSeconds, SeedID: status.LifecycleSeedID, At: parseLifecycleAt(status.LifecycleAt)})
		}
		if resp.Message != "" {
			return nil, errors.New(resp.Message)
		}
		return nil, errors.New("the start was refused")
	case resp.StatusCode == http.StatusServiceUnavailable:
		// The wake's own retryable reply — the record is fresh and the control
		// plane continues the start. Observe it.
		lastState, lastSeedID = resp.State, resp.SeedID
		return pollStart(ctx, cfg, report, &lastState, &lastSeedID, &lastReported)
	default:
		hint := ""
		if resp.StatusCode == http.StatusForbidden {
			hint = forbiddenHint(cfg.Region, resp.Message)
		}
		return nil, fmt.Errorf("start failed (HTTP %d, state %q)%s: %s",
			resp.StatusCode, resp.State, hint, resp.Message)
	}
}

// pollStart watches a start the control plane is carrying: it polls the
// status, reporting the record's phase each time the situation changes, until
// the node is ready or the caller's deadline expires. It returns the status as
// the ready response — the caller treats the node being up as the start's
// outcome — or the give-up error.
//
// The record is gone — deleted by an abort, a scheduled stop or an undeploy —
// without the node being up: the start ended, and the caller reports the end
// rather than watch a start nothing will carry. A running node is the one
// other way out, and it is a success only once the engine is answering — the
// same gate the wake's own ready reply carries.
func pollStart(ctx context.Context, cfg Config, report func(Phase), lastState, lastSeedID *string, lastReported *Phase) (*Response, error) {
	for {
		status, err := Status(ctx, cfg)
		if err == nil && status != nil {
			if status.LifecycleAction != "" {
				phase := Phase{State: status.LifecycleState, RetryAfterSeconds: status.LifecycleRetryAfterSeconds, SeedID: status.LifecycleSeedID, At: parseLifecycleAt(status.LifecycleAt)}
				if phase.State != lastReported.State || phase.SeedID != lastReported.SeedID || phase.RetryAfterSeconds != lastReported.RetryAfterSeconds {
					report(phase)
				}
				*lastState, *lastSeedID = status.LifecycleState, status.LifecycleSeedID
			}
			switch status.State {
			case "running":
				// The node is up, but the start is not done until the engine is
				// answering: the wake gates its own ready reply on the same health
				// check, and the status reply carries the reading. An absent
				// reading (an older plane that carries none) falls back to the TCP
				// probe, the rule the fleet's wake path uses for the same case.
				ready := status.Healthy != nil && *status.Healthy
				if status.Healthy == nil {
					ready = ProbeReachability(status.BaseURL) == nil
				}
				if ready {
					status.State = "ready"
					return status, nil
				}
			case "stopping":
				return nil, errors.New("a stop is in progress on the node — the start cannot finish until it lands")
			case "undeployed":
				return nil, errors.New("the node was undeployed while the start was in flight")
			}
			// The record is gone and the node is not up: the start ended — an
			// abort, a scheduled stop, a lost retry — and nothing will carry it
			// to ready, so report the end rather than watch until the deadline.
			// A start in flight with no fresh record is still the start's own:
			// the record write is best-effort, so the lock can hold with the
			// record gone — the reply's own flag says so and is the way out.
			if status.LifecycleAction == "" && !status.StartInProgress && status.State != "running" {
				return nil, fmt.Errorf("the start ended — the node is %s", status.State)
			}
		}
		select {
		case <-ctx.Done():
			return nil, giveUpWaiting(ctx, *lastState, *lastSeedID)
		case <-time.After(startPollEvery):
		}
	}
}

// Abort asks the control plane to cancel a start in progress: the record is
// cleared, the pending retry schedule is deleted, and a running start ends on
// its next poll. It is not a stop — any launched instance is left running for
// the idle sweep. The abort is start-only: a stop in flight is not aborted.
// The reply carries the abort's outcome — "aborted" when a start was in
// flight, "ignored" when none was.
func Abort(ctx context.Context, cfg Config) (*Response, error) {
	u, err := url.Parse(cfg.StartURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("action", "abort")
	u.RawQuery = q.Encode()
	resp, err := call(ctx, cfg, http.MethodPost, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, controlReplyError(cfg.Region, "abort", resp)
	}
	return resp, nil
}

// Status reports the instance state and endpoint health without side effects.
func Status(ctx context.Context, cfg Config) (*Response, error) {
	resp, err := call(ctx, cfg, http.MethodGet, cfg.StartURL, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, controlReplyError(cfg.Region, "status", resp)
	}
	return resp, nil
}

// Stop stops the instance immediately rather than waiting for the idle timer:
// it terminates it, discarding the boot disk and the weights on it, so the
// next start is a full launch.
func Stop(ctx context.Context, cfg Config) (*Response, error) {
	resp, err := call(ctx, cfg, http.MethodPost, cfg.StopURL, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, controlReplyError(cfg.Region, "stop", resp)
	}
	return resp, nil
}

// Pause stops the instance without terminating it: the boot disk and its
// weights survive, so a later Start re-wakes it instead of launching fresh.
// The instance is terminated by the control plane's sweep once it has been
// stopped beyond the retention window. When force is set, the stop is marked
// forced on the way over: the control plane takes the box down without first
// asking the engine to shut down, which is what a wedged engine or daemon
// needs.
func Pause(ctx context.Context, cfg Config, force bool) (*Response, error) {
	resp, err := call(ctx, cfg, http.MethodPost, pauseURL(cfg.StopURL, force), nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, controlReplyError(cfg.Region, "pause", resp)
	}
	return resp, nil
}

// Restart stops the instance in the pause manner — without terminating it, so
// the boot disk and its weights survive, the re-wake is fast, and the
// node's address does not change — and then wakes it up, reusing
// Start's retry and deadline behaviour until the model serves again. force
// marks the stop as forced: the engine is not asked to shut down first. When
// the wake fails after the stop takes effect, the error says the instance is
// stopped and that Start will bring it back — the very state a manual pause
// leaves behind.
func Restart(ctx context.Context, cfg Config, force bool, progress func(string), onPhase func(Phase)) (*Response, error) {
	if _, err := Pause(ctx, cfg, force); err != nil {
		return nil, err
	}
	progress("stopped; waking it")
	resp, err := Start(ctx, cfg, progress, onPhase, nil)
	if err != nil {
		return nil, fmt.Errorf("%w — the instance is stopped; `spinloop cloud start` will bring it back", err)
	}
	return resp, nil
}

// pauseURL points the stop Lambda at its pause mode: the same Function URL
// with an action parameter, so both modes share the one configured endpoint
// and old configs need no new entry. force additionally marks the stop as
// forced — the same parameter the terminate mode reads — so a control plane
// that predates it simply ignores it and makes the graceful stop.
func pauseURL(stopURL string, force bool) string {
	u, err := url.Parse(stopURL)
	if err != nil {
		return stopURL
	}
	q := u.Query()
	q.Set("action", "pause")
	if force {
		q.Set("force", "true")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Keep sets the Retain-Until tag on the node's instance, preventing the
// idle sweep from terminating it before the stated deadline. A manual stop or
// pause still takes effect: the tag guards against accidental death. The CLI
// computes the deadline from a duration and passes the absolute time here.
func Keep(ctx context.Context, cfg Config, retainUntil time.Time) (*Response, error) {
	if cfg.UpdateURL == "" {
		return nil, fmt.Errorf(
			"no update_url configured: the cloud deployment needs to be updated for keep support")
	}
	u, err := url.Parse(cfg.UpdateURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("cmd", "set-keep")
	q.Set("retainUntil", retainUntil.UTC().Format(time.RFC3339))
	u.RawQuery = q.Encode()
	resp, err := call(ctx, cfg, http.MethodPost, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, controlReplyError(cfg.Region, "keep", resp)
	}
	return resp, nil
}

// Env returns the environment variables for an endpoint (base URL and API key)
// without starting the instance. The API key is stored in Secrets Manager and
// the EIP is allocated at deploy, so both are available regardless of instance
// state.
func Env(ctx context.Context, cfg Config) (*Response, error) {
	if cfg.EnvURL == "" {
		return nil, fmt.Errorf(
			"no env_url configured: the cloud deployment needs to be updated for env support")
	}
	resp, err := call(ctx, cfg, http.MethodGet, cfg.EnvURL, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		detail := resp.Message
		if detail == "" {
			detail = resp.Error
		}
		return nil, fmt.Errorf("env failed (HTTP %d): %s", resp.StatusCode, detail)
	}
	return resp, nil
}

// call signs and sends one request. body is nil for the bodyless calls
// (start/stop/status); deploy passes JSON, which must be hashed into the
// signature rather than sent unsigned. The node's name travels as the `env`
// query parameter on every call — the Lambdas are shared across nodes and
// require it; the parameter name itself is legacy.
func call(ctx context.Context, cfg Config, method, rawURL string, body []byte) (*Response, error) {
	return callOnce(ctx, cfg, method, rawURL, body)
}

// sendPlane is send with the plane's one repair built in: when the attempt
// failed the way a moved or re-bootstrapped plane fails — the host cannot be
// reached, or the authorizer rejects the credential because it belonged to
// the plane that used to be — the plane is resolved once more and the request
// is sent once against the answer. Every verb that reaches the plane goes
// through here, so the repair is the rule rather than per-verb luck: a
// long-lived process (a dashboard, the gateway) heals at its first failed
// call instead of staying wrong until it is restarted. Any ordinary failure
// is returned as it came.
func sendPlane(
	ctx context.Context, cfg Config, method, rawURL string, body []byte,
) (int, []byte, error) {
	status, respBody, err := send(ctx, cfg, method, rawURL, body)
	stale := stalePlane(err) ||
		(err == nil && status == http.StatusForbidden && expiredCredsMarker(string(respBody)))
	if !stale {
		return status, respBody, err
	}
	next, changed := refreshPlane(ctx, cfg, os.Getenv)
	if !changed {
		return status, respBody, err
	}
	called, ok := swapEndpoint(cfg, next, rawURL)
	if !ok {
		return status, respBody, err
	}
	return send(ctx, next, method, called, body)
}

// summary is everything a reply carries about why it failed, for the one
// question revalidate asks: did the caller's credential get rejected?
func (r *Response) summary() string {
	if r == nil {
		return ""
	}
	return r.Error + " " + r.Message
}

// callOnce signs and sends one request, with no revalidation behind it. body is
// nil for the bodyless calls (start/stop/status); deploy passes JSON, which
// must be hashed into the signature rather than sent unsigned. The node's name
// travels as the `env` query parameter on every call — the Lambdas are shared
// across nodes and require it; the parameter name itself is legacy.
func callOnce(ctx context.Context, cfg Config, method, rawURL string, body []byte) (*Response, error) {
	if cfg.Node != "" {
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		q.Set("env", cfg.Node)
		u.RawQuery = q.Encode()
		rawURL = u.String()
	}
	status, respBody, err := sendPlane(ctx, cfg, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	out := &Response{StatusCode: status}
	if err := json.Unmarshal(respBody, out); err != nil {
		hint := ""
		if status == http.StatusForbidden {
			hint = forbiddenHint(cfg.Region, string(respBody))
		}
		return nil, fmt.Errorf("%s returned HTTP %d%s: %s",
			method, status, hint, truncate(string(respBody), 200))
	}
	return out, nil
}

// send signs and performs one request, returning the status and raw body. It
// is the transport half of call, split out because the seed Lambda's replies
// have their own shapes: seeds are account-wide, so they share the signing but
// not the Response struct or the `env` query parameter.
func send(
	ctx context.Context, cfg Config, method, rawURL string, body []byte,
) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		// Set explicitly: with a bytes.Reader net/http would infer it, but the
		// signature covers Content-Length, so leaving it to chance risks a
		// mismatch between what is signed and what is sent.
		req.ContentLength = int64(len(body))
	}
	if err := sign(ctx, req, cfg.Region, body); err != nil {
		return 0, nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	checkControlPlaneVersion(resp.Header)
	return resp.StatusCode, respBody, nil
}

// sign SigV4-signs the request with the default AWS credential chain
// (environment, shared config/credentials, SSO). Function URL IAM auth
// requires the payload hash to be sent and signed via X-Amz-Content-Sha256.
func sign(ctx context.Context, req *http.Request, region string, body []byte) error {
	awsCfg, err := LoadAWSConfig(ctx, region)
	if err != nil {
		return err
	}
	creds, err := awsCfg.Credentials.Retrieve(ctx)
	if err != nil {
		if credentialError(err) {
			return fmt.Errorf(
				"AWS credentials are expired or invalid: %w (%s)", err, credsRefreshHint(region))
		}
		return fmt.Errorf(
			"resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", err)
	}
	// sha256 of the exact bytes sent (of the empty string for a bodyless call).
	hash := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(hash[:])
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	return v4.NewSigner().SignHTTP(ctx, creds, req, payloadHash, "lambda", region, time.Now())
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// refreshCredsHint is the fix appended when a request is rejected because the
// caller's ambient AWS credentials are expired or invalid, rather than lacking
// permission.
const refreshCredsHint = "refresh your env credentials, profile, or SSO session"

// storedCredsHint is the refresh guidance when the stored control-plane key
// was the credential in use: refreshing the ambient credentials would not
// change what signs the request, so the fix is to store a new key.
const storedCredsHint = "run `spinloop cloud auth --store` to create a new stored key"

// credsRefreshHint picks the refresh guidance for a rejected request by the
// source of the credential that signed it: explicit ambient credentials win
// over the stored key in resolution, so they name themselves; a stored key in
// use names `spinloop cloud auth --store`; anything else is ambient.
func credsRefreshHint(region string) string {
	if _, ok := LookupStoredCredential(region); ok && !explicitAmbientCreds() {
		return storedCredsHint
	}
	return refreshCredsHint
}

// credentialErrorCodes are the SDK/smithy error codes that mean the caller's
// credentials are expired or otherwise invalid. The same tokens appear in the
// body of an authorizer 403 on a Function URL, where the rejection arrives as
// an HTTP reply rather than a typed error.
var credentialErrorCodes = []string{
	"ExpiredToken",
	"ExpiredTokenException",
	"InvalidClientTokenId",
	"RequestExpired",
	"UnrecognizedClientException",
}

// credentialError reports whether err is an AWS expired- or invalid-credential
// failure — distinct from lacking permission. It matches a smithy API error
// code first, then falls back to the message text, since SSO and some
// credential-provider failures surface as plain errors, not typed ones.
func credentialError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		for _, code := range credentialErrorCodes {
			if apiErr.ErrorCode() == code {
				return true
			}
		}
	}
	return expiredCredsMarker(err.Error())
}

// expiredCredsMarker matches the stable tokens AWS uses for an expired or
// invalid credential, in an error string or the body of an authorizer 403.
func expiredCredsMarker(s string) bool {
	for _, code := range credentialErrorCodes {
		if strings.Contains(s, code) {
			return true
		}
	}
	lower := strings.ToLower(s)
	return strings.Contains(lower, "security token") && strings.Contains(lower, "expired")
}

// forbiddenHint builds the guidance appended to an HTTP 403 from a control
// endpoint: a rejection carrying an expired/invalid-credential marker tells the
// user to refresh the credential that signed the request (source-aware — the
// stored key, if that is what signed it); anything else keeps the
// IAM-permission hint, since a resolvable credential that lacks
// lambda:InvokeFunctionUrl fails the same way.
func forbiddenHint(region, detail string) string {
	if expiredCredsMarker(detail) {
		return fmt.Sprintf(" (AWS credentials are expired or invalid — %s)", credsRefreshHint(region))
	}
	return " (do your AWS credentials grant lambda:InvokeFunctionUrl?)"
}

// controlReplyError turns a non-success control reply into an error, reading the
// reply's own detail (error or message) and, for a 403, classifying whether the
// credentials are expired/invalid or merely lack permission. Callers that treat
// some non-200 statuses as expected (Start's 503 "still starting") must handle
// those before falling through to this.
func controlReplyError(region, method string, resp *Response) error {
	detail := resp.Error
	if detail == "" {
		detail = resp.Message
	}
	hint := ""
	if resp.StatusCode == http.StatusForbidden {
		hint = forbiddenHint(region, detail)
	}
	return fmt.Errorf("%s returned HTTP %d%s: %s", method, resp.StatusCode, hint, truncate(detail, 200))
}

// EngineInstanceStats is one daemon engine and its own metrics in a stats
// relay. The embedded status carries the daemon instanceId; Metrics never
// borrows another engine's figures.
type EngineInstanceStats struct {
	daemon.StatusResponse
	Metrics *metrics.Stats `json:"metrics,omitempty"`
}

// StatsResponse is the JSON reply from the stats Lambda.
type StatsResponse struct {
	StatusCode int `json:"-"`
	// Message carries a rejection reason on a non-success reply — including the
	// authorizer's own text on a 403 — so an expired-credential rejection can be
	// classified even though the stats fields are empty.
	Message string `json:"message"`
	// Node names the cloud node the reply is about. The wire key stays
	// `environment`: already-deployed planes answer with it.
	Node         string `json:"environment"`
	State        string `json:"state"`
	InstanceID   string `json:"instanceId"` // EC2 instance, never a daemon engine ID
	InstanceType string `json:"instanceType"`
	// EngineInstances carries each daemon engine separately. EngineInstanceID
	// and Logs are used only by the targeted daemon-log relay.
	EngineInstances  []EngineInstanceStats `json:"engineInstances,omitempty"`
	EngineInstanceID string                `json:"engineInstanceId,omitempty"`
	Logs             *daemon.LogsResponse  `json:"logs,omitempty"`
	Runner           string                `json:"runner"`
	ModelID          string                `json:"modelId"`
	// ServedName is the name the engine answers to beside the model id,
	// relayed from the node's deploy config — the same field the
	// status reply's Response.ServedName carries, so a stopped node's
	// wakeable name matches what it reported while running.
	ServedName string `json:"servedName"`
	// ContextSize is the window the stored deploy config declares — the same
	// field the status reply carries, so a stopped node's wakeable facts and a
	// running node's status cannot disagree about the window the engine serves.
	ContextSize   int         `json:"contextSize"`
	UptimeSeconds int         `json:"uptimeSeconds"`
	Tokens        *TokenStats `json:"tokens"`
	GPUs          []GpuStat   `json:"gpus"`
	CPU           *CpuStat    `json:"cpu"`
	Memory        *MemoryStat `json:"memory"`
	// History relays the daemon's retained system readings verbatim — the data
	// the bar format draws. Nil for a daemon that has never run an engine, or
	// a daemon that predates the field; the drawing falls back to the gauge
	// for a series with no readings, per series.
	History []metrics.HistorySample `json:"history,omitempty"`
	// Speed is the engine's current generation rate in tokens per second,
	// relayed verbatim from the daemon's reply. Nil for a daemon that predates
	// the field, a stopped or quiet engine, or a daemon the control plane
	// could not reach — every case where the engine has no figure to report.
	Speed *float64 `json:"speed,omitempty"`
	// PromptProgress is how far through a prompt the engine is, as a
	// percent, relayed verbatim from the daemon's reply. Nil for a daemon
	// that predates the field, an engine between prompts, or a daemon the
	// control plane could not reach — every case where the engine has no
	// figure to report.
	PromptProgress *float64 `json:"promptProgress,omitempty"`
	// PromptEtaSeconds is the estimated time remaining to complete the
	// prompt, in seconds, relayed verbatim from the daemon's reply. Nil
	// alongside a nil PromptProgress, and also while no rate of advance
	// has yet been established.
	PromptEtaSeconds *float64 `json:"promptEtaSeconds,omitempty"`
	Errors           []string `json:"errors"`
	// LastActiveAt and IdleSeconds relay the on-instance daemon's answer to
	// "has this engine been working?", verbatim. Empty when the daemon was
	// unreachable, when no engine has run, or when the control plane predates
	// this — in every case the formatters simply omit the line.
	LastActiveAt string `json:"lastActiveAt"`
	IdleSeconds  int    `json:"idleSeconds"`
	// Version is the spinloop binary's build-time version string, relayed from
	// the daemon's /v1/status by the stats Lambda. Empty when the daemon was
	// unreachable or the control plane predates this.
	Version string `json:"version"`
	// RetainUntil is the instance's retention deadline, RFC 3339, read from the
	// Retain-Until tag by the stats Lambda. Empty when the instance has no tag
	// or its deadline has already passed — the reply carries it only while it
	// still keeps the instance alive — and for control planes that predate keep.
	RetainUntil string `json:"retainUntil"`
	// LifecycleAction names the action the lifecycle record carries while a start or stop is in progress — "start" or "stop". Empty when no lifecycle action is in progress.
	LifecycleAction string `json:"lifecycle_action"`
	// LifecycleState is the record's phase, carried verbatim — e.g. "starting", "no-capacity", "seeding", "stopping". Empty when no lifecycle action is in progress.
	LifecycleState string `json:"lifecycle_state"`
	// LifecycleAt is the time the record was written, RFC 3339, carried only while a lifecycle action is in flight.
	LifecycleAt string `json:"lifecycle_at"`
	// LifecycleRetryAfterSeconds is the record's nominal wait in seconds, carried only while the record names one.
	LifecycleRetryAfterSeconds int `json:"lifecycle_retry_after_seconds,omitempty"`
	// LifecycleSeedID is the seed id the record names while the weights seed. Empty otherwise.
	LifecycleSeedID string `json:"lifecycle_seed_id"`
}

// The stat sub-types are aliases into internal/metrics, their canonical home
// since collection moved in-process: the Lambda's reply and the local
// collector speak the same dialect, so the formatters render either.
type (
	// TokenStats holds per-runner token/request counters from /metrics.
	TokenStats = metrics.TokenStats
	// GpuStat holds per-GPU metrics from nvidia-smi.
	GpuStat = metrics.GpuStat
	// CpuStat holds CPU utilization from vmstat.
	CpuStat = metrics.CpuStat
	// MemoryStat holds system memory from free.
	MemoryStat = metrics.MemoryStat
)

// Stats queries the stats Lambda for instance metrics: token usage, GPU, CPU,
// and RAM utilization. Returns an error if the stats URL is not configured,
// indicating the control plane was deployed before stats support was added.
func Stats(ctx context.Context, cfg Config) (*StatsResponse, error) {
	if cfg.StatsURL == "" {
		return nil, fmt.Errorf(
			"no stats_url configured: the control plane needs re-deploying with `pnpm run deploy` (or set SPINLOOP_CLOUD_STATS_URL)")
	}
	out, err := callStats(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if out.StatusCode != http.StatusOK {
		detail := strings.Join(out.Errors, "; ")
		if detail == "" {
			detail = out.Message
		}
		hint := ""
		if out.StatusCode == http.StatusForbidden {
			hint = forbiddenHint(cfg.Region, detail)
		}
		return nil, fmt.Errorf("stats failed (HTTP %d)%s: %s", out.StatusCode, hint, detail)
	}
	return out, nil
}

// DaemonLogs relays one daemon engine's log through the stats Lambda. The
// query names a daemon instanceId, never the EC2 instance ID carried by the
// host lookup.
func DaemonLogs(ctx context.Context, cfg Config, instanceID string, offset int64, limit int) (*StatsResponse, error) {
	if cfg.StatsURL == "" {
		return nil, fmt.Errorf("no stats_url configured: the control plane needs re-deploying with `pnpm run deploy` (or set SPINLOOP_CLOUD_STATS_URL)")
	}
	if strings.TrimSpace(instanceID) == "" {
		return nil, fmt.Errorf("a daemon engine instanceId is required")
	}
	u, err := url.Parse(cfg.StatsURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("daemonLog", instanceID)
	if offset != daemon.TailLog {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if cfg.Node != "" {
		q.Set("env", cfg.Node)
	}
	u.RawQuery = q.Encode()
	status, body, err := sendPlane(ctx, cfg, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	out := &StatsResponse{StatusCode: status}
	if err := json.Unmarshal(body, out); err != nil {
		return nil, fmt.Errorf("stats returned HTTP %d: %s", status, truncate(string(body), 200))
	}
	if status != http.StatusOK {
		detail := out.Message
		if detail == "" && len(out.Errors) > 0 {
			detail = strings.Join(out.Errors, "; ")
		}
		return nil, fmt.Errorf("daemon log returned HTTP %d: %s", status, detail)
	}
	return out, nil
}

// StopDaemon stops either one explicitly named daemon engine or every engine
// on the host, without stopping EC2. The ordinary Stop/Pause path remains the
// EC2 lifecycle operation and performs its own graceful all:true first.
func StopDaemon(ctx context.Context, cfg Config, instanceID string, all bool) (*Response, error) {
	if cfg.StopURL == "" {
		return nil, fmt.Errorf("no stop_url configured")
	}
	if !all && strings.TrimSpace(instanceID) == "" {
		return nil, fmt.Errorf("a daemon engine instanceId or an explicit all target is required")
	}
	u, err := url.Parse(cfg.StopURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if all {
		q.Set("daemonStop", "all")
	} else {
		q.Set("daemonStop", "instance")
		q.Set("daemonInstance", instanceID)
	}
	u.RawQuery = q.Encode()
	resp, err := call(ctx, cfg, http.MethodPost, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, controlReplyError(cfg.Region, "daemon stop", resp)
	}
	if resp.Stopped != nil && !*resp.Stopped {
		return nil, fmt.Errorf("daemon stop request was not delivered")
	}
	return resp, nil
}

// callStats signs and sends a request to the stats Lambda, parsing the
// stats-specific response shape.
func callStats(ctx context.Context, cfg Config) (*StatsResponse, error) {
	rawURL := cfg.StatsURL
	if cfg.Node != "" {
		u, err := url.Parse(rawURL)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		q.Set("env", cfg.Node)
		u.RawQuery = q.Encode()
		rawURL = u.String()
	}
	status, respBody, err := sendPlane(ctx, cfg, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	out := &StatsResponse{StatusCode: status}
	if err := json.Unmarshal(respBody, out); err != nil {
		hint := ""
		if status == http.StatusForbidden {
			hint = forbiddenHint(cfg.Region, string(respBody))
		}
		return nil, fmt.Errorf("stats returned HTTP %d%s: %s",
			status, hint, truncate(string(respBody), 200))
	}
	return out, nil
}

// ProbeTimeout is the maximum time to wait for a TCP connection when probing
// the endpoint's reachability. A variable so tests can shorten it.
var ProbeTimeout = 5 * time.Second

// ProbeReachability performs a TCP dial to the host and port derived from a
// base URL (e.g. "http://198.51.100.1:8000/v1" -> "198.51.100.1:8000"). It
// returns nil if the connection succeeds within probeTimeout, or an error if
// it cannot connect.
func ProbeReachability(baseURL string) error {
	u, err := url.Parse(baseURL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), ProbeTimeout)
	defer cancel()
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}
