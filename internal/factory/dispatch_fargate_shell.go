package factory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
)

const fargateLaunchDocumentKeyPrefix = "launches/"

var newFargateLaunchReader = newLogObjectsReadOnly
var newFargateLaunchWriter = func(ctx context.Context, bucket, prefix string) (logObjectStore, error) {
	return openLogObjects(ctx, bucket, prefix, false)
}

// newFargateShellSpec builds the credential-free supervisor document for a
// deterministic workflow step. The command lives in this document, not in a
// second command-line override. Foreground launches persist the complete
// document in S3; hosted launches resolve the same document from their durable
// intent inside the supervisor.
func newFargateShellSpec(hc FactoryConfig, item Item, attemptID, itemDir, workspaceDir, logPath, logKey, latestLogKey, logBucket, logPrefix string) fargateLaunchSpec {
	bin, args, wrapEnv := wrapCommand("/bin/sh", []string{"-c", item.Run}, hc)
	spec := fargateLaunchSpec{
		Version:          1,
		Kind:             fargateLaunchKindShell,
		ItemID:           item.ID,
		AttemptID:        attemptID,
		Harness:          "shell",
		Model:            item.Model,
		Prompt:           item.Prompt,
		Run:              item.Run,
		Context:          item.Context,
		ItemDir:          itemDir,
		WorkspaceDir:     workspaceDir,
		LogPath:          logPath,
		ContainerLogPath: "/tmp/spinloop-fargate-" + sanitizeNamespace(attemptID) + ".log",
		LogKey:           logKey,
		LatestLogKey:     latestLogKey,
		LogBucket:        logBucket,
		LogPrefix:        logPrefix,
		StateStore:       StateFile,
		Command:          append([]string{bin}, args...),
		Environment:      append(shellMetadataEnvironment(item, workspaceDir, "fargate"), wrapEnv...),
	}
	if logBucket == "" {
		spec.LogPrefix = ""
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
	return spec
}

// fargateShellEnvironment contains only the supervisor entrypoint, the small
// launch-document location and explicit non-secret step metadata. It never
// inherits the supervisor's AWS, provider, gateway or factory environment.
// The raw launch-document variable is cleared explicitly: a task definition
// must not be able to make this shell launch fall back to an older document.
func fargateShellEnvironment(spec fargateLaunchSpec) map[string]string {
	env := map[string]string{
		FargateSupervisorEnvVar:        "1",
		fargateLaunchEnv:               "",
		FargateIntentEnvVar:            "",
		FargateAttemptEnvVar:           "",
		fargateLaunchDocumentBucketEnv: "",
		fargateLaunchDocumentPrefixEnv: "",
		fargateLaunchDocumentKeyEnv:    "",
		"PWD":                          dockerWorkspaceRoot,
		"SPINLOOP_ITEM_ID":             spec.ItemID,
		"SPINLOOP_ATTEMPT_ID":          spec.AttemptID,
	}
	for _, pair := range spec.Environment {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		switch key {
		case "SPINLOOP_WORKFLOW", "SPINLOOP_STEP", "SPINLOOP_ITEM_ID",
			"SPINLOOP_WORKSPACE", "SPINLOOP_STEP_INDEX", "SPINLOOP_STEP_COUNT",
			"SPINLOOP_DISPATCH", "STARTUP", "SHUTDOWN":
			env[key] = value
		}
	}
	return env
}

func fargateShellDocumentEnvironment(spec fargateLaunchSpec, bucket, prefix, key string) map[string]string {
	env := fargateShellEnvironment(spec)
	env[fargateLaunchDocumentBucketEnv] = bucket
	env[fargateLaunchDocumentPrefixEnv] = prefix
	env[fargateLaunchDocumentKeyEnv] = key
	return env
}

// fargateLaunchDocumentDestination chooses an existing durable S3 destination.
// Logs are preferred because they already have a supervisor read/write contract;
// the workspace bucket is the required fallback for foreground Fargate runs
// which have no log bucket. The launch object lives beside, not inside, the
// workspace snapshot objects under items/.
func fargateLaunchDocumentDestination(spec fargateLaunchSpec) (bucket, prefix, key string, err error) {
	bucket, prefix = spec.LogBucket, spec.LogPrefix
	fallback := DefaultLogPrefix
	if bucket == "" && spec.WorkspaceStore == "s3" && spec.WorkspaceBucket != "" {
		bucket, prefix = spec.WorkspaceBucket, spec.WorkspacePrefix
		fallback = "workspaces"
	}
	if bucket == "" {
		return "", "", "", fmt.Errorf("the fargate shell launch needs a durable S3 destination: set state.logs-bucket or workspace.bucket")
	}
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return "", "", "", err
	}
	prefix, err = normalizeFactoryS3Prefix(prefix, fallback)
	if err != nil {
		return "", "", "", fmt.Errorf("the fargate launch document prefix is unsafe: %v", err)
	}
	key = fargateLaunchDocumentKeyPrefix + fargateRunToken(spec.AttemptID) + ".json"
	if err := validateFactoryS3Key(key); err != nil {
		return "", "", "", fmt.Errorf("the fargate launch document key is unsafe: %v", err)
	}
	return bucket, prefix, key, nil
}

