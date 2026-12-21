package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/contextsize"
	"github.com/spinloop-ai/spinloop/internal/envref"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/inference"
	"github.com/spinloop-ai/spinloop/internal/opencode"
	"github.com/spinloop-ai/spinloop/internal/preset"
	"github.com/spinloop-ai/spinloop/internal/spinloop"
	"github.com/spinloop-ai/spinloop/internal/spinloopsrc"
)

// cmdCloud dispatches the cloud subcommands, which control the
// scale-to-zero GPU inference instance defined in this repo's remote/:
// start boots it and prints the endpoint exports, pause stops it without
// terminating it (the sweep terminates stopped instances after their
// retention, and a later start re-wakes them), stop shuts it down
// immediately (its stop Lambda also runs on a schedule to auto-stop on
// idle), status reports instance state and endpoint health, keep sets the
// retention deadline to prevent the sweep from terminating the instance
// early, and deploy sets what the instance will serve from the Spinloop itself.
// Each subcommand acts on one cloud node on the plane — the --node flag
// names it, and there is no fallback name to assume; see resolveCloudConfig.
// Each also takes an optional Spinloop path, read for
// its ENV instructions and adjacent .env only. The group itself does nothing
// — see groupFallback for what a bare or mistyped invocation gets.

// cmdCloud runs the cloud subcommands through the tree — the seam the suite
// calls directly.
func cmdCloud(args []string) error {
	return execCmd(cloudCmd(), args)
}

// applySpinloopEnv makes the cloud commands respect the Spinloop's local
// environment. The AWS SDK's credential chain reads the process environment
// directly, and the SPINLOOP_CLOUD_*/AWS_REGION lookups (Viper's AutomaticEnv
// included) ultimately do the same, so the values have to be present in the
// environment itself — a lookup closure would not reach the SDK. It therefore
// mutates this process's environment, in two passes that give the precedence
// ENV > process environment > .env:
//
//  1. the .env beside the Spinloop fills only gaps — a variable already set in
//     the environment wins, so a deliberately exported credential is not shadowed;
//  2. the Spinloop's ENV instructions override both.
//
// An ENV value may itself carry environment references ($FOO, ${FOO},
// ${FOO:-bar} — see internal/envref), which resolve here, at the moment the
// value is set, against the environment the earlier pass left; its key is a
// name and reaches os.Setenv exactly as written. A malformed reference fails
// the command naming the ENV key.
//
// ENV (and .env) apply only to this local process; they are never sent to the
// deployed instance — deployConfigFor builds the deploy payload from Spinloop
// fields alone. spinloopPath is the Spinloop's own path; its directory is where
// its .env lives. A URL-sourced Spinloop has no local directory to look beside,
// so its .env read is skipped entirely — not attempted against a nonsense
// path — leaving the Spinloop's own ENV instructions and the process
// environment as the two remaining sources.
func applySpinloopEnv(sel spinloop.Selection, spinloopPath string) error {
	if !spinloopsrc.IsURL(spinloopPath) {
		vars, err := opencode.ParseEnvFile(filepath.Join(filepath.Dir(spinloopPath), ".env"))
		if err != nil {
			return err
		}
		for key, value := range vars {
			if os.Getenv(key) == "" {
				if err := os.Setenv(key, value); err != nil {
					return err
				}
			}
		}
	}
	for _, e := range sel.Env {
		value, err := envref.Expand(e.Value)
		if err != nil {
			return fmt.Errorf("ENV %s: %w", e.Key, err)
		}
		if err := os.Setenv(e.Key, value); err != nil {
			return err
		}
	}
	return nil
}

// nodeFlagUsage is the --node flag's help text on every cloud subcommand that
// acts on one node.
const nodeFlagUsage = "the node to act on, deployed on the control plane your credentials reach (required)"

// resolveCloudConfig resolves the cloud node a subcommand acts on: its name on
// the control plane this machine's credentials and region resolve. Nothing local
// is consulted, so a node a colleague deployed is driven exactly as one
// deployed here was, and the same command run by two people with credentials for
// one plane drives the same node.
//
// A Spinloop given as an argument (or the ./Spinloop in the working directory,
// when no argument was given) is read for its ENV instructions and adjacent .env
// only, applied before any control-plane work: it never selects a node.
func resolveCloudConfig(ctx context.Context, nodeName, spinloopArg string) (cloud.Config, error) {
	if spinloopArg != "" {
		sel, spinloopPath, err := readSpinloop("cloud", spinloopArg)
		if err != nil {
			return cloud.Config{}, err
		}
		if err := applySpinloopEnv(sel, spinloopPath); err != nil {
			return cloud.Config{}, err
		}
	} else if defaultSpinloopNamed() {
		sel, spinloopPath, err := readSpinloop("cloud", "")
		if err != nil {
			return cloud.Config{}, err
		}
		if err := applySpinloopEnv(sel, spinloopPath); err != nil {
			return cloud.Config{}, err
		}
	}
	if nodeName == "" {
		return cloud.Config{}, errNoNode(ctx)
	}
	return cloud.ResolveNode(ctx, nodeName, cloud.PlaneRequest{GetName: viperGetenv()})
}

// errNoNode is what a cloud subcommand fails with when it names no
// node. There is no node to fall back to: several of these
// subcommands change the state of a cloud instance, an instance nobody named is
// not one to start, stop or terminate, and on a shared plane an assumed name
// could act on somebody else's deployment. The plane's nodes are listed,
// so the next thing to type is in the error rather than a directory listing away
// — and a plane that could not be read says so, rather than looking empty.
func errNoNode(ctx context.Context) error {
	var b strings.Builder
	b.WriteString("no cloud node named: pass --node <name>")
	var inv *cloud.Inventory
	plane, err := cloudConfigForPlane(ctx)
	if err == nil {
		inv, err = cloud.ReadInventory(ctx, plane)
	}
	if err != nil {
		// The flag is still the fix; the plane's problem is worth saying, but it
		// must not swallow the instruction.
		b.WriteString(" (`spinloop cloud ls` lists what the plane holds)")
		return errors.New(b.String())
	}
	if !inv.Complete() {
		// A half-read inventory must not pass as the full list of names.
		b.WriteString(" (`spinloop cloud ls` lists what the plane could read)")
		return errors.New(b.String())
	}
	if len(inv.Nodes) == 0 {
		b.WriteString(" (none deployed yet — `spinloop cloud deploy --node <name>` creates one)")
		return errors.New(b.String())
	}
	names := make([]string, 0, len(inv.Nodes))
	for _, e := range inv.Nodes {
		names = append(names, e.Name)
	}
	slices.Sort(names)
	fmt.Fprintf(&b, " (the plane holds: %s)", strings.Join(names, ", "))
	return errors.New(b.String())
}

// cloudConfigForPlane returns the resolved plane's own config, for a call that
// is about the plane rather than one node — listing it, naming its
// nodes in a failure. An unresolvable plane returns ResolvePlane's error, which
// names the account and region searched and how to choose another.
func cloudConfigForPlane(ctx context.Context) (cloud.Config, error) {
	plane, err := cloud.ResolvePlane(ctx, cloud.PlaneRequest{GetName: viperGetenv()})
	if err != nil {
		return cloud.Config{}, err
	}
	return plane.Config, nil
}

// defaultSpinloopNamed reports whether there is a default Spinloop for readSpinloop
// to resolve — one named by SPINLOOP_ALIAS, or a ./Spinloop here. Only the
// existence question is answered; readSpinloop does the resolving, so a variable
// naming an alias that is unregistered or dangling fails there rather than
// falling silently back to the per-user config.
func defaultSpinloopNamed() bool {
	// Same Viper read as readSpinloop's empty-path branch: the gate and the
	// reader must count the same default, or a variable-named Spinloop is read
	// by apply and skipped here.
	return cliViper.GetString("alias") != "" || defaultSpinloopExists()
}

// defaultSpinloopExists reports whether the working directory holds a file
// named exactly "Spinloop". A plain os.Stat would do, except that on
// case-insensitive filesystems (macOS, Windows) it also matches a file named
// "spinloop" — such as the binary `make build` drops in this repo's root — so
// the directory listing is checked for the exact name instead.
func defaultSpinloopExists() bool {
	entries, err := os.ReadDir(".")
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Name() == spinloop.DefaultFile && !entry.IsDir() {
			return true
		}
	}
	return false
}

// spinloopArg returns the optional positional Spinloop path after the flags.
// spinloopArg is the first positional argument of a cloud subcommand — the
// Spinloop path — or "" when none was given.
func spinloopArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// heartbeatEvery is how often a start that is still waiting says so. The start
// endpoint blocks until the model is serving, which on a cold start is minutes,
// so without this the command looks hung. A variable so tests can shorten it.
var heartbeatEvery = 30 * time.Second

