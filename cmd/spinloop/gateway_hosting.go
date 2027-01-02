package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/gateway"
)

// gatewayStackName is the CloudFormation stack the gateway deploys — the
// cloud-vm-llm control plane's own sibling, holding the gateway Lambda and
// its Function URL. Destroy removes exactly this stack and nothing else.
const gatewayStackName = "cloud-vm-llm-gateway"

// gatewayEnvVar names the environment variable the CDK app reads the caller
// token from when it synthesizes the function's environment. The deploy sets
// it on the cdk invocation; the token never appears in the ZIP, the command
// line, the stack outputs or the plan.
const gatewayTokenEnvVar = fleet.GatewayTokenEnvVar

// Gateway-specific seams, shared by deploy, destroy and status. The binary
// stage is the one deploy-time build: it downloads the release's linux/arm64
// binary for a clean release, or builds it from the source tree for a dev
// build. The status command reads live — the stack and the function's own
// config — and takes no CDK machinery, so it has no seams beyond the read.
var (
	downloadBinaryFn = cloud.DownloadBinary
	buildBinaryFn    = buildGatewayBinary
	outputsFn        = cloud.StackOutputs
	stackInfoFn      = cloud.ReadStackInfo
	functionInfoFn   = cloud.GetGatewayFunctionInfo
	// fetchGatewayTopology is the status command's read of the gateway's own
	// /v1/fleet endpoint: one authenticated GET, decoded into the topology,
	// returning the configured node names in file order. It is a variable
	// so tests substitute a fake.
	fetchGatewayTopology = fetchGatewayTopologyFn
)

// fetchGatewayTopologyTimeout bounds one topology read: the gateway's own
// worst case is a single fan-out over its fleet, so this is room for the
// read, not a second opinion on the fleet.
const fetchGatewayTopologyTimeout = 30 * time.Second

// fetchGatewayTopologyFn is the seam the status command's probe uses. The
// token is the gateway's bearer token — the same one the deploy sets on the
// function — and a failure reads the same whichever way the probe fails:
// the gateway is not answering, or its reply is not the topology.
func fetchGatewayTopologyFn(ctx context.Context, url, token string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(url, "/")+"/v1/fleet", nil)
	if err != nil {
		return nil, fmt.Errorf("the gateway %s is not an address: %v", url, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: fetchGatewayTopologyTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the gateway %s did not answer: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the gateway %s answered %s", url, resp.Status)
	}
	var topo gateway.Topology
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&topo); err != nil {
		return nil, fmt.Errorf("the gateway %s's topology is not a record: %v", url, err)
	}
	names := make([]string, 0, len(topo.Nodes))
	for _, n := range topo.Nodes {
		names = append(names, n.Name)
	}
	return names, nil
}

// gatewayDeployCmd deploys the fleet gateway to AWS Lambda.
func gatewayDeployCmd() *cobra.Command {
	var (
		fleetPath string
		apiToken  string
		ref       string
		dir       string
		region    string
		dryRun    bool
		assumeYes bool
		pkgMgr    string
	)
	c := &cobra.Command{
		Use:   "deploy",
		Short: "deploy the fleet gateway to AWS Lambda",
		Long: `deploys the fleet gateway to AWS Lambda: stages the function ZIP
(the gateway binary plus the fleet file it serves and the Spinloop sources
the file names), drives the gateway stack's deploy through the same
version-matched-sources machinery as bootstrap, and prints the Function URL
to name in the fleet file's gateway section.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runGatewayDeploy(resolvedGatewayFleetFile(), apiToken, ref, dir, region, dryRun, assumeYes, pkgMgr)
		},
	}
	fs := c.Flags()
	fs.StringVarP(&fleetPath, "fleet", "f", "", fleetFileUsage)
	fs.StringVar(&apiToken, "api-token", "", "the gateway's bearer token (default: SPINLOOP_GATEWAY_API_TOKEN or OPENAI_API_KEY)")
	fs.StringVar(&ref, "ref", "", "git ref of remote/ to download (default: matches this binary)")
	fs.StringVar(&dir, "dir", "", "where to place the downloaded remote/ sources")
	fs.StringVar(&region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.BoolVarP(&dryRun, "dry-run", "n", false, "print the plan and exit without doing anything")
	fs.BoolVarP(&assumeYes, "yes", "y", false, "skip the confirmation prompt")
	fs.StringVar(&pkgMgr, "package-manager", "", "package manager to use: pnpm or npm (default: auto-detect, preferring pnpm)")
	fs.SetInterspersed(false)
	compRegister(c, "fleet", compFiles)
	return c
}

// gatewayDestroyCmd removes the gateway stack.
func gatewayDestroyCmd() *cobra.Command {
	var (
		ref       string
		dir       string
		region    string
		dryRun    bool
		assumeYes bool
		pkgMgr    string
	)
	c := &cobra.Command{
		Use:   "destroy",
		Short: "remove the gateway stack",
		Long: `removes the gateway stack — the Lambda and its Function URL — and
nothing else: no environment, instance, control-plane function or other
stack.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runGatewayDestroy(ref, dir, region, dryRun, assumeYes, pkgMgr)
		},
	}
	fs := c.Flags()
	fs.StringVar(&ref, "ref", "", "git ref of remote/ to download (default: matches this binary)")
	fs.StringVar(&dir, "dir", "", "where to find the downloaded remote/ sources")
	fs.StringVar(&region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.BoolVarP(&dryRun, "dry-run", "n", false, "print the plan and exit without doing anything")
	fs.BoolVarP(&assumeYes, "yes", "y", false, "skip the confirmation prompt")
	fs.StringVar(&pkgMgr, "package-manager", "", "package manager to use: pnpm or npm (default: auto-detect, preferring pnpm)")
	fs.SetInterspersed(false)
	compRegister(c, "dir", compFiles)
	return c
}

