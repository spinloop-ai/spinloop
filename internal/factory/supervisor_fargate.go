package factory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/strands"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
	"github.com/spinloop-ai/spinloop/internal/workspace"
)

const (
	// FargateSupervisorEnvVar marks the one-shot supervisor container. The
	// image entrypoint is the spinloop binary with no command arguments.
	FargateSupervisorEnvVar = "SPINLOOP_FACTORY_SUPERVISOR"
	// FargateIntentEnvVar carries a raw outbox intent for local supervisors and
	// tests. The deployed pipe supplies only FargateAttemptEnvVar; the full
	// document is then read from the durable table inside the task.
	FargateIntentEnvVar  = "SPINLOOP_FACTORY_INTENT"
	FargateAttemptEnvVar = "SPINLOOP_FACTORY_ATTEMPT_ID"
	// FargateItemRootEnv overrides the remote item root for local supervisors
	// and tests. Production uses the container's /item root by default.
	FargateItemRootEnv = "SPINLOOP_FACTORY_ITEM_ROOT"

	// Foreground shell launches keep the complete launch document in S3. The
	// ECS override carries only its location, so a multiline run never has to
	// fit ECS's 8192-character container-override limit. These values are
	// supervisor lifecycle metadata; the shell command itself receives a
	// separately constructed allowlist below.
	fargateLaunchDocumentBucketEnv = "SPINLOOP_FARGATE_LAUNCH_BUCKET"
	fargateLaunchDocumentPrefixEnv = "SPINLOOP_FARGATE_LAUNCH_PREFIX"
	fargateLaunchDocumentKeyEnv    = "SPINLOOP_FARGATE_LAUNCH_KEY"
)

var (
	// These seams keep supervisor tests independent of ECS metadata and AWS.
	fargateTaskARN         = fargateTaskARNFromMetadata
	newSupervisorECSClient = newFargateECSClient
	hostedFargateClock     = durableClock
	hostedFargateAttemptID = newDurableAttemptID
	// fargateLogShipInterval is variable so lifecycle tests can observe
	// periodic shipping without sleeping for a production interval.
	fargateLogShipInterval = 5 * time.Second
	newFargateWorkspace    = func(spec fargateLaunchSpec) (workspace.Store, error) {
		return workspace.New(workspace.Config{
			Store: spec.WorkspaceStore, Bucket: spec.WorkspaceBucket,
			Prefix: spec.WorkspacePrefix, Excludes: spec.WorkspaceExcludes,
		})
	}
)

// RunFargateSupervisorFromEnvironment is the container entrypoint for both
// launch modes. Foreground launchers supply SPINLOOP_FARGATE_LAUNCH, or the
// small SPINLOOP_FARGATE_LAUNCH_REF pointer when the inline document exceeds
// ECS's limit; the hosted pipe supplies SPINLOOP_FACTORY_ATTEMPT_ID and the
// supervisor reads the durable row. SPINLOOP_FACTORY_INTENT remains available
// for local supervisors and tests.
func RunFargateSupervisorFromEnvironment() error {
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	if raw := os.Getenv(FargateIntentEnvVar); raw != "" {
		if err := rejectLegacyJSONInstructions([]byte(raw), "durable dispatch intent", true); err != nil {
			return err
		}
		var intent DispatchIntent
		if err := json.Unmarshal([]byte(raw), &intent); err != nil {
			return fmt.Errorf("parsing the hosted factory intent: %v", err)
		}
		return runHostedFargateIntent(ctx, intent)
	}
	if attemptID := os.Getenv(FargateAttemptEnvVar); attemptID != "" {
		return runHostedFargateAttemptFromEnvironmentContext(ctx, attemptID)
	}
	document, found, err := fargateLaunchDocumentFromEnvironment(ctx)
	if err != nil {
		return err
	}
	if found {
		return executeFargateSpec(ctx, document)
	}
	if os.Getenv(fargateLaunchEnv) == "" && os.Getenv(fargateLaunchRefEnv) == "" {
		return fmt.Errorf("the fargate supervisor needs %s, a durable launch document location, %s or %s", fargateLaunchEnv, FargateIntentEnvVar, FargateAttemptEnvVar)
	}
	spec, err := readFargateLaunchSpec(ctx)
	if err != nil {
		return err
	}
	return executeFargateSpec(ctx, spec)
}

// readFargateLaunchSpec resolves either the inline foreground launch or its
// attempt-scoped S3 reference. A reference is not just a location: the exact
// uploaded bytes are digest-checked, then bound to the launch's attempt and
// workspace destination before the supervisor executes any command.
func readFargateLaunchSpec(ctx context.Context) (fargateLaunchSpec, error) {
	inline := os.Getenv(fargateLaunchEnv)
	rawReference := os.Getenv(fargateLaunchRefEnv)
	if inline != "" && rawReference != "" {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate supervisor received both an inline launch and a launch reference")
	}
	if rawReference == "" {
		if inline == "" {
			return fargateLaunchSpec{}, fmt.Errorf("the fargate supervisor needs SPINLOOP_FARGATE_LAUNCH or %s, %s or %s", fargateLaunchRefEnv, FargateIntentEnvVar, FargateAttemptEnvVar)
		}
		spec, err := decodeFargateLaunchDocument([]byte(inline))
		if err != nil {
			return fargateLaunchSpec{}, fmt.Errorf("parsing the fargate launch document: %v", err)
		}
		return spec, nil
	}

	var reference fargateLaunchReference
	if err := json.Unmarshal([]byte(rawReference), &reference); err != nil {
		return fargateLaunchSpec{}, fmt.Errorf("parsing the fargate launch reference: %v", err)
	}
	expectedAttemptID := os.Getenv("SPINLOOP_ATTEMPT_ID")
	if expectedAttemptID == "" {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate launch reference requires the supervisor attempt identity")
	}
	if reference.Key != fargateLaunchKey(expectedAttemptID) {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate launch reference is not scoped to attempt %q", expectedAttemptID)
	}
	if os.Getenv("SPINLOOP_WORKSPACE_STORE") != "s3" {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate launch reference requires an S3 workspace")
	}
	expectedBucket := os.Getenv("SPINLOOP_WORKSPACE_BUCKET")
	if expectedBucket == "" || reference.Bucket != expectedBucket {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate launch reference does not match its workspace destination")
	}
	expectedPrefix, err := normalizeFactoryS3Prefix(os.Getenv("SPINLOOP_WORKSPACE_PREFIX"), "workspaces")
	if err != nil || reference.Prefix != expectedPrefix {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate launch reference does not match its workspace destination")
	}
	prefix, err := normalizeFactoryS3Prefix(reference.Prefix, "")
	if err != nil || prefix == "" || prefix != reference.Prefix {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate launch reference has an unsafe workspace prefix %q", reference.Prefix)
	}
	if _, err := reference.objectKey(); err != nil {
		return fargateLaunchSpec{}, fmt.Errorf("the fargate launch reference is invalid: %v", err)
	}

	accessCtx, cancel := context.WithTimeout(ctx, fargateAPITimeout)
	defer cancel()
	store, err := newFargateLaunchStore(withAWSRegion(accessCtx, os.Getenv("SPINLOOP_FACTORY_REGION")), reference.Bucket, reference.Prefix)
	if err != nil {
		return fargateLaunchSpec{}, fmt.Errorf("opening the fargate launch store: %v", err)
	}
	launchJSON, err := store.get(accessCtx, reference.Key)
	if err != nil {
		return fargateLaunchSpec{}, fmt.Errorf("reading the referenced fargate launch: %v", err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(launchJSON))
	if reference.SHA256 != digest {
		return fargateLaunchSpec{}, fmt.Errorf("the referenced fargate launch digest does not match its reference")
	}

	spec, err := decodeFargateLaunchDocument(launchJSON)
	if err != nil {
		return fargateLaunchSpec{}, fmt.Errorf("parsing the referenced fargate launch document: %v", err)
	}
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return fargateLaunchSpec{}, fmt.Errorf("validating the referenced fargate launch: %v", err)
	}
	if spec.AttemptID == "" {
		return fargateLaunchSpec{}, fmt.Errorf("the referenced fargate launch has no attempt identity")
	}
	if reference.Key != fargateLaunchKey(spec.AttemptID) {
		return fargateLaunchSpec{}, fmt.Errorf("the referenced fargate launch is not scoped to attempt %q", spec.AttemptID)
	}
	if spec.WorkspaceStore != "s3" || spec.WorkspaceBucket != reference.Bucket || spec.WorkspacePrefix != reference.Prefix {
		return fargateLaunchSpec{}, fmt.Errorf("the referenced fargate launch does not match its workspace destination")
	}
	return spec, nil
}

// fargateWorkspaceAccessVerifier is implemented by the S3 workspace store.
// Keeping it optional lets the lightweight workspace fakes prove the rest of
// the supervisor contract without an AWS client.
type fargateWorkspaceAccessVerifier interface {
	VerifyAccess(context.Context) error
}

// verifyFargateSpecAccess proves the remote stores before a hosted supervisor
// claims an item. The production S3 workspace store verifies reads and writes;
// newLogObjects performs the equivalent log-bucket probe. A failed probe is
// returned before any durable claim, leaving the intent available for a later
// delivery or the outbox reconciler rather than recording a false attempt.
func verifyFargateSpecAccess(ctx context.Context, spec fargateLaunchSpec) error {
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return err
	}
	if spec.WorkspaceStore != "" && spec.WorkspaceStore != "local" {
		store, err := newFargateWorkspace(spec)
		if err != nil {
			return fmt.Errorf("opening the remote workspace store: %v", err)
		}
		if store == nil {
			return fmt.Errorf("opening the remote workspace store returned no store")
		}
		accessCtx, cancel := context.WithTimeout(ctx, fargateAPITimeout)
		if verifier, ok := store.(fargateWorkspaceAccessVerifier); ok {
			err = verifier.VerifyAccess(accessCtx)
		} else {
			_, err = store.HasSnapshot(accessCtx, workspace.Scope{ID: spec.ItemID, Dir: spec.ItemDir})
		}
		cancel()
		if err != nil {
			return fmt.Errorf("verifying remote workspace access: %v", err)
		}
	}
	if spec.LogBucket != "" {
		accessCtx, cancel := context.WithTimeout(ctx, fargateAPITimeout)
		_, err := newLogObjects(accessCtx, spec.LogBucket, spec.LogPrefix)
		cancel()
		if err != nil {
			return fmt.Errorf("verifying durable log access: %v", err)
		}
	}
	return nil
}

func ensureFargateWorkspaceRoot(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("workspace root %q is not a real directory", dir)
	}
	return nil
}

