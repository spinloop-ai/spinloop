package factory

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	// HostedConfigDirEnv overrides the directory containing the staged
	// factory.yaml, work.yaml and workflows.yaml. The Lambda default is
	// /var/task/config.
	HostedConfigDirEnv = "SPINLOOP_FACTORY_CONFIG_DIR"
	// HostedConfigPathEnv and HostedItemsPathEnv name individual staged files.
	// The _PATH spellings are accepted as aliases for deployment tooling.
	HostedConfigPathEnv    = "SPINLOOP_FACTORY_CONFIG"
	HostedItemsPathEnv     = "SPINLOOP_FACTORY_ITEMS"
	HostedWorkflowsPathEnv = "SPINLOOP_FACTORY_WORKFLOWS"
	HostedContextPathEnv   = "SPINLOOP_FACTORY_CONTEXT"

	HostedTableEnv     = "SPINLOOP_FACTORY_TABLE"
	HostedNamespaceEnv = "SPINLOOP_FACTORY_NAMESPACE"
	HostedLogBucketEnv = "SPINLOOP_FACTORY_LOG_BUCKET"
	HostedLogPrefixEnv = "SPINLOOP_FACTORY_LOG_PREFIX"
	HostedDispatchEnv  = "SPINLOOP_FACTORY_DISPATCH"
	HostedWorkspaceEnv = "SPINLOOP_FACTORY_WORKSPACE_BUCKET"
	HostedModelEnv     = "SPINLOOP_FACTORY_MODEL"
	HostedBaseDirEnv   = "SPINLOOP_FACTORY_BASE_DIR"

	// Secret ARNs are non-secret references. The values are read only by the
	// hosted API/supervisor through their execution roles.
	HostedAPISecretARNEnv     = "SPINLOOP_FACTORY_API_TOKEN_SECRET_ARN"
	HostedRuntimeSecretARNEnv = "SPINLOOP_FACTORY_ENV_SECRET_ARN"
)

const defaultHostedConfigDir = "/var/task/config"

