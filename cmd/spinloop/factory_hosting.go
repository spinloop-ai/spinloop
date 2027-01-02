package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/factorycontext"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/runtime"
	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
	"github.com/spinloop-ai/spinloop/internal/workspace"
	"github.com/spinloop-ai/spinloop/internal/yamlutil"
	"gopkg.in/yaml.v3"
)

// factoryStackName is the one CloudFormation stack owned by the hosted
// factory commands. The stack owns the API, its Function URL, the Fargate
// runtime and the shared-state resources; destroy removes that stack only.
const factoryStackName = "cloud-vm-llm-factory"
const factoryDefaultPipeName = "cloud-vm-llm-factory-dispatch"
const factoryAPIFunctionLogicalMarker = "FactoryApiFn"

// The CDK context keys used by factory deploy. They are deliberately names
// and addresses, never token values. The remote stack reads the staged
// configuration from factoryAsset for the rest of the runtime contract.
const (
	factoryAssetContext               = "factoryAsset"
	factoryTableContext               = "factoryTableName"
	factoryNamespaceContext           = "factoryNamespace"
	factoryLogBucketContext           = "factoryLogBucketName"
	factoryLogPrefixContext           = "factoryLogPrefix"
	factoryWorkspaceBucketContext     = "factoryWorkspaceBucket"
	factoryWorkspacePrefixContext     = "factoryWorkspacePrefix"
	factoryGatewayContext             = "factoryGatewayUrl"
	factoryDispatchContext            = "factoryDispatch"
	factoryRuntimeArnContext          = "factoryRuntimeArn"
	factoryRuntimeQualifierContext    = "factoryRuntimeQualifier"
	factoryRuntimeRegionContext       = "factoryRuntimeRegion"
	factoryRuntimeTargetContext       = "factoryRuntimeTarget"
	factoryDispatcherAPISecretContext = "factoryApiSecretArn"
	factoryDispatcherAPIURLContext    = "factoryApiUrl"
	factorySupervisorImageContext     = "factorySupervisorImage"
	factorySupervisorAssetContext     = "factorySupervisorAsset"
	factoryTableExistingContext       = "factoryTableExisting"
	factoryTableStreamContext         = "factoryTableStreamArn"
	factoryLogBucketExistingContext   = "factoryLogBucketExisting"
	factoryAPISecretARNContext        = "factoryApiTokenSecretArn"
	factoryRuntimeSecretARNContext    = "factoryRuntimeEnvironmentSecretArn"
	factoryVPCContext                 = "factoryVpcId"
	factoryPrivateSubnetContext       = "factoryPrivateSubnetIds"
	factoryPrivateAZContext           = "factoryPrivateSubnetAZs"
	factoryDefaultWorkspacePrefix     = "workspaces"
	factoryDefaultLogPrefix           = factory.DefaultLogPrefix
	factoryStagedConfigDir            = "config"
	factoryStagedItemsName            = "work.yaml"
	factoryStagedWorkflowsName        = "workflows.yaml"
	factoryStagedContextName          = "context.yaml"
	factoryStagedMetadataName         = "metadata.json"
	factoryStagedConfigName           = "factory.yaml"
	factoryStagedRuntimeMetadata      = "agentcore/spinloop-runtime.json"
	factoryStagedBinaryName           = "bootstrap"
	factoryStagedZipName              = "factory.zip"
	factoryFunctionURLOutputKeys      = "FactoryUrl,FactoryURL,FactoryFunctionUrl,FactoryFunctionURL,FactoryApiUrl,FactoryAPIUrl,FunctionUrl,FunctionURL,ApiUrl,APIUrl"
)

// factoryDeployOptions is the complete input to the deploy body. Token fields
// are used only to populate the CDK process environment; they are never
// included in the plan, the staged files or a CDK argument.
type factoryDeployOptions struct {
	ConfigPath       string
	ItemsPath        string
	WorkflowsPath    string
	Ref              string
	Dir              string
	Region           string
	VPCID            string
	PrivateSubnetIDs string
	PrivateSubnetAZs string
	DryRun           bool
	AssumeYes        bool
	PackageManager   string
	// SupervisorImage optionally names an existing registry image. Where it is
	// empty, deploy stages a supervisor image context from the API binary.
	SupervisorImage string
	Adoption        factoryResourceAdoption
	AdoptionKnown   bool
	AdoptExisting   bool
	Secrets         cloud.FactorySecretArns

	APIToken     string
	Gateway      string
	GatewayToken string
	TokenEnv     string
	FleetPath    string
	Dispatch     string
	// Bootstrap is set internally by runFactoryBootstrap. It relaxes item and
	// harness requirements without relaxing hosted state/workspace validation.
	Bootstrap bool
	// deferWorkflowResolution keeps dry-run and declined plans from fetching
	// repository workflows. The real deploy resolves after confirmation.
	deferWorkflowResolution bool

	// Custom Runtime V2 flags are accepted by factory deploy so one command can
	// deploy the runtime and the hosted dispatcher. The dispatch-agentcore-*
	// spellings mirror factory.yaml and the foreground factory flags.
	Project         string
	Name            string
	DispatchProject string
	DispatchRuntime string
	Target          string
	Model           string
	Prompt          string
	PromptSet       bool
	FactoryAPIURL   string
	GatewayTokenEnv string
	MaxIterations   int
	MaxTokens       int
	TimeoutSeconds  int
}

// factoryResourceAdoption records live create-versus-import decisions. Only
// names and the table stream ARN cross into CDK context; credentials never do.
type factoryResourceAdoption struct {
	TableExisting     bool
	TableStreamARN    string
	LogBucketExisting bool
}

type factoryStatusOptions struct {
	ConfigPath      string
	ItemsPath       string
	Region          string
	FleetPath       string
	Project         string
	Name            string
	DispatchProject string
	DispatchRuntime string
	Target          string
	Verbose         bool
}

type factoryDestroyOptions struct {
	ConfigPath     string
	ItemsPath      string
	Ref            string
	Dir            string
	Region         string
	DryRun         bool
	AssumeYes      bool
	PackageManager string
}

// factoryHostingInput is the validated, resolved set of files a deploy stages.
type factoryHostingInput struct {
	Config          factory.FactoryConfig
	ConfigPath      string
	ItemsPath       string
	Items           []factory.Item
	ItemsExists     bool
	WorkflowsPath   string
	Workflows       map[string][]factory.WorkflowStep
	WorkflowsExists bool
	// ResolvedWorkflows contains only qualified repository definitions captured
	// during deploy. It is staged separately from the authored local YAML.
	ResolvedWorkflows       map[string][]factory.WorkflowStep
	ResolvedWorkflowsExists bool
	ContextPath             string
	ContextExists           bool
	ContextRegistry         factorycontext.Registry
	// RuntimeDeployment is nil during bootstrap and for Fargate. AgentCore deploy
	// fills it only after the existing runtime flow records its metadata.
	RuntimeDeployment *runtime.Deployment
	// RuntimeMetadataPath identifies an existing record which must be checked
	// before a redeploy can reach the runtime phase.
	RuntimeMetadataPath string
}

// factoryStateDetails contains only non-secret addressing information. It is
// used for plans, output and status; no environment map is carried here.
type factoryStateDetails struct {
	Table           string
	Namespace       string
	LogBucket       string
	LogPrefix       string
	WorkspaceBucket string
	WorkspacePrefix string
}

// factoryFunctionInfo is the live Lambda diagnostic surface needed by status.
// Environment is deliberately absent: Lambda environment values can contain
// tokens and must never be printed by a status command.
type factoryFunctionInfo struct {
	Name             string
	Runtime          string
	MemoryMB         int32
	TimeoutSeconds   int32
	LogGroup         string
	VpcID            string
	SubnetIDs        []string
	SecurityGroupIDs []string
	// State contains only allowlisted, non-secret runtime addresses read from
	// the function configuration. Credentials and tokens are never copied.
	State factoryStateDetails
}

type factoryHostingMode int

const (
	factoryHostingDeploy factoryHostingMode = iota
	factoryHostingBootstrap
)

// The wrappers keep the existing gateway/bootstrap seams useful to factory
// tests while also giving this command its own injectable surface. A test can
// replace either the factory seam or the shared seam it delegates to.
var (
	factoryRunStepFn stepRunner = func(ctx context.Context, name string, argv []string, workDir string, env []string) error {
		return runStep(ctx, name, argv, workDir, env)
	}
	factoryDownloadFn = func(ctx context.Context, ref, dir string) error {
		return downloadFn(ctx, ref, dir)
	}
	factoryAccountFn = func(ctx context.Context, cfg aws.Config) (string, error) {
		return accountFn(ctx, cfg)
	}
	factoryStackDeployedFn = func(ctx context.Context, cfg aws.Config, stack string) (bool, error) {
		return stackDeployedFn(ctx, cfg, stack)
	}
	factoryPreflightFn = func(name string, pinned bool) (packageManager, error) {
		return preflightFn(name, pinned)
	}
	factoryOutputsFn = func(ctx context.Context, cfg aws.Config, stack string) (map[string]string, error) {
		return outputsFn(ctx, cfg, stack)
	}
	factoryStackInfoFn = func(ctx context.Context, cfg aws.Config, stack string) (cloud.StackInfo, error) {
		return stackInfoFn(ctx, cfg, stack)
	}
	factoryDownloadBinaryFn = func(ctx context.Context, ref, dest string) error {
		return downloadBinaryFn(ctx, ref, dest)
	}
	factoryBuildBinaryFn = func(ctx context.Context, repoDir, dest string) error {
		return buildBinaryFn(ctx, repoDir, dest)
	}
	factoryLoadCredsFn = func(ctx context.Context, region string) (aws.Config, error) {
		return loadCreds(ctx, region)
	}
	factoryFunctionInfoFn         = readFactoryFunctionInfo
	factoryInspectTableFn         = cloud.InspectFactoryTable
	factoryInspectBucketFn        = cloud.InspectFactoryBucket
	factoryValidateAdoptionFn     = cloud.ValidateFactoryAdoption
	factoryVerifyWorkspaceFn      = verifyWorkspaceStore
	factoryVerifyLogBucketFn      = factory.VerifyHostedLogBucket
	factoryCheckDockerFn          = factory.CheckDockerReachable
	factoryStageContextAssetsFn   = factory.StageContextAssets
	factoryResolveWorkflowsFn     = factory.ResolveWorkflowReferencesWithDefault
	factoryEnsureSecretsFn        = cloud.EnsureFactorySecrets
	factoryDeleteSecretsFn        = cloud.DeleteFactorySecrets
	factoryDeleteSecretsCreatedFn = cloud.DeleteFactorySecretsCreated
	factoryDisablePipeFn          = cloud.DisableFactoryPipe
	factoryDrainTasksFn           = cloud.DrainFactoryTasks
	factoryDrainAgentcoreFn       = drainFactoryAgentcore
	factoryClearAgentcoreDrainFn  = factory.ClearAgentcoreDrainMarker
	// Combined AgentCore deploy keeps the existing runtime implementation behind
	// a seam so ordering and validation tests remain hermetic.
	runFactoryRuntimeDeployFn = runRuntimeDeploy
	// Hosted diagnostics are separate from the custom runtime diagnostics so
	// factory status can report both without sharing credentials or output.
	runFactoryHostedStatusFn = runFactoryHostedStatus
)

// factoryDeployCmd deploys the hosted factory and, for agentcore, its custom
// Runtime V2 agent. Bootstrap remains a separate infrastructure phase.
func factoryDeployCmd() *cobra.Command {
	opts := factoryDeployOptions{ItemsPath: "./work.yaml"}
	c := &cobra.Command{
		Use:   "deploy",
		Short: "deploy the hosted factory and its selected runtime",
		Long: `deploys the hosted factory API and the dispatch compute selected by
factory.yaml. With dispatch: fargate it stages the ECS supervisor as before.
With dispatch: agentcore it requires a bootstrapped factory API, deploys the
custom Node.js 22 TypeScript Strands Runtime V2 agent using that Function URL,
and stages its non-secret metadata for the dispatcher. The plan is shown before
anything is built or changed; --dry-run changes nothing and --yes skips
confirmation.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			if !c.Flags().Changed("fleet") {
				opts.FleetPath = resolvedFleetFile()
			}
			opts.PromptSet = c.Flags().Changed("prompt")
			return runFactoryDeploy(opts)
		},
	}
	registerFactoryHostingFlags(c, &opts, true)
	return c
}

// factoryBootstrapCmd provisions only the hosted infrastructure. It deliberately
// does not resolve or require agentcore/spinloop-runtime.json.
func factoryBootstrapCmd() *cobra.Command {
	opts := factoryDeployOptions{ItemsPath: "./work.yaml"}
	c := &cobra.Command{
		Use:   "bootstrap",
		Short: "provision the hosted factory infrastructure",
		Long: `provisions the hosted factory API, durable DynamoDB/S3 state and the
 dispatcher selected by factory.yaml. With dispatch: agentcore no custom runtime
metadata, project deployment or runtime invocation is required. The plan is
shown before anything is changed; --dry-run changes nothing and --yes skips
confirmation. The completed command prints the API Function URL for the next
factory deploy.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			if !c.Flags().Changed("fleet") {
				opts.FleetPath = resolvedFleetFile()
			}
			return runFactoryBootstrap(opts)
		},
	}
	registerFactoryHostingFlags(c, &opts, false)
	registerFactoryRuntimeSelectorFlags(c, &opts)
	return c
}

// registerFactoryRuntimeSelectorFlags adds optional selectors used to find an
// existing runtime record during bootstrap. They are never required for a fresh
// infrastructure-only bootstrap.
func registerFactoryRuntimeSelectorFlags(c *cobra.Command, opts *factoryDeployOptions) {
	fs := c.Flags()
	fs.StringVar(&opts.Project, "project", "", "optional AgentCore project whose existing runtime record should be preserved")
	fs.StringVar(&opts.Name, "name", "", "optional custom runtime name for the existing record")
	fs.StringVar(&opts.DispatchProject, "dispatch-agentcore-project", "", "optional AgentCore project for agentcore bootstrap")
	fs.StringVar(&opts.DispatchRuntime, "dispatch-agentcore-runtime", "", "optional custom Runtime V2 name for agentcore bootstrap")
	fs.StringVar(&opts.Target, "target", "", "optional AgentCore deployment target for identity validation")
	compRegister(c, "project", compFiles)
	compRegister(c, "dispatch-agentcore-project", compFiles)
}

// registerFactoryHostingFlags registers the shared infrastructure flags and,
// for deploy, the custom Runtime V2 flags. Token values are never flag defaults
// or staged data.
func registerFactoryHostingFlags(c *cobra.Command, opts *factoryDeployOptions, runtimeDeploy bool) {
	fs := c.Flags()
	fs.StringVar(&opts.ConfigPath, "factory-config", "", "the hosted factory.yaml (default: factory.yaml beside the items file)")
	fs.StringVar(&opts.ItemsPath, "items", "./work.yaml", "the work items file to stage")
	fs.StringVar(&opts.WorkflowsPath, "workflows", "", "the workflows.yaml to stage (default: beside factory.yaml)")
	fs.StringVar(&opts.Dispatch, "dispatch", "", "override factory.yaml's dispatch backend: fargate or agentcore")
	fs.StringVarP(&opts.FleetPath, "fleet", "f", "", "optional fleet file supplying the gateway address and token variable")
	fs.StringVar(&opts.Gateway, "gateway", "", "the fleet gateway address (overrides the fleet file)")
	fs.StringVar(&opts.TokenEnv, "token-env", "", "the environment variable holding the gateway token (default: the fleet section or OPENAI_API_KEY)")
	fs.StringVar(&opts.APIToken, "api-token", "", "the factory API bearer token (default: SPINLOOP_WORK_API_TOKEN; never staged)")
	fs.StringVar(&opts.GatewayToken, "gateway-token", "", "the gateway bearer token (default: the variable named by --token-env; never staged)")
	fs.StringVar(&opts.Ref, "ref", "", "git ref of remote/ and, for agentcore, harness/ to download (default: matches this binary)")
	fs.StringVar(&opts.Dir, "dir", "", "where to place the downloaded remote/ sources")
	fs.StringVar(&opts.Region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.BoolVarP(&opts.DryRun, "dry-run", "n", false, "print the plan and exit without doing anything")
	fs.BoolVarP(&opts.AssumeYes, "yes", "y", false, "skip the confirmation prompt")
	fs.StringVar(&opts.PackageManager, "package-manager", "", "package manager to use: pnpm or npm (default: auto-detect, preferring pnpm)")
	fs.StringVar(&opts.SupervisorImage, "supervisor-image", "", "existing ECS supervisor image (default: stage one from this binary and the agent image)")
	fs.BoolVar(&opts.AdoptExisting, "adopt-existing", false, "explicitly adopt compatible pre-existing table/log-bucket resources on a fresh deploy")
	if runtimeDeploy {
		fs.StringVar(&opts.Project, "project", "", "the existing AgentCore project; factory.yaml's dispatch-agentcore-project where not given")
		fs.StringVar(&opts.Name, "name", "", "the custom runtime name; factory.yaml's dispatch-agentcore-runtime where not given")
		fs.StringVar(&opts.DispatchProject, "dispatch-agentcore-project", "", "the AgentCore project for agentcore dispatch and deployment")
		fs.StringVar(&opts.DispatchRuntime, "dispatch-agentcore-runtime", "", "the custom Runtime V2 name for agentcore dispatch and deployment")
		fs.StringVar(&opts.Target, "target", "", "the AgentCore deployment target")
		fs.StringVar(&opts.Model, "model", "", "the model alias the custom runtime asks the gateway for")
		fs.StringVar(&opts.Prompt, "prompt", "", "the custom agent's system prompt")
		fs.StringVar(&opts.FactoryAPIURL, "factory-api-url", "", "the factory completion API address; agentcore deploy uses the bootstrapped Function URL")
		fs.StringVar(&opts.GatewayTokenEnv, "gateway-token-env", "", "environment variable holding the gateway token; never the token itself")
		fs.IntVar(&opts.MaxIterations, "max-iterations", 0, "max agent loop iterations per invocation")
		fs.IntVar(&opts.MaxTokens, "max-tokens", 0, "max output tokens per invocation")
		fs.IntVar(&opts.TimeoutSeconds, "timeout-seconds", 0, "max duration in seconds per invocation")
	}
	fs.SetInterspersed(false)
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "items", compFiles)
	compRegister(c, "workflows", compFiles)
	compRegister(c, "fleet", compFiles)
	compRegister(c, "dir", compFiles)
	if runtimeDeploy {
		compRegister(c, "project", compFiles)
		compRegister(c, "dispatch-agentcore-project", compFiles)
	}
	compRegister(c, "dispatch", compDispatchBackends)
}