// executeFargateSpec materialises the scoped config and workspace, runs the
// harness command, and ships its output to CloudWatch and, where configured,
// the durable S3 log mirror. CloudWatch receives stdout/stderr continuously;
// the final object makes the log available to a cold API host as well.
func executeFargateSpec(ctx context.Context, spec fargateLaunchSpec) error {
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return err
	}
	if spec.LogBucket != "" && spec.LogKey == "" {
		return fmt.Errorf("item %q: the fargate log bucket requires a relative log key", spec.ItemID)
	}
	if len(spec.Command) == 0 || spec.Command[0] == "" {
		return fmt.Errorf("item %q: the fargate supervisor has no harness command", spec.ItemID)
	}
	runCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	if err := os.MkdirAll(spec.WorkspaceDir, 0o755); err != nil {
		return fmt.Errorf("item %q: creating the remote workspace: %v", spec.ItemID, err)
	}
	if err := ensureFargateWorkspaceRoot(spec.WorkspaceDir); err != nil {
		return fmt.Errorf("item %q: remote workspace root is unsafe: %v", spec.ItemID, err)
	}
	if spec.ConfigFile != "" {
		if err := os.MkdirAll(filepath.Dir(spec.ConfigFile), 0o700); err != nil {
			return fmt.Errorf("item %q: creating the remote config directory: %v", spec.ItemID, err)
		}
		if err := os.WriteFile(spec.ConfigFile, []byte(spec.Config), 0o600); err != nil {
			return fmt.Errorf("item %q: writing the remote config: %v", spec.ItemID, err)
		}
	}
	logPath := spec.ContainerLogPath
	if logPath == "" {
		logPath = spec.LogPath
	}
	if logPath == "" {
		logPath = filepath.Join(os.TempDir(), "spinloop-fargate-"+sanitizeNamespace(spec.AttemptID)+".log")
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return fmt.Errorf("item %q: creating the log directory: %v", spec.ItemID, err)
	}
	file, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("item %q: opening the supervisor log: %v", spec.ItemID, err)
	}

	var store workspace.Store
	var scope workspace.Scope
	var runErr error
	if spec.WorkspaceStore != "" && spec.WorkspaceStore != "local" {
		store, err = newFargateWorkspace(spec)
		if err != nil {
			// Keep going through the common log finalisation path: the launch
			// note and the failure still need an initial/final durable copy.
			runErr = fmt.Errorf("opening the remote workspace store: %w", err)
			store = nil
		} else if store == nil {
			runErr = fmt.Errorf("opening the remote workspace store returned no store")
		} else {
			scope = workspace.Scope{ID: spec.ItemID, Dir: spec.ItemDir}
		}
	}

	// The log is both a local file and a durable object. Take the same lock
	// for writes and snapshots so a periodic PUT never observes a half-written
	// line, and serialise PUTs so an older periodic snapshot cannot overwrite a
	// newer final one.
	var logMu, shipMu sync.Mutex
	var objects logObjectStore
	var openLogErr error
	if spec.LogBucket != "" {
		openCtx, cancel := context.WithTimeout(context.Background(), fargateAPITimeout)
		objects, openLogErr = newLogObjects(openCtx, spec.LogBucket, spec.LogPrefix)
		cancel()
	}
	shipLog := func() error {
		if spec.LogBucket == "" {
			return nil
		}
		shipMu.Lock()
		defer shipMu.Unlock()
		if openLogErr != nil {
			// A transient bucket/client failure must not permanently disable
			// the final flush. Retry opening under the ship lock; periodic and
			// final callers are serialised, so this is also race-free.
			openCtx, cancel := context.WithTimeout(context.Background(), fargateAPITimeout)
			objects, openLogErr = newLogObjects(openCtx, spec.LogBucket, spec.LogPrefix)
			cancel()
			if openLogErr != nil {
				return openLogErr
			}
		}
		if objects == nil {
			return fmt.Errorf("the durable log store is not configured")
		}
		logMu.Lock()
		data, err := os.ReadFile(logPath)
		logMu.Unlock()
		if err != nil {
			return fmt.Errorf("reading the supervisor log for durable shipping: %v", err)
		}
		shipCtx, cancel := context.WithTimeout(context.Background(), fargateAPITimeout)
		defer cancel()
		if err := objects.put(shipCtx, spec.LogKey, string(data)); err != nil {
			return fmt.Errorf("shipping the supervisor log: %v", err)
		}
		if spec.LatestLogKey != "" && spec.LatestLogKey != spec.LogKey {
			if err := objects.put(shipCtx, spec.LatestLogKey, string(data)); err != nil {
				return fmt.Errorf("shipping the latest step log: %v", err)
			}
		}
		return nil
	}

	if spec.StartNote != "" {
		if _, writeErr := file.WriteString(spec.StartNote); writeErr != nil {
			runErr = errors.Join(runErr, writeErr)
		}
	}
	// Ship the launch note before starting the harness, then periodically
	// while it runs. A signal or a crashed host therefore leaves useful output
	// in the durable mirror rather than only in the ephemeral task filesystem.
	_ = shipLog()
	stopPeriodic := make(chan struct{})
	var periodic sync.WaitGroup
	periodicStarted := false
	if spec.LogBucket != "" && openLogErr == nil {
		periodicStarted = true
		periodic.Add(1)
		go func() {
			defer periodic.Done()
			interval := fargateLogShipInterval
			if interval <= 0 {
				interval = time.Second
			}
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					_ = shipLog()
				case <-stopPeriodic:
					return
				}
			}
		}()
	}

	// CommandContext gives SIGINT/SIGTERM a real shutdown path. Final log
	// shipping deliberately uses a fresh context below: the signal context is
	// already cancelled by then and must not prevent the last durable write.
	notes := []string{}
	if runErr == nil && store != nil {
		has, err := store.HasSnapshot(runCtx, scope)
		if err != nil {
			runErr = fmt.Errorf("reading the remote workspace snapshot: %v", err)
		} else {
			n, err := store.MirrorIn(runCtx, scope, spec.WorkspaceDir)
			if err != nil {
				runErr = fmt.Errorf("mirroring the remote workspace: %v", err)
			} else if has {
				notes = append(notes, fmt.Sprintf("workspace: mirrored %s from the store", workspace.FormatBytes(n)))
			} else {
				notes = append(notes, "workspace: clean start — the store holds no snapshot")
			}
		}
	}
	if runErr == nil && store != nil {
		if err := ensureFargateWorkspaceRoot(spec.WorkspaceDir); err != nil {
			runErr = fmt.Errorf("mirroring the remote workspace left an unsafe root: %v", err)
		}
	}
	if runErr == nil {
		if err := validateContextManifest(spec.Context); err != nil {
			runErr = fmt.Errorf("validating context: %w", err)
		} else if err := materialiseContextFiles(spec.WorkspaceDir, spec.Context); err != nil {
			runErr = fmt.Errorf("materialising context: %w", err)
		}
	}
	if runCtx.Err() != nil && runErr == nil {
		runErr = runCtx.Err()
	}
	var command []string
	if runErr == nil {
		command, err = addContextSkillInstructions(spec.Command, spec.WorkspaceDir, spec.Context)
		if err != nil {
			runErr = fmt.Errorf("loading context skills: %w", err)
		}
	}
	if runErr == nil {
		// MirrorIn and config creation run as root. Give the dropped child
		// ownership of only its scoped workspace and config tree before exec.
		accessPaths := []string{spec.WorkspaceDir}
		if spec.ConfigFile != "" {
			accessPaths = append(accessPaths, filepath.Dir(spec.ConfigFile))
		}
		if err := prepareFargateChildAccess(accessPaths...); err != nil {
			runErr = err
		}
	}
	if runErr == nil {
		stdout := &lockedFargateWriter{mu: &logMu, w: io.MultiWriter(file, os.Stdout)}
		stderr := &lockedFargateWriter{mu: &logMu, w: io.MultiWriter(file, os.Stderr)}
		cmd := exec.CommandContext(runCtx, command[0], command[1:]...)
		// CommandContext's default is SIGKILL. Ask the harness (or the
		// lifecycle wrapper, which forwards TERM) for a graceful stop first,
		// with a bounded wait before the forced fallback.
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				return cmd.Process.Kill()
			}
			return nil
		}
		cmd.WaitDelay = 5 * time.Second
		cmd.Dir = spec.WorkspaceDir
		if spec.Kind == fargateLaunchKindShell {
			cmd.Env = fargateShellCommandEnvironment(spec.Environment)
		} else {
			cmd.Env = fargateHarnessEnvironment(os.Environ(), spec.Environment)
		}
		cmd.Env = setFargateEnvironment(cmd.Env, "PWD", spec.WorkspaceDir)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		if err := configureFargateCommand(cmd); err != nil {
			runErr = err
		} else {
			runErr = cmd.Run()
		}
		if runCtx.Err() != nil {
			// CommandContext can report the signal's exit status rather than
			// the context error. Keep the cancellation visible so the hosted
			// completion path treats this as an interruption, not a harness
			// failure that clears the session and workflow progress.
			runErr = errors.Join(runErr, runCtx.Err())
		}
	}
	if runCtx.Err() != nil && runErr == nil {
		runErr = runCtx.Err()
	}

	// SyncBack is the workspace commit boundary. Once it succeeds, logging and
	// log-mirror failures are best-effort: they cannot turn an attempt whose
	// workspace was committed into a failed attempt after the fact.
	workspaceCommitted := false
	if runErr == nil && store != nil {
		if err := ensureFargateWorkspaceRoot(spec.WorkspaceDir); err != nil {
			runErr = fmt.Errorf("syncing the remote workspace: unsafe root: %v", err)
		}
	}
	if runErr == nil {
		if stripErr := stripContextFromWorkspace(spec.WorkspaceDir, spec.Context); stripErr != nil {
			runErr = fmt.Errorf("excluding context from workspace sync-back: %w", stripErr)
		}
	}
	if runErr == nil && store != nil {
		n, err := store.SyncBack(runCtx, scope, spec.WorkspaceDir)
		if err != nil {
			runErr = fmt.Errorf("syncing the remote workspace: %v", err)
		} else {
			workspaceCommitted = true
			notes = append(notes, fmt.Sprintf("workspace: synced %s back to the store", workspace.FormatBytes(n)))
		}
	}
	if periodicStarted {
		close(stopPeriodic)
		periodic.Wait()
	}
	for _, note := range notes {
		_, _ = file.WriteString(noteLine(spec.ItemID, note))
	}
	if runErr == nil {
		_, _ = file.WriteString(noteLine(spec.ItemID, "done"))
	} else {
		_, _ = file.WriteString(noteLine(spec.ItemID, "failed: "+runErr.Error()))
	}
	closeErr := file.Close()
	finalLogErr := shipLog()
	interrupted := runCtx.Err()
	if interrupted != nil {
		// Keep a signal or caller cancellation visible even when the workspace
		// commit succeeded. Hosted completion must leave the running record for
		// interrupted-item recovery rather than writing a terminal result.
		runErr = errors.Join(runErr, interrupted)
	}
	if workspaceCommitted {
		if interrupted != nil {
			return runErr
		}
		return nil
	}
	if finalLogErr != nil || closeErr != nil {
		runErr = errors.Join(runErr, finalLogErr, closeErr)
	}
	if runErr != nil {
		return fmt.Errorf("item %q: fargate harness: %w", spec.ItemID, runErr)
	}
	return nil
}

type lockedFargateWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (w *lockedFargateWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

func mergeFargateEnvironment(base, overrides []string) []string {
	values := map[string]string{}
	for _, entry := range base {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	for _, entry := range overrides {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, outEntry(key, values[key]))
	}
	return out
}

func outEntry(key, value string) string { return key + "=" + value }

func setFargateEnvironment(env []string, key, value string) []string {
	return mergeFargateEnvironment(env, []string{key + "=" + value})
}

// fargateHarnessEnvironment keeps the supervisor's AWS task role and its
// metadata/secret references away from the harness process. The harness talks
// to the gateway through its rendered provider config; it does not need the
// supervisor's DynamoDB, S3, Secrets Manager or ECS permissions. Disable both
// metadata credential paths as defence in depth, including SDK fallback to the
// ECS task role when no explicit credential is present.
func fargateHarnessEnvironment(base, overrides []string) []string {
	env := mergeFargateEnvironment(base, overrides)
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if key == "AWS_REGION" || key == "AWS_DEFAULT_REGION" {
			filtered = append(filtered, entry)
			continue
		}
		if strings.HasPrefix(key, "AWS_") || strings.HasPrefix(key, "ECS_CONTAINER_METADATA_URI") || strings.HasPrefix(key, "SPINLOOP_FACTORY_") || key == fleet.GatewayTokenEnvVar || key == fargateLaunchEnv || key == fargateLaunchRefEnv {
			continue
		}
		filtered = append(filtered, entry)
	}
	filtered = setFargateEnvironment(filtered, "AWS_EC2_METADATA_DISABLED", "true")
	// Do not add a replacement credential endpoint. With every metadata and
	// credential variable removed and EC2 metadata disabled, an AWS SDK has no
	// task-role credential source to fall back to.
	return filtered
}

// fargateShellCommandEnvironment is deliberately narrower than the harness
// environment. A shell step gets its fixed workflow metadata and the two
// lifecycle scripts, plus the small POSIX baseline used by the other shell
// backends. In particular, spec.Environment is not a general-purpose container
// environment: filtering it here prevents a malformed or future launch document
// from leaking factory, provider, gateway or AWS values into the command.
func fargateShellCommandEnvironment(overrides []string) []string {
	filtered := make([]string, 0, len(overrides))
	for _, entry := range overrides {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "SPINLOOP_WORKFLOW", "SPINLOOP_STEP", "SPINLOOP_ITEM_ID",
			"SPINLOOP_WORKSPACE", "SPINLOOP_STEP_INDEX", "SPINLOOP_STEP_COUNT",
			"SPINLOOP_DISPATCH", "STARTUP", "SHUTDOWN":
			filtered = append(filtered, entry)
		}
	}
	return shellEnvironmentWithOverrides(filtered)
}

func hostedRemovalFenceExists(ctx context.Context, tbl dynamoTable, ns, itemID string) (bool, error) {
	_, found, err := tbl.get(ctx, ns, dynamoRowRemoval+itemID)
	return found, err
}

func validateFargateIntentIdentity(hc FactoryConfig, intent DispatchIntent) error {
	if err := validateDispatchIntentInputMetadata(intent); err != nil {
		return err
	}
	if intent.ItemID == "" || intent.AttemptID == "" {
		return &errInvalid{msg: "the fargate intent has no complete item/attempt identity"}
	}
	if intent.Operation != OutboxOperationDispatch || !intent.Dispatch {
		return &errInvalid{msg: fmt.Sprintf("item %q attempt %s is not a dispatch intent", intent.ItemID, intent.AttemptID)}
	}
	if hc.State != nil {
		if err := validateDurableIntentNamespace(intent, hc.State.Namespace); err != nil {
			return &errInvalid{msg: err.Error()}
		}
	}
	if intent.Item.ID != "" && intent.Item.ID != intent.ItemID {
		return &errInvalid{msg: fmt.Sprintf("the fargate intent names item %q but carries item %q", intent.ItemID, intent.Item.ID)}
	}
	if intent.Launch != nil && intent.Launch.ID != "" && intent.Launch.ID != intent.ItemID {
		return &errInvalid{msg: fmt.Sprintf("the fargate intent for item %q launches item %q", intent.ItemID, intent.Launch.ID)}
	}
	return nil
}

// sameTagSet compares tags as the set they represent. DynamoDB string sets
// have no stable order, while an intent document may preserve YAML order.
func sameTagSet(got, want []string) bool {
	gotValues := make(map[string]struct{}, len(got))
	for _, tag := range got {
		gotValues[tag] = struct{}{}
	}
	wantValues := make(map[string]struct{}, len(want))
	for _, tag := range want {
		wantValues[tag] = struct{}{}
	}
	if len(gotValues) != len(wantValues) {
		return false
	}
	for tag := range gotValues {
		if _, ok := wantValues[tag]; !ok {
			return false
		}
	}
	return true
}

func sameDispatchLaunch(got, want DispatchItem) bool {
	if got.ID != want.ID || got.Prompt != want.Prompt || got.Run != want.Run ||
		got.Step != want.Step || got.StepIndex != want.StepIndex || got.StepCount != want.StepCount ||
		got.StepKind != want.StepKind || got.InputFingerprint != want.InputFingerprint ||
		got.Workflow != want.Workflow || got.Dir != want.Dir || got.Priority != want.Priority {
		return false
	}
	// Authored and effective launches carry their model in separate fields.
	// Compare the exact value, including empty, so clearing a model cannot
	// turn into an inherited default during recovery.
	if got.Model != want.Model {
		return false
	}
	if !sameOptionalWorkflowDefinitionSnapshot(got.DefinitionSnapshot, want.DefinitionSnapshot) {
		return false
	}
	return sameTagSet(got.Tags, want.Tags) && sameContextManifest(got.Context, want.Context)
}

// sameDispatchLaunchExact is the strict identity comparison used for attempt
// replay. In particular, an empty model is not a wildcard for replay even
// though legacy stale-intent validation permits that inheritance above.
func sameDispatchLaunchExact(got, want DispatchItem) bool {
	return got.Model == want.Model && sameDispatchLaunch(got, want)
}

// validateFreshHostedWorkflowLaunch fences fields which must remain the
// authored item's fields even when a fresh intent deliberately uses its
// durable resolved input without re-reading workflows.yaml. AgentCore's
// asynchronous launch can carry a model override under its own contract.
func validateFreshHostedWorkflowLaunch(intent DispatchIntent, launch DispatchItem, defaultWorkflow string) error {
	if intent.Async {
		return nil
	}
	expectedWorkflow := intent.Item.Workflow
	if expectedWorkflow == "" {
		expectedWorkflow = defaultWorkflow
	}
	if launch.ID != intent.ItemID || launch.Workflow != expectedWorkflow {
		return &errConflict{msg: fmt.Sprintf("item %q attempt %s carries a mismatched durable workflow launch", intent.ItemID, intent.AttemptID)}
	}
	if launch.Dir != intent.Item.Dir || launch.Priority != intent.Item.Priority {
		return &errConflict{msg: fmt.Sprintf("item %q attempt %s carries a stale authored launch field", intent.ItemID, intent.AttemptID)}
	}
	if launch.Model != intent.Item.Model {
		return &errConflict{msg: fmt.Sprintf("item %q attempt %s carries a stale launch model", intent.ItemID, intent.AttemptID)}
	}
	return nil
}