// startProgress reports what a slow start is doing, as a renderer over the
// phases fleet.StartPhases builds from cloud.Start's callbacks — the same
// phases the dashboard tile draws, so the two surfaces cannot word one
// situation differently. Everything it writes goes to stderr, so `spinloop
// cloud start | grep '^export '` still yields just the exports while the user
// watching the terminal still sees progress.
type startProgress struct {
	mu    sync.Mutex
	since time.Time
	phase fleet.StartPhase // what the start is doing now; each report replaces it
	done  chan struct{}
	stop  sync.Once
}

func newStartProgress(every time.Duration) *startProgress {
	p := &startProgress{since: time.Now(), done: make(chan struct{})}
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-p.done:
				return
			case <-ticker.C:
				p.line(p.heartbeat())
			}
		}
	}()
	return p
}

// report prints one phase as the start enters it, and keeps it for the
// heartbeat to redraw. Called from cloud.Start's own goroutine.
func (p *startProgress) report(phase fleet.StartPhase) {
	p.mu.Lock()
	p.phase = phase
	p.mu.Unlock()
	p.line(fleet.RenderPhase(phase, time.Now()))
}

// callbacks are the pair to hand cloud.Start: the phases the onPhase half
// builds are what report renders; the progress half is the raw line path —
// the connection-dropped notice — so the two cannot both print a phase.
func (p *startProgress) callbacks() (progress func(string), onPhase func(cloud.Phase)) {
	_, phaseFn := fleet.StartPhases(p.report)
	return p.line, phaseFn
}

// heartbeat is the periodic line. A phase can hold for minutes — the attempt
// that obtains capacity keeps one request open for the whole boot and reports
// nothing while it does — so the line is the current phase redrawn at the
// current time, which counts a wait down and a boot up, plus how long the
// whole start has been running.
func (p *startProgress) heartbeat() string {
	p.mu.Lock()
	phase := p.phase
	p.mu.Unlock()
	return fmt.Sprintf("%s (%s elapsed)", fleet.RenderPhase(phase, time.Now()), p.elapsed())
}

func (p *startProgress) elapsed() time.Duration {
	return time.Since(p.since).Round(time.Second)
}

// line prints one progress line. Serialised, so a heartbeat landing at the same
// moment as a retry notice cannot interleave with it.
func (p *startProgress) line(msg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintln(os.Stderr, msg)
}

func (p *startProgress) close() {
	p.stop.Do(func() { close(p.done) })
}

// The variables a cloud endpoint is addressed by. The instance is started
// with its API key as --api-key on an OpenAI-compatible server, so these are
// the names every consumer uses: the export lines below, and the environment
// `spinloop harness open` hands the agent it launches.
const (
	cloudBaseURLEnv = "OPENAI_BASE_URL"
	cloudAPIKeyEnv  = "OPENAI_API_KEY"
)

// printCloudEnv prints the cloud endpoint's environment variables as shell
// export lines to stdout, suitable for eval. Nothing else on this path may
// write to stdout, or the eval fails on the stray line.
func printCloudEnv(resp *cloud.Response) {
	fmt.Printf("export %s=%s\n", cloudBaseURLEnv, resp.BaseURL)
	fmt.Printf("export %s=%s\n", cloudAPIKeyEnv, resp.APIKey)
}

func cloudEnvCmd() *cobra.Command {
	var nodeName string
	c := &cobra.Command{
		Use:   "env",
		Short: "print the running endpoint's env vars",
		Long: `returns the running endpoint's environment variables without
starting it.`,
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: aliasSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runCloudEnv(c.Context(), nodeName, args)
		},
	}
	c.Flags().StringVarP(&nodeName, "node", "n", "", nodeFlagUsage)
	compRegister(c, "node", compCloudNodes)
	return c
}

// runCloudEnv is the body of `spinloop cloud env`.
func runCloudEnv(ctx context.Context, nodeName string, args []string) error {
	cfg, err := resolveCloudConfig(ctx, nodeName, spinloopArg(args))
	if err != nil {
		return err
	}
	resp, err := cloud.Env(context.Background(), cfg)
	if err != nil {
		return err
	}
	printCloudEnv(resp)
	return nil
}

func cloudStartCmd() *cobra.Command {
	var timeout time.Duration
	const timeoutUsage = "overall time to wait for the endpoint"
	var nodeName string
	var printEnv bool
	var keepD string
	c := &cobra.Command{
		Use:   "start",
		Short: "boot the instance and print its endpoint",
		Long: `boots the instance and, with --print-env, prints the exports your
agent needs.`,
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: aliasSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runCloudStart(c.Context(), nodeName, args, timeout, printEnv, keepD)
		},
	}
	fs := c.Flags()
	fs.DurationVarP(&timeout, "timeout", "t", 15*time.Minute, timeoutUsage)
	fs.StringVarP(&nodeName, "node", "n", "", nodeFlagUsage)
	compRegister(c, "node", compCloudNodes)
	fs.BoolVar(&printEnv, "print-env", false, "print export lines to stdout for eval")
	fs.StringVar(&keepD, "keep", "", "retain instance until now + DURATION (e.g. 4h, 60m), preventing the idle sweep from stopping it")
	return c
}

// runCloudStart is the body of `spinloop cloud start`.
func runCloudStart(ctx context.Context, nodeName string, args []string, timeout time.Duration, printEnv bool, keepD string) error {
	cfg, err := resolveCloudConfig(ctx, nodeName, spinloopArg(args))
	if err != nil {
		return err
	}

	var retainUntil *time.Time
	if keepD != "" {
		d, err := time.ParseDuration(keepD)
		if err != nil {
			return fmt.Errorf("invalid --keep duration %q: %w", keepD, err)
		}
		if d <= 0 {
			return fmt.Errorf("--keep duration must be positive, got %q", keepD)
		}
		t := time.Now().Add(d)
		retainUntil = &t
	}

	progress := newStartProgress(heartbeatEvery)
	defer progress.close()
	progress.line(fmt.Sprintf(
		"Starting the endpoint. It boots, fetches the weights, and loads them into the GPU,\nwhich takes several minutes from cold; waiting up to %s.", timeout))

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	onProgress, onPhase := progress.callbacks()
	resp, err := cloud.Start(ctx, cfg, onProgress, onPhase, retainUntil)
	if err != nil {
		return err
	}
	progress.close()
	progress.line(fmt.Sprintf("ready after %s", progress.elapsed()))

	// Probe the inference endpoint to check whether this network can actually
	// reach it — the control plane (SigV4 Lambda URLs) works from anywhere,
	// but the inference port is guarded by a security group that admits only
	// one CIDR. A changed network means start succeeds but inference hangs.
	if err := cloud.ProbeReachability(resp.BaseURL); err != nil {
		cidr := "<your-ip>/32"
		if detected, detErr := detectPublicCIDRFn(context.Background()); detErr == nil {
			cidr = detected
		}
		fmt.Fprintln(os.Stderr, "the endpoint is ready but not reachable from this network — its ingress admits a different address.")
		fmt.Fprintf(os.Stderr, "Re-admit this machine with:\n  spinloop cloud deploy --overwrite --allowed-cidr %s\n", cidr)
	}

	if retainUntil != nil || resp.RetainUntil != "" {
		retainStr := resp.RetainUntil
		if retainStr == "" && retainUntil != nil {
			retainStr = retainUntil.Format(time.RFC3339)
		}
		progress.line(fmt.Sprintf("retain until: %s", retainStr))
	}

	if printEnv {
		envCtx, envCancel := context.WithTimeout(context.Background(), 30*time.Second)
		envResp, err := cloud.Env(envCtx, cfg)
		envCancel()
		if err != nil {
			return err
		}
		printCloudEnv(envResp)
	}
	return nil
}

// cloudListCmd lists the nodes deployed on the control plane the
// caller's credentials and region resolve — the plane's own record, so the list
// is the same on every machine with access to it and includes what a colleague
// deployed. Where the plane holds nothing it says so; where it cannot be reached
// it fails naming where it looked, rather than printing a list that is missing
// everything.
func cloudListCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "ls",
		Short:             "list the nodes deployed on the control plane",
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runCloudList(c.Context())
		},
	}
}