// factoryStatusCmd reads hosted diagnostics and, when configured, the custom
// runtime's live and local facts. It never resolves or prints bearer tokens.
func factoryStatusCmd() *cobra.Command {
	opts := factoryStatusOptions{ItemsPath: "./work.yaml"}
	c := &cobra.Command{
		Use:   "status",
		Short: "print hosted factory and custom runtime diagnostics",
		Long: `prints the hosted factory's Function URL, stack state, Lambda and
log-group diagnostics, and the DynamoDB table, namespace and S3 log bucket.
For an agentcore configuration it also prints the custom runtime project, name,
target, region, live state, ARN, model and endpoint. Live reads fall back to
non-secret local runtime facts with the reason noted. No token or secret value
is printed.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			if !c.Flags().Changed("fleet") {
				opts.FleetPath = resolvedFleetFile()
			}
			return runFactoryStatus(opts)
		},
	}
	fs := c.Flags()
	fs.StringVar(&opts.ConfigPath, "factory-config", "", "the factory.yaml to use for state and runtime addresses not reported by the stack")
	fs.StringVar(&opts.ItemsPath, "items", "./work.yaml", "the items file beside which factory.yaml is found by default")
	fs.StringVarP(&opts.FleetPath, "fleet", "f", "", fleetFileUsage)
	fs.StringVar(&opts.Region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.StringVar(&opts.Project, "project", "", "the AgentCore project to report on; factory.yaml's dispatch-agentcore-project where not given")
	fs.StringVar(&opts.Name, "name", "", "the custom runtime to report on; factory.yaml's dispatch-agentcore-runtime where not given")
	fs.StringVar(&opts.DispatchProject, "dispatch-agentcore-project", "", "the AgentCore project for agentcore status")
	fs.StringVar(&opts.DispatchRuntime, "dispatch-agentcore-runtime", "", "the custom Runtime V2 name for agentcore status")
	fs.StringVar(&opts.Target, "target", "", "the AgentCore deployment target")
	fs.BoolVarP(&opts.Verbose, "verbose", "v", false, "print more detailed diagnostic information")
	fs.SetInterspersed(false)
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "items", compFiles)
	compRegister(c, "fleet", compFiles)
	compRegister(c, "project", compFiles)
	compRegister(c, "dispatch-agentcore-project", compFiles)
	return c
}

// factoryDestroyCmd removes only the hosted compute stack. Durable state is
// explicitly retained and named in the plan and the completion message.
func factoryDestroyCmd() *cobra.Command {
	opts := factoryDestroyOptions{ItemsPath: "./work.yaml"}
	c := &cobra.Command{
		Use:   "destroy",
		Short: "remove hosted factory compute and retain durable state",
		Long: `removes cloud-vm-llm-factory — the API Lambda, Function URL,
selected dispatch runtime, pipe and other hosted compute — and nothing else.
The DynamoDB table (including backlog, records and abort asks) and the S3 log
bucket (including kept logs) are retained for a later deploy.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runFactoryDestroy(opts)
		},
	}
	fs := c.Flags()
	fs.StringVar(&opts.ConfigPath, "factory-config", "", "the factory.yaml naming the retained table and log bucket")
	fs.StringVar(&opts.ItemsPath, "items", "./work.yaml", "the items file beside which factory.yaml is found by default")
	fs.StringVar(&opts.Ref, "ref", "", "git ref of remote/ to download (default: matches this binary)")
	fs.StringVar(&opts.Dir, "dir", "", "where to find the downloaded remote/ sources")
	fs.StringVar(&opts.Region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.BoolVarP(&opts.DryRun, "dry-run", "n", false, "print the plan and exit without doing anything")
	fs.BoolVarP(&opts.AssumeYes, "yes", "y", false, "skip the confirmation prompt")
	fs.StringVar(&opts.PackageManager, "package-manager", "", "package manager to use: pnpm or npm (default: auto-detect, preferring pnpm)")
	fs.SetInterspersed(false)
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "items", compFiles)
	compRegister(c, "dir", compFiles)
	return c
}

// runFactoryDeploy is the body of `spinloop factory deploy`.
func runFactoryDeploy(opts factoryDeployOptions) error {
	if err := validateFactoryProjectHint(opts); err != nil {
		return err
	}
	return runFactoryHosting(opts, factoryHostingDeploy)
}

// runFactoryBootstrap is the body of `spinloop factory bootstrap`.
func runFactoryBootstrap(opts factoryDeployOptions) error {
	opts.Bootstrap = true
	return runFactoryHosting(opts, factoryHostingBootstrap)
}

// runFactoryHosting shares the validated plan, confirmation and CDK path between
// bootstrap and deploy. AgentCore deploy adds its runtime phase only after the
// bootstrapped Function URL has been read; bootstrap never enters that phase.
func runFactoryHosting(opts factoryDeployOptions, mode factoryHostingMode) (retErr error) {
	if mode == factoryHostingBootstrap {
		opts.Bootstrap = true
	}
	opts.deferWorkflowResolution = true
	in, err := loadFactoryDeployInput(opts)
	if err != nil {
		return err
	}
	backend := in.Config.Dispatch
	agentcore := backend == "agentcore"
	// Infrastructure-only AgentCore bootstrap does not consume the Fargate
	// gateway credential. Resolve any supplied gateway permissively, while the
	// real deploy path below retains the strict runtime credential checks.
	gatewayOpts := opts
	if agentcore && mode == factoryHostingBootstrap {
		gatewayOpts.DryRun = true
	}
	gatewayURL, gatewayTokenEnv, gatewayToken, err := resolveFactoryGatewayForConfig(gatewayOpts, in.Config)
	if err != nil {
		return err
	}
	opts.TokenEnv = gatewayTokenEnv
	apiToken := opts.APIToken
	if apiToken == "" {
		apiToken = os.Getenv(factory.TokenEnvVar)
	}
	if apiToken == "" {
		return fmt.Errorf("the hosted factory needs its API bearer token — pass --api-token <value> or set %s in the environment", factory.TokenEnvVar)
	}
	pmName, pmPinned, err := resolvePackageManagerName(opts.PackageManager)
	if err != nil {
		return err
	}
	loc, err := resolveSourceLocation(opts.Ref, opts.Dir)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	resolvedRegion := resolveRegion(opts.Region)
	// The stack's DynamoDB table lives in the stack region. Keep that region
	// explicit for AgentCore instead of letting a cross-region runtime record
	// silently redirect durable state to a different table region.
	if agentcore && in.Config.State != nil {
		if in.Config.State.Region != "" && in.Config.State.Region != resolvedRegion {
			return fmt.Errorf("the hosted state region %q does not match the factory stack region %q; deploy the factory stack in the runtime region", in.Config.State.Region, resolvedRegion)
		}
		in.Config.State.Region = resolvedRegion
	}

	account := "unknown"
	deployed := false
	var factoryOutputs map[string]string
	cfgAWS, credsErr := factoryLoadCredsFn(ctx, resolvedRegion)
	if credsErr == nil {
		if acct, err := factoryAccountFn(ctx, cfgAWS); err != nil {
			if !opts.DryRun {
				return fmt.Errorf("reading the AWS account for the factory plan: %w", err)
			}
		} else {
			account = acct
		}
		dep, err := factoryStackDeployedFn(ctx, cfgAWS, factoryStackName)
		if err != nil {
			if !opts.DryRun {
				return fmt.Errorf("checking the existing factory stack: %w", err)
			}
		} else {
			deployed = dep
			if deployed {
				factoryOutputs, err = factoryOutputsFn(ctx, cfgAWS, factoryStackName)
				if err != nil {
					if !opts.DryRun {
						return fmt.Errorf("reading the existing factory stack outputs: %w", err)
					}
				} else if err := factoryCheckExistingStateIdentity(in.Config, factoryOutputs); err != nil {
					return err
				}
			}
		}
	} else if !opts.DryRun {
		return fmt.Errorf("resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", credsErr)
	}

	bootstrappedFactoryAPIURL := ""
	runtimeMetadataPath := in.RuntimeMetadataPath
	var agentcoreRuntimeFlags runtimeDeployFlags
	if agentcore && mode == factoryHostingBootstrap && deployed {
		// Keep the raw output here. A fresh infrastructure-only bootstrap does
		// not need a Function URL at all; the existing-record check validates and
		// normalizes it only when there is a runtime record to preserve.
		bootstrappedFactoryAPIURL = factoryOutput(factoryOutputs, strings.Split(factoryFunctionURLOutputKeys, ",")...)
	}
	if agentcore && mode == factoryHostingDeploy {
		// Runtime deployment needs the public API URL, while the hosted dispatcher
		// needs the resulting runtime metadata. Refuse to reverse that cycle or to
		// create a runtime against an unbootstrapped stack.
		if credsErr != nil {
			return fmt.Errorf("agentcore factory deploy requires bootstrapped infrastructure; run `spinloop factory bootstrap` first (AWS credentials could not be read: %w)", credsErr)
		}
		if !deployed {
			return fmt.Errorf("agentcore factory deploy requires bootstrapped infrastructure — run `spinloop factory bootstrap` first")
		}
		bootstrappedFactoryAPIURL = factoryOutput(factoryOutputs, strings.Split(factoryFunctionURLOutputKeys, ",")...)
		if bootstrappedFactoryAPIURL == "" {
			return fmt.Errorf("the bootstrapped factory stack reported no Function URL — run `spinloop factory bootstrap` again or inspect its outputs")
		}
		normalized, err := agentcoreFactoryAPIURL(bootstrappedFactoryAPIURL, "")
		if err != nil {
			return fmt.Errorf("the bootstrapped factory Function URL is not usable by the custom runtime: %w", err)
		}
		bootstrappedFactoryAPIURL = normalized
		if opts.FactoryAPIURL != "" {
			configured, err := agentcoreFactoryAPIURL(opts.FactoryAPIURL, "")
			if err != nil {
				return err
			}
			if configured != bootstrappedFactoryAPIURL {
				return fmt.Errorf("--factory-api-url %q does not match the bootstrapped Function URL %q; use the URL printed by `spinloop factory bootstrap`", configured, bootstrappedFactoryAPIURL)
			}
		}
		agentcoreRuntimeFlags, err = factoryRuntimeDeployFlagsForHosting(opts, in, gatewayURL, gatewayTokenEnv, gatewayToken, bootstrappedFactoryAPIURL)
		if err != nil {
			return err
		}
		if err := validateFactoryRuntimeDeploy(agentcoreRuntimeFlags); err != nil {
			return err
		}
	}
	if agentcore && mode == factoryHostingBootstrap && deployed {
		// An absent stack has no Function URL against which an old runtime
		// record can be validated. Bootstrap the fresh infrastructure without
		// staging that record; deploy will validate it against the new URL and
		// refuse an incompatible in-place migration rather than silently using
		// the old endpoint. With no record, an existing stack's missing or
		// malformed URL remains irrelevant to infrastructure-only bootstrap.
		deployment, metadataPath, found, err := factoryExistingRuntimeDeployment(opts, in, gatewayURL, gatewayTokenEnv, gatewayToken, bootstrappedFactoryAPIURL)
		if err != nil {
			return err
		}
		if found {
			in.RuntimeDeployment = &deployment
			if err := applyFactoryAgentcoreDeployment(&in, &deployment); err != nil {
				return err
			}
			in.RuntimeDeployment = &deployment
			runtimeMetadataPath = metadataPath
		}
	}
	if agentcore && mode == factoryHostingBootstrap {
		if err := validateFactoryHostedConfig(in.Config); err != nil {
			return err
		}
	}
	if credsErr == nil && !agentcore {
		controlOutputs, err := factoryOutputsFn(ctx, cfgAWS, controlPlaneStackName)
		if err != nil {
			if !opts.DryRun {
				return fmt.Errorf("reading the control-plane VPC outputs (run spinloop cloud bootstrap first): %w", err)
			}
		} else if vpcID := factoryOutput(controlOutputs, "VpcId", "VPCId"); vpcID != "" {
			opts.VPCID = vpcID
			opts.PrivateSubnetIDs = factoryOutput(controlOutputs, "PrivateSubnetIds", "PrivateSubnets")
			opts.PrivateSubnetAZs = factoryOutput(controlOutputs, "PrivateSubnetAZs", "PrivateSubnetsAZs")
			if opts.PrivateSubnetIDs == "" || opts.PrivateSubnetAZs == "" {
				return fmt.Errorf("the control plane has no private subnet outputs — run spinloop cloud bootstrap before deploying the factory")
			}
		} else if !opts.DryRun {
			return fmt.Errorf("the control plane has no VpcId output — run spinloop cloud bootstrap before deploying the factory")
		}
	}
	requireGatewayCredentials := !opts.DryRun && !(agentcore && mode == factoryHostingBootstrap)
	if err := validateFactoryGateway(gatewayURL, gatewayToken, requireGatewayCredentials); err != nil {
		return err
	}
	if !opts.DryRun && !agentcore && opts.SupervisorImage == "" {
		if err := factoryCheckDockerFn(); err != nil {
			return fmt.Errorf("building the hosted supervisor image needs a reachable Docker daemon: %w", err)
		}
	}

	// Read-only identity checks happen before the plan and before confirmation.
	// Access probes are deliberately later: they write and remove objects, so
	// neither a dry-run nor a declined plan may perform them.
	if credsErr == nil {
		tableInfo, err := factoryInspectTableFn(ctx, cfgAWS, in.Config.State.Table)
		if err != nil {
			return err
		}
		bucketExists, err := factoryInspectBucketFn(ctx, cfgAWS, in.Config.State.LogsBucket)
		if err != nil {
			return err
		}
		if !deployed && (tableInfo.Exists || bucketExists) {
			if !opts.AdoptExisting {
				// Dry-run is a plan for the real operation, not a way around
				// the explicit fresh-adoption gate.
				return fmt.Errorf("compatible pre-existing state resources were found; pass --adopt-existing to adopt them explicitly, or choose different names")
			}
			adoptionTable, adoptionBucket := "", ""
			if tableInfo.Exists {
				adoptionTable = in.Config.State.Table
			}
			if bucketExists {
				adoptionBucket = in.Config.State.LogsBucket
			}
			if err := factoryValidateAdoptionFn(ctx, cfgAWS, adoptionTable, adoptionBucket); err != nil {
				return err
			}
			opts.Adoption = factoryResourceAdoption{
				TableExisting: tableInfo.Exists, TableStreamARN: tableInfo.StreamARN, LogBucketExisting: bucketExists,
			}
		}
		// A deployed stack already owns these resources. Import flags are only
		// for a fresh explicit adoption, never for an ordinary redeploy.
		opts.AdoptionKnown = true
	}

	var pm packageManager
	if !opts.DryRun {
		selected, err := factoryPreflightFn(pmName, pmPinned)
		if err != nil {
			return err
		}
		pm = selected
		if credsErr != nil {
			return fmt.Errorf("resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", credsErr)
		}
	} else {
		pm, _ = selectPackageManager(pmName)
	}

	renderFactoryDeployPlan(opts, in, gatewayURL, account, resolvedRegion, loc, deployed, pm)
	if opts.DryRun {
		return nil
	}
	if !opts.AssumeYes && !confirmProceed() {
		fmt.Fprintln(os.Stderr, "Aborted; nothing was created.")
		return nil
	}
	if err := resolveFactoryDeployInputWorkflows(&in); err != nil {
		return err
	}

	stageOpts := factoryStageOptions{
		Input:               in,
		Version:             version,
		GatewayURL:          gatewayURL,
		GatewayTokenEnv:     gatewayTokenEnv,
		APIToken:            apiToken,
		GatewayToken:        gatewayToken,
		RuntimeMetadataPath: runtimeMetadataPath,
	}
	prepared, err := prepareFactoryAsset(ctx, stageOpts, factoryDownloadBinaryFn, factoryBuildBinaryFn)
	if err != nil {
		return err
	}
	defer func() {
		if prepared != nil {
			_ = os.RemoveAll(prepared.stagingDir)
		}
	}()

	if agentcore && mode == factoryHostingDeploy {
		deployment, metadataPath, err := runFactoryAgentcoreRuntimePhase(agentcoreRuntimeFlags)
		if err != nil {
			return err
		}
		if err := validateFactoryRuntimeMetadataSource(metadataPath, factoryStageSecretsForInput(stageOpts)); err != nil {
			return err
		}
		if err := applyFactoryAgentcoreDeployment(&in, &deployment); err != nil {
			return err
		}
		in.RuntimeDeployment = &deployment
		runtimeMetadataPath = metadataPath
	}

	if credsErr == nil && (!agentcore || mode == factoryHostingDeploy) {
		workspaceRegion := resolvedRegion
		if agentcore && in.RuntimeDeployment != nil && in.RuntimeDeployment.Region != "" {
			workspaceRegion = in.RuntimeDeployment.Region
		}
		workspaceStore := workspace.NewS3WithRegion(in.Config.Workspace.Bucket, in.Config.Workspace.Prefix, in.Config.Workspace.Excludes, workspaceRegion)
		if err := factoryVerifyWorkspaceFn(workspaceStore); err != nil {
			return fmt.Errorf("verifying the hosted workspace bucket: %w", err)
		}
		if opts.Adoption.LogBucketExisting {
			if err := factoryVerifyLogBucketFn(ctx, cfgAWS, in.Config.State.LogsBucket, in.Config.State.LogPrefix()); err != nil {
				return fmt.Errorf("verifying the hosted log bucket: %w", err)
			}
		}
	}

	stageOpts.Input = in
	stageOpts.RuntimeMetadataPath = runtimeMetadataPath
	stagingDir, err := finishFactoryAsset(prepared, stageOpts)
	if err != nil {
		return err
	}
	prepared = nil
	defer os.RemoveAll(stagingDir)
	zipPath := filepath.Join(stagingDir, factoryStagedZipName)

	if err := factoryDownloadFn(ctx, loc.ref, loc.dir); err != nil {
		return err
	}
	env := regionEnv(resolvedRegion)
	// Secret values are written only to Secrets Manager after confirmation.
	// CDK receives their ARNs, never this map, a token, or a JSON document.
	runtimeEnv := map[string]string{}
	if in.Config.Dispatch != "agentcore" {
		// Fargate supervisors consume this environment. The custom AgentCore
		// runtime owns its gateway secret during the separate deploy phase; the
		// hosted API and dispatcher must not create an unused supervisor secret.
		for name, value := range in.Config.Env {
			if factoryReservedRuntimeEnv(name) {
				continue
			}
			if strings.HasPrefix(value, "{env:") && strings.HasSuffix(value, "}") {
				value = os.Getenv(value[len("{env:") : len(value)-1])
			}
			runtimeEnv[name] = value
		}
		if gatewayURL != "" {
			runtimeEnv["SPINLOOP_FACTORY_GATEWAY_URL"] = gatewayURL
			runtimeEnv["SPINLOOP_FACTORY_GATEWAY_LABEL"] = gatewayURL
		}
		if gatewayToken != "" {
			runtimeEnv[fleet.GatewayTokenEnvVar] = gatewayToken
		}
	}
	secretCtx := ctx
	if agentcore {
		secretCtx = cloud.WithoutFactorySupervisorEnvironment(secretCtx)
	}
	secrets, err := factoryEnsureSecretsFn(secretCtx, cfgAWS, in.Config.State.Namespace, apiToken, runtimeEnv)
	if err != nil {
		return fmt.Errorf("provisioning hosted factory secrets: %w", err)
	}
	opts.Secrets = secrets
	cdkDeployStarted := false
	defer func() {
		// Once CDK deploy is attempted, a partial stack may already reference
		// the secrets. Leave them for diagnosis and retry instead of deleting
		// credentials out from under that stack. Only pre-CDK failures roll back
		// objects created by this invocation.
		if cdkDeployStarted || (!secrets.APITokenCreated && !secrets.RuntimeEnvironmentCreated) {
			return
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancelCleanup()
		if cleanupErr := factoryDeleteSecretsCreatedFn(cleanupCtx, cfgAWS, in.Config.State.Namespace, secrets); cleanupErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("rolling back newly created hosted factory secrets: %w", cleanupErr))
		}
	}()
	run := func(name string, argv ...string) error {
		return factoryRunStepFn(ctx, name, argv, loc.dir, env)
	}
	if !dirExists(filepath.Join(loc.dir, "node_modules")) {
		if err := run("install", pm.install...); err != nil {
			return err
		}
	}
	supervisorAssetPath := ""
	if !agentcore {
		supervisorAssetPath = filepath.Join(stagingDir, "supervisor")
	}
	deployArgs := factoryCDKDeployArgs(zipPath, supervisorAssetPath, opts.SupervisorImage, in, gatewayURL, pm, opts.Adoption, opts.Secrets)
	deployArgs = append(deployArgs, "-c", "region="+resolvedRegion)
	if !agentcore {
		for _, context := range []struct{ key, value string }{
			{factoryVPCContext, opts.VPCID},
			{factoryPrivateSubnetContext, opts.PrivateSubnetIDs},
			{factoryPrivateAZContext, opts.PrivateSubnetAZs},
		} {
			if context.value != "" {
				deployArgs = append(deployArgs, "-c", context.key+"="+context.value)
			}
		}
	}
	cdkDeployStarted = true
	if err := run("deploy:factory", deployArgs...); err != nil {
		return err
	}

	outputs, err := factoryOutputsFn(ctx, cfgAWS, factoryStackName)
	if err != nil {
		return err
	}
	url := factoryOutput(outputs, strings.Split(factoryFunctionURLOutputKeys, ",")...)
	if url == "" {
		return fmt.Errorf("the factory stack deployed but reported no Function URL — check the stack's outputs in the AWS console")
	}
	details := factoryStateDetailsFor(in.Config, outputs)
	if agentcore && mode == factoryHostingDeploy {
		if err := factoryClearAgentcoreDrainFn(ctx, cfgAWS, details.Table, details.Namespace); err != nil {
			return fmt.Errorf("releasing the AgentCore drain fence after deploy: %w", err)
		}
	}
	switch {
	case mode == factoryHostingBootstrap:
		fmt.Printf("\nThe hosted factory infrastructure is bootstrapped.\nFunction URL: %s\n", url)
		fmt.Println("Next: spinloop factory deploy (with dispatch: agentcore or fargate as configured).")
	case agentcore:
		fmt.Printf("\nThe hosted factory and custom AgentCore runtime are deployed.\nFunction URL: %s\n", url)
		if in.RuntimeDeployment != nil {
			fmt.Printf("Runtime ARN: %s\n", in.RuntimeDeployment.RuntimeArn)
		}
	default:
		fmt.Printf("\nThe hosted factory is deployed.\nFunction URL: %s\n", url)
	}
	fmt.Printf("Shared state: dynamodb table %s, namespace %s\n", details.Table, details.Namespace)
	if details.LogBucket != "" {
		fmt.Printf("Log bucket:   s3://%s/%s/\n", details.LogBucket, details.LogPrefix)
	}
	return pruneSourceCaches(loc)
}