// hostedWorkflowLaunch resolves a hosted intent without discarding its durable
// launch. Fresh intents execute the input already stored in the intent, even
// if workflows.yaml has since changed or become unavailable. Recorded progress
// still goes through the definition/snapshot checks before any new action.
func hostedWorkflowLaunch(ds *DynamoDurableState, intent DispatchIntent, state *ItemState, hasState bool) (DispatchItem, string, int, []StepState, error) {
	if intent.Launch != nil && !hasRecordedWorkflowProgress(state) {
		launch := *intent.Launch
		if err := validateResolvedDispatchItemInputMetadata(launch); err != nil {
			return DispatchItem{}, "", -1, nil, err
		}
		if launch.ID == "" {
			launch.ID = intent.ItemID
		}
		if err := validateFreshHostedWorkflowLaunch(intent, launch, ds.defaultWorkflow); err != nil {
			return DispatchItem{}, "", -1, nil, err
		}
		if intent.Step != "" && launch.Step != intent.Step {
			return DispatchItem{}, "", -1, nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has a stale durable step", intent.ItemID, intent.AttemptID)}
		}
		if intent.StepIndex != nil && launch.StepIndex != *intent.StepIndex+1 {
			return DispatchItem{}, "", -1, nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has a stale durable step index", intent.ItemID, intent.AttemptID)}
		}
		var steps []StepState
		if hasState && state != nil && len(state.Steps) > 0 {
			steps = append([]StepState(nil), state.Steps...)
		} else if launch.DefinitionSnapshot != nil {
			steps = make([]StepState, len(launch.DefinitionSnapshot.Steps))
			for i, step := range launch.DefinitionSnapshot.Steps {
				steps[i] = StepState{Name: step.Name, State: StepPending}
			}
		} else {
			workflow := intent.Item.Workflow
			if workflow == "" {
				workflow = ds.defaultWorkflow
			}
			if defs, ok := ds.workflows[workflow]; ok {
				steps = initSteps(defs)
			}
		}
		return launch, launch.Step, launch.StepIndex - 1, steps, nil
	}
	item := intent.Item.item()
	if item.Workflow == "" {
		item.Workflow = ds.defaultWorkflow
		if item.Workflow == "" && intent.Async && intent.Launch != nil {
			// Async attempts carry their canonical resolved workflow on Launch;
			// the authored item deliberately remains workflow-less.
			item.Workflow = intent.Launch.Workflow
		}
	}
	return ds.durableWorkflowLaunch(item, state)
}

// hostedFargateGatewayToken resolves the supervisor's gateway credential. The
// gateway-specific variable wins; OPENAI_API_KEY is the fallback.
func hostedFargateGatewayToken() (string, error) {
	token := os.Getenv(fleet.GatewayTokenEnvVar)
	if token == "" {
		token = os.Getenv(fleet.DefaultGatewayTokenEnv)
	}
	if token == "" {
		return "", fmt.Errorf("the hosted fargate supervisor needs %s (or %s)", fleet.GatewayTokenEnvVar, fleet.DefaultGatewayTokenEnv)
	}
	return token, nil
}

// fargateSpecForIntent resolves a hosted intent into the same launch plan and
// scoped container config the Docker launcher uses. The item's original host
// directory is deliberately replaced by /item: a Fargate task cannot use the
// factory host's path.
// fargateOptionalDependencies accepts both the mainline table dependency and
// the context resolver used by context-enabled launches. Callers may supply
// either, both, or neither; invalid dependency types fail before launch.
func fargateOptionalDependencies(args ...any) (dynamoTable, ContextResolver, WorkflowResolver, error) {
	var tbl dynamoTable
	var contextResolver ContextResolver
	var workflowResolver WorkflowResolver
	for _, arg := range args {
		switch value := arg.(type) {
		case nil:
		case dynamoTable:
			tbl = value
		case ContextResolver:
			contextResolver = value
		case WorkflowResolver:
			workflowResolver = value
		default:
			return nil, nil, nil, fmt.Errorf("unsupported fargate dependency %T", arg)
		}
	}
	return tbl, contextResolver, workflowResolver, nil
}

func fargateSpecForIntentWithWorkflowResolver(hc FactoryConfig, workflows map[string][]WorkflowStep, intent DispatchIntent, contextResolver ContextResolver, workflowResolver WorkflowResolver) (fargateLaunchSpec, error) {
	return fargateSpecForIntent(hc, workflows, intent, contextResolver, workflowResolver)
}

func fargateSpecForIntent(hc FactoryConfig, workflows map[string][]WorkflowStep, intent DispatchIntent, args ...any) (fargateLaunchSpec, error) {
	tbl, contextResolver, workflowResolver, err := fargateOptionalDependencies(args...)
	if err != nil {
		return fargateLaunchSpec{}, err
	}
	if err := validateFactoryConfigDestinations(hc); err != nil {
		return fargateLaunchSpec{}, err
	}
	if err := validateFargateIntentIdentity(hc, intent); err != nil {
		return fargateLaunchSpec{}, err
	}
	if err := CheckFactoryEnvCollision(hc.Env); err != nil {
		return fargateLaunchSpec{}, err
	}
	item := intent.workflowItemWithDefault(hc.DefaultWorkflow())
	if intent.Launch != nil {
		item.Context = intent.Launch.Context
	}
	workflowStep := ""
	if item.Workflow != "" {
		// Resolve every workflow intent from the staged definitions, including
		// intents that already carry Launch. A stale or hand-edited launch must
		// not bypass the next-step and step-input checks. Fresh hosted intents
		// retain their durable resolved launch; recorded progress is fenced
		// against the staged definition and snapshot.
		ds := NewDynamoDurableState(tbl, intent.Namespace, nil, DurableStateOptions{Workflows: workflows, WorkflowResolver: workflowResolver, ContextResolver: contextResolver, DefaultWorkflow: hc.DefaultWorkflow()})
		recorded := hasRecordedWorkflowProgress(intent.State)
		launchItem, stepName, index, _, err := hostedWorkflowLaunch(ds, intent, intent.State, intent.State != nil)
		if err != nil {
			return fargateLaunchSpec{}, err
		}
		if launchItem.ID == "" {
			return fargateLaunchSpec{}, &errConflict{msg: fmt.Sprintf("item %q has no pending workflow step for attempt %s", intent.ItemID, intent.AttemptID)}
		}
		if intent.StepIndex != nil && *intent.StepIndex != index {
			return fargateLaunchSpec{}, &errConflict{msg: fmt.Sprintf("item %q attempt %s names workflow step index %d, but the next pending step is %d", intent.ItemID, intent.AttemptID, *intent.StepIndex, index)}
		}
		if intent.Step != "" && intent.Step != stepName {
			return fargateLaunchSpec{}, &errConflict{msg: fmt.Sprintf("item %q attempt %s names workflow step %q, but the next pending step is %q", intent.ItemID, intent.AttemptID, intent.Step, stepName)}
		}
		if intent.Async && intent.Launch != nil && intent.Launch.Model != "" {
			// AgentCore admission carries the effective model separately from
			// the authored item. Recompute the canonical step with that same
			// override before checking the rest of the launch identity.
			launchItem.Model = intent.Launch.Model
		}
		if intent.Launch != nil && recorded && !sameDispatchLaunch(*intent.Launch, launchItem) {
			return fargateLaunchSpec{}, &errConflict{msg: fmt.Sprintf("item %q attempt %s carries a stale workflow launch for step %q", intent.ItemID, intent.AttemptID, stepName)}
		}
		item = launchItem.item()
		workflowStep = stepName
	} else if intent.Launch != nil {
		return fargateLaunchSpec{}, &errInvalid{msg: fmt.Sprintf("item %q is not a workflow item but its intent carries a workflow launch", intent.ItemID)}
	}
	if item.Model == "" {
		return fargateLaunchSpec{}, &errConflict{msg: fmt.Sprintf("item %q attempt %s has no effective model; back up the state and rewrite the durable launch rather than inheriting a new default", intent.ItemID, intent.AttemptID)}
	}
	if err := validateContextManifest(item.Context); err != nil {
		return fargateLaunchSpec{}, &errInvalid{msg: fmt.Sprintf("item %q has an invalid context manifest: %v", item.ID, err)}
	}
	if item.Run != "" {
		return fargateShellSpecForIntent(hc, item, intent, workflowStep)
	}
	if _, err := (ModelRules{Default: hc.Model}).resolve(&item); err != nil {
		return fargateLaunchSpec{}, err
	}
	h, _, err := harness.Resolve(hc.Harness)
	if err != nil {
		return fargateLaunchSpec{}, err
	}
	gateway := os.Getenv("SPINLOOP_FACTORY_GATEWAY_URL")
	if gateway == "" {
		return fargateLaunchSpec{}, fmt.Errorf("the hosted fargate supervisor needs SPINLOOP_FACTORY_GATEWAY_URL")
	}
	token, err := hostedFargateGatewayToken()
	if err != nil {
		return fargateLaunchSpec{}, err
	}
	label := os.Getenv("SPINLOOP_FACTORY_GATEWAY_LABEL")
	if label == "" {
		label = gateway
	}
	itemRoot := os.Getenv(FargateItemRootEnv)
	if itemRoot == "" {
		itemRoot = dockerItemRoot
	}
	workspaceRoot := filepath.Join(itemRoot, "workspace")
	configRoot := filepath.Join(itemRoot, "config")
	remote := item
	remote.Dir = itemRoot
	cfg := dispatchConfig{
		h: h, gateway: gateway, gatewayLabel: label, token: token,
		createItemDirs: true, factoryConfig: hc,
	}
	plan, err := cfg.resolvePlan(remote)
	if err != nil {
		return fargateLaunchSpec{}, err
	}
	renderer, ok := h.(harness.ConfigRenderer)
	if !ok {
		return fargateLaunchSpec{}, fmt.Errorf("the %q harness cannot render a config for the fargate backend", h.Name())
	}
	redirect, ok := dockerHarnessRedirects[h.Name()]
	if !ok {
		return fargateLaunchSpec{}, fmt.Errorf("the %q harness has no container config mount known to the fargate backend", h.Name())
	}
	resolve := func(name string) string {
		if name == plan.provider.APIKeyEnv {
			return token
		}
		return os.Getenv(name)
	}
	rendered, err := renderer.RenderProviderConfig(plan.provider, plan.sel, resolve)
	if err != nil {
		return fargateLaunchSpec{}, fmt.Errorf("rendering the fargate config for item %q: %v", item.ID, err)
	}
	configFile := filepath.Join(configRoot, redirect.file)
	if err := os.MkdirAll(filepath.Dir(configFile), 0o700); err != nil {
		return fargateLaunchSpec{}, err
	}
	if err := os.WriteFile(configFile, rendered, 0o600); err != nil {
		return fargateLaunchSpec{}, err
	}
	bin, runArgs, wrapEnv := wrapCommand(h.Command(), plan.args, hc)
	if h.Name() == "strands" {
		runArgs = strands.WithAgentPath(runArgs, configRoot+"/agent.ts")
	}
	logBucket, logPrefix := "", ""
	if hc.State != nil {
		logBucket, logPrefix = hc.State.LogsBucket, hc.State.LogPrefix()
	}
	if value := os.Getenv("SPINLOOP_FACTORY_LOG_BUCKET"); value != "" {
		logBucket = value
	}
	if value := os.Getenv("SPINLOOP_FACTORY_LOG_PREFIX"); value != "" {
		logPrefix = value
	}
	logKey := item.ID + ".log"
	latestLogKey := ""
	if workflowStep != "" {
		logKey = hostedFargateStepLogKey(item.ID, workflowStep, intent.AttemptID)
		latestLogKey = item.ID + "/" + workflowStep + ".log"
	}
	environment := append(cfg.providerEnv(plan), wrapEnv...)
	environment = append(environment, fargateRedirectEnv(h.Name(), configRoot)...)
	environment = append(environment, contextSkillEnvironment(h.Name(), item.Context)...)
	spec := fargateLaunchSpec{
		Version: 1, Kind: fargateLaunchKindAgent, ItemID: item.ID, AttemptID: intent.AttemptID,
		SessionID: plan.sessionID, Harness: h.Name(), Model: item.Model,
		Prompt: item.Prompt, Run: item.Run, Context: item.Context, Gateway: gateway, BaseURL: plan.sel.BaseURL,
		ItemDir: plan.dir, WorkspaceDir: workspaceRoot,
		ConfigDir: configRoot, ConfigFile: filepath.Join(configRoot, redirect.file),
		Config: string(rendered), LogKey: logKey, LatestLogKey: latestLogKey, LogBucket: logBucket, LogPrefix: logPrefix,
		LogGroup:    os.Getenv("SPINLOOP_FACTORY_LOG_GROUP"),
		Command:     append([]string{bin}, runArgs...),
		Environment: environment,
	}
	if hc.Workspace != nil {
		spec.WorkspaceStore = hc.Workspace.StoreName()
		spec.WorkspaceBucket = hc.Workspace.Bucket
		spec.WorkspacePrefix = hc.Workspace.Prefix
		spec.WorkspaceExcludes = append([]string(nil), hc.Workspace.Excludes...)
	}
	if hc.State != nil {
		spec.StateStore = hc.State.StoreName()
		spec.StateTable = hc.State.Table
		spec.StateNamespace = hc.State.Namespace
	}
	if spec.LogBucket == "" {
		// A prefix without a bucket is not a destination and must not be
		// inherited from an otherwise file-only state section.
		spec.LogPrefix = ""
	}
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return fargateLaunchSpec{}, err
	}
	return spec, nil
}

// fargateIntentFromRow validates the complete durable document before the
// ordinary decoder can ignore a legacy field. Keeping this at the Fargate row
// boundary also covers abort control and target rows, not just dispatch rows.
func fargateIntentFromRow(row map[string]types.AttributeValue) (DispatchIntent, error) {
	if doc := attrStr(row, "doc"); doc != "" {
		if err := rejectLegacyJSONInstructions([]byte(doc), "durable dispatch intent", true); err != nil {
			return DispatchIntent{}, err
		}
	}
	return durableIntentFromRow(row)
}