// runCloudList is the body of `spinloop cloud ls`.
func runCloudList(ctx context.Context) error {
	cfg, err := cloudConfigForPlane(ctx)
	if err != nil {
		return err
	}
	inv, err := cloud.ReadInventory(ctx, cfg)
	if err != nil {
		return err
	}
	// Where the plane could not read part of its own record, say so beside
	// the list: a node missing from a half-read inventory is not a node
	// missing from the plane, and the listing must not let it read that way.
	if !inv.Complete() {
		defer func() {
			for _, e := range inv.Errors {
				fmt.Fprintf(os.Stderr, "The plane could not fully read its record: %s\n", e)
			}
		}()
	}
	if len(inv.Nodes) == 0 {
		fmt.Printf("No nodes are deployed on %s. `spinloop cloud deploy --node <name>` deploys one.\n",
			fleet.PlanePhrase(cfg.Region))
		return nil
	}
	// The deployer is a column because the plane is shared: on a plane with
	// several people's names on it, "who put this here, and when" is the first
	// thing anyone asks about a node they did not deploy.
	for _, e := range inv.Nodes {
		fields := []string{e.Name}
		owner := e.DeployedBy
		if owner == "" {
			owner = "unknown"
		}
		if since := e.Since(); since != "" {
			owner += " at " + since
		}
		fields = append(fields, owner)
		served := e.Served()
		if served == "" {
			served = "(nothing)"
		}
		fields = append(fields, served)
		address := e.BaseURL
		if address == "" {
			address = "(no address)"
		}
		fields = append(fields, address, e.State)
		if e.Partial {
			fields = append(fields, "(partial read)")
		}
		fmt.Println(strings.Join(fields, "\t"))
	}
	return nil
}

func cloudKeepCmd() *cobra.Command {
	var nodeName string
	c := &cobra.Command{
		Use:               "keep",
		Short:             "defer the instance's idle termination",
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: keepSlot,
		RunE: func(c *cobra.Command, rest []string) error {
			resolve(c)
			return runCloudKeep(c.Context(), nodeName, rest)
		},
	}
	c.Flags().StringVarP(&nodeName, "node", "n", "", nodeFlagUsage)
	compRegister(c, "node", compCloudNodes)
	return c
}

// runCloudKeep is the body of `spinloop cloud keep`.
func runCloudKeep(ctx context.Context, nodeName string, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("usage: spinloop cloud keep <duration> [path]")
	}
	durationStr := rest[0]
	d, err := time.ParseDuration(durationStr)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", durationStr, err)
	}
	if d <= 0 {
		return fmt.Errorf("duration must be positive, got %q", durationStr)
	}
	// The Spinloop path is the second positional, after the duration.
	spinloopPath := ""
	if len(rest) > 1 {
		spinloopPath = rest[1]
	}
	cfg, err := resolveCloudConfig(ctx, nodeName, spinloopPath)
	if err != nil {
		return err
	}
	retainUntil := time.Now().Add(d)
	_, err = cloud.Keep(context.Background(), cfg, retainUntil)
	if err != nil {
		return err
	}
	fmt.Printf("retain until: %s (in %s)\n", retainUntil.Format(time.RFC3339), d)
	return nil
}

func cloudPauseCmd() *cobra.Command {
	var nodeName string
	c := &cobra.Command{
		Use:               "pause",
		Short:             "stop the instance without terminating it",
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: aliasSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runCloudPause(c.Context(), nodeName, args)
		},
	}
	c.Flags().StringVarP(&nodeName, "node", "n", "", nodeFlagUsage)
	compRegister(c, "node", compCloudNodes)
	return c
}

// runCloudPause is the body of `spinloop cloud pause`.
func runCloudPause(ctx context.Context, nodeName string, args []string) error {
	cfg, err := resolveCloudConfig(ctx, nodeName, spinloopArg(args))
	if err != nil {
		return err
	}
	resp, err := cloud.Pause(context.Background(), cfg, false)
	if err != nil {
		return err
	}
	// State is "stopping" (EC2 has not finished) or "stopped" (it already
	// was); either way the instance is re-wakeable, and the control plane's
	// sweep terminates it once the stop retention passes.
	fmt.Printf("state: %s\n", resp.State)
	fmt.Println("the endpoint can be re-woken with `spinloop cloud start`, or terminated now with `spinloop cloud stop`")
	return nil
}

func cloudRestartCmd() *cobra.Command {
	var force bool
	var timeout time.Duration
	const timeoutUsage = "overall time to wait for the endpoint"
	var nodeName string
	c := &cobra.Command{
		Use:   "restart",
		Short: "stop the instance and bring it back",
		Long: `stops the instance without terminating it, then wakes it and blocks
until the model serves again. The boot disk and its weights survive, and the
endpoint's address is unchanged. With --force the graceful engine stop is
skipped: for when the engine or its daemon will not answer it.`,
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: aliasSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runCloudRestart(c.Context(), nodeName, args, force, timeout)
		},
	}
	fs := c.Flags()
	fs.BoolVarP(&force, "force", "F", false, "skip the graceful engine stop")
	fs.DurationVarP(&timeout, "timeout", "t", 15*time.Minute, timeoutUsage)
	fs.StringVarP(&nodeName, "node", "n", "", nodeFlagUsage)
	compRegister(c, "node", compCloudNodes)
	return c
}

// runCloudRestart is the body of `spinloop cloud restart`. It stops the
// instance in the pause manner — without terminating it, so the boot disk and
// weights survive and the address does not change — and reuses the wake's own
// deadline and retry handling to block until the model serves again.
func runCloudRestart(ctx context.Context, nodeName string, args []string, force bool, timeout time.Duration) error {
	cfg, err := resolveCloudConfig(ctx, nodeName, spinloopArg(args))
	if err != nil {
		return err
	}

	progress := newStartProgress(heartbeatEvery)
	defer progress.close()

	// A lenient status call up front: its reply only feeds a progress line
	// saying where the instance is now (running, or already stopped / no
	// instance). It gates nothing — the stop Lambda is correct for every
	// state — so a failed check just means we do not know the starting point.
	if status, err := cloud.Status(context.Background(), cfg); err == nil {
		switch status.State {
		case "stopped", "undeployed":
			progress.line(fmt.Sprintf("the instance is already %s; waking it", status.State))
		default:
			progress.line(fmt.Sprintf("the instance is %s; stopping it, then waking it", status.State))
		}
	}

	stopPhase := "stopping the instance, then waking it"
	if force {
		stopPhase = "stopping the instance (the graceful engine stop is skipped), then waking it"
	}
	progress.line(stopPhase)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	onProgress, onPhase := progress.callbacks()
	resp, err := cloud.Restart(ctx, cfg, force, onProgress, onPhase)
	if err != nil {
		return err
	}
	progress.close()
	progress.line(fmt.Sprintf("ready after %s", progress.elapsed()))
	fmt.Printf("base url: %s\n", resp.BaseURL)
	return nil
}

func cloudStopCmd() *cobra.Command {
	var nodeName string
	c := &cobra.Command{
		Use:               "stop",
		Short:             "shut the instance down",
		Long:              `shuts the instance down rather than waiting for the idle timer.`,
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: aliasSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runCloudStop(c.Context(), nodeName, args)
		},
	}
	c.Flags().StringVarP(&nodeName, "node", "n", "", nodeFlagUsage)
	compRegister(c, "node", compCloudNodes)
	return c
}

// runCloudStop is the body of `spinloop cloud stop`.
func runCloudStop(ctx context.Context, nodeName string, args []string) error {
	cfg, err := resolveCloudConfig(ctx, nodeName, spinloopArg(args))
	if err != nil {
		return err
	}
	resp, err := cloud.Stop(context.Background(), cfg)
	if err != nil {
		return err
	}
	fmt.Printf("state: %s\n", resp.State)
	return nil
}