// runFactoryStatus combines hosted diagnostics with the custom runtime report
// when agentcore (or an explicit runtime selector) is configured.
func runFactoryStatus(opts factoryStatusOptions) error {
	hc, configPath, err := loadFactoryHostingConfig(opts.ConfigPath, opts.ItemsPath, false)
	if err != nil {
		return err
	}
	hostedErr := runFactoryHostedStatusFn(opts)
	project := opts.Project
	if opts.DispatchProject != "" {
		if project != "" && project != opts.DispatchProject {
			return fmt.Errorf("--project and --dispatch-agentcore-project name different AgentCore projects")
		}
		project = opts.DispatchProject
	}
	name := opts.Name
	if opts.DispatchRuntime != "" {
		if name != "" && name != opts.DispatchRuntime {
			return fmt.Errorf("--name and --dispatch-agentcore-runtime name different custom runtimes")
		}
		name = opts.DispatchRuntime
	}
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if name == "" {
		name = hc.DispatchAgentcoreRuntime
	}
	runtimeRequested := hc.Dispatch == "agentcore" || opts.Project != "" || opts.Name != "" || opts.DispatchProject != "" || opts.DispatchRuntime != ""
	if !runtimeRequested {
		return hostedErr
	}
	if hostedErr != nil {
		fmt.Fprintf(os.Stderr, "note: hosted factory diagnostics were not read (%s) — showing custom runtime facts\n", hostedErr)
	}
	fmt.Println("\ncustom runtime:")
	fleetPath := opts.FleetPath
	if fleetPath == "" {
		fleetPath = fleet.DefaultFile
	}
	runtimeErr := runRuntimeStatusSelectedFleet(configPath, project, name, opts.Target, opts.Region, fleetPath, opts.Verbose)
	if hostedErr != nil {
		if runtimeErr != nil {
			return errors.Join(hostedErr, runtimeErr)
		}
		// The runtime's own live-read fallback has already printed its local
		// facts. Preserve the hosted error without hiding those facts.
		return hostedErr
	}
	return runtimeErr
}

// runFactoryHostedStatus reads only the hosted stack and function. It deliberately
// does not resolve either bearer token or print Lambda environment values.
func runFactoryHostedStatus(opts factoryStatusOptions) error {
	hc, _, err := loadFactoryHostingConfig(opts.ConfigPath, opts.ItemsPath, false)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	resolvedRegion := resolveRegion(opts.Region)
	cfgAWS, err := factoryLoadCredsFn(ctx, resolvedRegion)
	if err != nil {
		return fmt.Errorf("resolving AWS credentials for factory status: %w", err)
	}
	info, err := factoryStackInfoFn(ctx, cfgAWS, factoryStackName)
	if err != nil {
		return err
	}
	url := factoryOutput(info.Outputs, strings.Split(factoryFunctionURLOutputKeys, ",")...)
	if url == "" {
		return fmt.Errorf("the factory stack is deployed but reported no Function URL — check the stack's outputs in the AWS console")
	}
	fn, err := factoryFunctionInfoFn(ctx, cfgAWS)
	if err != nil {
		return err
	}
	details := factoryStateDetailsFor(hc, info.Outputs)
	// Stack outputs supply the addresses; the function's allowlisted
	// non-secret environment fills gaps such as namespace on older stacks and
	// refreshes the runtime's view. No other environment entries are read or
	// printed.
	if fn.State.Table != "" {
		details.Table = fn.State.Table
	}
	if fn.State.Namespace != "" {
		details.Namespace = fn.State.Namespace
	}
	if fn.State.LogBucket != "" {
		details.LogBucket = fn.State.LogBucket
	}
	if fn.State.LogPrefix != "" {
		details.LogPrefix = fn.State.LogPrefix
	}
	if fn.State.WorkspaceBucket != "" {
		details.WorkspaceBucket = fn.State.WorkspaceBucket
	}
	if fn.State.WorkspacePrefix != "" {
		details.WorkspacePrefix = fn.State.WorkspacePrefix
	}
	fmt.Printf("factory:     %s\n", url)
	fmt.Printf("stack:       %s (%s)\n", factoryStackName, info.Status)
	fmt.Printf("region:      %s\n", resolvedRegion)
	fmt.Printf("table:       %s\n", factoryValueOrUnknown(details.Table))
	fmt.Printf("namespace:   %s\n", factoryValueOrUnknown(details.Namespace))
	if details.LogBucket != "" {
		fmt.Printf("log bucket:  s3://%s/%s/\n", details.LogBucket, details.LogPrefix)
	} else {
		fmt.Println("log bucket:  (not reported)")
	}
	if details.WorkspaceBucket != "" {
		prefix := details.WorkspacePrefix
		if prefix == "" {
			prefix = factoryDefaultWorkspacePrefix
		}
		fmt.Printf("workspace:   s3://%s/%s/\n", details.WorkspaceBucket, prefix)
	}

	fmt.Printf("lambda:      %s\n", fn.Name)
	if fn.Runtime != "" {
		fmt.Printf("runtime:     %s\n", fn.Runtime)
	}
	fmt.Printf("memory:      %d MB\n", fn.MemoryMB)
	fmt.Printf("timeout:     %d s\n", fn.TimeoutSeconds)
	if fn.LogGroup != "" {
		fmt.Printf("log group:   %s\n", fn.LogGroup)
	}
	if opts.Verbose {
		if fn.VpcID != "" {
			fmt.Printf("vpc:         %s\n", fn.VpcID)
		}
		if len(fn.SubnetIDs) > 0 {
			fmt.Printf("subnets:     %s\n", strings.Join(fn.SubnetIDs, ", "))
		}
		if len(fn.SecurityGroupIDs) > 0 {
			fmt.Printf("security group: %s\n", strings.Join(fn.SecurityGroupIDs, ", "))
		}
	}
	return nil
}

// runFactoryDestroy is the body of `spinloop factory destroy`.
func runFactoryDestroy(opts factoryDestroyOptions) error {
	hc, _, err := loadFactoryHostingConfig(opts.ConfigPath, opts.ItemsPath, false)
	if err != nil {
		return err
	}
	pmName, pmPinned, err := resolvePackageManagerName(opts.PackageManager)
	if err != nil {
		return err
	}
	loc, err := resolveSourceLocation(opts.Ref, opts.Dir)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	resolvedRegion := resolveRegion(opts.Region)

	account := "unknown"
	deployed := false
	cfgAWS, credsErr := factoryLoadCredsFn(ctx, resolvedRegion)
	var outputs map[string]string
	if credsErr == nil {
		if acct, err := factoryAccountFn(ctx, cfgAWS); err != nil {
			if !opts.DryRun {
				return fmt.Errorf("reading the AWS account for the factory destroy plan: %w", err)
			}
		} else {
			account = acct
		}
		dep, err := factoryStackDeployedFn(ctx, cfgAWS, factoryStackName)
		if err != nil {
			if !opts.DryRun {
				return fmt.Errorf("checking the existing factory stack before destroy: %w", err)
			}
		} else {
			deployed = dep
			if deployed {
				outputs, err = factoryOutputsFn(ctx, cfgAWS, factoryStackName)
				if err != nil && !opts.DryRun {
					return fmt.Errorf("reading retained-resource outputs before destroy: %w", err)
				}
			}
		}
	} else if !opts.DryRun {
		return fmt.Errorf("resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", credsErr)
	}
	var pm packageManager
	if !opts.DryRun && deployed {
		selected, err := factoryPreflightFn(pmName, pmPinned)
		if err != nil {
			return err
		}
		pm = selected
	} else {
		// An absent stack needs only the SDK cleanup calls, not a Node/CDK
		// toolchain. Keep a manager name for the plan without probing PATH.
		pm, _ = selectPackageManager(pmName)
	}
	if !opts.DryRun && credsErr != nil {
		return fmt.Errorf("resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", credsErr)
	}
	details := factoryStateDetailsFor(hc, outputs)
	renderFactoryDestroyPlan(account, resolvedRegion, loc, deployed, details, pm)
	if opts.DryRun {
		return nil
	}
	if !deployed {
		fmt.Fprintln(os.Stderr, "The hosted factory stack is not deployed; cleaning up any remaining pipe, tasks and deploy-time secrets.")
	}
	if !opts.AssumeYes && !confirmProceed() {
		fmt.Fprintln(os.Stderr, "Aborted; nothing was removed.")
		return nil
	}
	var run func(string, ...string) error
	if deployed {
		if err := factoryDownloadFn(ctx, loc.ref, loc.dir); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "\nUsing %s to run the CDK project.\n", pm.name)
		run = func(name string, argv ...string) error {
			return factoryRunStepFn(ctx, name, argv, loc.dir, regionEnv(resolvedRegion))
		}
		if !dirExists(filepath.Join(loc.dir, "node_modules")) {
			if err := run("install", pm.install...); err != nil {
				return err
			}
		}
	}
	// Quiesce only after every local preflight step has succeeded. A download
	// or install failure must not leave a deployed factory with its pipe
	// stopped and its supervisors drained. An absent stack still gets these
	// cleanup steps so a previous partial destroy can be retried.
	// Live outputs, not a possibly stale local factory.yaml, identify the
	// backend. Refuse an unknown deployed backend before disabling the pipe.
	liveAgentcore := factoryOutput(outputs, "FactoryAgentCoreDispatcherArn") != ""
	liveFargate := factoryOutput(outputs, "FactoryClusterName") != ""
	if deployed && !liveAgentcore && !liveFargate {
		return fmt.Errorf("the live factory stack has no identifiable dispatch backend; cannot drain active work before destroy")
	}
	pipeName := factoryOutput(outputs, "FactoryPipeName", "FactoryPipe")
	if pipeName == "" {
		pipeName = factoryDefaultPipeName
	}
	if err := factoryDisablePipeFn(ctx, cfgAWS, pipeName); err != nil {
		return fmt.Errorf("quiescing the factory dispatch pipe before destroy: %w", err)
	}
	// Drain every backend identified by the live stack. For an absent stack,
	// retain the legacy Fargate cleanup retry; no local AgentCore configuration
	// can make an unknown live backend appear safe to destroy.
	if liveAgentcore {
		if err := factoryDrainAgentcoreFn(ctx, cfgAWS, factoryOutput(outputs, "FactoryAgentCoreDispatcherArn")); err != nil {
			return fmt.Errorf("draining AgentCore sessions before destroy: %w", err)
		}
	}
	if liveFargate || !deployed && hc.Dispatch == "fargate" {
		cluster := factoryOutput(outputs, "FactoryClusterName")
		if cluster == "" {
			cluster = "cloud-vm-llm-factory"
		}
		if err := factoryDrainTasksFn(ctx, cfgAWS, cluster); err != nil {
			return fmt.Errorf("draining factory supervisors before destroy: %w", err)
		}
	}
	if deployed {
		if err := run("destroy:factory", pm.script("destroy:factory", "-c", "region="+resolvedRegion, "-c", "factoryDestroy=true", "--force")...); err != nil {
			return err
		}
	}
	// Secret deletion is independent of stack existence and is deliberately
	// last: a failed pipe drain or CDK destroy leaves the API credentials in
	// place for diagnosis and retry. Missing secrets are already a no-op.
	if err := factoryDeleteSecretsFn(ctx, cfgAWS, details.Namespace); err != nil {
		return fmt.Errorf("removing hosted factory secrets after destroy: %w", err)
	}
	fmt.Println("\nThe hosted factory compute is removed. The DynamoDB table, S3 log bucket and S3 workspace snapshots were retained; backlog, records, abort asks and kept logs remain.")
	if details.Table != "" {
		fmt.Printf("Retained DynamoDB table: %s (namespace %s)\n", details.Table, details.Namespace)
	}
	if details.LogBucket != "" {
		fmt.Printf("Retained S3 log bucket: s3://%s/%s/\n", details.LogBucket, details.LogPrefix)
	}
	if details.WorkspaceBucket != "" {
		fmt.Printf("Retained S3 workspace bucket: s3://%s/%s/\n", details.WorkspaceBucket, details.WorkspacePrefix)
	}
	if !deployed {
		// No CDK sources were downloaded for an absent-stack cleanup. Do not
		// prune the operator's ref-keyed source caches as a side effect.
		return nil
	}
	return pruneSourceCaches(loc)
}

// loadFactoryHostingConfig resolves factory.yaml without requiring an items
// file. Status and destroy can therefore read a deployment from a different
// machine; deploy passes required=true and gets a named missing-input error.
func loadFactoryHostingConfig(configPath, itemsPath string, required bool, allowAgentcoreFallback ...bool) (factory.FactoryConfig, string, error) {
	if itemsPath == "" {
		itemsPath = "./work.yaml"
	}
	path := configPath
	if path == "" {
		path = filepath.Join(filepath.Dir(itemsPath), "factory.yaml")
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) && !required && configPath == "" {
			return factory.FactoryConfig{}, "", nil
		}
		if os.IsNotExist(err) && required {
			return factory.FactoryConfig{}, "", fmt.Errorf("hosted factory configuration is missing: %s (pass --factory-config <path> or keep factory.yaml beside the items file)", path)
		}
		return factory.FactoryConfig{}, "", fmt.Errorf("reading factory configuration %s: %w", path, err)
	}
	loadConfig := factory.LoadFactoryConfig
	if len(allowAgentcoreFallback) > 0 && allowAgentcoreFallback[0] {
		loadConfig = factory.LoadFactoryConfigForHostedDeploy
	}
	hc, err := loadConfig(configPath, itemsPath)
	if err != nil {
		return factory.FactoryConfig{}, "", err
	}
	if hc.Path == "" {
		return factory.FactoryConfig{}, "", fmt.Errorf("hosted factory configuration is missing: %s", path)
	}
	return hc, hc.Path, nil
}