// runHostedFargateAttemptFromEnvironment resolves the small pipe override to
// the durable outbox row. The row, not the event payload, is the source of
// truth for the attempt and its current dispatch state.
func runHostedFargateAttemptFromEnvironment(attemptID string) error {
	return runHostedFargateAttemptFromEnvironmentContext(context.Background(), attemptID)
}

func runHostedFargateAttemptFromEnvironmentContext(ctx context.Context, attemptID string) error {
	hc, _, _, _, err := loadHostedSupervisorConfig()
	if err != nil {
		return err
	}
	tbl, err := newDynamoTable(ctx, hc.State.Table)
	if err != nil {
		return err
	}
	row, found, err := tbl.get(ctx, hc.State.Namespace, dynamoRowOutbox+attemptID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the outbox intent %s is not present", attemptID)
	}
	intent, err := fargateIntentFromRow(row)
	if err != nil {
		return err
	}
	return runHostedFargateIntent(ctx, intent)
}

// runHostedFargateIntent executes one durable dispatch or control intent.
func runHostedFargateIntent(ctx context.Context, intent DispatchIntent) error {
	if intent.Operation == OutboxOperationPriority && intent.AttemptID == "" {
		// A priority audit record without an attempt identity has no execution
		// semantics and needs no AWS client.
		return nil
	}
	hc, workflows, workflowResolver, contextResolver, err := loadHostedSupervisorConfig()
	if err != nil {
		return err
	}
	if hc.State == nil || hc.State.StoreName() != StateDynamoDB {
		return fmt.Errorf("the hosted fargate supervisor needs DynamoDB state")
	}
	tbl, err := newDynamoTable(ctx, hc.State.Table)
	if err != nil {
		return err
	}
	tx, ok := tbl.(dynamoTransactor)
	if !ok {
		return fmt.Errorf("the hosted fargate supervisor requires DynamoDB transactions")
	}
	if intent.AttemptID == "" {
		return fmt.Errorf("the hosted fargate intent has no attempt identity")
	}
	row, found, err := tbl.get(ctx, hc.State.Namespace, dynamoRowOutbox+intent.AttemptID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the outbox intent %s is not present", intent.AttemptID)
	}
	stored, err := fargateIntentFromRow(row)
	if err != nil {
		return err
	}
	// The durable row is authoritative. A raw stream payload may carry only an
	// attempt id, but it may not substitute a different item, namespace,
	// operation or abort target for the row that was actually committed.
	rawIntent := intent
	if rawIntent.ItemID != "" && rawIntent.ItemID != stored.ItemID || rawIntent.Namespace != "" && rawIntent.Namespace != stored.Namespace || rawIntent.Operation != "" && rawIntent.Operation != stored.Operation || rawIntent.TargetAttemptID != "" && rawIntent.TargetAttemptID != stored.TargetAttemptID || rawIntent.TargetTaskARN != "" && rawIntent.TargetTaskARN != stored.TargetTaskARN {
		return fmt.Errorf("the stream intent for attempt %s does not match its durable row", intent.AttemptID)
	}
	intent = stored
	if err := validateDurableIntentNamespace(intent, hc.State.Namespace); err != nil {
		return err
	}
	// Custom asynchronous attempts are invoked and fenced by their own
	// factory path. A delayed pipe delivery must never start an ECS supervisor
	// for one (or try to stop it as an ECS task).
	if intent.Async {
		return nil
	}
	if fenced, err := hostedRemovalFenceExists(ctx, tbl, hc.State.Namespace, intent.ItemID); err != nil {
		return err
	} else if fenced {
		// The tombstone is authoritative even when the stream event is old or
		// the outbox row is still pending. Acknowledge the delivery without
		// rendering a launch, claiming the attempt or starting a harness.
		return nil
	}
	switch intent.Operation {
	case OutboxOperationPriority:
		// Priority is durable audit intent, not work for a supervisor.
		return nil
	case OutboxOperationAbort:
		return runHostedFargateAbortWithWorkflowResolver(ctx, hc, workflows, intent, contextResolver, workflowResolver)
	case OutboxOperationDispatch:
		if !intent.Dispatch {
			return &errInvalid{msg: fmt.Sprintf("dispatch attempt %s is not marked dispatch", intent.AttemptID)}
		}
	default:
		return fmt.Errorf("the outbox intent %s has unknown operation %q", intent.AttemptID, intent.Operation)
	}
	if status := attrStr(row, "status"); status != OutboxStatusPending {
		// A repeated stream record is an acknowledgement, not a second run.
		// Check this before validating the rest of an old terminal document.
		if hostedFargateAcknowledgedStatus(status) {
			return nil
		}
		return fmt.Errorf("the outbox intent %s has unknown status %q", intent.AttemptID, status)
	}
	if err := validateFargateIntentIdentity(hc, intent); err != nil {
		return err
	}
	spec, err := fargateSpecForIntent(hc, workflows, intent, tbl, contextResolver, workflowResolver)
	if err != nil {
		if hostedFargateStaleError(err) {
			if failErr := failHostedFargateIntent(ctx, tx, tbl, hc.State.Namespace, intent, err); failErr != nil {
				return errors.Join(err, failErr)
			}
		}
		return err
	}
	if err := verifyFargateSpecAccess(ctx, spec); err != nil {
		// Do not claim the item or register a task until both remote stores
		// answer. Access failures stay pending for a later delivery/reconciler;
		// they are not a harness failure and must not become a false record.
		return fmt.Errorf("item %q: hosted fargate preflight: %v", intent.ItemID, err)
	}
	taskARN, err := fargateTaskARN(ctx)
	if err != nil {
		return fmt.Errorf("registering the fargate task for item %q: %v", intent.ItemID, err)
	}
	if !validECSTaskARN(taskARN) {
		return fmt.Errorf("registering the fargate task for item %q: invalid ECS task ARN %q", intent.ItemID, taskARN)
	}
	intent.TaskARN = taskARN
	run, err := beginHostedFargateRunWithDefaultAndWorkflowResolver(ctx, tx, tbl, hc.State.Namespace, intent, spec, workflows, hc.DefaultWorkflow(), contextResolver, workflowResolver)
	if err != nil {
		if fenced, fenceErr := hostedRemovalFenceExists(ctx, tbl, hc.State.Namespace, intent.ItemID); fenceErr != nil {
			return errors.Join(err, fenceErr)
		} else if fenced {
			// Removal won the race with the claim. It is an acknowledgement,
			// not a stale-attempt failure to write over the tombstone.
			return nil
		}
		if errors.Is(err, errHostedFargateSuperseded) {
			if markErr := markHostedFargateIntentRunning(ctx, tx, tbl, hc.State.Namespace, intent); markErr != nil {
				return errors.Join(err, markErr)
			}
			return nil
		}
		var tableErr *hostedFargateTableError
		if errors.As(err, &tableErr) {
			return err
		}
		// Another delivery may have claimed or completed this same attempt
		// while this one was reading state. Its terminal row is an
		// acknowledgement, not a reason to execute or fail it again.
		if status, statusErr := hostedFargateIntentStatus(ctx, tbl, hc.State.Namespace, intent.AttemptID); statusErr == nil && hostedFargateAcknowledgedStatus(status) {
			return nil
		}
		if hostedFargateStaleError(err) {
			if failErr := failHostedFargateIntent(ctx, tx, tbl, hc.State.Namespace, intent, err); failErr != nil {
				return errors.Join(err, failErr)
			}
		}
		return err
	}
	runErr := executeFargateSpec(ctx, spec)
	return completeHostedFargateAttempt(ctx, tx, run, runErr)
}

// hostedFargateInterrupted reports a cancellation of the harness context.
// SIGTERM and a caller deadline are recovery boundaries, not ordinary agent
// failures: the running record, session and workflow step must remain available
// to the next opener's existing interrupted-item recovery.
func hostedFargateInterrupted(ctx context.Context, runErr error) bool {
	if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
		return true
	}
	// A clean harness result followed by SIGTERM is still an interrupted
	// attempt. An ordinary harness error, however, remains an ordinary failure
	// and is completed with a fresh bookkeeping context below.
	return runErr == nil && ctx.Err() != nil
}

// hostedFargateBookkeepingContext gives durable verification and cleanup a
// fresh bounded lifetime. A cancelled delivery context must not strand a claim
// whose transaction actually committed, or prevent its abort fence from being
// released after ECS has answered.
func hostedFargateBookkeepingContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), fargateAPITimeout)
}

// completeHostedFargateAttempt preserves both sides of a failed attempt: the
// harness/workspace error and the durable completion error. Returning only the
// former would hide a lost claim or a state transition conflict.
func completeHostedFargateAttempt(ctx context.Context, tx dynamoTransactor, run *hostedFargateRun, runErr error) error {
	if hostedFargateInterrupted(ctx, runErr) {
		// Do not call finishHostedFargateRun here. Leaving the claim and record
		// running is deliberate: recoverRecords will fail a plain item while
		// naming its session, or return a workflow to its interrupted step with
		// earlier progress intact. A terminal transition would make that
		// recovery information impossible to apply.
		if runErr != nil {
			return runErr
		}
		return ctx.Err()
	}
	// The harness context may have been cancelled by SIGTERM or a caller
	// deadline after the harness ended. Completion is durable bookkeeping, not
	// harness work: give it a fresh bounded context so the attempt does not
	// remain falsely running.
	completionCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fargateAPITimeout)
	defer cancel()
	return errors.Join(runErr, finishHostedFargateRun(completionCtx, tx, run, runErr))
}

var errHostedFargateSuperseded = errors.New("the hosted fargate intent was already claimed")

// hostedFargateTableError marks failures which should leave a pending intent
// available for a later delivery. Validation and lost-claim failures, in
// contrast, are terminally stale and are failed by the caller below.
type hostedFargateTableError struct{ err error }

func (e *hostedFargateTableError) Error() string { return e.err.Error() }
func (e *hostedFargateTableError) Unwrap() error { return e.err }

func hostedFargateAcknowledgedStatus(status string) bool {
	switch status {
	case OutboxStatusRunning, OutboxStatusClaiming, OutboxStatusAborting,
		OutboxStatusDone, OutboxStatusFailed, OutboxStatusAborted, OutboxStatusRemoved:
		return true
	default:
		return false
	}
}

func hostedFargateStaleError(err error) bool {
	if isTransientContextResolutionError(err) {
		return false
	}
	var conflict *errConflict
	var invalid *errInvalid
	return errors.As(err, &conflict) || errors.As(err, &invalid)
}