// NewHostedHandlerFromEnvironment is the Lambda entrypoint's constructor. It
// reads the staged factory configuration and items, applies the hosted
// environment's table/namespace/log settings, and returns an HTTP handler with
// no listener and no foreground namespace lease. The factory bearer token is
// mandatory; SPINLOOP_API_TOKEN is intentionally not a fallback because it
// belongs to another surface.
func NewHostedHandlerFromEnvironment() (http.Handler, error) {
	token := os.Getenv(TokenEnvVar)
	if token == "" {
		// A second, explicitly factory-scoped spelling is useful to deployers,
		// but the gateway's SPINLOOP_API_TOKEN is never accepted here.
		token = os.Getenv("SPINLOOP_FACTORY_API_TOKEN")
	}
	if token == "" {
		secretToken, err := hostedAPITokenFromSecret()
		if err != nil {
			return nil, err
		}
		token = secretToken
	}
	if token == "" {
		return nil, fmt.Errorf("hosted factory API requires %s, SPINLOOP_FACTORY_API_TOKEN, or %s with a non-empty bearer token", TokenEnvVar, HostedAPISecretARNEnv)
	}

	_, configPath, itemsPath, workflowsPath := hostedConfigPaths()

	hc, err := LoadFactoryConfig(configPath, itemsPath)
	if err != nil {
		return nil, fmt.Errorf("reading staged factory configuration %s: %v", configPath, err)
	}
	if hc.Path == "" {
		return nil, fmt.Errorf("hosted factory configuration %s does not exist; stage factory.yaml under /var/task/config or set %s", configPath, HostedConfigPathEnv)
	}
	// Validate the staged items before opening AWS clients. They are not
	// retained as an in-memory backlog: DynamoDB remains the source of every
	// subsequent list and mutation, including items added by other handlers.
	items, err := loadHostedItemsForEnvironment(itemsPath, hc.DefaultWorkflow())
	if err != nil {
		return nil, fmt.Errorf("reading staged factory items %s: %v", itemsPath, err)
	}
	workflows, workflowResolver, err := LoadHostedWorkflows(workflowsPath, filepath.Dir(configPath))
	if err != nil {
		return nil, fmt.Errorf("reading staged factory workflows: %v", err)
	}
	workflows, workflowResolver, err = ResolveWorkflowReferencesWithDefault(items, workflows, hc.DefaultWorkflow(), workflowResolver)
	if err != nil {
		return nil, fmt.Errorf("resolving staged factory workflows: %v", err)
	}
	if err := ValidateWorkflows(workflows); err != nil {
		return nil, fmt.Errorf("validating staged factory workflows: %v", err)
	}
	if err := CheckItemsWorkflows(items, workflows); err != nil {
		return nil, fmt.Errorf("validating staged factory items: %v", err)
	}
	contextRegistry, contextResolver, err := loadHostedContext(configPath, itemsPath)
	if err != nil {
		return nil, fmt.Errorf("loading staged factory context: %v", err)
	}
	if err := ValidateWorkflowContexts(workflows, contextRegistry); err != nil {
		return nil, fmt.Errorf("validating staged factory workflow context: %v", err)
	}

	// The API never launches a harness or consumes factory provider env
	// values. Staged {env:NAME} references belong to the supervisor's runtime
	// secret; requiring those variables here would make an otherwise valid API
	// cold start depend on a secret the API role does not hold. The hosted
	// overlay below resolves references it can see and omits the others.
	if err := CheckFactoryEnvCollision(hc.Env); err != nil {
		return nil, err
	}
	applyHostedEnvironment(&hc)
	var attemptCredentialProvider AttemptCredentialProvider
	if hc.Dispatch == DispatchAgentcore {
		// Bootstrap may intentionally have no runtime metadata yet. When the
		// record is present, use it for both destination fallback and attempt
		// credential derivation; admission fails closed if it is still absent.
		provider, _, err := configureHostedAgentcore(context.Background(), &hc, false)
		if err != nil {
			return nil, err
		}
		attemptCredentialProvider = provider
	}
	if err := ValidateHostedConfig(hc); err != nil {
		return nil, err
	}
	// Keep construction side-effect-free with respect to AWS. Normal
	// authenticated routes open the table and seed only missing staged rows.
	// Attempt credential checks use a separate read-only opener so an invalid
	// credential cannot probe-write or seed the backlog.
	openState := func(ctx context.Context, seed bool, evidence bool) (DurableState, error) {
		opts := DurableStateOptions{
			ModelRules: ModelRules{
				Default:           hc.Model,
				IgnoresItemModels: hc.Dispatch == DispatchAgentcore,
			},
			Workflows:                 workflows,
			WorkflowResolver:          workflowResolver,
			ContextResolver:           contextResolver,
			DefaultWorkflow:           hc.DefaultWorkflow(),
			BaseDir:                   hc.BaseDir,
			Log:                       slog.Default(),
			Dispatch:                  hc.Dispatch,
			FactoryAPIURL:             hc.DispatchAgentcoreFactoryAPIURL,
			AttemptCredentialProvider: attemptCredentialProvider,
		}
		if hc.Workspace != nil {
			opts.WorkspaceBucket = hc.Workspace.Bucket
			opts.WorkspacePrefix = hc.Workspace.Prefix
		}
		if !seed && !evidence {
			state, err := openDurableStateReadOnly(ctx, hc.State, opts)
			if err != nil {
				return nil, fmt.Errorf("opening hosted factory state read-only: %v", err)
			}
			return state, nil
		}
		state, err := OpenDurableState(ctx, hc.State, opts)
		if err != nil {
			return nil, fmt.Errorf("opening hosted factory durable state: %v", err)
		}
		if seed {
			if err := state.EnsureBacklog(ctx, items); err != nil {
				return nil, fmt.Errorf("seeding the staged factory backlog: %v", err)
			}
		}
		return state, nil
	}
	return newLazyHostedHandler(token, func(ctx context.Context) (DurableState, error) {
		return openState(ctx, true, false)
	}, slog.Default()).withAttemptStateFactory(func(ctx context.Context) (DurableState, error) {
		return openState(ctx, false, false)
	}).withRecoveryStateFactory(func(ctx context.Context) (DurableState, error) {
		return openState(ctx, false, true)
	}), nil
}

// loadHostedItemsForEnvironment treats an absent staged items file as an empty
// backlog for infrastructure-only hosted construction. Malformed files still
// fail validation; deploy-time callers retain the strict missing-file behavior.
func loadHostedItemsForEnvironment(path, defaultWorkflow string) ([]Item, error) {
	items, err := LoadItemsWithWorkflowDefault(path, defaultWorkflow)
	if os.IsNotExist(err) {
		return []Item{}, nil
	}
	return items, err
}