// validateFactoryHostedConfig is kept local to the CLI staging boundary so
// this file remains usable before the shared hosted validator is integrated.
// It mirrors the hosted contract: durable shared state, a remote-reachable
// workspace and either hosted dispatch backend, with no foreground fallback.
func validateFactoryHostedConfig(hc factory.FactoryConfig) error {
	if hc.State == nil || hc.State.StoreName() != factory.StateDynamoDB {
		return fmt.Errorf("hosted factory deployment needs state.store: dynamodb with state.table and state.namespace")
	}
	if err := hc.State.Validate(); err != nil {
		return fmt.Errorf("hosted factory state: %v", err)
	}
	if hc.State.LogsBucket == "" {
		return fmt.Errorf("hosted factory deployment needs state.logs-bucket so retained logs have a stable name")
	}
	if hc.Workspace == nil || hc.Workspace.StoreName() != "s3" {
		return fmt.Errorf("hosted factory deployment needs workspace.store: s3 and workspace.bucket; the local workspace store is not reachable from a Fargate task")
	}
	if err := hc.Workspace.Validate(); err != nil {
		return fmt.Errorf("hosted factory workspace: %v", err)
	}
	if hc.Dispatch != "fargate" && hc.Dispatch != "agentcore" {
		return fmt.Errorf("hosted factory deployment needs dispatch: fargate or agentcore; bare and docker are foreground backends")
	}
	return nil
}

// applyFactoryAgentcoreDeployment resolves the recorded non-secret deployment
// into the hosted configuration before validation, staging and CDK argument
// generation. Explicit destinations are checked first; only omitted values
// inherit the record. The state region remains the stack region.
func applyFactoryAgentcoreDeployment(in *factoryHostingInput, deployment *runtime.Deployment) error {
	return applyFactoryAgentcoreDeploymentWithModelChange(in, deployment, false)
}

// applyFactoryAgentcoreDeploymentFallbackOnly is used before a real redeploy.
// It fills omitted destinations without pre-empting the runtime deployer's own
// immutable-identity checks; the full check runs again after that phase.
func applyFactoryAgentcoreDeploymentFallbackOnly(in *factoryHostingInput, deployment *runtime.Deployment) error {
	if in == nil || deployment == nil || in.Config.Dispatch != factory.DispatchAgentcore {
		return nil
	}
	if in.Config.Model == "" {
		in.Config.Model = deployment.Model
	}
	if in.Config.State != nil && in.Config.State.Region != "" && deployment.Region != "" && in.Config.State.Region != deployment.Region {
		return fmt.Errorf("the hosted state region %q does not match the AgentCore runtime region %q; deploy the factory stack in the runtime region", in.Config.State.Region, deployment.Region)
	}
	return factory.ApplyAgentcoreDeploymentFallback(&in.Config, deployment)
}

func applyFactoryAgentcoreDeploymentWithModelChange(in *factoryHostingInput, deployment *runtime.Deployment, allowModelChange bool) error {
	if in == nil || deployment == nil || in.Config.Dispatch != factory.DispatchAgentcore {
		return nil
	}
	if !allowModelChange && deployment.Model != "" {
		// The recorded deployment is the source of truth for the hosted API and
		// dispatcher. A deploy flag may have changed the runtime model; staging
		// the resulting record keeps those two sides on the same model.
		in.Config.Model = deployment.Model
	} else if in.Config.Model == "" {
		in.Config.Model = deployment.Model
	}
	if in.Config.State != nil && in.Config.State.Region != "" && deployment.Region != "" && in.Config.State.Region != deployment.Region {
		return fmt.Errorf("the hosted state region %q does not match the AgentCore runtime region %q; deploy the factory stack in the runtime region", in.Config.State.Region, deployment.Region)
	}
	if err := factory.ValidateAgentcoreDeploymentConfig(in.Config, *deployment); err != nil {
		return err
	}
	if err := factory.ApplyAgentcoreDeploymentFallback(&in.Config, deployment); err != nil {
		return err
	}
	return validateFactoryHostedConfig(in.Config)
}

// factoryRuntimeMetadataSource checks the directory entry before ReadDeployment
// follows it. A dangling link must not be mistaken for an absent deployment and
// allowed to reach the runtime phase.
func factoryRuntimeMetadataSource(project string) (string, bool, error) {
	if project == "" {
		return "", false, nil
	}
	path := runtime.MetadataPath(project)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading the recorded AgentCore deployment metadata: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("refusing to stage %s: runtime metadata must be a regular file", filepath.Base(path))
	}
	return path, true, nil
}

// recordedFactoryAgentcoreDeployment reads only the local non-secret record.
// It lets a redeploy use the same destination/model fallback during a dry-run
// and during infrastructure-only bootstrap, before any AWS mutation.
func recordedFactoryAgentcoreDeployment(opts factoryDeployOptions, hc factory.FactoryConfig) (*runtime.Deployment, string, bool, error) {
	project := opts.DispatchProject
	if project == "" {
		project = opts.Project
	}
	if project == "" {
		project = hc.DispatchAgentcoreProject
	}
	if project == "" {
		return nil, "", false, nil
	}
	metadataPath, found, err := factoryRuntimeMetadataSource(project)
	if err != nil || !found {
		return nil, "", false, err
	}
	deployment, err := runtime.ReadDeployment(project)
	if os.IsNotExist(err) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", true, fmt.Errorf("reading the recorded AgentCore deployment for hosted configuration: %w", err)
	}
	deployment = runtime.NormalizeDeploymentIdentity(deployment)
	if deployment.State != runtime.DeployedState {
		return nil, metadataPath, true, fmt.Errorf("the recorded AgentCore deployment state is %q, not deployed", deployment.State)
	}
	if err := runtime.ValidateDeploymentIdentity(deployment); err != nil {
		return nil, metadataPath, true, fmt.Errorf("the recorded AgentCore deployment is invalid: %w", err)
	}
	return &deployment, metadataPath, true, nil
}

func loadFactoryDeployInput(opts factoryDeployOptions) (factoryHostingInput, error) {
	hc, configPath, err := loadFactoryHostingConfig(opts.ConfigPath, opts.ItemsPath, true, true)
	if err != nil {
		return factoryHostingInput{}, err
	}
	if opts.Dispatch != "" {
		hc.Dispatch = opts.Dispatch
	}
	// The runtime deployment and the hosted API/dispatcher must consume the
	// same effective invocation contract. Flags are explicit overrides, not
	// deployment-only values that disappear when the YAML is staged.
	if opts.Model != "" {
		hc.Model = opts.Model
	}
	if opts.Prompt != "" {
		hc.Prompt = opts.Prompt
	}
	if opts.FactoryAPIURL != "" {
		hc.DispatchAgentcoreFactoryAPIURL = opts.FactoryAPIURL
	}
	if opts.MaxIterations != 0 {
		hc.MaxIterations = opts.MaxIterations
	}
	if opts.MaxTokens != 0 {
		hc.MaxTokens = opts.MaxTokens
	}
	if opts.TimeoutSeconds != 0 {
		hc.TimeoutSeconds = opts.TimeoutSeconds
	}
	if hc.MaxIterations < 0 || hc.MaxTokens < 0 || hc.TimeoutSeconds < 0 {
		return factoryHostingInput{}, fmt.Errorf("invocation limits must be positive when supplied")
	}
	var recordedDeployment *runtime.Deployment
	recordedDeploymentPath := ""
	if hc.Dispatch == factory.DispatchAgentcore && !opts.Bootstrap {
		deployment, metadataPath, found, err := recordedFactoryAgentcoreDeployment(opts, hc)
		if err != nil {
			return factoryHostingInput{}, err
		}
		if found {
			recordedDeployment = deployment
			recordedDeploymentPath = metadataPath
			resolved := factoryHostingInput{Config: hc, RuntimeMetadataPath: metadataPath}
			if opts.DryRun {
				if err := applyFactoryAgentcoreDeploymentWithModelChange(&resolved, deployment, true); err != nil {
					return factoryHostingInput{}, err
				}
			} else if err := applyFactoryAgentcoreDeploymentFallbackOnly(&resolved, deployment); err != nil {
				return factoryHostingInput{}, err
			}
			hc = resolved.Config
		}
	}
	// AgentCore bootstrap deliberately defers destination validation until an
	// existing stack and its validated runtime record have been inspected. A
	// fresh bootstrap still gets the same complete validation before any write.
	if !opts.Bootstrap || hc.Dispatch != factory.DispatchAgentcore {
		if err := validateFactoryHostedConfig(hc); err != nil {
			return factoryHostingInput{}, err
		}
	}
	// Bootstrap provisions infrastructure, not a supervisor image or a local
	// harness. AgentCore deploy likewise never resolves a managed harness.
	if !opts.Bootstrap && hc.Dispatch == "fargate" {
		h, _, err := harness.Resolve(hc.Harness)
		if err != nil {
			return factoryHostingInput{}, fmt.Errorf("resolving the hosted factory harness: %w", err)
		}
		if !factory.HasOneShotForm(h.Name()) {
			return factoryHostingInput{}, fmt.Errorf("the %s harness has no single-task form the hosted factory can run", h.Name())
		}
		if _, ok := h.(harness.ConfigRenderer); !ok {
			return factoryHostingInput{}, fmt.Errorf("the %s harness cannot render a config for the fargate backend", h.Name())
		}
	}
	for name := range hc.Env {
		if factoryReservedRuntimeEnv(name) {
			return factoryHostingInput{}, fmt.Errorf("factory.yaml env names reserved runtime variable %q; use the hosted runtime environment instead", name)
		}
	}
	if err := factory.CheckFactoryEnvCollision(hc.Env); err != nil {
		return factoryHostingInput{}, err
	}
	if err := factory.ValidateHostedEnvReferences(hc); err != nil {
		return factoryHostingInput{}, err
	}
	itemsPath := opts.ItemsPath
	if itemsPath == "" {
		itemsPath = "./work.yaml"
	}
	items := []factory.Item{}
	itemsExists := true
	itemsInfo, itemsStatErr := os.Lstat(itemsPath)
	if itemsStatErr != nil {
		if os.IsNotExist(itemsStatErr) && opts.Bootstrap {
			itemsExists = false
		} else {
			return factoryHostingInput{}, fmt.Errorf("reading work items file %s: %w", itemsPath, itemsStatErr)
		}
	} else if !itemsInfo.Mode().IsRegular() {
		return factoryHostingInput{}, fmt.Errorf("refusing to stage %s: configuration inputs must be regular files, not symlinks or special files", itemsPath)
	}
	if itemsExists {
		items, err = factory.LoadItemsWithWorkflowDefault(itemsPath, hc.DefaultWorkflow())
		if err != nil {
			return factoryHostingInput{}, fmt.Errorf("reading work items file %s: %w", itemsPath, err)
		}
	}
	if err := factory.ValidateHostedModelsWithRules(items, factory.ModelRules{Default: hc.Model, IgnoresItemModels: hc.Dispatch == factory.DispatchAgentcore}); err != nil {
		return factoryHostingInput{}, fmt.Errorf("validating hosted item models: %w", err)
	}
	configDir := filepath.Dir(configPath)
	workflowsPath := opts.WorkflowsPath
	if workflowsPath == "" {
		workflowsPath = filepath.Join(configDir, factory.WorkflowFile)
	}
	workflowsExists := false
	workflowsInfo, workflowsStatErr := os.Lstat(workflowsPath)
	if workflowsStatErr == nil {
		if !workflowsInfo.Mode().IsRegular() {
			return factoryHostingInput{}, fmt.Errorf("refusing to stage %s: configuration inputs must be regular files, not symlinks or special files", workflowsPath)
		}
		workflowsExists = true
	} else if !os.IsNotExist(workflowsStatErr) {
		return factoryHostingInput{}, fmt.Errorf("reading workflows file %s: %w", workflowsPath, workflowsStatErr)
	} else if opts.WorkflowsPath != "" {
		return factoryHostingInput{}, fmt.Errorf("reading workflows file %s: %w", workflowsPath, workflowsStatErr)
	}
	var workflows map[string][]factory.WorkflowStep
	if workflowsExists {
		workflows, err = factory.LoadWorkflows(opts.WorkflowsPath, configDir)
		if err != nil {
			return factoryHostingInput{}, err
		}
	}
	contextConfigPath := hc.Path
	if contextConfigPath == "" {
		contextConfigPath = configPath
	}
	contextCandidate := filepath.Join(filepath.Dir(contextConfigPath), factorycontext.FileName)
	if contextInfo, contextStatErr := os.Lstat(contextCandidate); contextStatErr == nil {
		if !contextInfo.Mode().IsRegular() {
			return factoryHostingInput{}, fmt.Errorf("refusing to stage %s: configuration inputs must be regular files, not symlinks or special files", contextCandidate)
		}
	} else if !os.IsNotExist(contextStatErr) {
		return factoryHostingInput{}, fmt.Errorf("reading context file %s: %w", contextCandidate, contextStatErr)
	}
	contextRegistry, err := factorycontext.Load("", contextConfigPath, itemsPath)
	if err != nil {
		return factoryHostingInput{}, err
	}
	contextPath := contextRegistry.Path
	if contextPath == "" {
		contextPath = filepath.Join(configDir, factoryStagedContextName)
	}
	contextExists := contextRegistry.Exists
	in := factoryHostingInput{
		Config:              hc,
		RuntimeDeployment:   recordedDeployment,
		ConfigPath:          configPath,
		ItemsPath:           itemsPath,
		Items:               items,
		ItemsExists:         itemsExists,
		WorkflowsPath:       workflowsPath,
		Workflows:           workflows,
		WorkflowsExists:     workflowsExists,
		ContextPath:         contextPath,
		ContextExists:       contextExists,
		ContextRegistry:     contextRegistry,
		RuntimeMetadataPath: recordedDeploymentPath,
	}
	if opts.deferWorkflowResolution || opts.DryRun {
		if err := validateAuthoredFactoryDeployInput(&in); err != nil {
			return factoryHostingInput{}, err
		}
		return in, nil
	}
	if err := resolveFactoryDeployInputWorkflows(&in); err != nil {
		return factoryHostingInput{}, err
	}
	return in, nil
}

func validateFactoryWorkflowReference(value string) error {
	if value == "" || !workflowrepo.IsQualified(value) {
		return nil
	}
	if strings.ContainsAny(value, "?#") {
		return fmt.Errorf("workflow reference contains query or fragment components")
	}
	if _, err := workflowrepo.ParseID(value); err != nil {
		return fmt.Errorf("invalid workflow reference %q: %w", workflowrepo.SafeReferenceForError(value), err)
	}
	return nil
}

func validateFactoryWorkflowReferences(in *factoryHostingInput) error {
	for name := range in.Workflows {
		if err := validateFactoryWorkflowReference(name); err != nil {
			return fmt.Errorf("workflow %q: %w", workflowrepo.SafeReferenceForError(name), err)
		}
	}
	for _, item := range in.Items {
		if err := validateFactoryWorkflowReference(item.Workflow); err != nil {
			return fmt.Errorf("item %q: %w", item.ID, err)
		}
	}
	if err := validateFactoryWorkflowReference(in.Config.DefaultWorkflow()); err != nil {
		return fmt.Errorf("workflow.default %q: %w", workflowrepo.SafeReferenceForError(in.Config.DefaultWorkflow()), err)
	}
	return nil
}

func validateFactorySourceFiles(in *factoryHostingInput) error {
	paths := []string{in.ConfigPath}
	if in.ItemsExists {
		paths = append(paths, in.ItemsPath)
	}
	if in.WorkflowsExists {
		paths = append(paths, in.WorkflowsPath)
	}
	if in.ContextExists {
		paths = append(paths, in.ContextPath)
	}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("validating staging input %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to stage %s: configuration inputs must be regular files, not symlinks or special files", path)
		}
	}
	return nil
}

func validateAuthoredFactoryDeployInput(in *factoryHostingInput) error {
	if err := validateFactorySourceFiles(in); err != nil {
		return err
	}
	if err := validateFactoryWorkflowReferences(in); err != nil {
		return err
	}
	if err := factory.ValidateWorkflows(in.Workflows); err != nil {
		return err
	}
	if err := factory.CheckItemsWorkflows(in.Items, in.Workflows); err != nil {
		return err
	}
	if err := factory.ValidateWorkflowContexts(in.Workflows, in.ContextRegistry); err != nil {
		return err
	}
	defaultWorkflow := in.Config.DefaultWorkflow()
	if defaultWorkflow != "" && !workflowrepo.IsQualified(defaultWorkflow) {
		if _, ok := in.Workflows[defaultWorkflow]; !ok {
			return fmt.Errorf("workflow.default names the workflow %q, which workflows.yaml does not define", workflowrepo.SafeReferenceForError(defaultWorkflow))
		}
	}
	return nil
}

func resolveFactoryDeployInputWorkflows(in *factoryHostingInput) error {
	if err := validateAuthoredFactoryDeployInput(in); err != nil {
		return err
	}
	workflows, _, err := factoryResolveWorkflowsFn(in.Items, in.Workflows, in.Config.DefaultWorkflow())
	if err != nil {
		return fmt.Errorf("resolving hosted factory workflows: %w", err)
	}
	in.Workflows = workflows
	if err := factory.ValidateWorkflows(in.Workflows); err != nil {
		return err
	}
	if err := factory.CheckItemsWorkflows(in.Items, in.Workflows); err != nil {
		return err
	}
	if err := factory.ValidateWorkflowContexts(in.Workflows, in.ContextRegistry); err != nil {
		return err
	}
	if err := validateFactoryWorkflowReferences(in); err != nil {
		return err
	}
	// Stage only definitions reachable from the authored backlog or default.
	// Unused qualified-looking YAML entries are not runtime inputs and must not
	// be copied into a hosted artifact merely because their keys look remote.
	required := make(map[string]bool)
	for _, item := range in.Items {
		if workflowrepo.IsQualified(item.Workflow) {
			required[item.Workflow] = true
		}
	}
	if workflowrepo.IsQualified(in.Config.DefaultWorkflow()) {
		required[in.Config.DefaultWorkflow()] = true
	}
	resolvedWorkflows := make(map[string][]factory.WorkflowStep)
	for name, steps := range in.Workflows {
		if required[name] && workflowrepo.IsQualified(name) {
			resolvedWorkflows[name] = steps
		}
	}
	in.ResolvedWorkflows = resolvedWorkflows
	in.ResolvedWorkflowsExists = len(resolvedWorkflows) > 0
	return nil
}