func hostedFargateIntentStatus(ctx context.Context, tbl dynamoTable, ns, attemptID string) (string, error) {
	row, found, err := tbl.get(ctx, ns, dynamoRowOutbox+attemptID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	return attrStr(row, "status"), nil
}

// failHostedFargateIntent gives a stale pending row a terminal outcome instead
// of leaving it for the deferred stale-running-row reconciler. A row claimed or
// finished by another delivery is left alone.
func failHostedFargateIntent(ctx context.Context, tx dynamoTransactor, tbl dynamoTable, ns string, intent DispatchIntent, cause error) error {
	return failHostedFargateIntentWithMarker(ctx, tx, tbl, ns, intent, cause, false)
}

func failHostedFargateAbortIntent(ctx context.Context, tx dynamoTransactor, tbl dynamoTable, ns string, intent DispatchIntent, cause error) error {
	return failHostedFargateIntentWithMarker(ctx, tx, tbl, ns, intent, cause, true)
}

func failHostedFargateIntentWithMarker(ctx context.Context, tx dynamoTransactor, tbl dynamoTable, ns string, intent DispatchIntent, cause error, consumeMarker bool) error {
	status, err := hostedFargateIntentStatus(ctx, tbl, ns, intent.AttemptID)
	if err != nil {
		return err
	}
	if status != OutboxStatusPending {
		if hostedFargateAcknowledgedStatus(status) {
			return nil
		}
		return fmt.Errorf("the outbox intent %s has unknown status %q", intent.AttemptID, status)
	}
	attrs, err := durableIntentRow(intent, OutboxStatusFailed)
	if err != nil {
		return err
	}
	attrs["updatedAt"] = sAttr(hostedFargateClock().UTC().Format(time.RFC3339Nano))
	// Keep the durable row free of rendered configuration or credentials that
	// an error string might happen to contain; the supervisor log carries the
	// detailed diagnostic.
	attrs["error"] = sAttr(fmt.Sprintf("%T", cause))
	write := durableWrite{
		kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
		condition: "#s = :pending", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
	}
	writes := []durableWrite{write}
	if consumeMarker {
		markerRow, markerFound, err := tbl.get(ctx, ns, dynamoRowAbort+intent.ItemID)
		if err != nil {
			return err
		}
		if markerFound && durableAbortMarkerMatches(markerRow, intent) {
			writes = append(writes, durableAbortMarkerGuard(dynamoRowAbort+intent.ItemID, markerRow, true, intent))
		}
	}
	if err := tx.transact(ctx, ns, writes); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

// markHostedFargateIntentRunning repairs the small inconsistent window where
// the state row says this attempt is running but its outbox row is still
// pending. It is conditional so it cannot overwrite another delivery's result.
func markHostedFargateIntentRunning(ctx context.Context, tx dynamoTransactor, tbl dynamoTable, ns string, intent DispatchIntent) error {
	status, err := hostedFargateIntentStatus(ctx, tbl, ns, intent.AttemptID)
	if err != nil {
		return err
	}
	if status != OutboxStatusPending {
		if hostedFargateAcknowledgedStatus(status) {
			return nil
		}
		return fmt.Errorf("the outbox intent %s has unknown status %q", intent.AttemptID, status)
	}
	attrs, err := durableIntentRow(intent, OutboxStatusRunning)
	if err != nil {
		return err
	}
	attrs["updatedAt"] = sAttr(hostedFargateClock().UTC().Format(time.RFC3339Nano))
	write := durableWrite{
		kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
		condition: "#s = :pending", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
	}
	if err := tx.transact(ctx, ns, []durableWrite{write}); err != nil {
		return durableConditionalConflict(err)
	}
	return nil
}

type hostedFargateRun struct {
	intent           DispatchIntent
	spec             fargateLaunchSpec
	claimID          string
	state            ItemState
	stateRow         map[string]types.AttributeValue
	hasState         bool
	stepIndex        int
	startedAt        string
	workflows        map[string][]WorkflowStep
	workflow         string
	workflowResolver WorkflowResolver
	contextResolver  ContextResolver

	// attemptRecord is non-nil only for a custom asynchronous runtime attempt.
	// Hosted Fargate runs leave it nil and retain their original transaction.
	attemptRecord  *AttemptRecord
	completion     *AttemptCompletion
	completionKey  string
	completionHash string
	// workspaceLocation is promoted only by the custom attempt's conditional
	// completion transaction; hosted Fargate leaves it empty.
	workspaceLocation string
	// expectedAttemptRevision and expectedClaimExpiry are set only by the
	// factory's conditional attempt completion/fencing path.
	expectedAttemptRevision *int64
	expectedClaimExpiry     string
}

// hostedNextDispatch builds the next durable dispatch without writing it.
// A workflow with no pending step returns (nil, nil); a plain item always
// returns one intent. The caller commits that intent with the state transition
// that makes it eligible, so a failed transition cannot strand a dispatch.
func hostedNextDispatch(ns string, item Item, state *ItemState, workflows map[string][]WorkflowStep, args ...any) (*DispatchIntent, error) {
	return hostedNextDispatchForWorkflow(ns, item, state, workflows, item.Workflow, args...)
}

// hostedNextDispatchForWorkflow builds the next intent from an authored item
// and its effective workflow. The authored workflow remains in Item; the
// effective one is carried by the step Launch.
func hostedNextDispatchForWorkflowWithResolver(ns string, item Item, state *ItemState, workflows map[string][]WorkflowStep, defaultWorkflow string, contextResolver ContextResolver, workflowResolver WorkflowResolver) (*DispatchIntent, error) {
	return hostedNextDispatchForWorkflow(ns, item, state, workflows, defaultWorkflow, contextResolver, workflowResolver)
}

func hostedNextDispatchForWorkflow(ns string, item Item, state *ItemState, workflows map[string][]WorkflowStep, defaultWorkflow string, args ...any) (*DispatchIntent, error) {
	tbl, contextResolver, workflowResolver, err := fargateOptionalDependencies(args...)
	if err != nil {
		return nil, err
	}
	ds := NewDynamoDurableState(tbl, ns, nil, DurableStateOptions{Workflows: workflows, WorkflowResolver: workflowResolver, ContextResolver: contextResolver, DefaultWorkflow: defaultWorkflow})
	ds.now = hostedFargateClock
	ds.attemptID = hostedFargateAttemptID
	effective := withWorkflowDefault(item, defaultWorkflow)
	var launch *DispatchItem
	var step string
	var stepIndex *int
	if effective.Workflow != "" {
		launchItem, stepName, index, _, err := ds.durableWorkflowLaunch(effective, state)
		if err != nil {
			return nil, err
		}
		if launchItem.ID == "" {
			return nil, nil
		}
		launch = &launchItem
		step, stepIndex = stepName, &index
	}
	intent, err := ds.newIntent(effective, OutboxOperationDispatch, "", state, launch)
	if err != nil {
		return nil, err
	}
	setIntentAuthoredWorkflow(&intent, item.Workflow)
	intent.Step, intent.StepIndex = step, stepIndex
	return &intent, nil
}

func validateHostedItemIntent(ctx context.Context, tbl dynamoTable, ns string, intent DispatchIntent) error {
	row, found, err := tbl.get(ctx, ns, dynamoRowItem+intent.ItemID)
	if err != nil {
		return &hostedFargateTableError{err: err}
	}
	if !found {
		// Some recovery/tools tests and older rows carry only state/outbox
		// records. The state and workflow checks still apply; where an authored
		// item row exists, it is an additional stale-intent fence.
		return nil
	}
	if err := rejectLegacyItemRow(row); err != nil {
		return err
	}
	current := Item{
		ID: attrStr(row, "id"), Prompt: attrStr(row, "prompt"),
		Workflow: attrStr(row, "workflow"), Dir: attrStr(row, "dir"),
		Model: attrStr(row, "model"), Tags: attrList(row, "tags"),
	}
	if current.ID == "" {
		current.ID = intent.ItemID
	}
	if intent.Item.Context != nil {
		return &errInvalid{msg: fmt.Sprintf("item %q attempt %s carries context in its authored item instead of its launch", intent.ItemID, intent.AttemptID)}
	}
	expected := intent.Item
	if expected.ID == "" {
		expected.ID = intent.ItemID
	}
	if current.ID != expected.ID || current.Prompt != expected.Prompt || current.Workflow != expected.Workflow || current.Dir != expected.Dir {
		return &errConflict{msg: fmt.Sprintf("item %q's authored definition changed after attempt %s was written", intent.ItemID, intent.AttemptID)}
	}
	if intent.AuthoredModel != nil {
		if current.Model != *intent.AuthoredModel {
			return &errConflict{msg: fmt.Sprintf("item %q's authored model changed after attempt %s was written", intent.ItemID, intent.AttemptID)}
		}
	} else if current.Model != expected.Model {
		// Legacy intents did not distinguish an authored model from the
		// effective default. An empty/non-empty disagreement is ambiguous,
		// so refuse it rather than silently choosing a new default.
		return &errConflict{msg: fmt.Sprintf("item %q has a legacy intent without an authored model; back up the state and rewrite the intent before retrying attempt %s", intent.ItemID, intent.AttemptID)}
	}
	if !sameTagSet(current.Tags, expected.Tags) {
		return &errConflict{msg: fmt.Sprintf("item %q's tags changed after attempt %s was written", intent.ItemID, intent.AttemptID)}
	}
	return nil
}

func beginHostedFargateRun(ctx context.Context, tx dynamoTransactor, tbl dynamoTable, ns string, intent DispatchIntent, spec fargateLaunchSpec, workflows map[string][]WorkflowStep, resolvers ...ContextResolver) (*hostedFargateRun, error) {
	return beginHostedFargateRunWithDefault(ctx, tx, tbl, ns, intent, spec, workflows, "", resolvers...)
}

func beginHostedFargateRunWithDefault(ctx context.Context, tx dynamoTransactor, tbl dynamoTable, ns string, intent DispatchIntent, spec fargateLaunchSpec, workflows map[string][]WorkflowStep, defaultWorkflow string, resolvers ...ContextResolver) (*hostedFargateRun, error) {
	var contextResolver ContextResolver
	if len(resolvers) > 0 {
		contextResolver = resolvers[0]
	}
	return beginHostedFargateRunWithDefaultAndWorkflowResolver(ctx, tx, tbl, ns, intent, spec, workflows, defaultWorkflow, contextResolver, nil)
}

func beginHostedFargateRunWithDefaultAndWorkflowResolver(ctx context.Context, tx dynamoTransactor, tbl dynamoTable, ns string, intent DispatchIntent, spec fargateLaunchSpec, workflows map[string][]WorkflowStep, defaultWorkflow string, contextResolver ContextResolver, workflowResolver WorkflowResolver) (*hostedFargateRun, error) {
	hc := FactoryConfig{State: &StateConfig{Namespace: ns}}
	if err := validateFargateIntentIdentity(hc, intent); err != nil {
		return nil, err
	}
	if spec.ItemID != "" && spec.ItemID != intent.ItemID || spec.AttemptID != "" && spec.AttemptID != intent.AttemptID {
		return nil, &errInvalid{msg: fmt.Sprintf("the fargate launch identity does not match attempt %s", intent.AttemptID)}
	}
	stateRow, hasState, err := tbl.get(ctx, ns, dynamoRowState+intent.ItemID)
	if err != nil {
		return nil, &hostedFargateTableError{err: err}
	}
	if spec.AttemptRecord != nil {
		// The item state is only a secondary fence. If its row was lost or a
		// newer attempt owns it, an active attempt row still forbids a second
		// invocation for this item.
		attemptRows, queryErr := tbl.queryPrefix(ctx, ns, dynamoRowAttempt)
		if queryErr != nil {
			return nil, &hostedFargateTableError{err: queryErr}
		}
		for _, row := range attemptRows {
			record, decodeErr := attemptRecordFromRow(row)
			if decodeErr != nil {
				return nil, decodeErr
			}
			if record.ItemID == intent.ItemID && record.Status == AttemptStatusActive && record.AttemptID != intent.AttemptID {
				return nil, &errConflict{msg: fmt.Sprintf("item %q is still running under attempt %s; attempt %s was refused", intent.ItemID, record.AttemptID, intent.AttemptID)}
			}
		}
	}
	if err := validateHostedItemIntent(ctx, tbl, ns, intent); err != nil {
		return nil, err
	}
	workflowItem := intent.workflowItemWithDefault(defaultWorkflow)
	if intent.Launch != nil {
		workflowItem.Context = intent.Launch.Context
	}
	now := hostedFargateClock().UTC().Format(time.RFC3339Nano)
	st := ItemState{}
	if hasState {
		if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &st); err != nil {
			return nil, fmt.Errorf("reading the item record for %q: %v", intent.ItemID, err)
		}
	}
	if spec.retryFromFailed {
		if !hasState || st.State != StateFailed {
			return nil, &errConflict{msg: fmt.Sprintf("item %q is not failed and cannot be retried by attempt %s", intent.ItemID, intent.AttemptID)}
		}
		if spec.retryState == nil || spec.retryState.State != StateBacklog {
			return nil, &errInvalid{msg: "retry attempt admission requires a backlog state"}
		}
		st = cloneItemState(*spec.retryState)
	}
	run := &hostedFargateRun{intent: intent, spec: spec, state: st, stateRow: stateRow, hasState: hasState, stepIndex: -1, startedAt: now, workflows: workflows, workflow: workflowItem.Workflow, workflowResolver: workflowResolver, contextResolver: contextResolver}
	currentAttempt := attrStr(stateRow, "attemptId")
	if hasState {
		switch {
		case st.State == StateDone || st.State == StateFailed:
			return nil, &errConflict{msg: fmt.Sprintf("item %q is already %s and cannot be dispatched by attempt %s", intent.ItemID, st.State, intent.AttemptID)}
		case st.State == StateRunning && currentAttempt != intent.AttemptID:
			// A successful workflow step deliberately leaves the item running
			// with its next step pending. The next one-shot supervisor may take
			// over only after that previous attempt has durably completed; a
			// running/claiming previous attempt is still an interruption or a
			// competing execution and must not be bypassed.
			handoff := false
			if workflowItem.Workflow != "" && currentAttempt != "" {
				previousRow, previousFound, getErr := tbl.get(ctx, ns, dynamoRowOutbox+currentAttempt)
				if getErr != nil {
					return nil, &hostedFargateTableError{err: getErr}
				}
				previousItem := attrStr(previousRow, "itemId")
				if previousItem == "" {
					previousItem = attrStr(previousRow, "id")
				}
				handoff = previousFound && previousItem == intent.ItemID && attrStr(previousRow, "status") == OutboxStatusDone
			}
			if !handoff {
				holder := currentAttempt
				if holder == "" {
					holder = "an earlier factory attempt"
				}
				return nil, &errConflict{msg: fmt.Sprintf("item %q is still running under %s; attempt %s was refused", intent.ItemID, holder, intent.AttemptID)}
			}
		case st.State == StateRunning && currentAttempt == intent.AttemptID:
			return nil, errHostedFargateSuperseded
		}
	}
	if workflowItem.Workflow != "" {
		if _, ok := workflows[workflowItem.Workflow]; !ok && !isQualifiedWorkflow(workflowItem.Workflow) {
			return nil, &errInvalid{msg: fmt.Sprintf("item %q names the workflow %q, which is not staged", intent.ItemID, workflowrepo.SafeReferenceForError(workflowItem.Workflow))}
		}
		ds := NewDynamoDurableState(tbl, ns, nil, DurableStateOptions{Workflows: workflows, WorkflowResolver: workflowResolver, ContextResolver: contextResolver, DefaultWorkflow: defaultWorkflow})
		recorded := hasRecordedWorkflowProgress(&st)
		launchItem, stepName, index, steps, err := hostedWorkflowLaunch(ds, intent, &st, hasState)
		if err != nil {
			return nil, err
		}
		if len(st.Steps) == 0 {
			if len(steps) == 0 {
				return nil, &errConflict{msg: fmt.Sprintf("item %q has no workflow step progress or durable definition snapshot", intent.ItemID)}
			}
			st.Steps = append([]StepState(nil), steps...)
		}
		if launchItem.ID == "" || index < 0 || index >= len(st.Steps) {
			return nil, &errConflict{msg: fmt.Sprintf("item %q has no pending workflow step for attempt %s", intent.ItemID, intent.AttemptID)}
		}
		if intent.StepIndex != nil && *intent.StepIndex != index {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s is stale: it names step index %d, but the current next step is %d", intent.ItemID, intent.AttemptID, *intent.StepIndex, index)}
		}
		if intent.Step != "" && intent.Step != stepName {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s is stale: it names step %q, but the current next step is %q", intent.ItemID, intent.AttemptID, intent.Step, stepName)}
		}
		if intent.Async && intent.Launch != nil && intent.Launch.Model != "" {
			// Preserve only the effective model override carried by custom
			// asynchronous admission. Every other launch field is still checked
			// against the canonical workflow step below.
			launchItem.Model = intent.Launch.Model
		}
		if intent.Launch != nil && recorded && !sameDispatchLaunch(*intent.Launch, launchItem) {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s carries a stale workflow launch", intent.ItemID, intent.AttemptID)}
		}
		legacyLogKey := intent.ItemID + "/" + stepName + ".log"
		attemptLogKey := hostedFargateStepLogKey(intent.ItemID, stepName, intent.AttemptID)
		if spec.LogKey != "" && spec.LogKey != legacyLogKey && spec.LogKey != attemptLogKey {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has a stale log identity for step %q", intent.ItemID, intent.AttemptID, stepName)}
		}
		if spec.LatestLogKey != "" && spec.LatestLogKey != legacyLogKey {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has a stale latest-step log identity for step %q", intent.ItemID, intent.AttemptID, stepName)}
		}
		// An empty spec model belongs to async attempt metadata, which has no
		// rendered Fargate command. A supplied model must exactly match the
		// durable effective model, including an empty durable value.
		if spec.Model != "" && spec.Model != launchItem.Model {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has a stale model for step %q", intent.ItemID, intent.AttemptID, stepName)}
		}
		// The rendered command is checked as well as the optional Launch
		// pointer. Otherwise an old intent with no Launch can still render an
		// old step's prompt from its snapshot.
		if spec.Prompt != "" && spec.Prompt != launchItem.Prompt {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has stale prompt for workflow step %q", intent.ItemID, intent.AttemptID, stepName)}
		}
		if spec.Run != launchItem.Run {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has stale run command for workflow step %q", intent.ItemID, intent.AttemptID, stepName)}
		}
		run.stepIndex = index
		st.Steps[index].State = StepRunning
		st.Steps[index].StartedAt = now
		st.Steps[index].EndedAt = ""
		st.Steps[index].Why = ""
		contextHashValue, hashErr := validatedContextHash(launchItem.Context)
		if hashErr != nil {
			return nil, &errConflict{msg: fmt.Sprintf("item %q has an invalid launch context: %v", intent.ItemID, hashErr)}
		}
		st.ContextHash = contextHashValue
	} else {
		if intent.Launch != nil && !intent.Async {
			return nil, &errInvalid{msg: fmt.Sprintf("item %q is not a workflow item but its intent carries a launch", intent.ItemID)}
		}
		if intent.Launch != nil && (intent.Launch.ID != "" && intent.Launch.ID != intent.ItemID || intent.Launch.Workflow != "" && intent.Launch.Workflow != intent.Item.Workflow) {
			return nil, &errInvalid{msg: fmt.Sprintf("item %q attempt %s carries a mismatched plain launch", intent.ItemID, intent.AttemptID)}
		}
		if len(st.Steps) > 0 {
			return nil, &errConflict{msg: fmt.Sprintf("item %q has workflow progress but its intent is not for a workflow", intent.ItemID)}
		}
		if spec.Prompt != "" && spec.Prompt != intent.Item.Prompt {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has stale prompt", intent.ItemID, intent.AttemptID)}
		}
		if spec.Run != intent.Item.Run {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has stale run command", intent.ItemID, intent.AttemptID)}
		}
		if spec.LogKey != "" && spec.LogKey != intent.ItemID+".log" {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has a stale log identity", intent.ItemID, intent.AttemptID)}
		}
		if spec.Model != "" && spec.Model != intent.Item.Model {
			return nil, &errConflict{msg: fmt.Sprintf("item %q attempt %s has a stale model", intent.ItemID, intent.AttemptID)}
		}
		st.ContextHash = ""
	}
	st.State = StateRunning
	st.Session = spec.SessionID
	st.AttemptID = intent.AttemptID
	st.EndedAt = ""
	if st.StartedAt == "" {
		st.StartedAt = now
	}
	syncStep(&st)
	claimID, err := newDurableAttemptID()
	if err != nil {
		return nil, err
	}
	st.ClaimID = claimID
	run.state = st
	run.claimID = claimID
	stateAttrs, err := durableStateAttrsForAttempt(intent.ItemID, st, now, intent.AttemptID)
	if err != nil {
		return nil, err
	}
	var stateWrite durableWrite
	if hasState {
		stateWrite = durablePutWrite(dynamoRowState+intent.ItemID, stateAttrs, stateRow, true)
	} else {
		stateWrite = durableWrite{kind: dynamoRowState + intent.ItemID, attrs: stateAttrs}
		condition, names, values := durablePutIfAbsent()
		stateWrite.condition, stateWrite.names, stateWrite.values = condition, names, values
	}
	durableAttemptCondition(&stateWrite, currentAttempt)
	outboxAttrs, err := durableIntentRow(intent, OutboxStatusRunning)
	if err != nil {
		return nil, err
	}
	outboxAttrs["updatedAt"] = sAttr(now)
	outboxAttrs["claimId"] = sAttr(claimID)
	outboxWrite := durableWrite{
		kind: dynamoRowOutbox + intent.AttemptID, attrs: outboxAttrs,
		condition: "#s = :pending", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
	}
	if spec.CreateIntent {
		// Custom asynchronous admission has no separately visible pending row:
		// the running intent, claim, item state and attempt record commit once.
		// Accept an old pending row as well so a retry of the same begin can
		// reconcile it; a different running claim still fails the condition.
		outboxWrite.condition = "(attribute_not_exists(#k) OR #s = :pending)"
		outboxWrite.names["#k"] = "k"
	}
	writes := []durableWrite{stateWrite, outboxWrite}
	if spec.removalWrite != nil {
		writes = append(writes, *spec.removalWrite)
	} else {
		writes = append(writes, durableRemovalGuard(intent.ItemID))
	}
	writes = append(writes, spec.additionalWrites...)
	if spec.AttemptRecord != nil {
		writes = append(writes, durableAbortAbsentGuard(intent.ItemID))
		record := *spec.AttemptRecord
		record.Version = 1
		record.Namespace = ns
		record.ItemID = intent.ItemID
		record.AttemptID = intent.AttemptID
		record.ClaimID = claimID
		record.Dispatch = intent
		record.Status = AttemptStatusActive
		record.State = st
		attrs, err := attemptRecordRow(record)
		if err != nil {
			return nil, err
		}
		condition, names, values := durablePutIfAbsent()
		writes = append(writes, durableWrite{
			kind: dynamoRowAttempt + intent.AttemptID, attrs: attrs,
			condition: condition, names: names, values: values,
		})
	}
	if err := tx.transact(ctx, ns, writes); err != nil {
		// A transaction can commit and still have its response lost. The
		// per-claim token lets this invocation resume without mistaking another
		// delivery's running row for its own and executing twice.
		readCtx, cancelRead := hostedFargateBookkeepingContext(ctx)
		defer cancelRead()
		if row, found, getErr := tbl.get(readCtx, ns, dynamoRowOutbox+intent.AttemptID); getErr == nil && found && attrStr(row, "status") == OutboxStatusRunning {
			if attrStr(row, "claimId") == claimID {
				stateRow, stateFound, stateErr := tbl.get(readCtx, ns, dynamoRowState+intent.ItemID)
				if stateErr == nil && stateFound && attrStr(stateRow, "attemptId") == intent.AttemptID {
					var current ItemState
					if json.Unmarshal([]byte(attrStr(stateRow, "doc")), &current) == nil && current.State == StateRunning {
						return run, nil
					}
				}
				return nil, &errConflict{msg: fmt.Sprintf("attempt %s lost its current state before execution", intent.AttemptID)}
			}
			return nil, errHostedFargateSuperseded
		}
		// A lost race is a conflict, not proof that this attempt was
		// superseded. Only the explicit same-attempt check above is an
		// acknowledgement; callers must not hide a real state conflict.
		var conflict *errConflict
		if errors.As(err, &conflict) {
			return nil, conflict
		}
		if isConditionalTransactionError(err) {
			return nil, durableConditionalConflict(err)
		}
		return nil, &hostedFargateTableError{err: err}
	}
	return run, nil
}

func finishHostedFargateRun(ctx context.Context, tx dynamoTransactor, run *hostedFargateRun, runErr error) error {
	now := hostedFargateClock().UTC().Format(time.RFC3339Nano)
	st := cloneItemState(run.state)
	status := OutboxStatusDone
	if runErr != nil {
		status = OutboxStatusFailed
		st.State = StateFailed
		st.Why = runErr.Error()
	} else {
		st.State = StateDone
		st.Why = ""
	}
	st.EndedAt = now
	st.Session = ""
	if runErr == nil && run.workspaceLocation != "" && run.completion != nil && run.completion.WorkspaceCommitted {
		// The pointer and terminal attempt state commit in this same
		// transaction. A late staging upload from an aborted or replaced
		// attempt therefore cannot become the item's current snapshot.
		st.WorkspaceLocation = run.workspaceLocation
		st.WorkspacePointer = true
	}
	if run.workflow != "" {
		if run.stepIndex < 0 || run.stepIndex >= len(st.Steps) {
			return fmt.Errorf("the workflow step record for %q is invalid", run.intent.ItemID)
		}
		if runErr == nil {
			st.Steps[run.stepIndex] = StepState{Name: st.Steps[run.stepIndex].Name, State: StepDone, StartedAt: st.Steps[run.stepIndex].StartedAt, EndedAt: now}
		} else {
			st.Steps[run.stepIndex] = StepState{Name: st.Steps[run.stepIndex].Name, State: StepFailed, Why: runErr.Error(), StartedAt: st.Steps[run.stepIndex].StartedAt, EndedAt: now}
		}
		if runErr == nil && nextPendingIndex(st.Steps) >= 0 {
			st.State = StateRunning
			st.EndedAt = ""
		}
	}

	// Build the next intent before committing the successful step. A context
	// resolver failure must not strand the current outbox row in running state.
	// If the recorded manifest can carry the next intent without a resolver, use
	// it; otherwise record an explicit failure for the next step in this same
	// transaction while leaving the just-finished step done.
	var next *DispatchIntent
	var nextErr error
	if runErr == nil && run.workflow != "" && run.attemptRecord == nil && nextPendingIndex(st.Steps) >= 0 {
		nextItem := run.intent.Item.item()
		if run.intent.Launch != nil {
			nextItem.Context = run.intent.Launch.Context
		}
		var tbl dynamoTable
		if table, ok := tx.(dynamoTable); ok {
			tbl = table
		}
		next, nextErr = hostedNextDispatchForWorkflow(run.intent.Namespace, nextItem, statePointer(st, true), run.workflows, run.workflow, tbl, run.contextResolver, run.workflowResolver)
		if nextErr != nil && isTransientContextResolutionError(nextErr) && run.intent.Launch != nil && run.intent.Launch.Context != nil {
			var fallback *DispatchIntent
			fallback, nextErr = hostedNextDispatchForWorkflow(run.intent.Namespace, nextItem, statePointer(st, true), run.workflows, run.workflow, tbl, nil, run.workflowResolver)
			if nextErr == nil {
				next = fallback
			}
		}
		if nextErr == nil && next == nil {
			nextErr = permanentContextFailure(errors.New("the next workflow dispatch was not produced"))
		}
		if nextErr != nil {
			next = nil
			nextIndex := nextPendingIndex(st.Steps)
			if nextIndex >= 0 {
				nextName := st.Steps[nextIndex].Name
				st.Steps[nextIndex] = StepState{Name: nextName, State: StepFailed, Why: nextErr.Error(), StartedAt: st.Steps[nextIndex].StartedAt, EndedAt: now}
				st.Why = fmt.Sprintf("step %q could not be dispatched: %v", nextName, nextErr)
			} else {
				st.Why = fmt.Sprintf("the next workflow step could not be dispatched: %v", nextErr)
			}
			st.State = StateFailed
			st.EndedAt = now
		}
	}
	syncStep(&st)
	stateAttrs, err := durableStateAttrsForAttempt(run.intent.ItemID, st, now, run.intent.AttemptID)
	if err != nil {
		return err
	}
	stateWrite := durablePutWrite(dynamoRowState+run.intent.ItemID, stateAttrs, map[string]types.AttributeValue{"updatedAt": sAttr(run.startedAt)}, true)
	if run.attemptRecord != nil {
		// Older custom-attempt rows may carry ownership only in the document.
		// The completion preflight has checked that document; this condition
		// still rejects a concurrently introduced indexed owner.
		durableAttemptConditionAllowMissingRow(&stateWrite, run.stateRow, run.intent.AttemptID)
	} else {
		stateWrite.condition += " AND #a = :a"
		stateWrite.names["#a"] = "attemptId"
		stateWrite.values[":a"] = sAttr(run.intent.AttemptID)
	}
	outboxAttrs, err := durableIntentRow(run.intent, status)
	if err != nil {
		return err
	}
	outboxAttrs["updatedAt"] = sAttr(now)
	if run.claimID != "" {
		outboxAttrs["claimId"] = sAttr(run.claimID)
	}
	outboxWrite := durableWrite{
		kind: dynamoRowOutbox + run.intent.AttemptID, attrs: outboxAttrs,
		condition: "#s = :running", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":running": sAttr(OutboxStatusRunning)},
	}
	if run.claimID != "" {
		outboxWrite.condition += " AND #claim = :claim"
		outboxWrite.names["#claim"] = "claimId"
		outboxWrite.values[":claim"] = sAttr(run.claimID)
	}
	writes := []durableWrite{stateWrite, outboxWrite, durableRemovalGuard(run.intent.ItemID)}
	if run.attemptRecord != nil {
		// The removal and abort guards make the fences part of the completion
		// transaction itself. A pre-transaction read alone would let an abort
		// commit between that read and this write.
		writes = append(writes, durableAbortAbsentGuard(run.intent.ItemID))
	}
	if next != nil {
		// A custom asynchronous attempt is completed by the factory API and
		// resumed by WorkList. It must not pre-create a pending next-step
		// intent that has no attempt record or invocation credential; WorkList
		// admits that step through BeginAttempt on its next pass. Hosted
		// Fargate retains its original supervisor-driven chain.
		inheritAuthoredModel(next, run.intent)
		if run.attemptRecord != nil {
			next.Async = true
		}
		if next.AttemptID == "" || next.AttemptID == run.intent.AttemptID {
			return fmt.Errorf("the next workflow step for item %q did not receive a fresh attempt identity", run.intent.ItemID)
		}
		if next.ItemID != run.intent.ItemID || next.StepIndex == nil || next.Launch == nil {
			return fmt.Errorf("the next workflow step for item %q has incomplete attempt identity", run.intent.ItemID)
		}
		nextAttrs, err := durableIntentRow(*next, OutboxStatusPending)
		if err != nil {
			return err
		}
		condition, names, values := durablePutIfAbsent()
		writes = append(writes, durableWrite{
			kind: dynamoRowOutbox + next.AttemptID, attrs: nextAttrs,
			condition: condition, names: names, values: values,
		})
	}
	if run.attemptRecord != nil {
		record := *run.attemptRecord
		record.Status = status
		record.State = st
		record.UpdatedAt = now
		record.CompletedAt = now
		record.Completion = run.completion
		record.CompletionKey = run.completionKey
		record.CompletionHash = run.completionHash
		if runErr == nil && run.workspaceLocation != "" && run.completion != nil && run.completion.WorkspaceCommitted {
			record.WorkspaceLocation = run.workspaceLocation
			record.WorkspaceCommitted = true
		}
		if run.completion != nil && run.completion.location() != "" {
			record.LogLocation = run.completion.location()
			// A completion may name a different durable object. Prefer that
			// exact location for subsequent reads instead of leaving a stale
			// default LogKey authoritative.
			record.LogKey = ""
		}
		attrs, err := attemptRecordRow(record)
		if err != nil {
			return err
		}
		attemptWrite := durableWrite{
			kind: dynamoRowAttempt + run.intent.AttemptID, attrs: attrs,
			condition: "#s = :active AND #claim = :claim",
			names:     map[string]string{"#s": "status", "#claim": "claimId"},
			values: map[string]types.AttributeValue{
				":active": sAttr(AttemptStatusActive), ":claim": sAttr(run.claimID),
			},
		}
		if run.expectedAttemptRevision != nil {
			attemptWrite.condition += " AND (attribute_not_exists(#revision) OR #revision = :revision)"
			attemptWrite.names["#revision"] = "revision"
			attemptWrite.values[":revision"] = nAttr(*run.expectedAttemptRevision)
		}
		if run.expectedClaimExpiry != "" {
			// Legacy rows may carry the lease only in the document. An absent
			// top-level attribute is therefore compatible with the observed
			// expiry; a newer heartbeat attribute still fails the condition.
			attemptWrite.condition += " AND (attribute_not_exists(#expiry) OR #expiry = :expiry)"
			attemptWrite.names["#expiry"] = "claimExpiresAt"
			attemptWrite.values[":expiry"] = sAttr(run.expectedClaimExpiry)
		}
		writes = append(writes, attemptWrite)
	}
	if err := tx.transact(ctx, run.intent.Namespace, writes); err != nil {
		return errors.Join(nextErr, durableConditionalConflict(err))
	}
	if nextErr != nil {
		// The successful step and the explicit next-step failure are already
		// durable. Return the resolution error for diagnostics without leaving
		// the current attempt running or retrying a successful step.
		return nextErr
	}
	return nil
}

