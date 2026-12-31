package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/factory"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/workspace"
	"gopkg.in/yaml.v3"
)

// factoryStackName is the one CloudFormation stack owned by the hosted
// factory commands. The stack owns the API, its Function URL, the Fargate
// runtime and the shared-state resources; destroy removes that stack only.
const factoryStackName = "cloud-vm-llm-factory"
const factoryDefaultPipeName = "cloud-vm-llm-factory-dispatch"

// The CDK context keys used by factory deploy. They are deliberately names
// and addresses, never token values. The remote stack reads the staged
// configuration from factoryAsset for the rest of the runtime contract.
const (
	factoryAssetContext             = "factoryAsset"
	factoryTableContext             = "factoryTableName"
	factoryNamespaceContext         = "factoryNamespace"
	factoryLogBucketContext         = "factoryLogBucketName"
	factoryLogPrefixContext         = "factoryLogPrefix"
	factoryWorkspaceBucketContext   = "factoryWorkspaceBucket"
	factoryWorkspacePrefixContext   = "factoryWorkspacePrefix"
	factoryGatewayContext           = "factoryGatewayUrl"
	factorySupervisorImageContext   = "factorySupervisorImage"
	factorySupervisorAssetContext   = "factorySupervisorAsset"
	factoryTableExistingContext     = "factoryTableExisting"
	factoryTableStreamContext       = "factoryTableStreamArn"
	factoryLogBucketExistingContext = "factoryLogBucketExisting"
	factoryAPISecretARNContext      = "factoryApiTokenSecretArn"
	factoryRuntimeSecretARNContext  = "factoryRuntimeEnvironmentSecretArn"
	factoryVPCContext               = "factoryVpcId"
	factoryPrivateSubnetContext     = "factoryPrivateSubnetIds"
	factoryPrivateAZContext         = "factoryPrivateSubnetAZs"
	factoryDefaultWorkspacePrefix   = "workspaces"
	factoryDefaultLogPrefix         = factory.DefaultLogPrefix
	factoryStagedConfigDir          = "config"
	factoryStagedItemsName          = "work.yaml"
	factoryStagedWorkflowsName      = "workflows.yaml"
	factoryStagedMetadataName       = "metadata.json"
	factoryStagedConfigName         = "factory.yaml"
	factoryStagedBinaryName         = "bootstrap"
	factoryStagedZipName            = "factory.zip"
	factoryFunctionURLOutputKeys    = "FactoryUrl,FactoryURL,FactoryFunctionUrl,FactoryFunctionURL,FactoryApiUrl,FactoryAPIUrl,FunctionUrl,FunctionURL,ApiUrl,APIUrl"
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
}

// factoryResourceAdoption records live create-versus-import decisions. Only
// names and the table stream ARN cross into CDK context; credentials never do.
type factoryResourceAdoption struct {
	TableExisting     bool
	TableStreamARN    string
	LogBucketExisting bool
}

type factoryStatusOptions struct {
	ConfigPath string
	ItemsPath  string
	Region     string
	Verbose    bool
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
	WorkflowsPath   string
	Workflows       map[string][]factory.WorkflowStep
	WorkflowsExists bool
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
	factoryEnsureSecretsFn        = cloud.EnsureFactorySecrets
	factoryDeleteSecretsFn        = cloud.DeleteFactorySecrets
	factoryDeleteSecretsCreatedFn = cloud.DeleteFactorySecretsCreated
	factoryDisablePipeFn          = cloud.DisableFactoryPipe
	factoryDrainTasksFn           = cloud.DrainFactoryTasks
)