// cloudUndeployCmd is `spinloop cloud undeploy`: the one command that ends a
// node rather than stopping its instance, and therefore the one that
// asks twice — for a name, and for consent.
func cloudUndeployCmd() *cobra.Command {
	var nodeName string
	var yes, dryRun bool
	c := &cobra.Command{
		Use:   "undeploy",
		Short: "destroy a node and every resource it owns",
		Long: `destroys a cloud node on the control plane: its instance, address, security group, API-key secret, schedules and stored deploy config — everything the node owns and nothing another node shares.

A node on a shared plane may not be yours alone: the name is required (nothing defaults), consent is required (--yes, or the prompt), and --dry-run says what would go without destroying it.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			return runCloudUndeploy(c.Context(), nodeName, yes, dryRun)
		},
	}
	c.Flags().StringVarP(&nodeName, "node", "n", "", nodeFlagUsage)
	c.Flags().BoolVar(&yes, "yes", false, "confirm the destruction without being asked")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be released, releasing nothing")
	compRegister(c, "node", compCloudNodes)
	return c
}

// runCloudUndeploy is the body of `spinloop cloud undeploy`.
//
// Existence is settled by the plane's inventory before anything else: a name
// the plane does not hold is refused without a prompt and without a call, so
// the refusal never becomes the surprise. Consent is explicit because the
// plane is shared — --yes, or an answer at the prompt; where stdin cannot
// answer (a script, a pipe) the command aborts naming the flag that confirms,
// rather than reading silence as consent.
func runCloudUndeploy(ctx context.Context, nodeName string, yes, dryRun bool) error {
	cfg, err := resolveCloudConfig(ctx, nodeName, "")
	if err != nil {
		return err
	}
	record, found, err := planeHoldsNode(ctx, cfg, nodeName)
	if err != nil {
		return err
	}
	if !found {
		return &cloud.NotDeployed{Node: nodeName, Region: cfg.Region}
	}
	if dryRun {
		res, err := cloud.Undeploy(ctx, cfg, true)
		if err != nil {
			return err
		}
		fmt.Printf("dry run: %s would release: %s\n", res.Node, releasedPhrase(res.Released))
		fmt.Println("nothing was destroyed.")
		return nil
	}
	if !yes {
		owner := record.DeployedBy
		if owner == "" {
			owner = "someone"
		}
		deployed := "It was deployed by " + owner
		if when := record.Since(); when != "" {
			deployed += " on " + when
		}
		fmt.Fprintf(os.Stderr,
			"undeploy the cloud node %q on %s? %s. It cannot be recovered. Type the node name to confirm, or pass --yes: ",
			nodeName, fleet.PlanePhrase(cfg.Region), deployed)
		if !confirmNodeName(nodeName) {
			return fmt.Errorf(
				"undeploy of the cloud node %q was not confirmed; nothing was destroyed (pass --yes to confirm without being asked)",
				nodeName)
		}
	}
	res, err := cloud.Undeploy(ctx, cfg, false)
	if err != nil {
		return err
	}
	fmt.Printf("undeployed %s: released %s\n", res.Node, releasedPhrase(res.Released))
	return nil
}

// confirmNodeName waits for the node's own name to be typed: the consent of
// someone who knows what they are destroying, not of whoever happened to
// answer y. Anything else — a refusal, a typo, stdin that cannot answer
// (a script, a pipe) — does not confirm.
func confirmNodeName(name string) bool {
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line) == name
}

// planeHoldsNode asks the plane sitting under cfg whether it carries
// name, and returns its record when it does. Existence belongs to the plane:
// no local memory decides it, and a plane that cannot answer is an error, not
// an empty list.
func planeHoldsNode(ctx context.Context, cfg cloud.Config, name string) (cloud.Node, bool, error) {
	inv, err := cloud.ReadInventory(ctx, cfg)
	if err != nil {
		return cloud.Node{}, false, err
	}
	record, found := inv.Lookup(name)
	if !found {
		// A name missing from an inventory the plane itself reported as
		// incomplete proves nothing, and this answer gates a destroy:
		// refuse rather than conclude "not deployed" from a short list.
		if uncertain := inv.Uncertain(); uncertain != nil {
			return cloud.Node{}, false, fmt.Errorf(
				"cannot check whether cloud node %q is deployed: %w", name, uncertain)
		}
	}
	return record, found, nil
}

// releasedPhrase words what an undeploy released. An empty list is said as
// such: "released " after a node reads as a bug report, not a result.
func releasedPhrase(released []string) string {
	if len(released) == 0 {
		return "nothing (the node held no allocated resources)"
	}
	return strings.Join(released, ", ")
}

func formatDuration(seconds int) string {
	d := time.Duration(seconds) * time.Second
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func formatBytes(b int64) string {
	const unit = 1024.0
	if b < int64(unit) {
		return fmt.Sprintf("%d B", b)
	}
	kb := float64(b) / unit
	if kb < unit {
		return fmt.Sprintf("%.0f KB", kb)
	}
	mb := kb / unit
	if mb < unit {
		return fmt.Sprintf("%.0f MB", mb)
	}
	return fmt.Sprintf("%.1f GB", mb/unit)
}

// getOnDemandPrice fetches the hourly on-demand price for an instance type
// from the AWS Price List API. Uses GetProducts with a filter on instance type
// and operation (Linux/Windows). Returns the price per hour.
func getOnDemandPrice(ctx context.Context, region, instanceType string) (float64, error) {
	return cloud.GetOnDemandPrice(ctx, region, instanceType)
}

// runnerFor maps a Spinloop's PROVIDER to the inference runner the cloud should
// run. PROVIDER already names the engine — `spinloop serve` starts that engine
// locally, `spinloop cloud deploy` asks the cloud for the same one — so no
// separate keyword is needed. Providers that are not self-hosted engines have
// nothing to deploy.
func runnerFor(provider string) (string, error) {
	switch provider {
	case "llamacpp", "vllm":
		return provider, nil
	default:
		return "", fmt.Errorf(
			"PROVIDER %q cannot be deployed: cloud deploy runs a self-hosted engine, so use llamacpp or vllm",
			provider)
	}
}

// providerForRunner is runnerFor's reverse: it maps a deployed node's
// runner back to the catalogue provider that engine kind is configured under,
// so a launch with no Spinloop can key a provider selection off what a
// node reports it is running. Since runnerFor's mapping is an identity
// for every runner it accepts, this only has to reject anything else — no
// runner value that isn't llamacpp or vllm can ever reach a deploy-config,
// because runnerFor already refused it at deploy time.
func providerForRunner(runner string) (string, error) {
	switch runner {
	case "llamacpp", "vllm":
		return runner, nil
	default:
		return "", fmt.Errorf("cloud node reports an unrecognised runner %q", runner)
	}
}

// nodeRunnerFor is the runner resolver for the node path — waking a fleet node
// that already exists. It accepts every engine `serve` can run and a daemon can
// supervise: llamacpp, vllm, and mtplx. MTPLX is Apple-Silicon-only and has no
// machine image, so it never becomes a cloud runner (see runnerFor).
func nodeRunnerFor(provider string) (string, error) {
	switch provider {
	case "llamacpp", "vllm", "mtplx":
		return provider, nil
	default:
		return "", fmt.Errorf(
			"PROVIDER %q cannot be woken: a fleet node runs a self-hosted engine, so use llamacpp, vllm or mtplx",
			provider)
	}
}

// splitModelQuant splits a model reference into the Hugging Face repo and an
// optional quant tag, as used by llama.cpp's -hf (org/model:QUANT). Repo ids
// cannot contain a colon, so the first one separates them.
func splitModelQuant(model string) (repo, quant string) {
	if i := strings.Index(model, ":"); i >= 0 {
		return model[:i], model[i+1:]
	}
	return model, ""
}

// cloudOwnedFlags are the llama-server settings the cloud sets itself, from the
// deploy config and the instance's own environment. They are dropped from a
// preset before it becomes serveArgs, so a preset written for a local run does
// not fight the deployment — binding to 127.0.0.1, say, or serving from a local
// .gguf path or an HF repo that the instance does not use (it syncs the weights
// from S3 instead). Keyed by canonical name, so short aliases match too.
var cloudOwnedFlags = map[string]bool{
	"host": true, "port": true,
	"model": true, "model-url": true,
	"hf-repo": true, "hf-file": true, "hf-token": true,
	"api-key": true, "api-key-file": true,
	"ctx-size": true, "max-model-len": true, "alias": true, "served-model-name": true, "metrics": true,
	// MTPLX's own spellings of the settings the destination computes from the
	// deploy config: the served name, the context window, and the slot count.
	// Keyed by canonical name like the rest, so a preset's raw values do not
	// double-define the computed flags. They collide with no llama.cpp or vLLM
	// key, so the cloud path is untouched.
	"model-id": true, "context-window": true, "max-active-requests": true,
	// Companion weights: the cloud syncs these from S3 and names them at its
	// own paths, so the preset's local paths must not travel. Only the
	// location is cloud-owned — how the engine is asked to use a drafter
	// (--spec-type) stays the user's, exactly as it is for a local run.
	"spec-draft-model": true, "mmproj": true,
	// Parallelism: spinloop computes each runner's own flag from
	// DeployConfig.Parallel, exactly as it computes ctx-size — a preset's
	// raw value would otherwise survive in serveArgs and double-define the
	// flag alongside the computed one.
	"parallel": true, "max-num-seqs": true, "max-concurrent-requests": true,
}

// companionRoleForFlag maps a preset flag naming a companion weight to the
// deploy-config role the cloud knows it by. Keyed by canonical name, so every
// spelling the preset dialect accepts (`md`, `model-draft`, `mm`) resolves
// here too.
var companionRoleForFlag = map[string]string{
	"spec-draft-model": "draft",
	"mmproj":           "mmproj",
}

// isCloudOwned reports whether the cloud sets this preset key itself.
func isCloudOwned(key string) bool {
	return cloudOwnedFlags[preset.CanonicalKey(key)]
}

// parallelPresetKey names the preset key holding a runner's slot count, in
// that engine's own vocabulary — the same split the *ServeParams functions
// make when they render it. It is what a deploy reads back out of a preset,
// so the value survives cloudOwnedFlags dropping it from the passthrough args.
// A runner with no parallelism key yields "", which reads as "not set".
func parallelPresetKey(runner string) string {
	switch runner {
	case "llamacpp":
		return "parallel" // also matches the np alias, via CanonicalKey
	case "vllm":
		return "max-num-seqs"
	case "omlx":
		return "max-concurrent-requests"
	case "mtplx":
		return "max-active-requests"
	default:
		return ""
	}
}

// modelPresetKey names the preset key holding the model, in that runner's own
// vocabulary — the same split the *ServeParams functions make when they read
// it. A runner with no preset model key yields "", which reads as "not set".
func modelPresetKey(runner string) string {
	switch runner {
	case "mtplx":
		return "model"
	case "llamacpp", "vllm":
		return "hf"
	default:
		return ""
	}
}

// modelSourceFlags names the canonical flag keys under which a PARAM (or a
// preset, through the same keys) may name a runner's model — llamacpp's
// hf-repo/model/hf-file, mtplx's and unsloth's model. A runner that takes its model
// positionally has none, so a PARAM cannot stand in for a MODEL there and the
// error that names the ways a model may be given does not name one either.
func modelSourceFlags(runner string) []string {
	switch runner {
	case "llamacpp":
		return []string{"hf-repo", "model", "hf-file"}
	case "mtplx", "unsloth":
		return []string{"model"}
	default:
		return nil
	}
}

// contextPresetKey names the preset key holding the context window, in that
// runner's own vocabulary.
func contextPresetKey(runner string) string {
	switch runner {
	case "mtplx":
		return "context-window"
	case "vllm":
		return "max-model-len"
	case "llamacpp":
		return "ctx-size"
	case "unsloth":
		return "context-length"
	default:
		return ""
	}
}

// isNodeOwned reports whether a fleet node's daemon sets this preset key
// itself. It is the cloud's set minus the bind and the companion paths: a node
// is a machine the operator owns, so where its engine listens is their choice
// to make. Dropping the bind left a woken engine on llama.cpp's loopback
// default however the preset was written — reachable from nobody else in the
// fleet, which is the whole point of a fleet.
//
// The companion paths go the same way, for the same reason. The cloud owns them
// because it seeds the weights from Hugging Face and puts them where it likes;
// a node has the files already, at the path its preset names, so dropping them
// would lose the drafter with nothing to replace it.
func isNodeOwned(key string) bool {
	switch preset.CanonicalKey(key) {
	case "host", "port", "spec-draft-model", "mmproj":
		return false
	}
	return isCloudOwned(key)
}

// dropOwned returns the params the destination does not set for itself.
func dropOwned(owned func(string) bool, params []preset.Param) []preset.Param {
	var kept []preset.Param
	for _, p := range params {
		if !owned(p.Key) {
			kept = append(kept, p)
		}
	}
	return kept
}

// deployConfigFor turns a Spinloop (plus its preset, if any) into the config the
// deploy Lambda accepts. The Spinloop is the single source of truth: PROVIDER
// picks the runner, MODEL, the preset's model reference, or a PARAM naming the
// model names the weights, CONTEXT the window, ALIAS the served name, and
// whatever the preset and the PARAMs set becomes the runner's own flags, a
// PARAM standing over the preset where both set a flag.
//
// A context size is required, because a cloud instance has to be sized before
// it is provisioned. deployConfigWithoutContext is the same derivation for a
// caller where that is not true.
func deployConfigFor(sel spinloop.Selection, spinloopPath string) (inference.DeployConfig, error) {
	return deployConfig(sel, spinloopPath, deployTarget{
		runner:         runnerFor,
		requireContext: true,
		seedsWeights:   true,
		owns:           isCloudOwned,
	})
}

// deployConfigForNode derives the same config for a machine that already
// exists — a fleet node being woken. Three things differ from a cloud
// deployment, all because the machine is the operator's rather than the
// deployment's: sizing falls back to the engine's own default, so a Spinloop
// that `spinloop serve` runs happily needs no CONTEXT added merely to be
// routed; the preset's bind survives, so an engine told to listen on 0.0.0.0
// does; and the Spinloop's own BASEURL is carried too, so a node with no
// preset does not wake onto the engine's default — llama.cpp's loopback,
// reachable from nobody but the node itself.
func deployConfigForNode(sel spinloop.Selection, spinloopPath string) (inference.DeployConfig, error) {
	return deployConfig(sel, spinloopPath, deployTarget{
		runner:         nodeRunnerFor,
		owns:           isNodeOwned,
		carriesBaseURL: true,
	})
}

// deployTarget is what the derivation cannot decide for itself: which runners
// it accepts, whether a context size is required, which preset flags the
// destination assigns, whether it fetches the weights itself (and so needs
// companions named), and whether the Spinloop's BASEURL is rendered into the
// engine's bind — a machine the operator owns listens wherever the Spinloop
// says; the cloud assigns its own port, so it keeps the field empty.
type deployTarget struct {
	runner         func(provider string) (string, error)
	requireContext bool
	seedsWeights   bool
	owns           func(key string) bool
	carriesBaseURL bool
}

func deployConfig(sel spinloop.Selection, spinloopPath string, target deployTarget) (inference.DeployConfig, error) {
	dc, _, err := deployConfigWithCredential(sel, spinloopPath, target, nil)
	return dc, err
}

// deployCredential describes a credential found in the preset/PARAM layers.
// Form is "literal" for a value that can be supplied as EngineAPIKey, "file"
// for an unsupported file reference, and empty when no credential was found.
// The value is never included in diagnostics or in ServeArgs.
type deployCredential struct {
	Key  string
	Form string
}

// deployConfigWithCredential is the snapshot-aware form of deployConfig. A
// non-nil pre-parsed preset is used instead of fetching it again, which lets
// the daemon client derive from one source/preset snapshot. The optional
// credential result is metadata for that client; existing deploy callers keep
// the original two-result wrapper above.
func deployConfigWithCredential(sel spinloop.Selection, spinloopPath string, target deployTarget, pre *preset.Preset) (dc inference.DeployConfig, credential deployCredential, err error) {
	runner, err := target.runner(sel.Provider)
	if err != nil {
		return dc, credential, err
	}
	dc.Runner = runner
	engine, err := engineFor(dc.Runner)
	if err != nil {
		return dc, credential, err
	}

	// The preset and the PARAMs supply the model and the runner flags when the
	// Spinloop does not state them, so a single Spinloop can drive both serve
	// and deploy. The [*] globals are a separate layer that the chosen section
	// overrides, and the PARAMs stand over the preset — the same layering a
	// local serve gives them — so settings written there (commonly ngl and
	// jinja) are not lost.
	var global, params, paramLayer []preset.Param
	if sel.Preset != "" {
		if pre == nil {
			presetPath, err := resolvePresetPath(sel.Preset, spinloopPath)
			if err != nil {
				return dc, credential, err
			}
			data, err := spinloopsrc.Fetch(presetPath)
			if err != nil {
				return dc, credential, fmt.Errorf("reading preset %s: %w", presetPath, err)
			}
			parsed, err := preset.Parse(data)
			if err != nil {
				return dc, credential, fmt.Errorf("%s: %w", presetPath, err)
			}
			pre = &parsed
		}
		sec, err := pre.Select(sel.Alias)
		if err != nil {
			return dc, credential, fmt.Errorf("%s: %w", spinloopPath, err)
		}
		global, params = pre.Global, sec.Params
	}

	// The Spinloop's own PARAMs are the layer between the preset and its typed
	// instructions: they supply the model, the context window, and the slot
	// count the preset's keys do, and ride into ServeArgs with the preset's
	// own layers, with the same owned-flag dropping. Their values are resolved
	// here — before the model, window and slot count are read from them — so
	// the deployment carries resolved text and nothing raw reaches the
	// instance.
	paramLayer, err = selectionParams(sel)
	if err != nil {
		return dc, credential, err
	}
	credential = credentialFromLayers(engine, global, params, paramLayer)

	// The model falls back in the Spinloop's own order: MODEL, then a PARAM
	// naming the model for a runner that takes it as a flag, then the preset's
	// model key — a PARAM standing over the preset, exactly as one does for a
	// local serve. The PARAM is read in the runner's own dialect, through the
	// engine: its spelling of the model key is not the preset's (an MTPLX
	// preset's `m` is not a model key, for instance).
	model := sel.Model
	if model == "" {
		model, _ = paramModel(engine, paramLayer)
	}
	if model == "" {
		// Model-source aliases are semantic rather than a rendering dialect:
		// vLLM accepts the same hf/hf-repo source spellings during derivation
		// even though its final model argument is positional.
		model = presetValue(modelPresetKey(dc.Runner), global, params)
	}
	if model == "" {
		fix := fmt.Sprintf("set MODEL in %s, or %s in its preset", spinloopPath, modelPresetKey(dc.Runner))
		if len(modelSourceFlags(dc.Runner)) > 0 {
			fix += ", or a PARAM naming the model"
		}
		return dc, credential, fmt.Errorf("nothing to deploy: %s", fix)
	}
	// A local model path is refused only where the destination fetches the
	// weights itself — the cloud, which cannot ship a file. A node has the file
	// the Spinloop points at, so the node path carries the path as the model to
	// load; today's unconditional check also blocked llamacpp and vllm node
	// wakes with local weights, which moving it unblocks too.
	if target.seedsWeights && isModelPath(model) {
		return dc, credential, fmt.Errorf(
			"cannot deploy the local model file %q: the cloud downloads weights from Hugging Face, so name a repo (org/model:QUANT)",
			model)
	}
	dc.ModelID, dc.Quant = splitModelQuant(model)

	context := sel.Context
	if context == "" {
		context = presetValueWithDialect(engine.dialect, contextPresetKey(dc.Runner), global, params, paramLayer)
	}
	if context == "" && target.requireContext {
		return dc, credential, fmt.Errorf("no context size: set CONTEXT in %s, or %s in its preset, or a PARAM naming it", spinloopPath, contextPresetKey(dc.Runner))
	}
	if context != "" {
		n, err := contextsize.Parse(context)
		if err != nil {
			return dc, credential, err
		}
		dc.ContextSize = n
	}

	// Parallel falls back to the preset's and PARAMs' own parallelism key the
	// same way context falls back to ctx-size, since that value is about to be
	// dropped from serveArgs below (it is cloud-owned) — capturing it here is
	// what keeps it from being silently lost rather than re-emitted as the
	// deployment's own computed flag. The key is the runner's own spelling:
	// reading only llama.cpp's would drop a vLLM preset's max-num-seqs on the
	// floor, since dropOwned removes it either way.
	parallel := sel.Parallel
	if key := parallelPresetKey(dc.Runner); parallel == "" && key != "" {
		parallel = presetValueWithDialect(engine.dialect, key, global, params, paramLayer)
	}
	if parallel != "" {
		n, err := parseParallel(parallel)
		if err != nil {
			return dc, credential, err
		}
		dc.Parallel = n
	}

	// The served name is what a coding agent asks for. ALIAS is the friendly
	// name; without one the repo id is served under its own name.
	dc.ServedModelName = sel.Alias
	if dc.ServedModelName == "" {
		dc.ServedModelName = dc.ModelID
	}

	// Companion weights are read from the same preset and PARAM keys that
	// drive a local serve, so one Spinloop still works both ways. Only where
	// the destination fetches the weights itself: it pulls them from the
	// model's own repo, so only the filename travels and the local path the
	// user downloaded to is meaningless there. A node already has its files,
	// and keeps its own path.
	if target.seedsWeights {
		dc.Companions = companionsFrom(global, params, paramLayer)
	}

	// The Spinloop's own bind is the final layer, where it travels at all: it
	// wins over the preset's and PARAMs' host and port exactly as it does for
	// a local serve, so a woken engine listens wherever the Spinloop says
	// rather than on the engine's default.
	layers := [][]preset.Param{
		dropOwned(target.owns, global),
		dropOwned(target.owns, params),
		dropOwned(target.owns, paramLayer),
	}
	if target.carriesBaseURL {
		bind, err := bindAddressParams(sel)
		if err != nil {
			return dc, credential, err
		}
		layers = append(layers, bind)
	}
	dc.ServeArgs = engine.dialect.Flags(layers...)
	if dc.ServeArgs == nil {
		dc.ServeArgs = []string{}
	}
	return dc, credential, nil
}

// credentialFromLayers returns the last credential in layer order. Credential
// keys are compared in the selected engine's dialect, so llama.cpp's hft and
// hf-token collapse to one credential and a later PARAM can replace a preset
// value. File references are reported rather than silently treated as keys.
func credentialFromLayers(engine serveEngine, layers ...[]preset.Param) deployCredential {
	var credential deployCredential
	for _, layer := range layers {
		for _, p := range layer {
			switch engine.dialect.CanonicalKey(p.Key) {
			case "api-key", "hf-token":
				if strings.TrimSpace(p.Value) == "" {
					credential = deployCredential{Form: "file"}
					continue
				}
				credential = deployCredential{Key: p.Value, Form: "literal"}
			case "api-key-file":
				credential = deployCredential{Form: "file"}
			}
		}
	}
	return credential
}

// presetValueWithDialect is presetValue with the selected runner's canonical
// key rules. It is used for model, context, and parallelism fallback so a
// runner never reads another runner's spelling.
func presetValueWithDialect(dialect preset.Dialect, key string, layers ...[]preset.Param) string {
	want := dialect.CanonicalKey(key)
	value := ""
	for _, layer := range layers {
		for _, p := range layer {
			if dialect.CanonicalKey(p.Key) == want {
				value = p.Value
			}
		}
	}
	return value
}

// companionsFrom collects the companion weights a preset names, as role ->
// filename. The value is reduced to its base name: a companion ships in the
// model's own repo, so the basename is what the seed asks Hugging Face for.
func companionsFrom(layers ...[]preset.Param) map[string]string {
	companions := map[string]string{}
	for _, layer := range layers {
		for _, p := range layer {
			role, ok := companionRoleForFlag[preset.CanonicalKey(p.Key)]
			if !ok || strings.TrimSpace(p.Value) == "" {
				continue
			}
			companions[role] = filepath.Base(strings.TrimSpace(p.Value))
		}
	}
	if len(companions) == 0 {
		return nil
	}
	return companions
}

// presetValue returns a preset param's value across layers, or "" when it is
// not set. Later layers win, matching preset.Flags — so a section overrides the
// [*] globals.
func presetValue(key string, layers ...[]preset.Param) string {
	want := preset.CanonicalKey(key)
	value := ""
	for _, layer := range layers {
		for _, p := range layer {
			if preset.CanonicalKey(p.Key) == want {
				value = p.Value
			}
		}
	}
	return value
}

// Seams for the deploy flow, so tests drive it without AWS or a network.
var (
	deployDiscoverFn = cloud.DiscoverControlPlane
	// deployResolvePlaneFn and cloudInventoryFn are the plane's own two answers
	// a deploy needs — where it is, and what it already holds — so a test can
	// stand a plane in for both without a network.
	deployResolvePlaneFn = cloud.ResolvePlane
	cloudInventoryFn     = cloud.ReadInventory
	cloudDeployFn        = cloud.Deploy
	cloudStatusFn        = cloud.Status
	detectPublicCIDRFn   = detectPublicCIDR
)

// metricsWatchInterval is the polling interval for --watch mode.
// Tests override this to avoid sleeping 60 seconds.
var metricsWatchInterval = 60 * time.Second

func cloudDeployCmd() *cobra.Command {
	var (
		dryRun          bool
		overwrite       bool
		reseed          bool
		allowedCidr     string
		region          string
		spinloopVersion string
		instanceType    string
		apiKeyEnv       string
		nodeName        string
	)
	c := &cobra.Command{
		Use:   "deploy",
		Short: "set what the instance serves, from the Spinloop",
		Long: `creates the node named by --node — its own
address, API key and allowed CIDR — and says what it serves (PROVIDER picks
the engine, just as it does for serve). --spinloop-version pins the spinloop
release a fresh boot of the node installs; without it, a boot
installs the latest published release. --instance-type names the EC2 instance
type the node's instances launch as; without it, they launch as the
control plane's default. The type is recorded on the node and applies
from its next fresh launch.`,
		Args:              cobra.ArbitraryArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: aliasSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			return runCloudDeploy(c.Context(), args, nodeName, dryRun, overwrite, reseed, allowedCidr, region, spinloopVersion, instanceType, apiKeyEnv)
		},
	}
	fs := c.Flags()
	fs.BoolVar(&dryRun, "dry-run", false, "print the config that would be deployed, without sending it")
	fs.BoolVar(&overwrite, "overwrite", false, "proceed against a node the plane already holds, or one that is running")
	fs.BoolVar(&reseed, "reseed", false, "re-fetch the weights even if they are already in S3 (starts a ~20-minute seed)")
	fs.StringVar(&allowedCidr, "allowed-cidr", "", "who may reach this node's instance (default: your public IP as a /32, on first deploy)")
	fs.StringVar(&region, "region", "", "AWS region of the control plane (default: SPINLOOP_CLOUD_REGION, then the region your AWS credentials configure)")
	fs.StringVar(&spinloopVersion, "spinloop-version", "", "spinloop release the node's instances install at boot (default: latest)")
	fs.StringVar(&instanceType, "instance-type", "", "EC2 instance type the node's instances launch as (e.g. g6e.xlarge; default: the control plane's default type)")
	fs.StringVar(&apiKeyEnv, "api-key-env", "", "the environment variable holding the API key to store for this node (a variable name, never the key itself)")
	fs.StringVarP(&nodeName, "node", "n", "", "the node deploy creates (required)")
	compRegister(c, "node", compCloudNodes)
	return c
}

// runCloudDeploy is the body of `spinloop cloud deploy`.
func runCloudDeploy(ctx context.Context, args []string, nodeName string, dryRun, overwrite, reseed bool, allowedCidr, region, spinloopVersion, instanceType, apiKeyEnv string) error {
	_, spinloopPath, dc, err := deriveDeployTarget("spinloop cloud deploy <file>", spinloopArg(args), nodeName)
	if err != nil {
		return err
	}
	outcome, err := runDeploy(ctx, spinloopPath, nodeName, dc, deployOpts{
		dryRun:          dryRun,
		overwrite:       overwrite,
		reseed:          reseed,
		allowedCidr:     allowedCidr,
		region:          region,
		spinloopVersion: spinloopVersion,
		instanceType:    instanceType,
		apiKeyEnv:       apiKeyEnv,
	})
	if err != nil {
		return err
	}
	fmt.Print(outcome.Text)
	return nil
}

// deriveDeployTarget turns a raw Spinloop argument (a bare alias name, a
// path, or a URL — whatever readSpinloop accepts) and the cloud node name
// the caller supplies into everything a deploy needs: the Spinloop it read,
// the deploy config it derives, and the name to register under. usage is
// readSpinloop's error-message context, so a caller other than `cloud deploy`
// (namely `fleet deploy`, which names the node with the fleet node's own
// name) gets a message naming itself rather than a hard-coded command line.
//
// The Spinloop says what the node serves; the name arrives from
// outside it — the --node flag for `cloud deploy`, the node name for `fleet
// deploy` — so a node's resolved Spinloop source and a standalone `cloud
// deploy` of the same file agree about what they deploy and each names its
// own node.
func deriveDeployTarget(usage, spinloopArg, nodeName string) (sel spinloop.Selection, spinloopPath string, dc inference.DeployConfig, err error) {
	sel, spinloopPath, err = readSpinloop(usage, spinloopArg)
	if err != nil {
		return
	}
	// Respect the Spinloop's local environment (.env beside it, then its ENV
	// lines) before any AWS work, so the credentials the deploy signs with, the
	// region, and the SPINLOOP_CLOUD_* overrides all see it. ENV stays local — it
	// never enters dc, so nothing here reaches the deployed instance.
	if err = applySpinloopEnv(sel, spinloopPath); err != nil {
		return
	}
	// Resolve after the environment layers, so the file's own ENV feeds the
	// values the deploy config derives from; PARAMs resolve inside
	// deployConfigFor's own choke point on the same environment.
	if sel, err = resolveSelection(sel); err != nil {
		return
	}
	dc, err = deployConfigFor(sel, spinloopPath)
	if err != nil {
		return
	}
	if nodeName == "" {
		err = fmt.Errorf("deploy must name the cloud node it creates: pass --node <name> (e.g. --node %s)", dc.ServedModelName)
		return
	}
	if !cloud.IsNodeName(nodeName) {
		err = cloud.NotNodeName(nodeName)
		return
	}
	return
}

// deployOpts are the flags a deploy takes, independent of the Spinloop file
// itself — shared by `cloud deploy` and `fleet deploy`, which each collect
// them from their own flag set.
type deployOpts struct {
	dryRun          bool
	overwrite       bool
	reseed          bool
	allowedCidr     string
	region          string
	spinloopVersion string
	// instanceType names the EC2 instance type the node's instances
	// launch as. Empty means launch as the control plane's default. It is
	// recorded on the node at deploy time and read back on the next
	// fresh launch.
	instanceType string
	// apiKeyEnv names the environment variable holding an externally
	// supplied key to store as the node's engine key, never a
	// literal on the command line. Empty means the control plane manages
	// its own key as it always has.
	apiKeyEnv string
}

// deployOutcome is a successful (or dry-run) deploy's result: the plan/result
// text a standalone `cloud deploy` prints verbatim, plus the values a
// caller driving several nodes wants without re-parsing that text. A failed
// or guarded deploy is reported through the error runDeploy returns instead
// — an errDeployGuarded distinguishes "needs --overwrite" from any other
// failure.
type deployOutcome struct {
	Text    string
	DryRun  bool
	BaseURL string
	Seeding bool
	SeedID  string
}

// errDeployGuarded means the named node is already deployed or
// live, and --overwrite was not given. Distinct from any other deploy
// failure so a caller driving several nodes (fleet deploy) can label this
// one "guarded" rather than "failed".
type errDeployGuarded struct {
	node, what string
}

func (e *errDeployGuarded) Error() string {
	return fmt.Sprintf("the control plane already holds a cloud node named %q%s — pass --overwrite to redeploy over it", e.node, e.what)
}

// runDeploy is everything a deploy does once its target is known: validate
// the deploy-only flags, print the plan, and — unless --dry-run — clobber-
// guard, discover the control plane, deploy, and register the node.
// It writes nothing to stdout itself; the caller decides what to do with
// deployOutcome.Text, which is how `fleet deploy` labels several nodes'
// outcomes instead of interleaving raw prints from concurrent goroutines.
func runDeploy(ctx context.Context, spinloopPath, nodeName string, dc inference.DeployConfig, opts deployOpts) (deployOutcome, error) {
	if opts.allowedCidr != "" && !cidrPattern.MatchString(opts.allowedCidr) {
		return deployOutcome{}, fmt.Errorf("--allowed-cidr must be an IPv4 CIDR (e.g. 203.0.113.7/32), got %q", opts.allowedCidr)
	}
	// The spinloop release a fresh boot installs: empty (or `latest`) means the
	// boot's own default, a pin means exactly that release. Normalised the way
	// the control plane is — the v a tag carries is not part of the version —
	// and checked here, so a typo is named now rather than as a 404 inside a
	// boot nobody is watching.
	if pin := strings.TrimPrefix(strings.TrimSpace(opts.spinloopVersion), "v"); pin != "" && pin != "latest" {
		if !spinloopVersionPattern.MatchString(pin) {
			return deployOutcome{}, fmt.Errorf("--spinloop-version must be a release version (e.g. 1.26.1) or latest, got %q", opts.spinloopVersion)
		}
		dc.SpinloopVersion = pin
	}
	// The EC2 instance type the node's instances launch as: empty (or
	// whitespace) means the control plane's own default, a name means exactly
	// that machine. Checked here, so a typo is named now rather than as a
	// RunInstances failure inside a deploy nobody is watching.
	if name := strings.TrimSpace(opts.instanceType); name != "" {
		if !cloud.IsInstanceType(name) {
			return deployOutcome{}, fmt.Errorf(
				"--instance-type must be an EC2 instance type (a family and size separated by a dot, e.g. g6e.xlarge), got %q",
				opts.instanceType)
		}
		dc.InstanceType = name
	}
	// A supplied key arrives the way every other secret does: as a reference
	// to an environment variable, never a literal on the command line. By
	// this point deriveDeployTarget has already applied the Spinloop's local
	// environment (a process-wide side effect), so the variable is
	// resolvable from here whichever caller is deploying; one set nowhere
	// fails before anything is sent.
	var apiKey string
	if opts.apiKeyEnv != "" {
		apiKey = os.Getenv(opts.apiKeyEnv)
		if apiKey == "" {
			return deployOutcome{}, fmt.Errorf(
				"--api-key-env: %s is not set: export it, or put it in the .env beside the Spinloop",
				opts.apiKeyEnv)
		}
	}

	var buf strings.Builder
	fmt.Fprintf(&buf, "Deploying from %s\n", spinloopPath)
	fmt.Fprintf(&buf, "  node: %s\n", nodeName)
	fmt.Fprintf(&buf, "  runner:  %s\n", dc.Runner)
	fmt.Fprintf(&buf, "  model:   %s", dc.ModelID)
	if dc.Quant != "" {
		fmt.Fprintf(&buf, " (%s)", dc.Quant)
	}
	buf.WriteByte('\n')
	fmt.Fprintf(&buf, "  context: %d\n", dc.ContextSize)
	if dc.Parallel > 0 {
		fmt.Fprintf(&buf, "  parallel: %d\n", dc.Parallel)
	}
	fmt.Fprintf(&buf, "  served:  %s\n", dc.ServedModelName)
	// Companions are easy to get wrong quietly — a renamed file yields no
	// drafter and a slower endpoint with no error — so show what was picked up.
	for _, role := range slices.Sorted(maps.Keys(dc.Companions)) {
		fmt.Fprintf(&buf, "  %-8s %s\n", role+":", dc.Companions[role])
	}
	if len(dc.ServeArgs) > 0 {
		fmt.Fprintf(&buf, "  args:    %s\n", strings.Join(dc.ServeArgs, " "))
	}
	// Worth stating: a re-seed costs a ~20-minute instance and re-downloads the
	// weights, so --reseed --dry-run must not look like a plain deploy.
	if opts.reseed {
		buf.WriteString("  reseed:  yes — the weights will be re-fetched even if already in S3\n")
	}
	// A fresh boot's spinloop: latest is a promise, not an absence, so the plan
	// always says which release a boot will install.
	spinloopVer := dc.SpinloopVersion
	if spinloopVer == "" {
		spinloopVer = "latest"
	}
	fmt.Fprintf(&buf, "  spinloop:  %s\n", spinloopVer)
	// A machine is worth stating too: a name is a promise, the default a
	// statement — so the plan always says what the node launches as.
	instanceType := dc.InstanceType
	if instanceType == "" {
		instanceType = "the control plane's default"
	}
	fmt.Fprintf(&buf, "  instance:  %s\n", instanceType)
	// A key is worth stating too — it rotates — but the value is never
	// printed, in the dry run or the report.
	if opts.apiKeyEnv != "" {
		fmt.Fprintf(&buf, "  api key:  stored from %s\n", opts.apiKeyEnv)
	}
	if opts.dryRun {
		return deployOutcome{Text: buf.String(), DryRun: true}, nil
	}

	// The plane is resolved from the caller's credentials and region. The
	// node may not exist yet, so there is nothing local to consult — and
	// nothing here writes anything either: the plane is the record of what it
	// holds, which is what makes a deploy from one machine visible from another.
	plane, err := deployResolvePlaneFn(ctx, cloud.PlaneRequest{Region: opts.region, GetName: viperGetenv()})
	if err != nil {
		return deployOutcome{}, err
	}
	cfg := plane.Config
	cfg.Node = nodeName

	// Refuse to clobber silently. Whether the node exists is the plane's
	// answer rather than this machine's memory of deploying it, so the guard
	// fires for a colleague's node seen from a machine that has never
	// heard of it — and names who put it there, which is what makes a name
	// shared between people explainable.
	inventory, err := cloudInventoryFn(ctx, plane.Config)
	if err != nil {
		return deployOutcome{}, err
	}
	existing, deploymentFound := inventory.Lookup(nodeName)
	if !deploymentFound && !inventory.Complete() {
		// An incomplete inventory cannot certify a name free; deploying over
		// an unread colleague's node on the strength of a gap is exactly
		// the clobber this guard exists to refuse.
		return deployOutcome{}, fmt.Errorf("cannot check whether cloud node %q already exists: %w",
			nodeName, inventory.Uncertain())
	}
	live := false
	if status, err := cloudStatusFn(ctx, cfg); err == nil {
		live = status.State == "running" || status.State == "pending" || status.State == "starting"
	}
	if (deploymentFound || live) && !opts.overwrite {
		what := ""
		if deploymentFound {
			what = " (" + deployerPhrase(existing) + ")"
		}
		if live {
			what += ", and it has a live instance"
		}
		return deployOutcome{}, &errDeployGuarded{node: nodeName, what: what}
	}

	// Ingress is per node. A fresh node's CIDR defaults to the caller's own
	// public address; when that cannot be detected the deploy is sent with
	// none, which the plane accepts only when a gateway is deployed to reach
	// the node. An existing node's CIDR is never defaulted: on a shared plane,
	// widening a colleague's ingress to whichever IP is deploying this minute
	// is not a safe default. With no --allowed-cidr the plane keeps the CIDR
	// the node already admits and brings only its gateway and control-plane
	// rules up to date.
	allowedCidr := opts.allowedCidr
	if allowedCidr == "" {
		if deploymentFound || live {
			fmt.Fprintf(&buf, "  ingress: unchanged (set it with --allowed-cidr)\n")
		} else if allowedCidr, err = detectPublicCIDRFn(ctx); err != nil {
			allowedCidr = ""
			fmt.Fprintf(&buf, "  ingress: the gateway only (could not detect your public IP: %v; set it with --allowed-cidr)\n", err)
		} else {
			fmt.Fprintf(&buf, "  ingress: %s (your public IP; override with --allowed-cidr)\n", allowedCidr)
		}
	}

	resp, err := cloudDeployFn(ctx, cfg, dc, allowedCidr, opts.reseed, apiKey)
	if err != nil {
		return deployOutcome{}, err
	}

	buf.WriteByte('\n')
	fmt.Fprintf(&buf, "deployed: node %s at %s\n", nodeName, resp.BaseURL)
	// The plane is named because a name is only unique on one: an operator who
	// deploys `dev` and then cannot find it from another account has to be told
	// which plane this landed on.
	fmt.Fprintf(&buf, "on: %s\n", fleet.PlanePhrase(cfg.Region))
	// A rotation is worth stating out loud: it invalidates the key a live
	// agent may still be holding, and the action — never the value — is all
	// the reply carries.
	if resp.APIKeyAction == "rotated" {
		buf.WriteString("api key: rotated — the previous key no longer works\n")
	} else if resp.APIKeyAction != "" {
		buf.WriteString("api key: created\n")
	}
	// The daemon token is generated once and never regenerated; "created" is
	// the only moment it is worth stating.
	if resp.DaemonTokenAction == "created" {
		buf.WriteString("daemon token: created\n")
	}
	if resp.Seeding {
		fmt.Fprintf(&buf, "seeding the weights — follow it with `spinloop cloud seed status %s`.\n", resp.SeedID)
		buf.WriteString("Wait for it to finish before `spinloop cloud start`, or the instance will\n")
		buf.WriteString("start against an incomplete download.\n")
	} else {
		buf.WriteString("weights already in place — `spinloop cloud start` will serve this.\n")
	}

	return deployOutcome{
		Text:    buf.String(),
		BaseURL: resp.BaseURL,
		Seeding: resp.Seeding,
		SeedID:  resp.SeedID,
	}, nil
}

// deployerPhrase says who deployed a node, when, and what it serves.
// It is what makes a name taken by somebody else explicable: on a shared plane a
// refusal that only says "already exists" leaves the operator guessing whether
// it is their own stale deployment from another machine or a colleague's live
// one.
func deployerPhrase(e cloud.Node) string {
	owner := e.DeployedBy
	if owner == "" {
		owner = "an unknown deployer"
	}
	phrase := "deployed by " + owner
	if since := e.Since(); since != "" {
		phrase += " on " + since
	}
	if served := e.Served(); served != "" {
		phrase += ", serving " + served
	}
	return phrase
}

// cidrPattern matches an IPv4 CIDR, the same shape the deploy Lambda accepts.
var cidrPattern = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}/\d{1,2}$`)

// spinloopVersionPattern matches a release version pin, the same charset the
// deploy Lambda accepts after its leading v is stripped (1.26.1, not v1.26.1).
var spinloopVersionPattern = regexp.MustCompile(`^[0-9A-Za-z.-]+$`)

// detectPublicCIDR returns the caller's public IPv4 address as a /32, the
// default ingress for a fresh node.
func detectPublicCIDR(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://checkip.amazonaws.com", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return "", err
	}
	ip := strings.TrimSpace(string(data))
	cidr := ip + "/32"
	if !cidrPattern.MatchString(cidr) {
		return "", fmt.Errorf("unexpected public-IP response %q", ip)
	}
	return cidr, nil
}

// Test seams: the suite calls these the way the tree does — each runs its
// command through execCmd rather than parsing a private FlagSet.
func cmdCloudBootstrap(args []string) error { return execCmd(cloudBootstrapCmd(), args) }
func cmdCloudStart(args []string) error     { return execCmd(cloudStartCmd(), args) }
func cmdCloudPause(args []string) error     { return execCmd(cloudPauseCmd(), args) }
func cmdCloudRestart(args []string) error   { return execCmd(cloudRestartCmd(), args) }
func cmdCloudStop(args []string) error      { return execCmd(cloudStopCmd(), args) }
func cmdCloudUndeploy(args []string) error  { return execCmd(cloudUndeployCmd(), args) }
func cmdCloudDeploy(args []string) error    { return execCmd(cloudDeployCmd(), args) }
func cmdCloudEnv(args []string) error       { return execCmd(cloudEnvCmd(), args) }
func cmdCloudList(args []string) error      { return execCmd(cloudListCmd(), args) }
func cmdCloudKeep(args []string) error      { return execCmd(cloudKeepCmd(), args) }