func runHostedFargateAbort(ctx context.Context, hc FactoryConfig, workflows map[string][]WorkflowStep, intent DispatchIntent, resolvers ...ContextResolver) error {
	var contextResolver ContextResolver
	if len(resolvers) > 0 {
		contextResolver = resolvers[0]
	}
	return runHostedFargateAbortWithWorkflowResolver(ctx, hc, workflows, intent, contextResolver, nil)
}

func runHostedFargateAbortWithWorkflowResolver(ctx context.Context, hc FactoryConfig, workflows map[string][]WorkflowStep, intent DispatchIntent, contextResolver ContextResolver, workflowResolver WorkflowResolver) error {
	if hc.State == nil {
		return fmt.Errorf("the hosted fargate supervisor needs DynamoDB state")
	}
	tbl, err := newDynamoTable(ctx, hc.State.Table)
	if err != nil {
		return err
	}
	tx, ok := tbl.(dynamoTransactor)
	if !ok {
		return fmt.Errorf("the hosted fargate supervisor requires DynamoDB transactions")
	}
	if intent.AttemptID == "" {
		return fmt.Errorf("the hosted fargate abort has no control attempt identity")
	}
	controlRow, found, err := tbl.get(ctx, hc.State.Namespace, dynamoRowOutbox+intent.AttemptID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the abort outbox intent %s is not present", intent.AttemptID)
	}
	stored, err := fargateIntentFromRow(controlRow)
	if err != nil {
		return err
	}
	rawIntent := intent
	intent = stored
	if rawIntent.Operation != "" && rawIntent.Operation != stored.Operation {
		// Operation is used to choose the entry path before the row is read.
		// Refuse the mismatch without failing the row: it may be a valid dispatch
		// or abort delivered under the other operation by a malformed payload.
		return fmt.Errorf("the abort stream operation does not match durable attempt %s", intent.AttemptID)
	}
	validationError := func(err error) error {
		if failErr := failHostedFargateAbortIntent(ctx, tx, tbl, hc.State.Namespace, intent, err); failErr != nil {
			return errors.Join(err, failErr)
		}
		return err
	}
	if rawIntent.ItemID != "" && rawIntent.ItemID != stored.ItemID || rawIntent.Namespace != "" && rawIntent.Namespace != stored.Namespace || rawIntent.TargetAttemptID != "" && rawIntent.TargetAttemptID != stored.TargetAttemptID || rawIntent.TargetTaskARN != "" && rawIntent.TargetTaskARN != stored.TargetTaskARN {
		return fmt.Errorf("the abort stream payload does not match durable control attempt %s", intent.AttemptID)
	}
	if status := attrStr(controlRow, "status"); status != OutboxStatusPending {
		// A repeated pipe record is an acknowledgement, not a second stop or
		// a second re-dispatch. A claiming row is owned by another delivery.
		if hostedFargateAcknowledgedStatus(status) {
			return nil
		}
		return fmt.Errorf("the abort outbox intent %s has unknown status %q", intent.AttemptID, status)
	}
	if err := validateDurableIntentNamespace(intent, hc.State.Namespace); err != nil {
		return validationError(err)
	}
	if fenced, err := hostedRemovalFenceExists(ctx, tbl, hc.State.Namespace, intent.ItemID); err != nil {
		return err
	} else if fenced {
		return nil
	}
	if intent.Operation != OutboxOperationAbort || !intent.Dispatch || intent.ItemID == "" || intent.TargetAttemptID == "" {
		return validationError(fmt.Errorf("the outbox row %s is not a complete abort intent", intent.AttemptID))
	}
	if intent.TargetTaskARN == "" {
		return validationError(&errConflict{msg: fmt.Sprintf("the abort intent for item %q has no target ECS task ARN; retry after the supervisor registers it", intent.ItemID)})
	}
	if !validECSTaskARN(intent.TargetTaskARN) {
		return validationError(fmt.Errorf("the abort target %q is not a valid ECS task ARN", intent.TargetTaskARN))
	}
	if intent.TargetAttemptID == intent.AttemptID {
		return validationError(fmt.Errorf("the abort control attempt %s cannot target itself", intent.AttemptID))
	}
	targetRow, found, err := tbl.get(ctx, hc.State.Namespace, dynamoRowOutbox+intent.TargetAttemptID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the abort target dispatch %s is not present", intent.TargetAttemptID)
	}
	target, err := fargateIntentFromRow(targetRow)
	if err != nil {
		return err
	}
	if err := validateDurableIntentNamespace(target, hc.State.Namespace); err != nil {
		return validationError(err)
	}
	if target.Operation != OutboxOperationDispatch || !target.Dispatch || target.ItemID != intent.ItemID || target.AttemptID != intent.TargetAttemptID {
		return validationError(fmt.Errorf("the abort target dispatch %s does not belong to item %q", intent.TargetAttemptID, intent.ItemID))
	}
	if target.TaskARN == "" || target.TaskARN != intent.TargetTaskARN || !validECSTaskARN(target.TaskARN) {
		return validationError(fmt.Errorf("the abort target ARN does not match dispatch %s or is not an ECS task ARN", target.AttemptID))
	}
	targetStatus := attrStr(targetRow, "status")
	if targetStatus != OutboxStatusPending && targetStatus != OutboxStatusRunning && targetStatus != OutboxStatusAborting {
		return validationError(&errConflict{msg: fmt.Sprintf("abort target dispatch %s is %s, not pending or running", target.AttemptID, targetStatus)})
	}
	if targetStatus == OutboxStatusAborting && attrStr(targetRow, "abortAttemptId") != intent.AttemptID {
		return validationError(&errConflict{msg: fmt.Sprintf("abort target dispatch %s is already being aborted by another control intent", target.AttemptID)})
	}

	// The API has already moved the item to backlog. Refuse a stale abort if
	// another attempt now owns the record, and use that identity when selecting
	// the running row rather than guessing from creation time.
	stateRow, hasState, err := tbl.get(ctx, hc.State.Namespace, dynamoRowState+intent.ItemID)
	if err != nil {
		return err
	}
	var currentState *ItemState
	currentAttempt := ""
	// The target attempt, not a newly added default, determines what an
	// abort is stopping. A workflow record is the fallback for older intents
	// that predate carrying an inherited workflow in Launch.
	workflow := target.workflowOrDefault("")
	missingWorkflowState := !hasState && workflow != ""
	if hasState {
		var st ItemState
		if err := json.Unmarshal([]byte(attrStr(stateRow, "doc")), &st); err != nil {
			return err
		}
		if st.State != StateBacklog {
			return validationError(&errConflict{msg: fmt.Sprintf("item %q is %s rather than backlog; the abort is stale", intent.ItemID, st.State)})
		}
		currentAttempt = attrStr(stateRow, "attemptId")
		if currentAttempt != "" && currentAttempt != target.AttemptID {
			return validationError(&errConflict{msg: fmt.Sprintf("item %q now belongs to attempt %s, not abort target %s", intent.ItemID, currentAttempt, target.AttemptID)})
		}
		currentState = &st
		if workflow == "" && len(st.Steps) > 0 {
			workflow = hc.DefaultWorkflow()
		}
	}
	ds := NewDynamoDurableState(tbl, hc.State.Namespace, nil, DurableStateOptions{Workflows: workflows, WorkflowResolver: workflowResolver, ContextResolver: contextResolver, DefaultWorkflow: hc.DefaultWorkflow()})
	live, err := ds.liveDispatchIntents(ctx, intent.ItemID)
	if err != nil {
		return err
	}
	// A stale second active row must not cause a third execution through an
	// automatic requeue. Count it now, but refuse only after the target has
	// been fenced: the API has already moved the record to backlog, so returning
	// before this claim could let a late completion overwrite that transition.
	otherActive := 0
	for _, candidate := range live {
		if candidate.AttemptID != target.AttemptID {
			otherActive++
		}
	}
	if missingWorkflowState && otherActive == 0 {
		if targetStatus == OutboxStatusAborting {
			// The first pass fenced this target but could not safely construct
			// a workflow replacement without its record. Do not turn that
			// retry into a terminal failure or consume its marker: the missing
			// record must be restored or reconciled before this can finish.
			return &errConflict{msg: fmt.Sprintf("item %q's workflow backlog record is missing; the target is already fenced, but the abort cannot be completed safely. Restore or reconcile the record before retrying", intent.ItemID)}
		}
		// Without a workflow record there is no safe step to resume. An
		// unambiguous abort is therefore rejected before it can requeue work.
		// An ambiguous legacy abort is handled below: fence its target and
		// leave the control pending rather than consuming the marker.
		return validationError(fmt.Errorf("the aborted workflow item %q has no backlog record", intent.ItemID))
	}
	if otherActive == 0 {
		active, err := ds.activeDispatchIntentForAttempt(ctx, intent.ItemID, currentAttempt)
		if err != nil {
			return err
		}
		if active.AttemptID != "" && active.AttemptID != target.AttemptID {
			return validationError(&errConflict{msg: fmt.Sprintf("item %q's current running attempt is %s, not abort target %s", intent.ItemID, active.AttemptID, target.AttemptID)})
		}
		if targetStatus == OutboxStatusRunning && active.AttemptID == "" {
			return validationError(&errConflict{msg: fmt.Sprintf("abort target dispatch %s is running but is not the current attempt", target.AttemptID)})
		}
	}

	abortRow, abortFound, err := tbl.get(ctx, hc.State.Namespace, dynamoRowAbort+intent.ItemID)
	if err != nil {
		return err
	}
	if abortFound && !durableAbortMarkerMatches(abortRow, intent) {
		return validationError(&errConflict{msg: fmt.Sprintf("item %q has a newer abort marker; refusing to consume it", intent.ItemID)})
	}

	// Guard the state read in both transactions. The guard is a no-op put for
	// an existing record and a conditional delete for the no-record case, so a
	// concurrent new attempt prevents both claiming and requeueing.
	var stateGuard durableWrite
	if hasState {
		stateGuard = durablePutWrite(dynamoRowState+intent.ItemID, stateRow, stateRow, true)
		durableAttemptCondition(&stateGuard, currentAttempt)
	} else {
		stateGuard = durableWrite{
			delete: true, kind: dynamoRowState + intent.ItemID,
			condition: "attribute_not_exists(#k)", names: map[string]string{"#k": "k"},
		}
	}
	markerGuard := durableAbortMarkerGuard(dynamoRowAbort+intent.ItemID, abortRow, abortFound, intent)

	// Build the replacement before signalling ECS. A workflow/configuration
	// error must be found while the abort is still pending, not after the task
	// has been stopped and the replacement identity has been consumed. An
	// ambiguous legacy workflow abort with no state row cannot build a safe
	// replacement; it is fenced below without computing or writing one.
	var next *DispatchIntent
	if !missingWorkflowState {
		nextItem := intent.Item.item()
		if target.Launch != nil {
			nextItem.Context = target.Launch.Context
		} else if intent.Launch != nil {
			nextItem.Context = intent.Launch.Context
		}
		next, err = hostedNextDispatchForWorkflow(hc.State.Namespace, nextItem, currentState, workflows, workflow, tbl, contextResolver, workflowResolver)
		if err != nil {
			if hostedFargateStaleError(err) {
				return validationError(err)
			}
			return err
		}
		if next != nil && (next.AttemptID == "" || next.AttemptID == intent.AttemptID || next.AttemptID == target.AttemptID) {
			return validationError(fmt.Errorf("the abort requeue did not receive a fresh attempt identity"))
		}
		if next != nil {
			inheritAuthoredModel(next, intent)
		}
	}

	now := hostedFargateClock().UTC().Format(time.RFC3339Nano)
	claimID, err := newDurableAttemptID()
	if err != nil {
		return err
	}
	controlAttrs, err := durableIntentRow(intent, OutboxStatusClaiming)
	if err != nil {
		return err
	}
	controlAttrs["updatedAt"] = sAttr(now)
	controlAttrs["claimId"] = sAttr(claimID)
	controlWrite := durableWrite{
		kind: dynamoRowOutbox + intent.AttemptID, attrs: controlAttrs,
		condition: "#s = :pending", names: map[string]string{"#s": "status"},
		values: map[string]types.AttributeValue{":pending": sAttr(OutboxStatusPending)},
	}
	targetAttrs, err := durableIntentRow(target, OutboxStatusAborting)
	if err != nil {
		return err
	}
	targetAttrs["updatedAt"] = sAttr(now)
	targetAttrs["abortAttemptId"] = sAttr(intent.AttemptID)
	targetAttrs["abortClaimId"] = sAttr(claimID)
	targetCondition := "#s IN (:pending, :running)"
	targetNames := map[string]string{"#s": "status"}
	targetValues := map[string]types.AttributeValue{
		":pending": sAttr(OutboxStatusPending), ":running": sAttr(OutboxStatusRunning),
	}
	if targetStatus == OutboxStatusAborting {
		targetCondition = "#s = :aborting AND #abort = :abort"
		targetNames["#abort"] = "abortAttemptId"
		targetValues = map[string]types.AttributeValue{
			":aborting": sAttr(OutboxStatusAborting), ":abort": sAttr(intent.AttemptID),
		}
	}
	targetWrite := durableWrite{
		kind: dynamoRowOutbox + target.AttemptID, attrs: targetAttrs,
		condition: targetCondition, names: targetNames, values: targetValues,
	}
	if err := tx.transact(ctx, hc.State.Namespace, []durableWrite{stateGuard, controlWrite, targetWrite, durableRemovalGuard(intent.ItemID)}); err != nil {
		if fenced, fenceErr := hostedRemovalFenceExists(ctx, tbl, hc.State.Namespace, intent.ItemID); fenceErr != nil {
			return errors.Join(err, fenceErr)
		} else if fenced {
			return nil
		}
		readCtx, cancelRead := hostedFargateBookkeepingContext(ctx)
		latest, _, getErr := tbl.get(readCtx, hc.State.Namespace, dynamoRowOutbox+intent.AttemptID)
		cancelRead()
		if getErr == nil && attrStr(latest, "status") == OutboxStatusClaiming && attrStr(latest, "claimId") == claimID {
			// The claim committed but its response was lost; this is still the
			// owner and may finish the stop exactly once.
		} else if getErr == nil && attrStr(latest, "status") != OutboxStatusPending {
			if hostedFargateAcknowledgedStatus(attrStr(latest, "status")) {
				return nil
			}
			return fmt.Errorf("the abort outbox intent %s has unknown status %q", intent.AttemptID, attrStr(latest, "status"))
		} else {
			return durableConditionalConflict(err)
		}
	}

	// Once an abort has been claimed, finish the stop and durable transitions
	// even if SIGTERM cancelled the delivery context. Each operation gets its
	// own fresh bounded context: expiry of one must not strand the next fence,
	// final write or claim release.
	releaseClaim := func(cause error) error {
		attrs, err := durableIntentRow(intent, OutboxStatusPending)
		if err != nil {
			return errors.Join(cause, err)
		}
		attrs["updatedAt"] = sAttr(hostedFargateClock().UTC().Format(time.RFC3339Nano))
		write := durableWrite{
			kind: dynamoRowOutbox + intent.AttemptID, attrs: attrs,
			condition: "#s = :claiming AND #claim = :claim", names: map[string]string{"#s": "status", "#claim": "claimId"},
			values: map[string]types.AttributeValue{":claiming": sAttr(OutboxStatusClaiming), ":claim": sAttr(claimID)},
		}
		releaseCtx, cancelRelease := hostedFargateBookkeepingContext(ctx)
		defer cancelRelease()
		if err := tx.transact(releaseCtx, hc.State.Namespace, []durableWrite{write}); err != nil {
			return errors.Join(cause, durableConditionalConflict(err))
		}
		return cause
	}

	if otherActive > 0 {
		// The target is now aborting, so a late harness completion cannot
		// overwrite the API's backlog transition. Leave the control pending and
		// the marker intact for an operator/reconciler to resolve the stale row;
		// never stop one task and consume the request without a replacement.
		return releaseClaim(&errConflict{msg: fmt.Sprintf("item %q has %d other active dispatch attempt(s); abort was fenced but not stopped or requeued. Resolve the other active rows before retrying", intent.ItemID, otherActive)})
	}

	// A pending target has not started a harness and needs no ECS call. A
	// running target is fenced by aborting before StopTask. StopTask is only a
	// request, so wait for an actual STOPPED description even when the call
	// returns an error (already stopped or a lost response).
	if targetStatus != OutboxStatusPending {
		clientCtx, cancelClient := hostedFargateBookkeepingContext(ctx)
		client, clientErr := newSupervisorECSClient(clientCtx, os.Getenv("SPINLOOP_FACTORY_REGION"))
		cancelClient()
		cluster := os.Getenv("SPINLOOP_FACTORY_CLUSTER")
		if clientErr == nil && cluster == "" {
			clientErr = fmt.Errorf("the hosted fargate supervisor needs SPINLOOP_FACTORY_CLUSTER to stop an abort")
		}
		if clientErr == nil && client == nil {
			clientErr = fmt.Errorf("the hosted fargate supervisor returned no ECS client")
		}
		if clientErr != nil {
			return releaseClaim(fmt.Errorf("stopping the fargate task for item %q: %w", intent.ItemID, clientErr))
		}
		stopCtx, cancelStop := hostedFargateBookkeepingContext(ctx)
		_, stopErr := client.StopTask(stopCtx, &ecs.StopTaskInput{
			Cluster: aws.String(cluster), Task: aws.String(intent.TargetTaskARN),
			Reason: aws.String("abort requested through the hosted factory API"),
		})
		cancelStop()

		waitCtx, cancelWait := context.WithTimeout(context.WithoutCancel(ctx), fargateStopWaitTimeout)
		watcher := newFargateChild(client, cluster, intent.TargetTaskARN, intent.ItemID, target.AttemptID, "", "", "", fargatePollInterval)
		watchErr := watcher.waitForTaskContext(waitCtx)
		cancelWait()
		watcher.mu.Lock()
		stopped := watcher.taskStopped
		watcher.mu.Unlock()
		if !stopped {
			// Keep the target aborting as the execution fence. A retry can issue
			// StopTask again and wait for the same confirmed termination.
			return releaseClaim(errors.Join(stopErr, watchErr, fmt.Errorf("fargate task %s did not reach STOPPED for item %q", intent.TargetTaskARN, intent.ItemID)))
		}
		// A confirmed STOPPED observation is authoritative, including when
		// StopTask's response was lost or the task was already stopped.
	}

	controlAttrs, err = durableIntentRow(intent, OutboxStatusDone)
	if err != nil {
		return releaseClaim(err)
	}
	controlAttrs["updatedAt"] = sAttr(now)
	controlWrite.attrs = controlAttrs
	controlWrite.condition = "#s = :claiming AND #claim = :claim"
	controlWrite.names = map[string]string{"#s": "status", "#claim": "claimId"}
	controlWrite.values = map[string]types.AttributeValue{":claiming": sAttr(OutboxStatusClaiming), ":claim": sAttr(claimID)}
	targetAttrs, err = durableIntentRow(target, OutboxStatusAborted)
	if err != nil {
		return releaseClaim(err)
	}
	targetAttrs["updatedAt"] = sAttr(now)
	targetAttrs["abortAttemptId"] = sAttr(intent.AttemptID)
	targetAttrs["abortClaimId"] = sAttr(claimID)
	targetWrite.attrs = targetAttrs
	targetWrite.condition = "#s = :aborting AND #abort = :abort AND #claim = :claim"
	targetWrite.names = map[string]string{"#s": "status", "#abort": "abortAttemptId", "#claim": "abortClaimId"}
	targetWrite.values = map[string]types.AttributeValue{
		":aborting": sAttr(OutboxStatusAborting), ":abort": sAttr(intent.AttemptID), ":claim": sAttr(claimID),
	}
	writes := []durableWrite{stateGuard, markerGuard, controlWrite, targetWrite, durableRemovalGuard(intent.ItemID)}

	if next != nil {
		nextAttrs, err := durableIntentRow(*next, OutboxStatusPending)
		if err != nil {
			return releaseClaim(err)
		}
		condition, names, values := durablePutIfAbsent()
		writes = append(writes, durableWrite{
			kind: dynamoRowOutbox + next.AttemptID, attrs: nextAttrs,
			condition: condition, names: names, values: values,
		})
	}
	finalCtx, cancelFinal := hostedFargateBookkeepingContext(ctx)
	err = tx.transact(finalCtx, hc.State.Namespace, writes)
	cancelFinal()
	if err != nil {
		readCtx, cancelRead := hostedFargateBookkeepingContext(ctx)
		controlNow, _, getErr := tbl.get(readCtx, hc.State.Namespace, dynamoRowOutbox+intent.AttemptID)
		cancelRead()
		if getErr == nil && attrStr(controlNow, "status") == OutboxStatusDone {
			return nil
		}
		// Do not strand a claiming row after a lost final response. The
		// target remains aborting as the execution fence; releasing only our
		// control claim lets this same intent retry the final transition.
		return releaseClaim(err)
	}
	return nil
}