// resolveFactoryGatewayForConfig lets the custom AgentCore runtime's gateway
// fields participate in hosted gateway resolution without changing the existing
// Fargate path.
func resolveFactoryGatewayForConfig(opts factoryDeployOptions, hc factory.FactoryConfig) (url, tokenEnv, token string, err error) {
	if hc.Dispatch == "agentcore" {
		if opts.GatewayTokenEnv != "" && opts.TokenEnv == "" {
			opts.TokenEnv = opts.GatewayTokenEnv
		}
		if opts.Gateway == "" {
			configPath := opts.ConfigPath
			if configPath == "" {
				configPath = hc.Path
			}
			_, fields, err := loadRuntimeFactoryConfig(configPath)
			if err != nil {
				return "", "", "", err
			}
			if fields.Gateway != "" {
				opts.Gateway = fields.Gateway
				if opts.TokenEnv == "" {
					opts.TokenEnv = fields.GatewayTokenEnv
				}
			}
		}
	}
	return resolveFactoryGateway(opts)
}

// resolveFactoryGateway optionally resolves the gateway address and token
// variable for the staged metadata and CDK environment. A missing token is
// left for the deployed API/stack to report; no secret is needed to allow a
// dry-run plan.
func resolveFactoryGateway(opts factoryDeployOptions) (url, tokenEnv, token string, err error) {
	tokenEnv = opts.TokenEnv
	if tokenEnv == "" {
		tokenEnv = fleet.DefaultGatewayTokenEnv
	}
	if !factoryValidEnvName(tokenEnv) {
		return "", "", "", fmt.Errorf("--token-env %q is not a valid environment variable name", tokenEnv)
	}
	url = opts.Gateway
	token = opts.GatewayToken
	fleetPath := opts.FleetPath
	explicitFleet := fleetPath != ""
	if fleetPath == "" {
		// The working directory's fleet.yaml is the final fallback, below an
		// explicit --fleet and SPINLOOP_FLEET (resolved by the constructor).
		if _, statErr := os.Stat(fleet.DefaultFile); statErr == nil {
			fleetPath = fleet.DefaultFile
		}
	}
	if url == "" && fleetPath != "" {
		cfg, resolveErr := fleet.Resolve(fleetPath)
		if resolveErr != nil {
			return "", "", "", fmt.Errorf("reading fleet file %s for the hosted factory gateway: %w", fleetPath, resolveErr)
		}
		gw, ok := cfg.GatewaySection()
		if !ok && explicitFleet {
			return "", "", "", fmt.Errorf("the fleet file %s has no gateway section — set --gateway or give the fleet a gateway section", fleetPath)
		}
		if ok {
			url = gw.URL
			if opts.TokenEnv == "" && gw.TokenEnv != "" {
				tokenEnv = gw.TokenEnv
				if !factoryValidEnvName(tokenEnv) {
					return "", "", "", fmt.Errorf("the fleet gateway's tokenEnv %q is not a valid environment variable name", tokenEnv)
				}
			}
			if token == "" {
				// The value is used only in the CDK process environment. A missing
				// token may still be allowed for a dry-run plan, but a malformed
				// fleet .env must be reported rather than silently ignored.
				resolvedToken, resolveErr := cfg.GatewayToken(tokenEnv)
				if resolveErr != nil {
					if !opts.DryRun || !strings.Contains(resolveErr.Error(), "is not set") {
						return "", "", "", fmt.Errorf("resolving the hosted factory gateway token: %w", resolveErr)
					}
				} else {
					token = resolvedToken
				}
			}
		}
	}
	if factoryReservedRuntimeEnv(tokenEnv) {
		return "", "", "", fmt.Errorf("--token-env %q is reserved for the hosted runtime; choose another variable", tokenEnv)
	}
	if token == "" {
		token = os.Getenv(tokenEnv)
	}
	return url, tokenEnv, token, nil
}

// validateFactoryGateway checks the address and, for a real deploy, the
// credential before the plan or any AWS mutation. Dry-run may omit the token
// so an operator can inspect a plan before exporting it.
func validateFactoryGateway(gatewayURL, token string, requireCredentials bool) error {
	if gatewayURL == "" {
		if requireCredentials {
			return fmt.Errorf("the hosted factory needs a gateway URL for its supervisors: pass --gateway or name a fleet gateway")
		}
		return nil
	}
	parsed, err := url.Parse(gatewayURL)
	if err != nil || parsed.Hostname() == "" {
		return fmt.Errorf("the hosted factory gateway is not a valid URL")
	}
	if parsed.User != nil {
		return fmt.Errorf("the hosted factory gateway must not contain userinfo credentials")
	}
	// This interface has no query or fragment parameters. Reject the whole
	// suffix rather than trying to recognise every credential spelling
	// (api_key, api-key, X-Amz-Credential, and so on); the accepted URL is also
	// printed, staged and embedded in runtime configuration.
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return fmt.Errorf("the hosted factory gateway must not contain a query string or fragment")
	}
	switch parsed.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return fmt.Errorf("the hosted factory gateway %q is loopback-only; supervisors need a remotely reachable address", gatewayURL)
	}
	if requireCredentials && token == "" {
		return fmt.Errorf("the hosted factory needs a gateway token for its supervisors: pass --gateway-token or set the variable named by --token-env")
	}
	return nil
}

// factoryCheckExistingStateIdentity prevents a redeploy from silently moving
// a retained backlog to a different table or namespace. Older stacks may not
// publish every output; only identities actually present in those outputs are
// compared.
func factoryCheckExistingStateIdentity(hc factory.FactoryConfig, outputs map[string]string) error {
	local := factoryStateDetailsFor(hc, nil)
	checks := []struct {
		name       string
		local      string
		outputKeys []string
	}{
		{"table", local.Table, []string{"FactoryTable", "FactoryTableName", "StateTable", "TableName", "Table"}},
		{"namespace", local.Namespace, []string{"FactoryNamespace", "StateNamespace", "Namespace"}},
		{"log bucket", local.LogBucket, []string{"FactoryLogBucket", "LogsBucket", "LogBucket"}},
		{"log prefix", local.LogPrefix, []string{"FactoryLogPrefix", "LogsPrefix", "LogPrefix"}},
		{"workspace bucket", local.WorkspaceBucket, []string{"FactoryWorkspaceBucket", "WorkspaceBucket"}},
		{"workspace prefix", local.WorkspacePrefix, []string{"FactoryWorkspacePrefix", "WorkspacePrefix"}},
	}
	for _, check := range checks {
		live := factoryOutput(outputs, check.outputKeys...)
		if live == "" || check.local == "" || live == check.local {
			continue
		}
		return fmt.Errorf("the existing factory stack uses %s %q, but factory.yaml names %q; refusing to switch durable state identities (restore the deployed value or choose a new stack)", check.name, live, check.local)
	}
	return nil
}

func factoryReservedRuntimeEnv(name string) bool {
	// Every SPINLOOP_FACTORY_* and SPINLOOP_FARGATE_* name is owned by the
	// staged runtime contract. In particular, config/items/workflow path
	// overrides and ECS identity variables must not come from factory.yaml.
	if strings.HasPrefix(name, "SPINLOOP_FACTORY_") || strings.HasPrefix(name, "SPINLOOP_FARGATE_") || strings.HasPrefix(name, "AWS_") {
		return true
	}
	switch name {
	case factory.TokenEnvVar, "SPINLOOP_API_TOKEN", fleet.GatewayTokenEnvVar,
		"CLOUD_VM_LLM_REGION", "SPINLOOP_CONTROL_PLANE_VERSION",
		"SPINLOOP_CLOUD_PACKAGE_MANAGER", "ECS_CONTAINER_METADATA_URI_V4":
		return true
	}
	return false
}

func factoryValidEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// factoryStateDetailsFor prefers live stack outputs and falls back to the
// local configuration. Output aliases keep status useful across stack
// revisions without ever reading Lambda environment values.
func factoryStateDetailsFor(hc factory.FactoryConfig, outputs map[string]string) factoryStateDetails {
	details := factoryStateDetails{}
	if hc.State != nil {
		details.Table = hc.State.Table
		details.Namespace = hc.State.Namespace
		details.LogBucket = hc.State.LogsBucket
		details.LogPrefix = hc.State.LogPrefix()
	}
	if hc.Workspace != nil {
		details.WorkspaceBucket = hc.Workspace.Bucket
		details.WorkspacePrefix = hc.Workspace.Prefix
	}
	if details.LogPrefix == "" {
		details.LogPrefix = factoryDefaultLogPrefix
	}
	if details.WorkspacePrefix == "" {
		details.WorkspacePrefix = factoryDefaultWorkspacePrefix
	}
	if value := factoryOutput(outputs, "FactoryTable", "FactoryTableName", "StateTable", "TableName", "Table"); value != "" {
		details.Table = value
	}
	if value := factoryOutput(outputs, "FactoryNamespace", "StateNamespace", "Namespace"); value != "" {
		details.Namespace = value
	}
	if value := factoryOutput(outputs, "FactoryLogBucket", "LogsBucket", "LogBucket"); value != "" {
		details.LogBucket = value
	}
	if value := factoryOutput(outputs, "FactoryLogPrefix", "LogsPrefix", "LogPrefix"); value != "" {
		details.LogPrefix = value
	}
	if value := factoryOutput(outputs, "FactoryWorkspaceBucket", "WorkspaceBucket"); value != "" {
		details.WorkspaceBucket = value
	}
	if value := factoryOutput(outputs, "FactoryWorkspacePrefix", "WorkspacePrefix"); value != "" {
		details.WorkspacePrefix = value
	}
	return details
}

func factoryOutput(outputs map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := outputs[key]; value != "" {
			return value
		}
	}
	return ""
}

func factoryValueOrUnknown(value string) string {
	if value == "" {
		return "(not reported)"
	}
	return value
}

// factoryCDKDeployArgs returns only non-secret CDK arguments. In particular,
// no token, environment map or credential file is passed as a context value.
func factoryCDKDeployArgs(zipPath, supervisorAssetPath, supervisorImage string, in factoryHostingInput, gatewayURL string, pm packageManager, adoption factoryResourceAdoption, secrets cloud.FactorySecretArns) []string {
	details := factoryStateDetailsFor(in.Config, nil)
	args := pm.script("deploy:factory",
		"-c", factoryAssetContext+"="+zipPath,
		"-c", factoryDispatchContext+"="+in.Config.Dispatch,
		"-c", factoryTableContext+"="+details.Table,
		"-c", factoryNamespaceContext+"="+details.Namespace,
	)
	for _, context := range []struct{ key, value string }{
		{factoryLogBucketContext, details.LogBucket},
		{factoryLogPrefixContext, details.LogPrefix},
		{factoryGatewayContext, gatewayURL},
		{factoryWorkspaceBucketContext, details.WorkspaceBucket},
		{factoryWorkspacePrefixContext, details.WorkspacePrefix},
	} {
		if context.value != "" {
			args = append(args, "-c", context.key+"="+context.value)
		}
	}
	if in.Config.Dispatch != "agentcore" {
		if supervisorImage != "" {
			args = append(args, "-c", factorySupervisorImageContext+"="+supervisorImage)
		} else if supervisorAssetPath != "" {
			args = append(args, "-c", factorySupervisorAssetContext+"="+supervisorAssetPath)
		}
	}
	if adoption.TableExisting {
		args = append(args, "-c", factoryTableExistingContext+"=true")
		if adoption.TableStreamARN != "" {
			args = append(args, "-c", factoryTableStreamContext+"="+adoption.TableStreamARN)
		}
	}
	if adoption.LogBucketExisting {
		args = append(args, "-c", factoryLogBucketExistingContext+"=true")
	}
	if secrets.APIToken != "" {
		args = append(args, "-c", factoryAPISecretARNContext+"="+secrets.APIToken)
	}
	if secrets.RuntimeEnvironment != "" && in.Config.Dispatch != "agentcore" {
		args = append(args, "-c", factoryRuntimeSecretARNContext+"="+secrets.RuntimeEnvironment)
	}
	if in.Config.Dispatch == "agentcore" && in.RuntimeDeployment != nil {
		deployment := in.RuntimeDeployment
		for _, context := range []struct{ key, value string }{
			{factoryRuntimeArnContext, deployment.RuntimeArn},
			{factoryRuntimeQualifierContext, factoryRuntimeQualifier(deployment.Target)},
			{factoryRuntimeRegionContext, deployment.Region},
			{factoryRuntimeTargetContext, deployment.Target},
			{factoryDispatcherAPISecretContext, deployment.FactoryAPISecretArn},
			{factoryDispatcherAPIURLContext, deployment.FactoryAPIURL},
		} {
			if context.value != "" {
				args = append(args, "-c", context.key+"="+context.value)
			}
		}
	}
	return args
}

// renderFactoryDeployPlan prints the complete plan before staging or CDK.
func renderFactoryDeployPlan(opts factoryDeployOptions, in factoryHostingInput, gatewayURL, account, region string, loc sourceLocation, deployed bool, pm packageManager) {
	w := os.Stderr
	details := factoryStateDetailsFor(in.Config, nil)
	agentcore := in.Config.Dispatch == "agentcore"
	title := "spinloop factory deploy — hosted API on Lambda with Fargate supervisors"
	if opts.Bootstrap {
		title = "spinloop factory bootstrap — hosted factory infrastructure"
	} else if agentcore {
		title = "spinloop factory deploy — custom Runtime V2 and AgentCore dispatcher"
	}
	fmt.Fprintln(w, title)
	fmt.Fprintln(w)
	fmt.Fprintf(w, "AWS account:  %s\n", account)
	fmt.Fprintf(w, "Region:       %s\n", region)
	fmt.Fprintf(w, "Factory:      %s\n", in.ConfigPath)
	fmt.Fprintf(w, "Stack:        %s\n", factoryStackName)
	if in.ItemsExists {
		fmt.Fprintf(w, "Items:        %s\n", in.ItemsPath)
	} else {
		fmt.Fprintln(w, "Items:        (empty backlog; bootstrap does not require work.yaml)")
	}
	fmt.Fprintf(w, "Workflows:    %s\n", in.WorkflowsPath)
	fmt.Fprintf(w, "Sources:      github.com/spinloop-ai/spinloop @ %s  ->  %s\n", loc.ref, loc.dir)
	if deployed {
		fmt.Fprintln(w, "Note:         the factory stack is already deployed; this will update it.")
	}
	if agentcore && !opts.Bootstrap {
		fmt.Fprintln(w, "Runtime phase: read the bootstrapped Function URL, deploy the custom runtime, then configure the dispatcher.")
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "The factory stack creates or updates:")
	fmt.Fprintln(w, "  • a custom-runtime API Lambda (ARM_64) and its Function URL")
	fmt.Fprintln(w, "  • a DynamoDB table, outbox and stream for shared backlog state")
	fmt.Fprintln(w, "  • an S3 log bucket and bounded-retention log groups")
	if agentcore {
		fmt.Fprintln(w, "  • an AgentCore dispatcher Lambda and an EventBridge Pipe")
		if opts.Bootstrap {
			fmt.Fprintln(w, "  • no custom runtime metadata is required during bootstrap")
		}
	} else {
		fmt.Fprintln(w, "  • an ECS Fargate supervisor runtime and an EventBridge Pipe")
	}
	fmt.Fprintln(w, "  • scoped execution roles; no EC2 instance, environment or AMI bake")
	fmt.Fprintf(w, "Shared state: DynamoDB table %s, namespace %s\n", details.Table, details.Namespace)
	if deployed {
		fmt.Fprintln(w, "Adoption:     existing stack resources will be updated in place, not imported")
	} else if !opts.AdoptionKnown {
		fmt.Fprintln(w, "Adoption:     unknown in a dry-run without AWS credentials; existing resources will be checked before deployment")
	} else if opts.Adoption.TableExisting || opts.Adoption.LogBucketExisting {
		fmt.Fprintln(w, "Adoption:     compatible retained table/bucket resources will be imported, not replaced")
	} else {
		fmt.Fprintln(w, "Adoption:     missing state resources will be created")
	}
	fmt.Fprintf(w, "Workspace:    s3://%s/%s/\n", details.WorkspaceBucket, details.WorkspacePrefix)
	if details.LogBucket != "" {
		fmt.Fprintf(w, "Logs:         s3://%s/%s/\n", details.LogBucket, details.LogPrefix)
	}
	if gatewayURL != "" {
		fmt.Fprintf(w, "Gateway:      %s (token variable %s; value not staged)\n", gatewayURL, factoryGatewayTokenEnvName(opts))
	}
	fmt.Fprintln(w)
	if agentcore {
		fmt.Fprintln(w, "Cost: Lambda requests/duration, AgentCore invocations, DynamoDB and S3 at rest,")
	} else {
		fmt.Fprintln(w, "Cost: Lambda requests/duration, Fargate while supervisors run, DynamoDB and S3 at rest,")
	}
	fmt.Fprintln(w, "and log ingestion. There is no EC2 or GPU instance charge in this stack.")
	fmt.Fprintln(w, "The ZIP carries sanitized configuration and metadata only; tokens and credentials are not staged.")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Commands (in %s, using %s):\n", loc.dir, pm.name)
	if !dirExists(filepath.Join(loc.dir, "node_modules")) {
		fmt.Fprintf(w, "  %s\n", strings.Join(pm.install, " "))
	}
	fmt.Fprintf(w, "  %s\n", strings.Join(pm.script("deploy:factory", "-c", "region="+region), " "))
}

func factoryGatewayTokenEnvName(opts factoryDeployOptions) string {
	if opts.TokenEnv != "" {
		return opts.TokenEnv
	}
	return fleet.DefaultGatewayTokenEnv
}