// decodeFargateLaunchDocument rejects the pre-rename field before encoding/json
// can silently discard it. The launch document's provider config is a string,
// so the recursive JSON check cannot mistake instructions inside that config
// for a launch field.
func decodeFargateLaunchDocument(data []byte) (fargateLaunchSpec, error) {
	if err := rejectLegacyJSONInstructions(data, "fargate launch document", true); err != nil {
		return fargateLaunchSpec{}, err
	}
	var spec fargateLaunchSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fargateLaunchSpec{}, err
	}
	return spec, nil
}

// fargateLaunchDocumentFromEnvironment reads the durable document used by a
// foreground shell launch. The hosted pipe path is handled before this helper:
// it reads the full intent from DynamoDB instead of passing a second document.
func fargateLaunchDocumentFromEnvironment(ctx context.Context) (fargateLaunchSpec, bool, error) {
	bucket := os.Getenv(fargateLaunchDocumentBucketEnv)
	prefix := os.Getenv(fargateLaunchDocumentPrefixEnv)
	key := os.Getenv(fargateLaunchDocumentKeyEnv)
	if bucket == "" && prefix == "" && key == "" {
		return fargateLaunchSpec{}, false, nil
	}
	if bucket == "" || prefix == "" || key == "" {
		return fargateLaunchSpec{}, true, fmt.Errorf("the fargate launch document location is incomplete: set %s, %s and %s", fargateLaunchDocumentBucketEnv, fargateLaunchDocumentPrefixEnv, fargateLaunchDocumentKeyEnv)
	}
	if err := validateFactoryS3Bucket(bucket); err != nil {
		return fargateLaunchSpec{}, true, err
	}
	prefix, err := normalizeFactoryS3Prefix(prefix, "")
	if err != nil {
		return fargateLaunchSpec{}, true, fmt.Errorf("the fargate launch document prefix is unsafe: %v", err)
	}
	if err := validateFactoryS3Key(key); err != nil {
		return fargateLaunchSpec{}, true, fmt.Errorf("the fargate launch document key is unsafe: %v", err)
	}
	readCtx, cancel := context.WithTimeout(withAWSRegion(ctx, os.Getenv("SPINLOOP_FACTORY_REGION")), fargateAPITimeout)
	defer cancel()
	objects, err := newFargateLaunchReader(readCtx, bucket, prefix)
	if err != nil {
		return fargateLaunchSpec{}, true, fmt.Errorf("opening the durable fargate launch document: %v", err)
	}
	body, ok, err := objects.fetch(readCtx, key)
	if err != nil {
		return fargateLaunchSpec{}, true, fmt.Errorf("reading the durable fargate launch document: %v", err)
	}
	if !ok {
		return fargateLaunchSpec{}, true, fmt.Errorf("the durable fargate launch document %s is not present", key)
	}
	spec, err := decodeFargateLaunchDocument([]byte(body))
	if err != nil {
		return fargateLaunchSpec{}, true, fmt.Errorf("parsing the durable fargate launch document: %v", err)
	}
	if spec.ItemID == "" || spec.AttemptID == "" {
		return fargateLaunchSpec{}, true, fmt.Errorf("the durable fargate launch document has no complete item/attempt identity")
	}
	if itemID := os.Getenv("SPINLOOP_ITEM_ID"); itemID != "" && spec.ItemID != itemID {
		return fargateLaunchSpec{}, true, fmt.Errorf("the durable fargate launch document names item %q, not %q", spec.ItemID, itemID)
	}
	if attemptID := os.Getenv("SPINLOOP_ATTEMPT_ID"); attemptID != "" && spec.AttemptID != attemptID {
		return fargateLaunchSpec{}, true, fmt.Errorf("the durable fargate launch document names attempt %q, not %q", spec.AttemptID, attemptID)
	}
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return fargateLaunchSpec{}, true, err
	}
	return spec, true, nil
}

func fargateShellStartNote(item Item, attemptID string) string {
	note := fmt.Sprintf("fargate supervisor started (attempt %s)", attemptID)
	if item.Step != "" {
		note += fmt.Sprintf(", shell step %q (run command)", item.Step)
	} else {
		note += ", shell run command"
	}
	return noteLine(item.ID, note)
}