func durableAbortMarkerMatches(row map[string]types.AttributeValue, intent DispatchIntent) bool {
	attempt := attrStr(row, "attemptId")
	target := attrStr(row, "targetAttemptId")
	if attempt != "" && attempt != intent.AttemptID {
		return false
	}
	if target != "" && target != intent.TargetAttemptID {
		return false
	}
	// The request timestamp is an additional fence for both current and
	// legacy markers. When both timestamps exist, a different request is newer
	// and must not be consumed by this abort.
	requested := attrStr(row, "requestedAt")
	if requested != "" && intent.CreatedAt != "" && requested != intent.CreatedAt {
		return false
	}
	// Rows written before marker identities were added remain consumable when
	// their legacy timestamp also agrees; once an identity is present it is
	// enforced in both directions.
	return true
}

func durableAbortMarkerGuard(kind string, row map[string]types.AttributeValue, found bool, intent DispatchIntent) durableWrite {
	if !found {
		condition, names, values := durablePutIfAbsent()
		return durableWrite{delete: true, kind: kind, condition: condition, names: names, values: values}
	}
	write := durableDeleteWrite(kind, row, true)
	if attempt := attrStr(row, "attemptId"); attempt != "" {
		write.condition += " AND #attempt = :attempt"
		if write.names == nil {
			write.names = map[string]string{}
		}
		if write.values == nil {
			write.values = map[string]types.AttributeValue{}
		}
		write.names["#attempt"] = "attemptId"
		write.values[":attempt"] = sAttr(intent.AttemptID)
	}
	if target := attrStr(row, "targetAttemptId"); target != "" {
		write.condition += " AND #target = :target"
		if write.names == nil {
			write.names = map[string]string{}
		}
		if write.values == nil {
			write.values = map[string]types.AttributeValue{}
		}
		write.names["#target"] = "targetAttemptId"
		write.values[":target"] = sAttr(intent.TargetAttemptID)
	}
	if requested := attrStr(row, "requestedAt"); requested != "" && intent.CreatedAt != "" {
		write.condition += " AND #requested = :requested"
		if write.names == nil {
			write.names = map[string]string{}
		}
		if write.values == nil {
			write.values = map[string]types.AttributeValue{}
		}
		write.names["#requested"] = "requestedAt"
		write.values[":requested"] = sAttr(intent.CreatedAt)
	}
	return write
}