// factoryDeployCmd deploys the hosted factory API and its Fargate runtime.
// The parent factory command registers this with status and destroy.
func factoryDeployCmd() *cobra.Command {
	opts := factoryDeployOptions{ItemsPath: "./work.yaml"}
	c := &cobra.Command{
		Use:   "deploy",
		Short: "deploy the hosted factory to AWS Lambda and Fargate",
		Long: `deploys the hosted factory API to AWS Lambda and its item supervisors
to ECS Fargate. The factory.yaml must use DynamoDB state, an S3 workspace
store and dispatch: fargate. The deploy stages a linux/arm64 bootstrap and
sanitized configuration, then drives the version-matched remote CDK project.
The plan is shown before anything is built or changed; --dry-run changes
nothing and --yes skips confirmation.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			if !c.Flags().Changed("fleet") {
				opts.FleetPath = resolvedFleetFile()
			}
			return runFactoryDeploy(opts)
		},
	}
	fs := c.Flags()
	fs.StringVar(&opts.ConfigPath, "factory-config", "", "the hosted factory.yaml (default: factory.yaml beside the items file)")
	fs.StringVar(&opts.ItemsPath, "items", "./work.yaml", "the work items file to stage")
	fs.StringVar(&opts.WorkflowsPath, "workflows", "", "the workflows.yaml to stage (default: beside factory.yaml)")
	fs.StringVarP(&opts.FleetPath, "fleet", "f", "", "optional fleet file supplying the gateway address and token variable")
	fs.StringVar(&opts.Gateway, "gateway", "", "the fleet gateway address (overrides the fleet file)")
	fs.StringVar(&opts.TokenEnv, "token-env", "", "the environment variable holding the gateway token (default: the fleet section or OPENAI_API_KEY)")
	fs.StringVar(&opts.APIToken, "api-token", "", "the factory API bearer token (default: SPINLOOP_WORK_API_TOKEN; never staged)")
	fs.StringVar(&opts.GatewayToken, "gateway-token", "", "the gateway bearer token (default: the variable named by --token-env; never staged)")
	fs.StringVar(&opts.Ref, "ref", "", "git ref of remote/ to download (default: matches this binary)")
	fs.StringVar(&opts.Dir, "dir", "", "where to place the downloaded remote/ sources")
	fs.StringVar(&opts.Region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.BoolVarP(&opts.DryRun, "dry-run", "n", false, "print the plan and exit without doing anything")
	fs.BoolVarP(&opts.AssumeYes, "yes", "y", false, "skip the confirmation prompt")
	fs.StringVar(&opts.PackageManager, "package-manager", "", "package manager to use: pnpm or npm (default: auto-detect, preferring pnpm)")
	fs.StringVar(&opts.SupervisorImage, "supervisor-image", "", "existing ECS supervisor image (default: stage one from this binary and the agent image)")
	fs.BoolVar(&opts.AdoptExisting, "adopt-existing", false, "explicitly adopt compatible pre-existing table/log-bucket resources on a fresh deploy")
	fs.SetInterspersed(false)
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "items", compFiles)
	compRegister(c, "workflows", compFiles)
	compRegister(c, "fleet", compFiles)
	compRegister(c, "dir", compFiles)
	return c
}

// factoryStatusCmd reads the deployed stack and function live. It does not
// resolve or print either bearer token.
func factoryStatusCmd() *cobra.Command {
	opts := factoryStatusOptions{ItemsPath: "./work.yaml"}
	c := &cobra.Command{
		Use:   "status",
		Short: "print the hosted factory's live address and diagnostics",
		Long: `prints the hosted factory's Function URL, stack state, Lambda and
log-group diagnostics, and the DynamoDB table, namespace and S3 log bucket.
The reads are live AWS reads; local factory.yaml supplies values only when
the stack does not report them. No token or secret value is printed.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runFactoryStatus(opts)
		},
	}
	fs := c.Flags()
	fs.StringVar(&opts.ConfigPath, "factory-config", "", "the factory.yaml to use for state addresses not reported by the stack")
	fs.StringVar(&opts.ItemsPath, "items", "./work.yaml", "the items file beside which factory.yaml is found by default")
	fs.StringVar(&opts.Region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.BoolVarP(&opts.Verbose, "verbose", "v", false, "print VPC, subnet and security-group diagnostics")
	fs.SetInterspersed(false)
	compRegister(c, "factory-config", compFiles)
	compRegister(c, "items", compFiles)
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
Fargate runtime, pipe and other hosted compute — and nothing else. The
DynamoDB table (including backlog, records and abort asks) and the S3 log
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
func runFactoryDeploy(opts factoryDeployOptions) (retErr error) {
	in, err := loadFactoryDeployInput(opts)
	if err != nil {
		return err
	}
	gatewayURL, gatewayTokenEnv, gatewayToken, err := resolveFactoryGateway(opts)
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

	account := "unknown"
	deployed := false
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
				outputs, err := factoryOutputsFn(ctx, cfgAWS, factoryStackName)
				if err != nil {
					if !opts.DryRun {
						return fmt.Errorf("reading the existing factory stack outputs: %w", err)
					}
				} else if err := factoryCheckExistingStateIdentity(in.Config, outputs); err != nil {
					return err
				}
			}
		}
	} else if !opts.DryRun {
		return fmt.Errorf("resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", credsErr)
	}
	if credsErr == nil {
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
	if err := validateFactoryGateway(gatewayURL, gatewayToken, !opts.DryRun); err != nil {
		return err
	}
	if !opts.DryRun && opts.SupervisorImage == "" {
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

	if credsErr == nil {
		workspaceStore := workspace.NewS3WithRegion(in.Config.Workspace.Bucket, in.Config.Workspace.Prefix, in.Config.Workspace.Excludes, resolvedRegion)
		if err := factoryVerifyWorkspaceFn(workspaceStore); err != nil {
			return fmt.Errorf("verifying the hosted workspace bucket: %w", err)
		}
		if opts.Adoption.LogBucketExisting {
			if err := factoryVerifyLogBucketFn(ctx, cfgAWS, in.Config.State.LogsBucket, in.Config.State.LogPrefix()); err != nil {
				return fmt.Errorf("verifying the hosted log bucket: %w", err)
			}
		}
	}

	stagingDir, err := stageFactoryAsset(ctx, factoryStageOptions{
		Input:           in,
		Version:         version,
		GatewayURL:      gatewayURL,
		GatewayTokenEnv: gatewayTokenEnv,
		APIToken:        apiToken,
		GatewayToken:    gatewayToken,
	}, factoryDownloadBinaryFn, factoryBuildBinaryFn)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stagingDir)
	zipPath := filepath.Join(stagingDir, factoryStagedZipName)

	if err := factoryDownloadFn(ctx, loc.ref, loc.dir); err != nil {
		return err
	}
	env := regionEnv(resolvedRegion)
	// Secret values are written only to Secrets Manager after confirmation.
	// CDK receives their ARNs, never this map, a token, or a JSON document.
	runtimeEnv := map[string]string{}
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
		runtimeEnv["SPINLOOP_FACTORY_GATEWAY_TOKEN"] = gatewayToken
	}
	secrets, err := factoryEnsureSecretsFn(ctx, cfgAWS, in.Config.State.Namespace, apiToken, runtimeEnv)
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
	deployArgs := factoryCDKDeployArgs(zipPath, filepath.Join(stagingDir, "supervisor"), opts.SupervisorImage, in, gatewayURL, pm, opts.Adoption, opts.Secrets)
	deployArgs = append(deployArgs, "-c", "region="+resolvedRegion)
	for _, context := range []struct{ key, value string }{
		{factoryVPCContext, opts.VPCID},
		{factoryPrivateSubnetContext, opts.PrivateSubnetIDs},
		{factoryPrivateAZContext, opts.PrivateSubnetAZs},
	} {
		if context.value != "" {
			deployArgs = append(deployArgs, "-c", context.key+"="+context.value)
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
	fmt.Printf("\nThe hosted factory is deployed.\nFunction URL: %s\n", url)
	fmt.Printf("Shared state: dynamodb table %s, namespace %s\n", details.Table, details.Namespace)
	if details.LogBucket != "" {
		fmt.Printf("Log bucket:   s3://%s/%s/\n", details.LogBucket, details.LogPrefix)
	}
	return pruneSourceCaches(loc)
}

// runFactoryStatus is the body of `spinloop factory status`.
func runFactoryStatus(opts factoryStatusOptions) error {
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
	pipeName := factoryOutput(outputs, "FactoryPipeName", "FactoryPipe")
	if pipeName == "" {
		pipeName = factoryDefaultPipeName
	}
	if err := factoryDisablePipeFn(ctx, cfgAWS, pipeName); err != nil {
		return fmt.Errorf("quiescing the factory dispatch pipe before destroy: %w", err)
	}
	cluster := factoryOutput(outputs, "FactoryClusterName")
	if cluster == "" {
		cluster = "cloud-vm-llm-factory"
	}
	if err := factoryDrainTasksFn(ctx, cfgAWS, cluster); err != nil {
		return fmt.Errorf("draining factory supervisors before destroy: %w", err)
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
func loadFactoryHostingConfig(configPath, itemsPath string, required bool) (factory.FactoryConfig, string, error) {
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
	hc, err := factory.LoadFactoryConfig(configPath, itemsPath)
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
// workspace and the Fargate dispatch backend, with no foreground fallback.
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
	if hc.Dispatch != "fargate" {
		return fmt.Errorf("hosted factory deployment needs dispatch: fargate; bare, docker and agentcore are foreground backends")
	}
	return nil
}

func loadFactoryDeployInput(opts factoryDeployOptions) (factoryHostingInput, error) {
	hc, configPath, err := loadFactoryHostingConfig(opts.ConfigPath, opts.ItemsPath, true)
	if err != nil {
		return factoryHostingInput{}, err
	}
	if err := validateFactoryHostedConfig(hc); err != nil {
		return factoryHostingInput{}, err
	}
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
	items, err := factory.LoadItemsWithWorkflowDefault(itemsPath, hc.DefaultWorkflow())
	if err != nil {
		return factoryHostingInput{}, fmt.Errorf("reading work items file %s: %w", itemsPath, err)
	}
	if err := factory.ValidateHostedModels(items, hc.Model); err != nil {
		return factoryHostingInput{}, fmt.Errorf("validating hosted item models: %w", err)
	}
	configDir := filepath.Dir(configPath)
	workflowsPath := opts.WorkflowsPath
	if workflowsPath == "" {
		workflowsPath = filepath.Join(configDir, factory.WorkflowFile)
	}
	workflows, err := factory.LoadWorkflows(opts.WorkflowsPath, configDir)
	if err != nil {
		return factoryHostingInput{}, err
	}
	workflowsExists := false
	if _, err := os.Stat(workflowsPath); err == nil {
		workflowsExists = true
	} else if !os.IsNotExist(err) {
		return factoryHostingInput{}, fmt.Errorf("reading workflows file %s: %w", workflowsPath, err)
	} else if opts.WorkflowsPath != "" {
		return factoryHostingInput{}, fmt.Errorf("reading workflows file %s: %w", workflowsPath, err)
	}
	if err := factory.ValidateWorkflows(workflows); err != nil {
		return factoryHostingInput{}, err
	}
	if err := factory.CheckItemsWorkflows(items, workflows); err != nil {
		return factoryHostingInput{}, err
	}
	return factoryHostingInput{
		Config:          hc,
		ConfigPath:      configPath,
		ItemsPath:       itemsPath,
		Items:           items,
		WorkflowsPath:   workflowsPath,
		Workflows:       workflows,
		WorkflowsExists: workflowsExists,
	}, nil
}

// resolveFactoryGateway optionally resolves the gateway address and token
// variable for the staged metadata and CDK environment. A missing token is
// left for the deployed API/stack to report; no secret is needed to make a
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
	case factory.TokenEnvVar, "SPINLOOP_API_TOKEN", "CLOUD_VM_LLM_REGION",
		"SPINLOOP_CONTROL_PLANE_VERSION", "SPINLOOP_CLOUD_PACKAGE_MANAGER",
		"ECS_CONTAINER_METADATA_URI_V4":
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
	if supervisorImage != "" {
		args = append(args, "-c", factorySupervisorImageContext+"="+supervisorImage)
	} else if supervisorAssetPath != "" {
		args = append(args, "-c", factorySupervisorAssetContext+"="+supervisorAssetPath)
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
	if secrets.RuntimeEnvironment != "" {
		args = append(args, "-c", factoryRuntimeSecretARNContext+"="+secrets.RuntimeEnvironment)
	}
	return args
}

// renderFactoryDeployPlan prints the complete plan before staging or CDK.
func renderFactoryDeployPlan(opts factoryDeployOptions, in factoryHostingInput, gatewayURL, account, region string, loc sourceLocation, deployed bool, pm packageManager) {
	w := os.Stderr
	details := factoryStateDetailsFor(in.Config, nil)
	fmt.Fprintln(w, "spinloop factory deploy — hosted API on Lambda with Fargate supervisors")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "AWS account:  %s\n", account)
	fmt.Fprintf(w, "Region:       %s\n", region)
	fmt.Fprintf(w, "Factory:      %s\n", in.ConfigPath)
	fmt.Fprintf(w, "Stack:        %s\n", factoryStackName)
	fmt.Fprintf(w, "Items:        %s\n", in.ItemsPath)
	fmt.Fprintf(w, "Workflows:    %s\n", in.WorkflowsPath)
	fmt.Fprintf(w, "Sources:      github.com/spinloop-ai/spinloop @ %s  ->  %s\n", loc.ref, loc.dir)
	if deployed {
		fmt.Fprintln(w, "Note:         the factory stack is already deployed; this will update it.")
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "The factory stack creates or updates:")
	fmt.Fprintln(w, "  • a custom-runtime API Lambda (ARM_64) and its Function URL")
	fmt.Fprintln(w, "  • a DynamoDB table, outbox and stream for shared backlog state")
	fmt.Fprintln(w, "  • an S3 log bucket and bounded-retention log groups")
	fmt.Fprintln(w, "  • an ECS Fargate supervisor runtime and an EventBridge Pipe")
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
	fmt.Fprintln(w, "Cost: Lambda requests/duration, Fargate while supervisors run, DynamoDB and S3 at rest,")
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
	fmt.Fprintln(w, "  • "+factoryStackName+" (API Lambda, Function URL, Fargate runtime, pipe and hosted compute)")
	fmt.Fprintln(w, "  • running factory supervisor tasks are stopped and drained before the stack is removed")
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
		fmt.Fprintln(w, "Cleanup:       the dispatch pipe, ECS tasks and deploy-time secrets will be checked; no CDK destroy is needed")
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
}

// stageFactoryAsset builds the custom-runtime ZIP. The asset directory is
// separate from the ZIP itself, so the existing writeZip helper cannot include
// a recursive copy of factory.zip. Only the three named configuration files
// and sanitized metadata are copied; .env, credential files and token files
// are never walked into the asset.
func stageFactoryAsset(ctx context.Context, opts factoryStageOptions, downloadBinaryFn func(context.Context, string, string) error, buildBinaryFn func(context.Context, string, string) error) (string, error) {
	stagingDir, err := os.MkdirTemp("", "spinloop-factory-")
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		os.RemoveAll(stagingDir)
		return "", err
	}
	assetDir := filepath.Join(stagingDir, "asset")
	configDir := filepath.Join(assetDir, factoryStagedConfigDir)
	if err := os.MkdirAll(configDir, 0o755); err != nil {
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

	secrets := factorySecretValues(opts.Input.Config, opts.APIToken, opts.GatewayToken)
	textFiles := []struct{ src, dst string }{
		{opts.Input.ConfigPath, filepath.Join(configDir, factoryStagedConfigName)},
		{opts.Input.ItemsPath, filepath.Join(configDir, factoryStagedItemsName)},
	}
	if opts.Input.WorkflowsExists {
		textFiles = append(textFiles, struct{ src, dst string }{opts.Input.WorkflowsPath, filepath.Join(configDir, factoryStagedWorkflowsName)})
	}
	sourcePaths := make([]string, 0, len(textFiles))
	for _, file := range textFiles {
		sourcePaths = append(sourcePaths, file.src)
	}
	secrets = append(secrets, factoryYAMLSecretValues(sourcePaths...)...)
	for _, file := range textFiles {
		if err := writeFactorySanitizedYAML(file.src, file.dst, secrets); err != nil {
			return fail(err)
		}
	}
	metadataPath := filepath.Join(configDir, factoryStagedMetadataName)
	if err := writeFactoryMetadata(metadataPath, opts); err != nil {
		return fail(err)
	}
	pathsToCheck := textFilesToPaths(textFiles)
	pathsToCheck = append(pathsToCheck, metadataPath)
	for _, path := range pathsToCheck {
		if err := factoryAssertNoSecrets(path, secrets); err != nil {
			return fail(err)
		}
	}

	// The Fargate task needs the same binary and sanitized configuration, but
	// in an image rather than in the Lambda ZIP. Keep this context outside the
	// API asset so the ZIP contains only the custom-runtime payload.
	supervisorDir := filepath.Join(stagingDir, "supervisor")
	if err := writeFactorySupervisorContext(supervisorDir, binaryPath, configDir, opts.Version); err != nil {
		return fail(err)
	}
	if err := factoryAssertNoSecrets(filepath.Join(supervisorDir, "Dockerfile"), secrets); err != nil {
		return fail(err)
	}

	zipPath := filepath.Join(stagingDir, factoryStagedZipName)
	if err := writeZip(zipPath, assetDir); err != nil {
		return fail(err)
	}
	return stagingDir, nil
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
	if err := copyPath(configDir, filepath.Join(dir, factoryStagedConfigDir)); err != nil {
		return err
	}
	dockerfile := fmt.Sprintf(`FROM %s
USER root
COPY bootstrap /usr/local/bin/spinloop
COPY config /var/task/config
RUN chmod 0755 /usr/local/bin/spinloop \
    && mkdir -p /item/workspace /item/config \
    && chown -R agent:agent /item /var/task/config
USER agent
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

// writeFactorySanitizedYAML copies one YAML input after replacing env values
// with environment references and redacting sensitive keys and known secret
// values. Unknown non-sensitive fields are retained rather than dropping them
// through a FactoryConfig round-trip.
func writeFactorySanitizedYAML(src, dst string, secrets []string) error {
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
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parsing %s for staging: %w", src, err)
	}
	sanitizeFactoryYAMLNode(&doc)
	data, err = yaml.Marshal(&doc)
	if err != nil {
		return fmt.Errorf("sanitizing %s for staging: %w", src, err)
	}
	data = redactFactorySecrets(data, secrets)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return err
	}
	return nil
}

func sanitizeFactoryYAMLNode(node *yaml.Node) {
	if node == nil {
		return
	}
	if node.Kind == yaml.DocumentNode {
		for _, child := range node.Content {
			sanitizeFactoryYAMLNode(child)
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
			if factorySensitiveConfigKey(key) {
				node.Content[i+1] = factoryYAMLScalar("[redacted]")
				continue
			}
			sanitizeFactoryYAMLNode(value)
		}
		return
	}
	for _, child := range node.Content {
		sanitizeFactoryYAMLNode(child)
	}
}

func factoryYAMLScalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func factorySensitiveConfigKey(key string) bool {
	normalized := factoryNormalizeName(key)
	// These fields name a variable; they do not contain its value.
	switch normalized {
	case "tokenenv", "gatewaytokenenv", "apitokenenv", "worktokenenv":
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
	return strings.NewReplacer("-", "", "_", "", ".", "").Replace(name)
}

// factoryYAMLSecretValues collects scalar values beneath sensitive YAML keys
// before sanitization. This covers credentials written directly into a config
// as well as the same value repeated in a non-sensitive field.
func factoryYAMLSecretValues(paths ...string) []string {
	seen := map[string]bool{}
	var values []string
	add := func(value string) {
		if value != "" && !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	var walk func(*yaml.Node)
	walk = func(node *yaml.Node) {
		if node == nil {
			return
		}
		if node.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(node.Content); i += 2 {
				key, value := node.Content[i], node.Content[i+1]
				if factorySensitiveConfigKey(key.Value) && value.Kind == yaml.ScalarNode {
					add(value.Value)
				}
				walk(value)
			}
			return
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue // the staging read below reports the actual input error
		}
		var doc yaml.Node
		if yaml.Unmarshal(data, &doc) == nil {
			walk(&doc)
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
		// repeated in instructions, a lifecycle script, or another YAML file.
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

func redactFactorySecrets(data []byte, secrets []string) []byte {
	for _, secret := range secrets {
		// Very short values are left for the final refusal check rather than
		// replacing every occurrence of a common character in the YAML.
		if len(secret) >= 4 {
			data = bytes.ReplaceAll(data, []byte(secret), []byte("[redacted]"))
		}
	}
	return data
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
	return nil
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
	if opts.Input.WorkflowsExists {
		metadata["workflows"] = factoryStagedWorkflowsName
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
		for _, fn := range listed.Functions {
			if name := aws.ToString(fn.FunctionName); strings.HasPrefix(name, factoryStackName) {
				functionName = name
				break
			}
		}
		if functionName != "" || listed.NextMarker == nil {
			break
		}
		marker = listed.NextMarker
	}
	if functionName == "" {
		return factoryFunctionInfo{}, fmt.Errorf("the hosted factory is not deployed — no function matches %s*", factoryStackName)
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