func (l *fargateLauncher) launchShell(item Item, logPath, attemptID string) (Child, string, error) {
	dir, err := resolveItemDir(l.dispatchConfig, item)
	if err != nil {
		return nil, "", err
	}
	itemDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", fmt.Errorf("resolving item %q's directory: %v", item.ID, err)
	}
	if attemptID == "" {
		attemptID, err = newFargateAttemptID()
		if err != nil {
			return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
		}
	}
	logBucket, logPrefix, err := l.logDestinationChecked()
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	spec := newFargateShellSpec(l.factoryConfig, item, attemptID, itemDir, dockerWorkspaceRoot, logPath, fargateLogKey(item.ID, logPath), "", logBucket, logPrefix)
	spec.LogGroup = l.config.LogGroup
	spec.StartNote = fargateShellStartNote(item, attemptID)
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	launchJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: encoding the fargate launch: %v", item.ID, err)
	}
	documentBucket, documentPrefix, documentKey, err := fargateLaunchDocumentDestination(spec)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	region := l.config.Region
	if region == "" && l.factoryConfig.Workspace != nil {
		region = l.factoryConfig.Workspace.Region
	}
	launchCtx, launchCancel := context.WithTimeout(withAWSRegion(context.Background(), region), fargateAPITimeout)
	launchObjects, launchErr := newFargateLaunchWriter(launchCtx, documentBucket, documentPrefix)
	launchCancel()
	if launchErr != nil {
		return nil, "", fmt.Errorf("item %q: opening the durable fargate launch store: %v", item.ID, launchErr)
	}
	writeCtx, writeCancel := context.WithTimeout(withAWSRegion(context.Background(), region), fargateAPITimeout)
	launchErr = launchObjects.put(writeCtx, documentKey, string(launchJSON))
	writeCancel()
	if launchErr != nil {
		return nil, "", fmt.Errorf("item %q: writing the durable fargate launch document: %v", item.ID, launchErr)
	}

	input, err := l.runTaskInput(spec, fargateShellDocumentEnvironment(spec, documentBucket, documentPrefix, documentKey))
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	// This is a defence-in-depth check for future supervisor overrides. The
	// script itself is not in Overrides; only the small durable location is.
	if data, merr := json.Marshal(input.Overrides); merr == nil && len(data) > fargateOverrideLimit {
		return nil, "", fmt.Errorf("item %q: the fargate launch configuration exceeds ECS's %d-character container-override limit; keep the supervisor's launch document in durable state instead of inlining it", item.ID, fargateOverrideLimit)
	}

	var logObjects logObjectStore
	if logBucket != "" {
		logCtx, logCancel := context.WithTimeout(context.Background(), fargateAPITimeout)
		logObjects, err = newFargateLogObjects(logCtx, logBucket, logPrefix)
		logCancel()
		if err != nil {
			return nil, "", fmt.Errorf("item %q: opening the durable fargate log store: %v", item.ID, err)
		}
	}
	clientCtx, clientCancel := context.WithTimeout(context.Background(), fargateAPITimeout)
	client, err := l.ecsClient(clientCtx)
	clientCancel()
	if err != nil {
		return nil, "", fmt.Errorf("item %q: %v", item.ID, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fargateRunTimeout)
	defer cancel()
	out, err := client.RunTask(ctx, input)
	if err != nil {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: %v", item.ID, err)
	}
	if out == nil {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: ECS returned no response", item.ID)
	}
	if len(out.Failures) > 0 {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: %s", item.ID, fargateFailures(out.Failures))
	}
	if len(out.Tasks) == 0 || aws.ToString(out.Tasks[0].TaskArn) == "" {
		return nil, "", fmt.Errorf("item %q: starting the fargate supervisor task: ECS returned no task ARN", item.ID)
	}
	taskARN := aws.ToString(out.Tasks[0].TaskArn)
	child := newFargateChild(client, l.config.Cluster, taskARN, item.ID, attemptID, "", logPath, l.config.ContainerName, fargatePollInterval)
	child.workspaceSessionSynced = spec.WorkspaceStore != "" && spec.WorkspaceStore != "local"
	child.logObjects = logObjects
	child.logKey = spec.LogKey
	child.remoteLog = logObjects != nil
	if err := writeFargateStartLog(logPath, spec.StartNote); err != nil {
		child.Kill()
		return nil, "", fmt.Errorf("item %q: keeping the fargate launch log: %w", item.ID, err)
	}
	return withItemLogCopy(wrapChild(child, l.factoryConfig), logPath, ItemLogFile(itemDir)), "", nil
}

// fargateShellSpecForIntent builds the hosted supervisor's shell document
// from the durable launch, without resolving a harness, gateway or provider.
func fargateShellSpecForIntent(hc FactoryConfig, item Item, intent DispatchIntent, workflowStep string) (fargateLaunchSpec, error) {
	itemRoot := os.Getenv(FargateItemRootEnv)
	if itemRoot == "" {
		itemRoot = dockerItemRoot
	}
	workspaceRoot := filepath.Join(itemRoot, "workspace")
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
	spec := newFargateShellSpec(hc, item, intent.AttemptID, itemRoot, workspaceRoot, "", logKey, latestLogKey, logBucket, logPrefix)
	spec.LogGroup = os.Getenv("SPINLOOP_FACTORY_LOG_GROUP")
	spec.StartNote = fargateShellStartNote(item, intent.AttemptID)
	if err := validateFargateLaunchSpec(&spec); err != nil {
		return fargateLaunchSpec{}, err
	}
	return spec, nil
}