func loadHostedSupervisorConfig() (FactoryConfig, map[string][]WorkflowStep, WorkflowResolver, ContextResolver, error) {
	if err := loadHostedRuntimeEnvironment(); err != nil {
		return FactoryConfig{}, nil, nil, nil, err
	}
	_, configPath, itemsPath, workflowsPath := hostedConfigPaths()
	hc, err := LoadFactoryConfig(configPath, itemsPath)
	if err != nil {
		return FactoryConfig{}, nil, nil, nil, err
	}
	if err := ValidateHostedEnvReferences(hc); err != nil {
		return FactoryConfig{}, nil, nil, nil, err
	}
	applyHostedEnvironment(&hc)
	if err := ValidateHostedConfig(hc); err != nil {
		return FactoryConfig{}, nil, nil, nil, err
	}
	if err := CheckFactoryEnvCollision(hc.Env); err != nil {
		return FactoryConfig{}, nil, nil, nil, fmt.Errorf("validating staged factory environment: %v", err)
	}
	items, err := LoadItemsWithWorkflowDefault(itemsPath, hc.DefaultWorkflow())
	if err != nil {
		return FactoryConfig{}, nil, nil, nil, fmt.Errorf("reading staged factory items: %v", err)
	}
	if err := ValidateHostedModelsWithRules(items, ModelRules{Default: hc.Model, IgnoresItemModels: hc.Dispatch == DispatchAgentcore}); err != nil {
		return FactoryConfig{}, nil, nil, nil, err
	}
	workflows, workflowResolver, err := LoadHostedWorkflows(workflowsPath, filepath.Dir(configPath))
	if err != nil {
		return FactoryConfig{}, nil, nil, nil, err
	}
	workflows, workflowResolver, err = ResolveWorkflowReferencesWithDefault(items, workflows, hc.DefaultWorkflow(), workflowResolver)
	if err != nil {
		return FactoryConfig{}, nil, nil, nil, fmt.Errorf("resolving staged factory workflows: %v", err)
	}
	if err := ValidateWorkflows(workflows); err != nil {
		return FactoryConfig{}, nil, nil, nil, fmt.Errorf("validating staged factory workflows: %v", err)
	}
	if err := CheckItemsWorkflows(items, workflows); err != nil {
		return FactoryConfig{}, nil, nil, nil, fmt.Errorf("validating staged factory items: %v", err)
	}
	contextRegistry, contextResolver, err := loadHostedContext(configPath, itemsPath)
	if err != nil {
		return FactoryConfig{}, nil, nil, nil, fmt.Errorf("loading staged factory context: %v", err)
	}
	if err := ValidateWorkflowContexts(workflows, contextRegistry); err != nil {
		return FactoryConfig{}, nil, nil, nil, fmt.Errorf("validating staged factory workflow context: %v", err)
	}
	return hc, workflows, workflowResolver, contextResolver, nil
}

// fargateTaskARNFromMetadata reads the task identity exposed by ECS's container
// metadata endpoint. It is called before the harness starts, so an abort can
// name the exact task even when the API and supervisor race.
func fargateTaskARNFromMetadata(ctx context.Context) (string, error) {
	uri := os.Getenv("ECS_CONTAINER_METADATA_URI_V4")
	if uri == "" {
		return "", fmt.Errorf("ECS_CONTAINER_METADATA_URI_V4 is not set")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(uri, "/")+"/task", nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ECS task metadata answered %s", resp.Status)
	}
	var body struct {
		TaskARN string `json:"TaskARN"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", err
	}
	if body.TaskARN == "" {
		return "", fmt.Errorf("ECS task metadata returned no TaskARN")
	}
	if !validECSTaskARN(body.TaskARN) {
		return "", fmt.Errorf("ECS task metadata returned an invalid ECS task ARN %q", body.TaskARN)
	}
	return body.TaskARN, nil
}