// renderFactoryDestroyPlan names every retained durable resource before the
// confirmation gate and the single-stack destroy command.
func renderFactoryDestroyPlan(account, region string, loc sourceLocation, deployed bool, details factoryStateDetails, pm packageManager) {
	w := os.Stderr
	fmt.Fprintln(w, "spinloop factory destroy — remove hosted compute, retain the work")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "AWS account:  %s\n", account)
	fmt.Fprintf(w, "Region:       %s\n", region)
	fmt.Fprintf(w, "Sources:      github.com/spinloop-ai/spinloop @ %s  ->  %s\n", loc.ref, loc.dir)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "This removes exactly one stack:")
	fmt.Fprintln(w, "  • "+factoryStackName+" (API Lambda, Function URL, selected dispatch runtime, pipe and hosted compute)")
	fmt.Fprintln(w, "  • running factory dispatch workers are stopped and drained before the stack is removed")
	fmt.Fprintln(w, "and no environment, instance, control-plane function, gateway or other stack.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Explicitly retained:")
	if details.Table != "" {
		fmt.Fprintf(w, "  • DynamoDB table %s, namespace %s — backlog, records and abort asks remain\n", details.Table, details.Namespace)
	} else {
		fmt.Fprintln(w, "  • the configured DynamoDB table and namespace — backlog, records and abort asks remain")
	}
	if details.LogBucket != "" {
		fmt.Fprintf(w, "  • S3 log bucket s3://%s/%s/ — kept logs remain\n", details.LogBucket, details.LogPrefix)
	} else {
		fmt.Fprintln(w, "  • the configured S3 log bucket — kept logs remain")
	}
	if details.WorkspaceBucket != "" {
		fmt.Fprintf(w, "  • S3 workspace bucket s3://%s/%s/ — workspace snapshots remain\n", details.WorkspaceBucket, details.WorkspacePrefix)
	} else {
		fmt.Fprintln(w, "  • the configured S3 workspace bucket — workspace snapshots remain")
	}
	if !deployed {
		fmt.Fprintln(w, "Note:         the factory stack is not deployed in this account and region.")
	}
	fmt.Fprintln(w)
	if !deployed {
		fmt.Fprintln(w, "Cleanup:       the dispatch pipe, dispatch workers and deploy-time secrets will be checked; no CDK destroy is needed")
		return
	}
	fmt.Fprintf(w, "Commands (in %s, using %s):\n", loc.dir, pm.name)
	if !dirExists(filepath.Join(loc.dir, "node_modules")) {
		fmt.Fprintf(w, "  %s\n", strings.Join(pm.install, " "))
	}
	fmt.Fprintf(w, "  %s\n", strings.Join(pm.script("destroy:factory", "-c", "region="+region, "-c", "factoryDestroy=true", "--force"), " "))
}

// factoryStageOptions carries only the resolved inputs needed by staging.
type factoryStageOptions struct {
	Input           factoryHostingInput
	Version         string
	GatewayURL      string
	GatewayTokenEnv string
	APIToken        string
	GatewayToken    string
	// RuntimeMetadataPath is empty during bootstrap and for Fargate. AgentCore
	// deploy stages only this non-secret metadata file, never the project tree.
	RuntimeMetadataPath string
}

// preparedFactoryAsset owns the source-preparation directory. Context and
// resolved workflow assets are fetched before any hosted side effect; the
// finalizer reuses this tree instead of fetching them a second time.
type preparedFactoryAsset struct {
	stagingDir string
	assetDir   string
	configDir  string
	binaryPath string
}

func prepareFactoryAsset(ctx context.Context, opts factoryStageOptions, downloadBinaryFn func(context.Context, string, string) error, buildBinaryFn func(context.Context, string, string) error) (*preparedFactoryAsset, error) {
	stagingDir, err := os.MkdirTemp("", "spinloop-factory-")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*preparedFactoryAsset, error) {
		os.RemoveAll(stagingDir)
		return nil, err
	}
	assetDir := filepath.Join(stagingDir, "asset")
	configDir := filepath.Join(assetDir, factoryStagedConfigDir)
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return fail(err)
	}
	if opts.Input.ContextExists {
		if _, err := factoryStageContextAssetsFn(opts.Input.ContextRegistry, configDir); err != nil {
			return fail(fmt.Errorf("staging hosted context assets: %w", err))
		}
	}
	secrets := factoryStageSecretsForInput(opts)
	if opts.RuntimeMetadataPath != "" {
		if err := validateFactoryRuntimeMetadataSource(opts.RuntimeMetadataPath, secrets); err != nil {
			return fail(err)
		}
	}
	if err := writeFactoryResolvedWorkflowSidecar(opts, configDir, secrets); err != nil {
		return fail(err)
	}
	if _, err := writeFactoryTextFiles(opts, configDir, secrets); err != nil {
		return fail(err)
	}
	if err := factoryAssertNoSecretsInTree(configDir, secrets); err != nil {
		return fail(err)
	}
	binaryPath := filepath.Join(assetDir, factoryStagedBinaryName)
	if cloud.IsCleanReleaseVersion(opts.Version) {
		ref := cloud.ResolveRef(opts.Version, "")
		if err := downloadBinaryFn(ctx, ref, binaryPath); err != nil {
			return fail(err)
		}
	} else {
		repoDir, err := sourceTreeDir(".")
		if err != nil {
			return fail(err)
		}
		if err := buildBinaryFn(ctx, repoDir, binaryPath); err != nil {
			return fail(err)
		}
	}
	if err := os.Chmod(binaryPath, 0o755); err != nil {
		return fail(err)
	}
	return &preparedFactoryAsset{stagingDir: stagingDir, assetDir: assetDir, configDir: configDir, binaryPath: binaryPath}, nil
}

func factoryStageSecretsForInput(opts factoryStageOptions) []string {
	secrets := factorySecretValues(opts.Input.Config, opts.APIToken, opts.GatewayToken)
	sourcePaths := []string{opts.Input.ConfigPath}
	if opts.Input.ItemsExists {
		sourcePaths = append(sourcePaths, opts.Input.ItemsPath)
	}
	if opts.Input.WorkflowsExists {
		sourcePaths = append(sourcePaths, opts.Input.WorkflowsPath)
	}
	if opts.Input.ContextExists {
		sourcePaths = append(sourcePaths, opts.Input.ContextPath)
	}
	secrets = append(secrets, factoryYAMLSecretValues(sourcePaths...)...)
	return factorySecretsLongestFirst(secrets)
}

func factorySecretsLongestFirst(secrets []string) []string {
	ordered := append([]string(nil), secrets...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if len(ordered[i]) == len(ordered[j]) {
			return ordered[i] < ordered[j]
		}
		return len(ordered[i]) > len(ordered[j])
	})
	return ordered
}

func factoryContainsSecret(value string, secrets []string) bool {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(value, secret) {
			return true
		}
	}
	return false
}

func redactFactoryString(value string, secrets []string) string {
	for _, secret := range factorySecretsLongestFirst(secrets) {
		if len(secret) >= 4 {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
	}
	return value
}

func validateFactoryResolvedWorkflowSecrets(workflows map[string][]factory.WorkflowStep, secrets []string) error {
	for name, steps := range workflows {
		label := workflowrepo.SafeReferenceForError(name)
		if factoryContainsSecret(name, secrets) {
			return fmt.Errorf("resolved workflow reference %q contains a secret value", label)
		}
		for _, step := range steps {
			values := []string{step.Name, step.Prompt, step.Run}
			values = append(values, step.Tags...)
			values = append(values, step.Context...)
			for _, value := range values {
				if factoryContainsSecret(value, secrets) {
					return fmt.Errorf("resolved workflow %q contains a secret value", label)
				}
			}
		}
	}
	return nil
}

func redactFactoryResolvedWorkflows(workflows map[string][]factory.WorkflowStep, secrets []string) (map[string][]factory.WorkflowStep, error) {
	redacted := make(map[string][]factory.WorkflowStep, len(workflows))
	for name, steps := range workflows {
		label := workflowrepo.SafeReferenceForError(name)
		if !workflowrepo.IsQualified(name) {
			return nil, fmt.Errorf("resolved workflow %q is not a qualified repository reference", label)
		}
		if err := validateFactoryWorkflowReference(name); err != nil {
			return nil, fmt.Errorf("invalid resolved workflow reference %q: %w", label, err)
		}
		if factoryContainsSecret(name, secrets) {
			return nil, fmt.Errorf("resolved workflow reference %q contains a secret value", label)
		}
		cloned := append([]factory.WorkflowStep(nil), steps...)
		for i := range cloned {
			identityValues := []string{cloned[i].Name}
			identityValues = append(identityValues, cloned[i].Tags...)
			identityValues = append(identityValues, cloned[i].Context...)
			for _, value := range identityValues {
				if factoryContainsSecret(value, secrets) {
					return nil, fmt.Errorf("resolved workflow %q contains a secret in a step identity field", label)
				}
			}
			// Prompt text may be redacted, but names, tags and context IDs are
			// executable identity and must be refused rather than rewritten.
			cloned[i].Prompt = redactFactoryString(cloned[i].Prompt, secrets)
			cloned[i].Run = redactFactoryString(cloned[i].Run, secrets)
			cloned[i].Tags = append([]string(nil), steps[i].Tags...)
			cloned[i].Context = append([]string(nil), steps[i].Context...)
		}
		redacted[name] = cloned
	}
	if err := validateFactoryResolvedWorkflowSecrets(redacted, secrets); err != nil {
		return nil, err
	}
	return redacted, nil
}

func writeFactoryResolvedWorkflowSidecar(opts factoryStageOptions, configDir string, secrets []string) error {
	if !opts.Input.ResolvedWorkflowsExists {
		return nil
	}
	redacted, err := redactFactoryResolvedWorkflows(opts.Input.ResolvedWorkflows, secrets)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(redacted, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding resolved workflows: %w", err)
	}
	data = append(data, '\n')
	path := filepath.Join(configDir, factory.ResolvedWorkflowsFile)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("writing resolved workflows: %w", err)
	}
	return factoryAssertNoSecrets(path, secrets)
}

// stageFactoryAsset builds the custom-runtime ZIP. The asset directory is
// separate from the ZIP itself, so the existing writeZip helper cannot include
// a recursive copy of factory.zip. Only named configuration files, sanitized
// metadata and explicitly staged immutable context assets are copied; .env,
// credential files and token files are never walked into the asset.
func stageFactoryAsset(ctx context.Context, opts factoryStageOptions, downloadBinaryFn func(context.Context, string, string) error, buildBinaryFn func(context.Context, string, string) error) (string, error) {
	prepared, err := prepareFactoryAsset(ctx, opts, downloadBinaryFn, buildBinaryFn)
	if err != nil {
		return "", err
	}
	return finishFactoryAsset(prepared, opts)
}

func finishFactoryAsset(prepared *preparedFactoryAsset, opts factoryStageOptions) (string, error) {
	stagingDir := prepared.stagingDir
	assetDir := prepared.assetDir
	configDir := prepared.configDir
	fail := func(err error) (string, error) {
		os.RemoveAll(stagingDir)
		return "", err
	}
	binaryPath := prepared.binaryPath
	secrets := factoryStageSecretsForInput(opts)
	pathsToCheck, err := writeFactoryTextFiles(opts, configDir, secrets)
	if err != nil {
		return fail(err)
	}
	if err := writeFactoryResolvedWorkflowSidecar(opts, configDir, secrets); err != nil {
		return fail(err)
	}
	if !opts.Input.ItemsExists {
		// Bootstrap can provision an empty hosted backlog without requiring a
		// work.yaml. Deploy still requires and stages the operator's items file.
		if err := os.WriteFile(filepath.Join(configDir, factoryStagedItemsName), []byte("[]\n"), 0o644); err != nil {
			return fail(err)
		}
	}
	metadataPath := filepath.Join(configDir, factoryStagedMetadataName)
	if err := writeFactoryMetadata(metadataPath, opts); err != nil {
		return fail(err)
	}
	runtimeMetadataPath := ""
	if opts.RuntimeMetadataPath != "" {
		runtimeMetadataPath = filepath.Join(configDir, factoryStagedRuntimeMetadata)
		if err := stageFactoryRuntimeMetadata(opts.RuntimeMetadataPath, runtimeMetadataPath, secrets); err != nil {
			return fail(err)
		}
	}
	if opts.Input.ContextExists {
		if err := factoryAssertNoSecretsInTree(configDir, secrets); err != nil {
			return fail(err)
		}
	}
	pathsToCheck = append(pathsToCheck, metadataPath)
	if opts.Input.ResolvedWorkflowsExists {
		pathsToCheck = append(pathsToCheck, filepath.Join(configDir, factory.ResolvedWorkflowsFile))
	}
	if runtimeMetadataPath != "" {
		pathsToCheck = append(pathsToCheck, runtimeMetadataPath)
	} else if !opts.Input.ItemsExists {
		pathsToCheck = append(pathsToCheck, filepath.Join(configDir, factoryStagedItemsName))
	}
	for _, path := range pathsToCheck {
		if err := factoryAssertNoSecrets(path, secrets); err != nil {
			return fail(err)
		}
	}

	// The Fargate task needs the same binary and sanitized configuration, but
	// in an image rather than in the Lambda ZIP. Keep this context outside the
	// API asset so the ZIP contains only the custom-runtime payload.
	if opts.Input.Config.Dispatch != "agentcore" {
		supervisorDir := filepath.Join(stagingDir, "supervisor")
		if err := writeFactorySupervisorContext(supervisorDir, binaryPath, configDir, opts.Version); err != nil {
			return fail(err)
		}
		if err := factoryAssertNoSecrets(filepath.Join(supervisorDir, "Dockerfile"), secrets); err != nil {
			return fail(err)
		}
	}

	zipPath := filepath.Join(stagingDir, factoryStagedZipName)
	if err := writeZip(zipPath, assetDir); err != nil {
		return fail(err)
	}
	return stagingDir, nil
}

// factoryValidateRuntimeMetadata refuses credential fields even when their
// values are not present in the process environment. ARN fields are references,
// not secret values, and remain valid in the deployment record.
func factoryValidateRuntimeMetadata(data []byte) error {
	if err := factory.ValidateAgentcoreMetadataFields(data); err != nil {
		return fmt.Errorf("refusing to stage runtime metadata: %v", err)
	}
	return nil
}

func validateFactoryRuntimeMetadataSource(src string, secrets []string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("reading runtime metadata for staging: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to stage %s: runtime metadata must be a regular file", filepath.Base(src))
	}
	if err := factoryAssertNoSecrets(src, secrets); err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("reading runtime metadata for staging: %w", err)
	}
	return factoryValidateRuntimeMetadata(data)
}

// stageFactoryRuntimeMetadata copies only the non-secret deployment record.
// It never walks the AgentCore project or includes credentials, target inventories
// or other project files.
func stageFactoryRuntimeMetadata(src, dst string, secrets []string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("reading runtime metadata for staging: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to stage %s: runtime metadata must be a regular file", filepath.Base(src))
	}
	if err := factoryAssertNoSecrets(src, secrets); err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("reading runtime metadata for staging: %w", err)
	}
	if err := factoryValidateRuntimeMetadata(data); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return err
	}
	return factoryAssertNoSecrets(dst, secrets)
}

// writeFactorySupervisorContext stages a small image definition around the
// official agent image. The spinloop binary is the supervisor entrypoint; the
// agent image supplies the harnesses and their normal container contract.
func writeFactorySupervisorContext(dir, binaryPath, configDir, version string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := copyFile(binaryPath, filepath.Join(dir, factoryStagedBinaryName)); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Join(dir, factoryStagedBinaryName), 0o755); err != nil {
		return err
	}
	supervisorConfigDir := filepath.Join(dir, factoryStagedConfigDir)
	if err := copyPath(configDir, supervisorConfigDir); err != nil {
		return err
	}
	// The ordinary copy keeps every configuration and secret file at 0644.
	// Re-copy only the explicitly staged context assets with their modes so
	// executable scripts survive into the Fargate image; do not make the rest
	// of the configuration executable.
	contextAssetsDir := filepath.Join(configDir, factory.ContextAssetsDirectory)
	if _, err := os.Stat(contextAssetsDir); err == nil {
		if err := copyPathPreservingMode(contextAssetsDir, filepath.Join(supervisorConfigDir, factory.ContextAssetsDirectory)); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	dockerfile := fmt.Sprintf(`FROM %s
USER root
COPY bootstrap /usr/local/bin/spinloop
COPY config /var/task/config
RUN chmod 0755 /usr/local/bin/spinloop \
    && mkdir -p /item/workspace /item/config \
    && chown -R agent:agent /item/workspace /item/config /var/task/config \
    && chown root:root /item \
    && chmod 0755 /item \
    && chmod -R a-w /var/task/config
# /item stays root-owned so the dropped child cannot replace its workspace
# root. The supervisor retains root only to drop each child to agent; the
# child cannot read this process's credentials through a same-UID /proc entry.
USER root
ENV SPINLOOP_FACTORY_SUPERVISOR=1 \
    SPINLOOP_FACTORY_CONFIG_DIR=/var/task/config
ENTRYPOINT ["/usr/local/bin/spinloop"]
`, factory.DefaultDockerImage(version))
	return os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644)
}

func textFilesToPaths(files []struct{ src, dst string }) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.dst)
	}
	return paths
}

// writeFactoryTextFiles sanitizes every authored text input into the staging
// directory. It is used during preparation as well as finalization so symlink,
// malformed-input and secret failures happen before hosted side effects.
func writeFactoryTextFiles(opts factoryStageOptions, configDir string, secrets []string) ([]string, error) {
	textFiles := []struct{ src, dst string }{
		{opts.Input.ConfigPath, filepath.Join(configDir, factoryStagedConfigName)},
	}
	if opts.Input.ItemsExists {
		textFiles = append(textFiles, struct{ src, dst string }{opts.Input.ItemsPath, filepath.Join(configDir, factoryStagedItemsName)})
	}
	if opts.Input.WorkflowsExists {
		textFiles = append(textFiles, struct{ src, dst string }{opts.Input.WorkflowsPath, filepath.Join(configDir, factoryStagedWorkflowsName)})
	}
	if opts.Input.ContextExists {
		textFiles = append(textFiles, struct{ src, dst string }{opts.Input.ContextPath, filepath.Join(configDir, factoryStagedContextName)})
	}
	for _, file := range textFiles {
		if file.dst == filepath.Join(configDir, factoryStagedConfigName) {
			if err := writeFactorySanitizedYAMLWithConfig(file.src, file.dst, secrets, &opts.Input.Config); err != nil {
				return nil, err
			}
			continue
		}
		if file.dst == filepath.Join(configDir, factoryStagedWorkflowsName) {
			if err := writeFactorySanitizedWorkflowsYAML(file.src, file.dst, secrets); err != nil {
				return nil, err
			}
			continue
		}
		if err := writeFactorySanitizedYAML(file.src, file.dst, secrets); err != nil {
			return nil, err
		}
	}
	return textFilesToPaths(textFiles), nil
}