// hostedConfigPaths is the single staged-config resolver shared by the API
// and the Fargate supervisor. Individual path overrides are useful for local
// integration tests and do not change the Lambda default layout.
func hostedConfigPaths() (configDir, configPath, itemsPath, workflowsPath string) {
	configDir = firstHostedEnv(HostedConfigDirEnv)
	if configDir == "" {
		configDir = defaultHostedConfigDir
	}
	configPath = firstHostedEnv(HostedConfigPathEnv, "SPINLOOP_FACTORY_CONFIG_PATH")
	if configPath == "" {
		configPath = filepath.Join(configDir, "factory.yaml")
	}
	itemsPath = firstHostedEnv(HostedItemsPathEnv, "SPINLOOP_FACTORY_ITEMS_PATH")
	if itemsPath == "" {
		itemsPath = filepath.Join(filepath.Dir(configPath), "work.yaml")
	}
	workflowsPath = firstHostedEnv(HostedWorkflowsPathEnv, "SPINLOOP_FACTORY_WORKFLOWS_PATH")
	return configDir, configPath, itemsPath, workflowsPath
}

func hostedContextPath(configPath string) string {
	if path := firstHostedEnv(HostedContextPathEnv, "SPINLOOP_FACTORY_CONTEXT_PATH"); path != "" {
		return path
	}
	return filepath.Join(filepath.Dir(configPath), "context.yaml")
}

func firstHostedEnv(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}

// ValidateHostedEnvReferences refuses a staged {env:NAME} reference whose
// value is absent. Silently deleting it would let an ambient credential be
// inherited instead of making the deployment's missing input explicit.
func ValidateHostedEnvReferences(hc FactoryConfig) error {
	for name, value := range hc.Env {
		if !strings.HasPrefix(value, "{env:") || !strings.HasSuffix(value, "}") {
			continue
		}
		reference := value[len("{env:") : len(value)-1]
		if reference == "" {
			return fmt.Errorf("factory.yaml env %q has an empty environment reference", name)
		}
		if _, ok := os.LookupEnv(reference); !ok {
			return fmt.Errorf("factory.yaml env %q references %s, which is not set in the hosted runtime", name, reference)
		}
	}
	return nil
}

// applyHostedEnvironment overlays only hosted runtime settings. It does not
// write factory.yaml or turn a foreground configuration into a hosted one
// implicitly: ValidateHostedConfig still requires the complete hosted shape.
func applyHostedEnvironment(hc *FactoryConfig) {
	table := os.Getenv(HostedTableEnv)
	namespace := os.Getenv(HostedNamespaceEnv)
	logBucket := os.Getenv(HostedLogBucketEnv)
	logPrefix := os.Getenv(HostedLogPrefixEnv)
	if table != "" || namespace != "" || logBucket != "" || logPrefix != "" {
		if hc.State == nil {
			hc.State = &StateConfig{}
		}
		hc.State.Store = StateDynamoDB
		if table != "" {
			hc.State.Table = table
		}
		if namespace != "" {
			hc.State.Namespace = namespace
		}
		if logBucket != "" {
			hc.State.LogsBucket = logBucket
		}
		if logPrefix != "" {
			hc.State.LogsPrefix = logPrefix
		}
	}
	if dispatch := os.Getenv(HostedDispatchEnv); dispatch != "" {
		hc.Dispatch = dispatch
	}
	if bucket := os.Getenv(HostedWorkspaceEnv); bucket != "" {
		if hc.Workspace == nil {
			hc.Workspace = &WorkspaceConfig{}
		}
		hc.Workspace.Store = "s3"
		hc.Workspace.Bucket = bucket
	} else if store := os.Getenv("SPINLOOP_FACTORY_WORKSPACE_STORE"); store != "" {
		if hc.Workspace == nil {
			hc.Workspace = &WorkspaceConfig{}
		}
		hc.Workspace.Store = store
	}
	if model := os.Getenv(HostedModelEnv); model != "" {
		hc.Model = model
	}
	if baseDir := os.Getenv(HostedBaseDirEnv); baseDir != "" {
		hc.BaseDir = baseDir
	}
	if prefix := os.Getenv("SPINLOOP_FACTORY_WORKSPACE_PREFIX"); prefix != "" {
		if hc.Workspace == nil {
			hc.Workspace = &WorkspaceConfig{}
		}
		hc.Workspace.Prefix = prefix
	}
	resolveHostedEnvReferences(hc)
}

// resolveHostedEnvReferences turns the staging format's {env:NAME}
// placeholders back into the values present in the runtime. If a value is not
// present, the entry is omitted so the harness inherits the task environment
// rather than receiving a literal placeholder.
func resolveHostedEnvReferences(hc *FactoryConfig) {
	for name, value := range hc.Env {
		if !strings.HasPrefix(value, "{env:") || !strings.HasSuffix(value, "}") {
			continue
		}
		reference := value[len("{env:") : len(value)-1]
		if actual, ok := os.LookupEnv(reference); ok {
			hc.Env[name] = actual
		} else {
			delete(hc.Env, name)
		}
	}
}