// gatewayStatusCmd prints the gateway's URL, the version the gateway itself
// reports and the configured node names, and — with --verbose and a deployed
// stack — the diagnostics: the stack's state, the function's name and config,
// its VPC and security group, and its log group. With no gateway stack
// deployed, the fleet file's gateway section is read instead.
func gatewayStatusCmd() *cobra.Command {
	var (
		region    string
		verbose   bool
		fleetPath string
		apiToken  string
	)
	c := &cobra.Command{
		Use:   "status",
		Short: "print the gateway's URL, version, node names and details",
		Long: `prints the gateway's address, the version the gateway itself
reports and the configured node names — the address the fleet is served
under, the build-time version the gateway answers with on its /health, and
the fleet the gateway fronts, probed from its /v1/fleet. With a deployed
gateway stack the stack's state and the region are printed alongside the
address, and --verbose adds the gateway's diagnostics: the function's name,
runtime, memory, timeout and log group, and the VPC it runs in with its
subnets and security groups. When no gateway stack is deployed, the fleet
file's gateway section is read instead — the address it names, and the
version and node names that gateway reports, with no AWS needed.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runGatewayStatus(region, verbose, resolvedGatewayFleetFile(), apiToken)
		},
	}
	fs := c.Flags()
	fs.StringVar(&region, "region", "", "AWS region (default: AWS_REGION or us-east-1)")
	fs.StringVarP(&fleetPath, "fleet", "f", "", fleetFileUsage)
	fs.StringVar(&apiToken, "api-token", "", "the gateway's bearer token (default: SPINLOOP_GATEWAY_API_TOKEN or OPENAI_API_KEY)")
	fs.BoolVarP(&verbose, "verbose", "v", false, "print more detailed diagnostic information")
	fs.SetInterspersed(false)
	compRegister(c, "fleet", compFiles)
	return c
}

// fetchStatusHealth is the seam the status command uses: one GET /health against
// the gateway's address with its bearer token, returning the version the
// gateway reported and the reason the probe could not be made. It is a
// variable so tests can substitute it. The token is never logged or echoed.
// gatewayHealthTimeout bounds the probe — the dashboard's own bound, the same
// 5 seconds.
var fetchStatusHealth = func(ctx context.Context, url, token string) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(url, "/")+"/health", nil)
	if err != nil {
		return "", err.Error()
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: gatewayHealthTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", err.Error()
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err.Error()
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Sprintf("answered %s", resp.Status)
	}
	var parsed struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Sprintf("answered %s", resp.Status)
	}
	if parsed.Version == "" {
		return "", "the gateway answered without a version"
	}
	return parsed.Version, ""
}

// runGatewayStatus is the body of `spinloop gateway status`. It reads the live
// state of the gateway stack — the URL, the stack state and the region, the
// version the gateway itself reports, probed from its /health, and the
// configured node names, probed from its /v1/fleet — and prints it. When no
// gateway stack is deployed (or no AWS credentials resolve), it reads the
// fleet file's gateway section instead: the address it names, and the
// version and node names that gateway reports, with no AWS at all.
func runGatewayStatus(region string, verbose bool, fleetPath, apiToken string) error {
	resolvedRegion := resolveRegion(region)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// The cloud path: the stack, and the version probed from the deployed
	// gateway. Only the definitively absent stack falls back to the fleet
	// file — any other read failure is a real failure worth naming.
	cfgAWS, err := loadCreds(ctx, resolvedRegion)
	if err != nil {
		fmt.Fprintf(os.Stderr, "note: could not read the gateway stack (%s) — showing the fleet file's gateway instead\n", err)
		return printFleetGateway(ctx, fleetPath)
	}
	info, err := stackInfoFn(ctx, cfgAWS, gatewayStackName)
	if err != nil {
		if strings.Contains(err.Error(), "is not deployed") {
			return printFleetGateway(ctx, fleetPath)
		}
		return err
	}

	url := info.Outputs["GatewayUrl"]
	if url == "" {
		return fmt.Errorf("the gateway stack is deployed but reported no Function URL — check the stack's outputs in the AWS console")
	}

	fmt.Printf("gateway:     %s\n", url)
	fmt.Printf("stack:       %s (%s)\n", gatewayStackName, info.Status)
	fmt.Printf("region:      %s\n", resolvedRegion)

	// The token comes from the flag, the environment, or the fleet file's
	// gateway section and its adjacent .env — and the version and the node list
	// are probed with it. A token that resolves nothing does not fail the
	// command: the deploy facts stand, the two probes are omitted, and the
	// reason is noted to stderr.
	token, tokenErr := resolveGatewayStatusToken(apiToken, fleetPath)
	if tokenErr != nil {
		fmt.Fprintf(os.Stderr, "note: %s — the version and node list are omitted\n", tokenErr)
	} else {
		printGatewayVersion(ctx, url, token)

		// The node list comes from the gateway itself — the fleet the gateway
		// serves, in file order — and a gateway that answers nothing fails
		// the command naming it, rather than printing an empty list that
		// reads as a nodeless fleet.
		names, err := fetchGatewayTopology(ctx, url, token)
		if err != nil {
			return err
		}
		nodes := strings.Join(names, ", ")
		if nodes == "" {
			nodes = "(none)"
		}
		fmt.Printf("nodes:       %s\n", nodes)
	}

	if !verbose {
		return nil
	}

	fn, err := functionInfoFn(ctx, cfgAWS)
	if err != nil {
		return err
	}
	fmt.Printf("lambda:      %s\n", fn.Name)
	if fn.Runtime != "" {
		fmt.Printf("runtime:     %s\n", fn.Runtime)
	}
	fmt.Printf("memory:      %d MB\n", fn.MemoryMB)
	fmt.Printf("timeout:     %d s\n", fn.TimeoutSeconds)
	if fn.VpcId != "" {
		fmt.Printf("vpc:         %s\n", fn.VpcId)
	}
	if len(fn.SubnetIds) > 0 {
		fmt.Printf("subnets:     %s\n", strings.Join(fn.SubnetIds, ", "))
	}
	if len(fn.SecurityGroupIds) > 0 {
		fmt.Printf("security group: %s\n", strings.Join(fn.SecurityGroupIds, ", "))
	}
	if fn.LogGroup != "" {
		fmt.Printf("log group:   %s\n", fn.LogGroup)
	}
	return nil
}

// printGatewayVersion probes the gateway's /health and prints the version it
// reported. A probe that cannot be made — no caller token, a gateway that does
// not answer, or a response without a version — omits the line and notes the
// reason to stderr: the deploy facts still stand.
func printGatewayVersion(ctx context.Context, url, token string) {
	if token == "" {
		fmt.Fprintln(os.Stderr, "note: no caller token available — the health path refuses the probe; pass --api-token or set SPINLOOP_GATEWAY_API_TOKEN or OPENAI_API_KEY")
		return
	}
	version, reason := fetchStatusHealth(ctx, url, token)
	if reason != "" {
		fmt.Fprintf(os.Stderr, "note: the gateway did not answer its health path: %s\n", reason)
		return
	}
	fmt.Printf("version:     %s\n", version)
}

// printFleetGateway is the body of `spinloop gateway status` when no gateway
// stack is deployed (or no AWS credentials resolve): it reads the fleet
// file's gateway section, probes that gateway's /health and /v1/fleet with
// the token the section names, and prints the address, the version and the
// configured node names the gateway reports. It needs no AWS.
func printFleetGateway(ctx context.Context, fleetPath string) error {
	cfg, err := fleet.Resolve(fleetPath)
	if err != nil {
		return err
	}
	gw, ok := cfg.GatewaySection()
	if !ok {
		return fmt.Errorf("the fleet file %s names no gateway section — add one (url: <the gateway's address>, tokenEnv: <the variable holding its token>)", cfg.Path)
	}
	url := strings.TrimSuffix(gw.URL, "/")
	fmt.Printf("gateway:     %s\n", url)
	token, err := cfg.GatewayToken(gw.TokenEnv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "note: %s\n", err)
		return nil
	}
	version, reason := fetchStatusHealth(ctx, url, token)
	if reason != "" {
		fmt.Fprintf(os.Stderr, "note: the gateway did not answer its health path: %s\n", reason)
	} else {
		fmt.Printf("version:     %s\n", version)
	}
	// The node list comes from the gateway itself, best-effort like the
	// version: the address is the fact worth printing, and an unanswering
	// gateway omits the line with the reason noted.
	names, err := fetchGatewayTopology(ctx, url, token)
	if err != nil {
		fmt.Fprintf(os.Stderr, "note: the gateway did not answer its fleet path: %s\n", err)
		return nil
	}
	nodes := strings.Join(names, ", ")
	if nodes == "" {
		nodes = "(none)"
	}
	fmt.Printf("nodes:       %s\n", nodes)
	return nil
}

// resolveGatewayToken resolves the caller token the deploy sets on the
// function: --api-token when given, then exported SPINLOOP_GATEWAY_API_TOKEN
// or OPENAI_API_KEY, then those variables from the working directory's .env.
// A missing token is a refusal, not an ungated read. Node and engine tokens
// are not read from the fleet file or its .env.
func resolveGatewayToken(flagValue string) (string, error) {
	token, err := gatewayToken(flagValue, "", ".")
	if err != nil {
		return "", err
	}
	if token != "" {
		return token, nil
	}
	return "", fmt.Errorf(
		"the gateway needs a caller token — pass --api-token <value>, set %s or %s in the environment, or put either in the working directory's .env",
		gatewayTokenEnvVar, fleet.DefaultGatewayTokenEnv)
}

// resolveGatewayStatusToken resolves the token status presents to the
// deployed gateway. The flag comes first, then exported values, then the .env
// beside the fleet file. Within each layer the order is
// SPINLOOP_GATEWAY_API_TOKEN, the fleet gateway section's tokenEnv, and the
// OPENAI_API_KEY fallback. The fleet file is optional here: a cloud status read
// must not start failing because no fleet file is present.
func resolveGatewayStatusToken(flagValue, fleetPath string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if v := os.Getenv(gatewayTokenEnvVar); v != "" {
		return v, nil
	}

	cfg, cfgErr := fleet.Resolve(fleetPath)
	envDir := ""
	tokenEnv := ""
	if cfgErr == nil {
		envDir = cfg.Dir
		if gw, ok := cfg.GatewaySection(); ok {
			tokenEnv = gw.TokenEnv
			if v := os.Getenv(tokenEnv); v != "" {
				return v, nil
			}
		}
	}

	if v := os.Getenv(fleet.DefaultGatewayTokenEnv); v != "" {
		return v, nil
	}

	// The exported values were checked above, so these lookups read the .env
	// beside the fleet file when envDir is set.
	token, err := apiTokenFrom("", "", gatewayTokenEnvVar, envDir)
	if err != nil {
		return "", err
	}
	if token != "" {
		return token, nil
	}

	var tokenEnvErr error
	if tokenEnv != "" {
		token, err := cfg.GatewayToken(tokenEnv)
		if err != nil {
			tokenEnvErr = err
		} else if token != "" {
			return token, nil
		}
	}

	if envDir != "" {
		token, err := apiTokenFrom("", "", fleet.DefaultGatewayTokenEnv, envDir)
		if err != nil {
			return "", err
		}
		if token != "" {
			return token, nil
		}
	}

	if tokenEnvErr != nil {
		return "", tokenEnvErr
	}
	if fleetPath == "" {
		fleetPath = fleet.DefaultFile
	}
	return "", fmt.Errorf(
		"the gateway needs a caller token — pass --api-token <value>, set %s or %s in the environment, or name a gateway tokenEnv in the fleet file and set it in the environment or the .env beside %s",
		gatewayTokenEnvVar, fleet.DefaultGatewayTokenEnv, fleetPath)
}

// runGatewayDeploy is the body of `spinloop gateway deploy`.
func runGatewayDeploy(fleetPath, apiToken, ref, dir, region string, dryRun, assumeYes bool, pkgMgr string) error {
	if fleetPath == "" {
		fleetPath = "./" + fleet.DefaultFile
	}
	requestedFleetPath := fleetPath
	resolvedFleetPath, err := resolveGatewayFleetPath(fleetPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Deploy has no --node target, so its missing-file guidance names
			// only the ways to name a fleet file.
			return fmt.Errorf("no fleet at %s: create one listing your nodes, or pass --fleet <path> or set SPINLOOP_FLEET for a file", requestedFleetPath)
		}
		return err
	}
	// Loading, validation and staging use the same resolved path.
	fleetPath = resolvedFleetPath

	// The fleet file is read and validated up front: the plan names what the
	// ZIP carries, and a file that cannot be staged must fail here rather
	// than after a confirmation.
	cfg, err := fleet.Load(fleetPath)
	if err != nil {
		return err
	}
	if err := validateFleetSources(cfg); err != nil {
		return err
	}

	token, err := resolveGatewayToken(apiToken)
	if err != nil {
		return err
	}

	pmName, pmPinned, err := resolvePackageManagerName(pkgMgr)
	if err != nil {
		return err
	}

	loc, err := resolveSourceLocation(ref, dir)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	resolvedRegion := resolveRegion(region)

	// AWS is best-effort for the plan; it is hard-required for a real run.
	account := "unknown"
	gatewayDeployed := false
	cfgAWS, credsErr := loadCreds(ctx, resolvedRegion)
	if credsErr == nil {
		if acct, err := accountFn(ctx, cfgAWS); err == nil {
			account = acct
		}
		if dep, err := stackDeployedFn(ctx, cfgAWS, gatewayStackName); err == nil {
			gatewayDeployed = dep
		}
	}

	var pm packageManager
	var vpcId, privateSubnetIds, privateSubnetAZs, startUrl, stopUrl, statsUrl, envUrl string
	if !dryRun {
		selected, err := preflightFn(pmName, pmPinned)
		if err != nil {
			return err
		}
		pm = selected
		if credsErr != nil {
			return fmt.Errorf(
				"resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", credsErr)
		}
		// The gateway stack imports the control plane's outputs, so the plane
		// must exist first — the same fail-fast bake makes.
		deployed, err := stackDeployedFn(ctx, cfgAWS, controlPlaneStackName)
		if err != nil {
			return err
		}
		if !deployed {
			return fmt.Errorf(
				"the control plane is not deployed in %s — run `spinloop cloud bootstrap` first", resolvedRegion)
		}
		// The gateway stack imports the control plane's function ARN outputs
		// and runs in the control plane's VPC in its private subnets, with the
		// plane stated outright in the function's environment; without them the
		// stack rolls back at creation. Check them up front so the failure names
		// the fix rather than the console.
		phaseOutputs, err := outputsFn(ctx, cfgAWS, controlPlaneStackName)
		if err != nil {
			return err
		}
		var missing []string
		for _, key := range []string{"StartFnArn", "StatsFnArn", "EnvFnArn", "VpcId", "PrivateSubnetIds", "PrivateSubnetAZs", "StartUrl", "StopUrl", "StatsUrl", "EnvUrl"} {
			if phaseOutputs[key] == "" {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf(
				"the control plane in %s has no %s output — run `spinloop cloud bootstrap` to update it (the gateway stack imports these to scope its role and to run in the control plane's VPC)", resolvedRegion, strings.Join(missing, ", "))
		}
		vpcId = phaseOutputs["VpcId"]
		privateSubnetIds = phaseOutputs["PrivateSubnetIds"]
		privateSubnetAZs = phaseOutputs["PrivateSubnetAZs"]
		startUrl = phaseOutputs["StartUrl"]
		stopUrl = phaseOutputs["StopUrl"]
		statsUrl = phaseOutputs["StatsUrl"]
		envUrl = phaseOutputs["EnvUrl"]
	} else {
		pm, _ = selectPackageManager(pmName)
	}

	renderGatewayPlan(account, resolvedRegion, fleetPath, loc.ref, loc.dir, gatewayDeployed, pm)

	if dryRun {
		return nil
	}
	if !assumeYes && !confirmProceed() {
		fmt.Fprintln(os.Stderr, "Aborted; nothing was created.")
		return nil
	}

	// The ZIP is built before anything is deployed: the plan has already been
	// shown, so the build is the one thing that can fail after the plan.
	stagingDir, err := stageGatewayAsset(ctx, cfg, fleetPath, version, downloadBinaryFn, buildBinaryFn)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stagingDir)

	if err := downloadFn(ctx, loc.ref, loc.dir); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "\nUsing %s to run the CDK project.\n", pm.name)
	run := func(name string, argv ...string) error {
		return runStep(ctx, name, argv, loc.dir, append(regionEnv(resolvedRegion), gatewayTokenEnvVar+"="+token))
	}
	if !dirExists(filepath.Join(loc.dir, "node_modules")) {
		if err := run("install", pm.install...); err != nil {
			return err
		}
	}
	zipPath := filepath.Join(stagingDir, "gateway.zip")
	if err := run("deploy:gateway", pm.script("cdk", "deploy", gatewayStackName, "-c", "gatewayAsset="+zipPath, "-c", "gatewayVpcId="+vpcId, "-c", "gatewayPrivateSubnetIds="+privateSubnetIds, "-c", "gatewayPrivateSubnetAZs="+privateSubnetAZs, "-c", "gatewayStartUrl="+startUrl, "-c", "gatewayStopUrl="+stopUrl, "-c", "gatewayStatsUrl="+statsUrl, "-c", "gatewayEnvUrl="+envUrl)...); err != nil {
		return err
	}

	outputs, err := outputsFn(ctx, cfgAWS, gatewayStackName)
	if err != nil {
		return err
	}
	url := outputs["GatewayUrl"]
	if url == "" {
		return fmt.Errorf("the gateway stack deployed but reported no Function URL — check the stack's outputs in the AWS console")
	}
	fmt.Printf("\nThe gateway is deployed.\nName it in the fleet file's gateway section:\n\n    url: %s\n", url)
	if sg := outputs["GatewaySecurityGroupId"]; sg != "" {
		fmt.Printf("\nThe gateway runs in the control plane's VPC as %s — the environment deploys admit it on the engines' ingress when they supply an allowed CIDR (re-run one to admit it now).\n", sg)
	}

	return pruneSourceCaches(loc)
}

// runGatewayDestroy is the body of `spinloop gateway destroy`.
func runGatewayDestroy(ref, dir, region string, dryRun, assumeYes bool, pkgMgr string) error {
	pmName, pmPinned, err := resolvePackageManagerName(pkgMgr)
	if err != nil {
		return err
	}

	loc, err := resolveSourceLocation(ref, dir)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	resolvedRegion := resolveRegion(region)

	// AWS is best-effort for the plan; it is hard-required for a real run.
	account := "unknown"
	gatewayDeployed := false
	cfgAWS, credsErr := loadCreds(ctx, resolvedRegion)
	if credsErr == nil {
		if acct, err := accountFn(ctx, cfgAWS); err == nil {
			account = acct
		}
		if dep, err := stackDeployedFn(ctx, cfgAWS, gatewayStackName); err == nil {
			gatewayDeployed = dep
		}
	}

	var pm packageManager
	if !dryRun {
		selected, err := preflightFn(pmName, pmPinned)
		if err != nil {
			return err
		}
		pm = selected
		if credsErr != nil {
			return fmt.Errorf(
				"resolving AWS credentials: %w (configure env credentials, a profile or an SSO session)", credsErr)
		}
	} else {
		pm, _ = selectPackageManager(pmName)
	}

	renderGatewayDestroyPlan(account, resolvedRegion, loc.ref, loc.dir, gatewayDeployed, pm)

	if dryRun {
		return nil
	}
	if !gatewayDeployed {
		fmt.Fprintln(os.Stderr, "The gateway stack is not deployed; nothing to remove.")
		return nil
	}
	if !assumeYes && !confirmProceed() {
		fmt.Fprintln(os.Stderr, "Aborted; nothing was removed.")
		return nil
	}

	if err := downloadFn(ctx, loc.ref, loc.dir); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "\nUsing %s to run the CDK project.\n", pm.name)
	run := func(name string, argv ...string) error {
		return runStep(ctx, name, argv, loc.dir, regionEnv(resolvedRegion))
	}
	if !dirExists(filepath.Join(loc.dir, "node_modules")) {
		if err := run("install", pm.install...); err != nil {
			return err
		}
	}
	if err := run("destroy", pm.script("cdk", "destroy", gatewayStackName)...); err != nil {
		return err
	}

	fmt.Println("\nThe gateway is removed. No other stack or resource was touched.")

	return pruneSourceCaches(loc)
}

// validateFleetSources reports the nodes whose Spinloop source the function
// cannot carry — an alias, which the alias registry (machine-local) resolves —
// naming the node and the fix. A node with no source at all is already
// reported by the fleet file's own validation; this checks the sources that
// exist but cannot ride in the ZIP.
func validateFleetSources(cfg *fleet.Config) error {
	for _, node := range cfg.Nodes {
		_, source, err := resolveNodeSpinloop(node, cfg.Dir)
		if err != nil {
			return err
		}
		if strings.HasPrefix(source, "alias ") {
			return fmt.Errorf(
				"node %q names its Spinloop through an alias, which the function cannot carry (the alias registry is machine-local): give the node a `file:` field or a subdirectory beside the fleet file",
				node.Name)
		}
	}
	return nil
}

// stageGatewayAsset builds the function ZIP for the fleet cfg: the gateway
// binary, the fleet file and every Spinloop source the file names, under
// /var/task/config/. It returns the staging directory (the ZIP and its
// inputs); the caller removes it.
//
// The binary is the running release's linux/arm64 build for a clean release,
// or a go build from the current directory for a dev build — the same source
// tree the CLI was built from. No secret enters the ZIP: the fleet file names
// environment variables, and the caller token is set on the function at deploy
// time, never baked in.
func stageGatewayAsset(ctx context.Context, cfg *fleet.Config, fleetPath, version string, downloadBinaryFn func(context.Context, string, string) error, buildBinaryFn func(context.Context, string, string) error) (string, error) {
	stagingDir, err := os.MkdirTemp("", "spinloop-gateway-")
	if err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		os.RemoveAll(stagingDir)
		return "", err
	}
	resolvedFleetPath, err := resolveGatewayFleetPath(fleetPath)
	if err != nil {
		return fail(err)
	}
	sourceDir := filepath.Dir(resolvedFleetPath)

	// The binary: the release's own build for a clean version, else a build
	// from the source tree this binary came from.
	binaryPath := filepath.Join(stagingDir, "bootstrap")
	if cloud.IsCleanReleaseVersion(version) {
		ref := cloud.ResolveRef(version, "")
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

	// The fleet file, and every Spinloop source the file names, under config/.
	configDir := filepath.Join(stagingDir, "config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return fail(err)
	}
	if err := copyGatewaySource(resolvedFleetPath, filepath.Join(configDir, "fleet.yaml")); err != nil {
		return fail(err)
	}
	for _, node := range cfg.Nodes {
		arg, _, err := resolveNodeSpinloop(node, sourceDir)
		if err != nil {
			return fail(err)
		}
		rel, err := gatewaySourceRel(sourceDir, arg)
		if err != nil {
			return fail(fmt.Errorf("node %q: %w", node.Name, err))
		}
		if err := copyGatewaySource(arg, filepath.Join(configDir, rel)); err != nil {
			return fail(err)
		}
	}

	// The ZIP: bootstrap at the root (the custom runtime's entrypoint), the
	// fleet file and its sources under config/.
	zipPath := filepath.Join(stagingDir, "gateway.zip")
	if err := writeZip(zipPath, stagingDir); err != nil {
		return fail(err)
	}
	return stagingDir, nil
}

// sourceTreeDir reports the repository root when dir is one — the directory
// holding both go.mod and cmd/spinloop/main.go. A dev build has no release
// artifact, so the binary must be built from this tree; the error names the
// fix.
func sourceTreeDir(dir string) (string, error) {
	goMod := filepath.Join(dir, "go.mod")
	mainGo := filepath.Join(dir, "cmd", "spinloop", "main.go")
	if info, err := os.Stat(goMod); err != nil || info.IsDir() {
		return "", fmt.Errorf("a development build has no release artifact — run this from the spinloop source tree, or install a released spinloop")
	}
	if _, err := os.Stat(mainGo); err != nil {
		return "", fmt.Errorf("a development build has no release artifact — run this from the spinloop source tree, or install a released spinloop")
	}
	return dir, nil
}

// buildGatewayBinary compiles the gateway for the Lambda runtime (linux/arm64,
// CGO off — a custom runtime ships a statically linked binary).
func buildGatewayBinary(ctx context.Context, repoDir, dest string) error {
	cmd := exec.CommandContext(ctx, "go", "build", "-o", dest, "./cmd/spinloop")
	cmd.Dir = repoDir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("go not found on PATH — a development build needs Go to compile the gateway binary")
		}
		return fmt.Errorf("building the gateway binary for linux/arm64: %w", err)
	}
	return nil
}

// copyFile copies a single file without making configuration or secret files
// executable. The caller that stages executable assets uses the narrow
// mode-preserving variant below instead.
func copyFile(src, dst string) error {
	return copyFileWithMode(src, dst, 0o644, false)
}

// copyFilePreservingMode copies one staged asset with its permission bits.
// It is deliberately separate from copyFile: ordinary configuration and secret
// files must continue to be written as non-executable 0644 files.
func copyFilePreservingMode(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	return copyFileWithMode(src, dst, info.Mode().Perm(), true)
}

func copyFileWithMode(src, dst string, mode os.FileMode, preserveMode bool) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if preserveMode {
		// OpenFile's mode is filtered by the process umask. Chmod after the
		// copy so an executable staged script keeps its executable bits.
		if err := out.Chmod(mode); err != nil {
			return err
		}
	}
	return out.Close()
}

// resolveGatewayFleetPath rejects symlink components in a fleet path within
// the working directory, then resolves the path for staging. Ancestors above
// the working directory are resolved rather than rejected: system paths such
// as /var on macOS commonly contain symlinks.
func resolveGatewayFleetPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(cwd, abs)
	if err != nil {
		return "", err
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel) {
		current := cwd
		for _, part := range strings.Split(rel, string(os.PathSeparator)) {
			if part == "" || part == "." {
				continue
			}
			current = filepath.Join(current, part)
			info, err := os.Lstat(current)
			if err != nil {
				return "", err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("refusing to stage symlinked gateway fleet file %s: use a real file or directory instead", current)
			}
		}
	} else {
		info, err := os.Lstat(abs)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing to stage symlinked gateway fleet file %s: use a real file or directory instead", abs)
		}
	}
	return filepath.EvalSymlinks(abs)
}

// gatewaySourceRel validates a node source before it is copied. It rejects
// symlink components below the resolved fleet directory and checks that the
// resolved source remains beside the fleet file.
func gatewaySourceRel(root, path string) (string, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("source %s is outside the fleet file's directory", path)
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing to stage symlinked gateway source root %s", root)
	}
	current := root
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing to stage symlinked gateway source %s: use a real file or directory instead", current)
		}
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	resolvedRel, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil {
		return "", err
	}
	if resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(os.PathSeparator)) || filepath.IsAbs(resolvedRel) {
		return "", fmt.Errorf("source %s resolves outside the fleet file's directory", path)
	}
	return rel, nil
}

// copyPath copies a file or a directory tree (a Spinloop source, possibly a
// subdirectory beside the fleet file).
func copyPath(src, dst string) error {
	return copyPathWithMode(src, dst, false)
}

// copyPathPreservingMode is for an explicitly staged asset tree only. It keeps
// executable scripts executable while leaving the ordinary copyPath behaviour
// unchanged for configuration and other non-asset files.
func copyPathPreservingMode(src, dst string) error {
	return copyPathWithMode(src, dst, true)
}

func copyPathWithMode(src, dst string, preserveMode bool) error {
	return copyPathRecursive(src, dst, preserveMode, false)
}

// copyGatewaySource copies a gateway staging source without dotenv files or
// symlinks at any depth. Other copyPath callers retain their existing behaviour.
func copyGatewaySource(src, dst string) error {
	return copyPathRecursive(src, dst, false, true)
}

func copyPathRecursive(src, dst string, preserveMode, excludeDotEnv bool) error {
	var info os.FileInfo
	var err error
	if excludeDotEnv {
		info, err = os.Lstat(src)
	} else {
		info, err = os.Stat(src)
	}
	if err != nil {
		return err
	}
	if excludeDotEnv && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to stage symlinked gateway source %s: use a real file or directory instead", src)
	}
	if excludeDotEnv && info.Name() == ".env" {
		return fmt.Errorf("refusing to stage dotenv source %s: use a Spinloop source instead", src)
	}
	if !info.IsDir() {
		if preserveMode {
			return copyFilePreservingMode(src, dst)
		}
		return copyFile(src, dst)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if excludeDotEnv && entry.Name() == ".env" {
			continue
		}
		if err := copyPathRecursive(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name()), preserveMode, excludeDotEnv); err != nil {
			return err
		}
	}
	return nil
}

// writeZip writes stagingDir as a ZIP: the bootstrap binary at the root and
// the fleet file and sources under config/. The binary and any explicitly
// staged executable assets keep their executable mode; ordinary files are plain.
func writeZip(zipPath, stagingDir string) error {
	f, err := os.OpenFile(zipPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	defer w.Close()

	err = filepath.Walk(stagingDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stagingDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		// The output archive itself lives at the staging root. Exclude any
		// root-level ZIP so the factory can reuse this writer for factory.zip
		// without recursively adding its own output to the archive.
		if filepath.Dir(rel) == "." && strings.HasSuffix(rel, ".zip") {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		header := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Deflate}
		if info.Mode().Perm()&0o111 != 0 {
			header.SetMode(0o755)
		} else {
			header.SetMode(0o644)
		}
		header.Modified = info.ModTime()
		zf, err := w.CreateHeader(header)
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if _, err := io.Copy(zf, in); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return w.Close()
}

// renderGatewayPlan prints the deploy plan — the account, the region, the
// resources the stack creates, the cost caveat and the commands — before
// anything is built or deployed.
func renderGatewayPlan(account, region, fleetPath, ref, cdkDir string, alreadyDeployed bool, pm packageManager) {
	w := os.Stderr
	fmt.Fprintln(w, "spinloop gateway deploy — the fleet gateway on AWS Lambda")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "AWS account:  %s\n", account)
	fmt.Fprintf(w, "Region:       %s\n", region)
	fmt.Fprintf(w, "Fleet file:   %s\n", fleetPath)
	fmt.Fprintf(w, "Sources:      github.com/spinloop-ai/spinloop @ %s  ->  %s\n", ref, cdkDir)
	if alreadyDeployed {
		fmt.Fprintln(w, "Note:         the gateway stack is already deployed; this will update it.")
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "The gateway stack creates:")
	fmt.Fprintln(w, "  • a custom-runtime Lambda (ARM_64, 900 s, in the control plane's VPC) — the fleet gateway binary")
	fmt.Fprintln(w, "    (the control plane's private subnets, routed through the NAT gateway)")
	fmt.Fprintln(w, "  • a Function URL (auth NONE, RESPONSE_STREAM) — the only address the fleet is served under")
	fmt.Fprintln(w, "  • a security group for the gateway (outbound to the engines and the control plane)")
	fmt.Fprintln(w, "  • an SSM parameter recording the gateway's security group id, so the control plane admits the gateway on every environment's ingress")
	fmt.Fprintln(w, "  • a log group (bounded retention)")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Cost: a function invocation per request and the log group — no instance of its own. The control plane gains one NAT gateway per AZ for")
	fmt.Fprintln(w, "the gateway's private subnets — the price of the gateway living inside the VPC.")
	fmt.Fprintln(w, "The fleet file, its sources and every token resolve in the function at invocation time; no secret enters the ZIP.")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Commands (in %s, using %s):\n", cdkDir, pm.name)
	if !dirExists(filepath.Join(cdkDir, "node_modules")) {
		fmt.Fprintf(w, "  %s\n", strings.Join(pm.install, " "))
	}
	fmt.Fprintf(w, "  %s\n", strings.Join(pm.script("cdk", "deploy", gatewayStackName), " "))
}

// renderGatewayDestroyPlan prints the destroy plan — the account, the region,
// the stack being removed, and the commands — before anything is removed.
func renderGatewayDestroyPlan(account, region, ref, cdkDir string, gatewayDeployed bool, pm packageManager) {
	w := os.Stderr
	fmt.Fprintln(w, "spinloop gateway destroy — remove the fleet gateway from AWS Lambda")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "AWS account:  %s\n", account)
	fmt.Fprintf(w, "Region:       %s\n", region)
	fmt.Fprintf(w, "Sources:      github.com/spinloop-ai/spinloop @ %s  ->  %s\n", ref, cdkDir)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "This removes exactly one stack:")
	fmt.Fprintln(w, "  • "+gatewayStackName+" (the gateway Lambda and its Function URL)")
	fmt.Fprintln(w, "and nothing else: no environment, instance, control-plane function or other stack.")
	if !gatewayDeployed {
		fmt.Fprintln(w, "Note:         the gateway stack is not deployed in this account and region.")
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Commands (in %s, using %s):\n", cdkDir, pm.name)
	if !dirExists(filepath.Join(cdkDir, "node_modules")) {
		fmt.Fprintf(w, "  %s\n", strings.Join(pm.install, " "))
	}
	fmt.Fprintf(w, "  %s\n", strings.Join(pm.script("cdk", "destroy", gatewayStackName), " "))
}