// writeFactorySanitizedYAML copies one YAML input after replacing env values
// with environment references and redacting sensitive keys and known secret
// values. Unknown non-sensitive fields are retained rather than dropping them
// through a FactoryConfig round-trip.
func writeFactorySanitizedYAML(src, dst string, secrets []string) error {
	return writeFactorySanitizedYAMLWithConfig(src, dst, secrets, nil)
}

// writeFactorySanitizedYAMLWithConfig preserves unknown YAML fields while
// overlaying the effective hosted configuration. This is important for flag
// overrides and recorded deployment fallbacks: the staged API must not revert
// to the original YAML after the CLI has resolved the deployment contract.
func writeFactorySanitizedYAMLWithConfig(src, dst string, secrets []string, resolved *factory.FactoryConfig) error {
	return writeFactorySanitizedYAMLWithOptions(src, dst, secrets, resolved, false)
}

func writeFactorySanitizedWorkflowsYAML(src, dst string, secrets []string) error {
	return writeFactorySanitizedYAMLWithOptions(src, dst, secrets, nil, true)
}

func writeFactorySanitizedYAMLWithOptions(src, dst string, secrets []string, resolved *factory.FactoryConfig, localWorkflowsOnly bool) error {
	info, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("reading %s for staging: %w", src, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to stage %s: configuration inputs must be regular files, not symlinks or special files", src)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("reading %s for staging: %w", src, err)
	}
	if err := factory.ValidateYAMLDocument(data); err != nil {
		return fmt.Errorf("parsing %s for staging: %w", src, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parsing %s for staging: %w", src, err)
	}
	if localWorkflowsOnly && factoryYAMLHasAliasOrMerge(&doc) {
		return fmt.Errorf("parsing %s for staging: YAML aliases and merge keys are not allowed in hosted workflows", src)
	}
	// Expand aliases before removing anchored or qualified nodes. Otherwise a
	// sensitive replacement can leave an alias pointing at an anchor which no
	// longer exists in the staged document.
	expanded, err := cloneFactoryYAMLNode(&doc, make(map[*yaml.Node]bool))
	if err != nil {
		return fmt.Errorf("parsing %s for staging: %w", src, err)
	}
	doc = *expanded
	if resolved != nil {
		if err := overlayFactoryResolvedYAML(&doc, *resolved); err != nil {
			return fmt.Errorf("resolving %s for staging: %w", src, err)
		}
	}
	if localWorkflowsOnly {
		filterFactoryQualifiedWorkflows(&doc)
	}
	if err := validateFactoryAuthoredIdentitySecrets(&doc, secrets, factoryAuthoredInputKind(src, dst, resolved, localWorkflowsOnly)); err != nil {
		return err
	}
	sanitizeFactoryYAMLNode(&doc, secrets)
	stripFactoryYAMLComments(&doc, make(map[*yaml.Node]bool))
	data, err = yaml.Marshal(&doc)
	if err != nil {
		return fmt.Errorf("sanitizing %s for staging: %w", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return err
	}
	return nil
}

func factoryYAMLHasAliasOrMerge(node *yaml.Node) bool {
	if node == nil {
		return false
	}
	if node.Kind == yaml.AliasNode {
		return true
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "<<" {
				return true
			}
		}
	}
	for _, child := range node.Content {
		if factoryYAMLHasAliasOrMerge(child) {
			return true
		}
	}
	return false
}

const (
	factoryYAMLMaxCopyNodes   = 10000
	factoryYAMLMaxCopyAliases = 1000
	factoryYAMLMaxCopyBytes   = 4 << 20
)

type factoryYAMLCopyBudget struct {
	nodes   int
	aliases int
	bytes   int
}

// cloneFactoryYAMLNode makes an independent staging tree with aliases expanded
// and anchors removed. Cyclic aliases and expansion beyond a fixed budget are
// rejected rather than risking recursion, exponential growth, or dangling aliases.
func cloneFactoryYAMLNode(node *yaml.Node, active map[*yaml.Node]bool) (*yaml.Node, error) {
	return cloneFactoryYAMLNodeWithBudget(node, active, &factoryYAMLCopyBudget{})
}

func cloneFactoryYAMLNodeWithBudget(node *yaml.Node, active map[*yaml.Node]bool, budget *factoryYAMLCopyBudget) (*yaml.Node, error) {
	if node == nil {
		return nil, nil
	}
	budget.nodes++
	if budget.nodes > factoryYAMLMaxCopyNodes {
		return nil, fmt.Errorf("YAML expansion exceeds the staging node limit")
	}
	if node.Kind == yaml.AliasNode {
		budget.aliases++
		if budget.aliases > factoryYAMLMaxCopyAliases {
			return nil, fmt.Errorf("YAML expansion exceeds the staging alias limit")
		}
	}
	budget.bytes += len(node.Value) + len(node.HeadComment) + len(node.LineComment) + len(node.FootComment)
	if budget.bytes > factoryYAMLMaxCopyBytes {
		return nil, fmt.Errorf("YAML expansion exceeds the staging size limit")
	}
	if active[node] {
		return nil, fmt.Errorf("cyclic YAML alias")
	}
	active[node] = true
	defer delete(active, node)
	if node.Kind == yaml.AliasNode {
		if node.Alias == nil {
			return nil, fmt.Errorf("YAML alias has no target")
		}
		return cloneFactoryYAMLNodeWithBudget(node.Alias, active, budget)
	}
	cloned := *node
	cloned.Anchor = ""
	cloned.Alias = nil
	cloned.Content = nil
	for _, child := range node.Content {
		clonedChild, err := cloneFactoryYAMLNodeWithBudget(child, active, budget)
		if err != nil {
			return nil, err
		}
		cloned.Content = append(cloned.Content, clonedChild)
	}
	return &cloned, nil
}

func factoryAuthoredInputKind(src, dst string, resolved *factory.FactoryConfig, localWorkflowsOnly bool) string {
	if localWorkflowsOnly {
		return "workflows"
	}
	if resolved != nil {
		return "config"
	}
	for _, name := range []string{filepath.Base(src), filepath.Base(dst)} {
		switch name {
		case factoryStagedConfigName:
			return "config"
		case factoryStagedItemsName:
			return "items"
		case factoryStagedWorkflowsName:
			return "workflows"
		case factoryStagedContextName:
			return "context"
		}
	}
	return "generic"
}

func factoryYAMLIdentityField(key string) bool {
	switch factoryNormalizeName(key) {
	case "id", "workflow", "dir", "model", "tags", "context", "name", "source", "repo", "path", "dest", "destination",
		"bucket", "table", "namespace", "prefix", "logsbucket", "logsprefix", "project", "runtime", "target", "harness", "region", "account",
		"dispatch", "store", "url", "endpoint", "runtimearn", "factoryapiurl", "factoryapisecretarn", "secretarn",
		"basedir", "startup", "shutdown", "dispatchagentcoreproject", "dispatchagentcoreruntime", "dispatchagentcorefactoryapiurl", "excludes",
		"dispatchagentcoregateway", "dispatchagentcoregatewaytokenenv", "dispatchagentcoreregion", "dispatchagentcoretarget",
		"tokenenv", "gatewaytokenenv", "apitokenenv", "worktokenenv":
		return true
	}
	return false
}

func factoryStructuralYAMLKey(key string) bool {
	switch factoryNormalizeName(key) {
	case "id", "instructions", "workflow", "dir", "model", "tags", "priority", "name", "steps", "context", "env",
		"workspace", "state", "store", "table", "namespace", "logsbucket", "logsprefix", "bucket", "prefix", "dispatch", "region", "account",
		"harness", "skills", "repos", "source", "path", "dest", "destination", "project", "runtime", "target", "url",
		"endpoint", "basedir", "startup", "shutdown", "dispatchagentcoreproject", "dispatchagentcoreruntime",
		"dispatchagentcorefactoryapiurl", "dispatchagentcoregateway", "dispatchagentcoregatewaytokenenv", "dispatchagentcoreregion",
		"dispatchagentcoretarget", "tokenenv", "gatewaytokenenv", "apitokenenv", "worktokenenv", "maxtokens", "maxiterations",
		"timeoutseconds", "createifnotexists", "excludes", "version", "scaffoldcontractversion", "runtimearn",
		"factoryapiurl", "factoryapisecretarn":
		return true
	}
	return false
}

// validateFactoryAuthoredIdentitySecrets refuses to rewrite executable identity
// through redaction. Prompt text and sensitive values may be redacted; IDs,
// workflow names, step names, tags, context IDs, directories and source
// coordinates must instead stop the deploy.
func validateFactoryAuthoredIdentitySecrets(doc *yaml.Node, secrets []string, kind string) error {
	if doc == nil {
		return nil
	}
	var walk func(*yaml.Node, []string, bool, bool) error
	walk = func(node *yaml.Node, path []string, allow, identity bool) error {
		if node == nil {
			return nil
		}
		if node.Kind == yaml.ScalarNode {
			if identity && !allow && factoryContainsSecret(node.Value, secrets) {
				return fmt.Errorf("refusing to stage %s: secret value in an executable identity field", kind)
			}
			return nil
		}
		if node.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(node.Content); i += 2 {
				key, value := node.Content[i], node.Content[i+1]
				childPath := append(append([]string(nil), path...), key.Value)
				if factoryNormalizeName(key.Value) == "dispatchagentcoregatewaytokenenv" && (value.Kind != yaml.ScalarNode || !factoryValidEnvName(value.Value)) {
					return fmt.Errorf("refusing to stage %s: gateway token field must name an environment variable", kind)
				}
				if !allow && factoryContainsSecret(key.Value, secrets) && !factorySensitiveConfigKey(key.Value) && !factoryStructuralYAMLKey(key.Value) {
					return fmt.Errorf("refusing to stage %s: secret value in a YAML identity key", kind)
				}
				if kind == "workflows" && len(path) == 0 && factoryContainsSecret(key.Value, secrets) {
					return fmt.Errorf("refusing to stage workflows: secret value in a workflow name")
				}
				if kind == "config" && len(path) == 1 && path[0] == "env" && factoryContainsSecret(key.Value, secrets) {
					return fmt.Errorf("refusing to stage config: secret value in an environment variable name")
				}
				childAllow, childIdentity := allow, identity || factoryYAMLIdentityField(key.Value)
				if key.Value == "instructions" || key.Value == "env" {
					childAllow, childIdentity = true, false
				}
				if factorySensitiveConfigKey(key.Value) && !factoryYAMLIdentityField(key.Value) {
					childAllow, childIdentity = true, false
				}
				if err := walk(value, childPath, childAllow, childIdentity); err != nil {
					return err
				}
			}
			return nil
		}
		for _, child := range node.Content {
			if err := walk(child, path, allow, identity); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(doc, nil, false, false)
}

func factoryYAMLKeyExists(mapping *yaml.Node, key string) bool {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return true
		}
	}
	return false
}

func factoryYAMLSet(mapping *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content[i+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, factoryYAMLScalar(key), value)
}

func factoryYAMLEnsureMapping(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			if mapping.Content[i+1].Kind == yaml.MappingNode {
				return mapping.Content[i+1]
			}
			mapping.Content[i+1] = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			return mapping.Content[i+1]
		}
	}
	child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	factoryYAMLSet(mapping, key, child)
	return child
}

func factoryYAMLSetStringIfNeeded(mapping *yaml.Node, key, value string) {
	if value == "" && !factoryYAMLKeyExists(mapping, key) {
		return
	}
	factoryYAMLSet(mapping, key, factoryYAMLScalar(value))
}

func factoryYAMLSetIntIfNeeded(mapping *yaml.Node, key string, value int) {
	if value == 0 && !factoryYAMLKeyExists(mapping, key) {
		return
	}
	factoryYAMLSet(mapping, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(value)})
}

func factoryYAMLSetBoolIfNeeded(mapping *yaml.Node, key string, value bool) {
	if !value && !factoryYAMLKeyExists(mapping, key) {
		return
	}
	factoryYAMLSet(mapping, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(value)})
}

func overlayFactoryResolvedYAML(doc *yaml.Node, hc factory.FactoryConfig) error {
	if doc == nil {
		return fmt.Errorf("the configuration document is empty")
	}
	root := doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) != 1 {
			return fmt.Errorf("the configuration document must contain one mapping")
		}
		root = doc.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("the configuration root must be a mapping")
	}
	factoryYAMLSetStringIfNeeded(root, "dispatch", hc.Dispatch)
	factoryYAMLSetStringIfNeeded(root, "model", hc.Model)
	factoryYAMLSetStringIfNeeded(root, "prompt", hc.Prompt)
	factoryYAMLSetStringIfNeeded(root, "dispatch-agentcore-factory-api-url", hc.DispatchAgentcoreFactoryAPIURL)
	factoryYAMLSetIntIfNeeded(root, "max-iterations", hc.MaxIterations)
	factoryYAMLSetIntIfNeeded(root, "max-tokens", hc.MaxTokens)
	factoryYAMLSetIntIfNeeded(root, "timeout-seconds", hc.TimeoutSeconds)
	if hc.Workspace != nil {
		workspace := factoryYAMLEnsureMapping(root, "workspace")
		factoryYAMLSetStringIfNeeded(workspace, "store", hc.Workspace.Store)
		factoryYAMLSetStringIfNeeded(workspace, "bucket", hc.Workspace.Bucket)
		factoryYAMLSetStringIfNeeded(workspace, "prefix", hc.Workspace.Prefix)
		factoryYAMLSetStringIfNeeded(workspace, "region", hc.Workspace.Region)
		factoryYAMLSetBoolIfNeeded(workspace, "create-if-not-exists", hc.Workspace.CreateIfNotExists)
		if hc.Workspace.Excludes != nil {
			sequence := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			for _, exclude := range hc.Workspace.Excludes {
				sequence.Content = append(sequence.Content, factoryYAMLScalar(exclude))
			}
			factoryYAMLSet(workspace, "excludes", sequence)
		}
	}
	if hc.State != nil {
		state := factoryYAMLEnsureMapping(root, "state")
		factoryYAMLSetStringIfNeeded(state, "store", hc.State.Store)
		factoryYAMLSetStringIfNeeded(state, "table", hc.State.Table)
		factoryYAMLSetStringIfNeeded(state, "namespace", hc.State.Namespace)
		factoryYAMLSetStringIfNeeded(state, "logs-bucket", hc.State.LogsBucket)
		factoryYAMLSetStringIfNeeded(state, "logs-prefix", hc.State.LogsPrefix)
		factoryYAMLSetStringIfNeeded(state, "region", hc.State.Region)
	}
	return nil
}

func filterFactoryQualifiedWorkflows(doc *yaml.Node) {
	if doc == nil {
		return
	}
	root := doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) != 1 {
			return
		}
		root = doc.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return
	}
	content := root.Content[:0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if workflowrepo.IsQualified(root.Content[i].Value) {
			continue
		}
		content = append(content, root.Content[i], root.Content[i+1])
	}
	root.Content = content
}

func sanitizeFactoryYAMLNode(node *yaml.Node, secrets []string) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode {
		// Redact values, never mapping keys or arbitrary serialized bytes. A
		// short secret which happens to occur in a field name must cause the
		// final refusal scan, not silently change the schema.
		if node.Tag == "!!str" {
			node.Value = redactFactoryString(node.Value, secrets)
		}
		return
	}
	if node.Kind == yaml.DocumentNode {
		for _, child := range node.Content {
			sanitizeFactoryYAMLNode(child, secrets)
		}
		return
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			value := node.Content[i+1]
			if key == "env" && value.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(value.Content); j += 2 {
					envName := value.Content[j].Value
					value.Content[j+1] = factoryYAMLScalar("{env:" + envName + "}")
				}
				continue
			}
			if factorySensitiveConfigKey(key) && !factoryYAMLIdentityField(key) {
				node.Content[i+1] = factoryYAMLScalar("[redacted]")
				continue
			}
			sanitizeFactoryYAMLNode(value, secrets)
		}
		return
	}
	for _, child := range node.Content {
		sanitizeFactoryYAMLNode(child, secrets)
	}
}

func stripFactoryYAMLComments(node *yaml.Node, seen map[*yaml.Node]bool) {
	if node == nil || seen[node] {
		return
	}
	seen[node] = true
	node.HeadComment = ""
	node.LineComment = ""
	node.FootComment = ""
	for _, child := range node.Content {
		stripFactoryYAMLComments(child, seen)
	}
	stripFactoryYAMLComments(node.Alias, seen)
}

func factoryYAMLScalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func factorySensitiveConfigKey(key string) bool {
	normalized := factoryNormalizeName(key)
	// These fields name a variable or an invocation limit; they do not contain
	// a credential value. In particular, max-tokens must remain an integer in
	// staged YAML rather than becoming the string "[redacted]".
	switch normalized {
	case "tokenenv", "gatewaytokenenv", "apitokenenv", "worktokenenv", "dispatchagentcoregatewaytokenenv", "maxtokens":
		return false
	}
	return factorySensitiveName(key)
}

func factorySensitiveName(name string) bool {
	normalized := factoryNormalizeName(name)
	for _, part := range []string{"token", "secret", "password", "credential", "apikey", "accesskey", "privatekey"} {
		if strings.Contains(normalized, part) {
			return true
		}
	}
	return false
}

func factoryNormalizeName(name string) string {
	name = strings.ToLower(name)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r == '.' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, name)
}

func factoryAddCommentCandidate(add func(string), value string) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return
	}
	add(raw)
	candidate := strings.Trim(raw, "[]{}(),")
	if len(candidate) >= 2 && ((candidate[0] == '"' && candidate[len(candidate)-1] == '"') || (candidate[0] == '\'' && candidate[len(candidate)-1] == '\'')) {
		candidate = candidate[1 : len(candidate)-1]
	}
	if candidate == "" {
		return
	}
	add(candidate)
	add(factoryDecodeEscapedText(candidate))
}

// factoryCollectMalformedCommentSecrets collects tolerant scalar candidates
// from every sensitive comment assignment. Valid YAML is handled by the normal
// walker too; this extra pass ensures malformed trailing flow text cannot hide
// a nested value from the final staged-file scan.
func factoryCollectMalformedCommentSecrets(text string, add func(string)) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
		key, value, ok := strings.Cut(line, ":")
		if !ok || !factorySensitiveConfigKey(strings.TrimSpace(key)) {
			continue
		}
		value = strings.TrimSpace(value)
		factoryAddCommentCandidate(add, value)
		runes := []rune(value)
		var token strings.Builder
		var quote rune
		flush := func() {
			if token.Len() > 0 {
				factoryAddCommentCandidate(add, token.String())
				token.Reset()
			}
		}
		for i := 0; i < len(runes); i++ {
			r := runes[i]
			if quote != 0 {
				token.WriteRune(r)
				if r == '\\' && quote == '"' && i+1 < len(runes) {
					i++
					token.WriteRune(runes[i])
					continue
				}
				if r == quote {
					if quote == '\'' && i+1 < len(runes) && runes[i+1] == '\'' {
						i++
						token.WriteRune(runes[i])
						continue
					}
					quote = 0
					flush()
				}
				continue
			}
			if r == '"' || r == '\'' {
				flush()
				quote = r
				token.WriteRune(r)
				continue
			}
			if unicode.IsSpace(r) || strings.ContainsRune("[]{}(),:", r) {
				flush()
				continue
			}
			token.WriteRune(r)
		}
		flush()
	}
}

// factoryYAMLSecretValues collects values beneath sensitive YAML keys before
// sanitization. Nested sequences, mappings and aliases are included, and
// sensitive assignments in comments are collected before comments are removed
// from the staged document.
func factoryYAMLSecretValues(paths ...string) []string {
	seenValues := map[string]bool{}
	var values []string
	add := func(value string) {
		if value != "" && !seenValues[value] {
			seenValues[value] = true
			values = append(values, value)
		}
	}
	var collectValues func(*yaml.Node, map[*yaml.Node]bool)
	collectValues = func(node *yaml.Node, seen map[*yaml.Node]bool) {
		if node == nil || seen[node] {
			return
		}
		seen[node] = true
		if node.Kind == yaml.ScalarNode {
			add(node.Value)
			return
		}
		if node.Kind == yaml.MappingNode {
			// Credentials can be represented as a mapping whose keys, rather
			// than only its values, contain the secret material.
			for _, child := range node.Content {
				collectValues(child, seen)
			}
			return
		}
		for _, child := range node.Content {
			collectValues(child, seen)
		}
		collectValues(node.Alias, seen)
	}
	var walk func(*yaml.Node, map[*yaml.Node]bool, bool)
	walk = func(node *yaml.Node, seen map[*yaml.Node]bool, parseComments bool) {
		if node == nil || seen[node] {
			return
		}
		seen[node] = true
		if parseComments {
			for _, comment := range []string{node.HeadComment, node.LineComment, node.FootComment} {
				text := strings.TrimSpace(comment)
				text = strings.TrimSpace(strings.TrimLeft(text, "#"))
				if text == "" {
					continue
				}
				factoryCollectMalformedCommentSecrets(text, add)
				commentDecoder := yaml.NewDecoder(strings.NewReader(text))
				for {
					var commentDocument yaml.Node
					err := commentDecoder.Decode(&commentDocument)
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						break
					}
					walk(&commentDocument, seen, false)
				}
			}
		}
		if node.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(node.Content); i += 2 {
				key, value := node.Content[i], node.Content[i+1]
				if factorySensitiveConfigKey(key.Value) {
					collectValues(value, make(map[*yaml.Node]bool))
				}
				walk(key, seen, parseComments)
				walk(value, seen, parseComments)
			}
			return
		}
		for _, child := range node.Content {
			walk(child, seen, parseComments)
		}
		walk(node.Alias, seen, parseComments)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue // the staging read below reports the actual input error
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var document yaml.Node
			err := decoder.Decode(&document)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				break
			}
			walk(&document, make(map[*yaml.Node]bool), true)
		}
	}
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	return values
}

// factorySecretValues collects values that must not appear in staged text.
// Environment variable names are retained in metadata, never these values.
func factorySecretValues(hc factory.FactoryConfig, extra ...string) []string {
	seen := map[string]bool{}
	var values []string
	add := func(value string) {
		if value != "" && !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	for _, value := range hc.Env {
		// Every env value is replaced in factory.yaml. Include all of them in
		// the whole-file scan as a second line of defence against a secret
		// repeated in prompt, a lifecycle script, or another YAML file.
		add(value)
	}
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && factorySensitiveName(key) {
			add(value)
		}
	}
	for _, value := range extra {
		add(value)
	}
	// Replace longer values first so a short value cannot leave a fragment of
	// a longer token behind.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	return values
}

func factoryYAMLNodeHasDuplicateKeys(node *yaml.Node, seen map[*yaml.Node]bool) bool {
	if node == nil || seen[node] {
		return false
	}
	seen[node] = true
	if node.Kind == yaml.MappingNode {
		keys := make(map[string]bool)
		for i := 0; i+1 < len(node.Content); i += 2 {
			identity, ok := yamlutil.MappingKeyIdentity(node.Content[i])
			if !ok {
				continue
			}
			if keys[identity] {
				return true
			}
			keys[identity] = true
		}
	}
	for _, child := range node.Content {
		if factoryYAMLNodeHasDuplicateKeys(child, seen) {
			return true
		}
	}
	return factoryYAMLNodeHasDuplicateKeys(node.Alias, seen)
}

func factoryAssertNoSecrets(path string, secrets []string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, secret := range secrets {
		if secret != "" && bytes.Contains(data, []byte(secret)) {
			return fmt.Errorf("refusing to stage %s: it contains a secret value", filepath.Base(path))
		}
	}
	extension := strings.ToLower(filepath.Ext(path))
	// Use encoding/json for valid JSON. go-yaml rejects some valid JSON escape
	// forms and only decodes the first YAML document, so neither is a sufficient
	// substitute for a structured secret scan.
	if json.Valid(data) {
		found, err := factoryJSONDataContainsSecret(data, secrets)
		if err != nil {
			return fmt.Errorf("refusing to stage %s: invalid JSON: %v", filepath.Base(path), err)
		}
		if found {
			return fmt.Errorf("refusing to stage %s: it contains a secret value", filepath.Base(path))
		}
		return nil
	}
	if extension == ".json" {
		return fmt.Errorf("refusing to stage %s: invalid JSON", filepath.Base(path))
	}
	if extension == ".yaml" || extension == ".yml" {
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var document yaml.Node
			err := decoder.Decode(&document)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				// A malformed structured input must not turn a failed decoded scan
				// into success. Do not include the parser's source excerpt in the
				// error because it may itself contain a credential.
				return fmt.Errorf("refusing to stage %s: invalid YAML", filepath.Base(path))
			}
			if factoryYAMLNodeHasDuplicateKeys(&document, make(map[*yaml.Node]bool)) {
				return fmt.Errorf("refusing to stage %s: duplicate YAML mapping key", filepath.Base(path))
			}
			if factoryYAMLNodeContainsSecret(&document, secrets) {
				return fmt.Errorf("refusing to stage %s: it contains a secret value", filepath.Base(path))
			}
		}
	}
	return nil
}

// factoryJSONDataContainsSecret walks JSON tokens rather than decoding into a
// map. Duplicate keys therefore cannot hide an earlier secret behind a later
// safe value, and every key is scanned as well as every value.
func factoryJSONDataContainsSecret(data []byte, secrets []string) (bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func() (bool, error)
	walk = func() (bool, error) {
		token, err := decoder.Token()
		if err != nil {
			return false, err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			if text, ok := token.(string); ok && factoryContainsSecret(text, secrets) {
				return true, nil
			}
			return false, nil
		}
		switch delim {
		case '{':
			seen := make(map[string]bool)
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return false, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return false, fmt.Errorf("invalid JSON object key")
				}
				if factoryContainsSecret(key, secrets) {
					return true, nil
				}
				if seen[key] {
					return false, fmt.Errorf("duplicate JSON object field")
				}
				seen[key] = true
				found, err := walk()
				if err != nil || found {
					return found, err
				}
			}
			if _, err := decoder.Token(); err != nil {
				return false, err
			}
			return false, nil
		case '[':
			for decoder.More() {
				found, err := walk()
				if err != nil || found {
					return found, err
				}
			}
			if _, err := decoder.Token(); err != nil {
				return false, err
			}
			return false, nil
		default:
			return false, fmt.Errorf("invalid JSON delimiter")
		}
	}
	found, err := walk()
	if err != nil || found {
		return found, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return false, fmt.Errorf("multiple JSON values")
		}
		return false, err
	}
	return false, nil
}

// factoryDecodeEscapedText decodes the common JSON/YAML backslash escapes in
// a comment or other malformed structured fragment. It is used only for
// detection; it never becomes staged content.
func factoryDecodeEscapedText(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if text[i] != '\\' {
			out.WriteByte(text[i])
			i++
			continue
		}
		if i+1 >= len(text) {
			out.WriteByte('\\')
			break
		}
		escape := text[i+1]
		digits := 0
		switch escape {
		case 'u':
			digits = 4
		case 'U':
			digits = 8
		case 'x':
			digits = 2
		}
		if digits > 0 && i+2+digits <= len(text) {
			if value, err := strconv.ParseUint(text[i+2:i+2+digits], 16, 32); err == nil {
				r := rune(value)
				consumed := 2 + digits
				if digits == 4 && utf16.IsSurrogate(r) && i+consumed+6 <= len(text) && text[i+consumed:i+consumed+2] == "\\u" {
					if low, lowErr := strconv.ParseUint(text[i+consumed+2:i+consumed+6], 16, 32); lowErr == nil {
						lowRune := rune(low)
						if utf16.IsSurrogate(lowRune) {
							r = utf16.DecodeRune(r, lowRune)
							consumed += 6
						}
					}
				}
				out.WriteRune(r)
				i += consumed
				continue
			}
		}
		switch escape {
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case 'b':
			out.WriteByte('\b')
		case 'f':
			out.WriteByte('\f')
		case '0':
			out.WriteByte(0)
		case 'a':
			out.WriteByte('\a')
		case 'v':
			out.WriteByte('\v')
		case 'e':
			out.WriteByte(0x1b)
		case 'N':
			out.WriteRune('\u0085')
		case '_':
			out.WriteRune('\u00a0')
		case 'L':
			out.WriteRune('\u2028')
		case 'P':
			out.WriteRune('\u2029')
		case ' ':
			out.WriteByte(' ')
		default:
			// This covers \/, \\, \", \' and YAML's other escaped
			// punctuation without interpreting the surrounding document.
			out.WriteByte(escape)
		}
		i += 2
	}
	return out.String()
}

func factoryTextContainsSecret(text string, secrets []string) bool {
	if factoryContainsSecret(text, secrets) {
		return true
	}
	return factoryContainsSecret(factoryDecodeEscapedText(text), secrets)
}

func factoryYAMLCommentContainsSecret(comment string, secrets []string) bool {
	text := strings.TrimSpace(comment)
	text = strings.TrimSpace(strings.TrimLeft(text, "#"))
	if text == "" {
		return false
	}
	// Check the raw fragment as well as its decoded form before attempting a
	// YAML parse. A malformed comment must not fail open.
	if factoryTextContainsSecret(text, secrets) {
		return true
	}
	decoder := yaml.NewDecoder(strings.NewReader(text))
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil {
			return false
		}
		if factoryYAMLNodeContainsSecret(&document, secrets) {
			return true
		}
	}
}

func factoryYAMLNodeContainsSecret(node *yaml.Node, secrets []string) bool {
	return factoryYAMLNodeContainsSecretSeen(node, secrets, make(map[*yaml.Node]bool))
}

func factoryYAMLNodeContainsSecretSeen(node *yaml.Node, secrets []string, seen map[*yaml.Node]bool) bool {
	if node == nil || seen[node] {
		return false
	}
	seen[node] = true
	if node.Kind == yaml.ScalarNode && factoryContainsSecret(node.Value, secrets) {
		return true
	}
	for _, comment := range []string{node.HeadComment, node.LineComment, node.FootComment} {
		if factoryYAMLCommentContainsSecret(comment, secrets) {
			return true
		}
	}
	for _, child := range node.Content {
		if factoryYAMLNodeContainsSecretSeen(child, secrets, seen) {
			return true
		}
	}
	return node.Alias != nil && factoryYAMLNodeContainsSecretSeen(node.Alias, secrets, seen)
}

// factoryAssertNoSecretsInTree applies the same scan to immutable context
// assets. WalkDir does not follow symlinks; refuse them explicitly rather than
// risking an external read or packaging a link that a hosted runtime could
// resolve outside the attempt workspace.
func factoryAssertNoSecretsInTree(root string, secrets []string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to stage %s: context assets may not contain symbolic links", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to stage %s: context assets must be regular files", path)
		}
		return factoryAssertNoSecrets(path, secrets)
	})
}

// writeFactoryMetadata writes the selected backend's non-secret runtime
// metadata. Environment is a sorted list of variable names, not a map of
// values; token fields contain variable names only.
func writeFactoryMetadata(path string, opts factoryStageOptions) error {
	environment := make([]string, 0, len(opts.Input.Config.Env))
	for name := range opts.Input.Config.Env {
		environment = append(environment, name)
	}
	sort.Strings(environment)
	details := factoryStateDetailsFor(opts.Input.Config, nil)
	metadata := map[string]any{
		"version":         1,
		"dispatch":        opts.Input.Config.Dispatch,
		"harness":         opts.Input.Config.Harness,
		"environment":     environment,
		"factoryTokenEnv": factory.TokenEnvVar,
		"gatewayTokenEnv": opts.GatewayTokenEnv,
		"config":          factoryStagedConfigName,
		"items":           factoryStagedItemsName,
		"state": map[string]string{
			"table":     details.Table,
			"namespace": details.Namespace,
			"logBucket": details.LogBucket,
			"logPrefix": details.LogPrefix,
		},
		"workspace": map[string]string{
			"store":  "s3",
			"bucket": details.WorkspaceBucket,
			"prefix": details.WorkspacePrefix,
		},
	}
	if opts.GatewayURL != "" {
		metadata["gateway"] = opts.GatewayURL
	}
	if opts.RuntimeMetadataPath != "" {
		metadata["runtime"] = factoryStagedRuntimeMetadata
	}
	if opts.Input.WorkflowsExists {
		metadata["workflows"] = factoryStagedWorkflowsName
	}
	if opts.Input.ResolvedWorkflowsExists {
		metadata["workflowsResolved"] = factory.ResolvedWorkflowsFile
	}
	if opts.Input.ContextExists {
		metadata["context"] = factoryStagedContextName
		metadata["contextManifest"] = factory.ContextManifestFile
		metadata["contextAssets"] = factory.ContextAssetsDirectory
	}
	data, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	return factoryAssertNoSecrets(path, factorySecretValues(opts.Input.Config, opts.APIToken, opts.GatewayToken))
}

// factoryAPIFunctionName selects the API Lambda by its stable CDK logical-name
// marker. AgentCore deployments also contain a dispatcher Lambda with the same
// stack prefix; it must never be reported as the API.
func factoryAPIFunctionName(names []string) string {
	for _, name := range names {
		if strings.HasPrefix(name, factoryStackName) && strings.Contains(name, factoryAPIFunctionLogicalMarker) {
			return name
		}
	}
	return ""
}

// readFactoryFunctionInfo is the small local AWS adapter used until the
// shared cloud package gains a factory-specific reader. It lists only the
// factory function prefix and reads configuration, never environment values.
func readFactoryFunctionInfo(ctx context.Context, cfg aws.Config) (factoryFunctionInfo, error) {
	client := lambda.NewFromConfig(cfg)
	var functionName string
	var marker *string
	for functionName == "" {
		listed, err := client.ListFunctions(ctx, &lambda.ListFunctionsInput{Marker: marker})
		if err != nil {
			return factoryFunctionInfo{}, fmt.Errorf("reading the hosted factory function: %w", err)
		}
		var names []string
		for _, fn := range listed.Functions {
			names = append(names, aws.ToString(fn.FunctionName))
		}
		if name := factoryAPIFunctionName(names); name != "" {
			functionName = name
			break
		}
		if functionName != "" || listed.NextMarker == nil {
			break
		}
		marker = listed.NextMarker
	}
	if functionName == "" {
		return factoryFunctionInfo{}, fmt.Errorf("the hosted factory API is not deployed — no function matches %s with logical marker %s", factoryStackName, factoryAPIFunctionLogicalMarker)
	}
	config, err := client.GetFunctionConfiguration(ctx, &lambda.GetFunctionConfigurationInput{FunctionName: aws.String(functionName)})
	if err != nil {
		return factoryFunctionInfo{}, fmt.Errorf("reading the hosted factory function configuration: %w", err)
	}
	info := factoryFunctionInfo{
		Name:           aws.ToString(config.FunctionName),
		Runtime:        string(config.Runtime),
		MemoryMB:       aws.ToInt32(config.MemorySize),
		TimeoutSeconds: aws.ToInt32(config.Timeout),
	}
	if config.LoggingConfig != nil {
		info.LogGroup = aws.ToString(config.LoggingConfig.LogGroup)
	}
	if config.VpcConfig != nil {
		info.VpcID = aws.ToString(config.VpcConfig.VpcId)
		info.SubnetIDs = append(info.SubnetIDs, config.VpcConfig.SubnetIds...)
		info.SecurityGroupIDs = append(info.SecurityGroupIDs, config.VpcConfig.SecurityGroupIds...)
	}
	if config.Environment != nil {
		// This is an allowlist, not a copy of Lambda's environment. In
		// particular SPINLOOP_WORK_API_TOKEN and every credential variable are
		// deliberately excluded.
		variables := config.Environment.Variables
		info.State.Table = variables["SPINLOOP_FACTORY_TABLE"]
		info.State.Namespace = variables["SPINLOOP_FACTORY_NAMESPACE"]
		info.State.LogBucket = variables["SPINLOOP_FACTORY_LOG_BUCKET"]
		info.State.LogPrefix = variables["SPINLOOP_FACTORY_LOG_PREFIX"]
		info.State.WorkspaceBucket = variables["SPINLOOP_FACTORY_WORKSPACE_BUCKET"]
		info.State.WorkspacePrefix = variables["SPINLOOP_FACTORY_WORKSPACE_PREFIX"]
	}
	return info, nil
}
