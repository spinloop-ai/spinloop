package main

// Tab completion. `spinloop completion <shell>` prints the script the CLI
// framework generates for that shell; the script hands every word typed so
// far to the hidden `spinloop __complete` (the framework's engine) and inserts
// whatever comes back, so the candidates never differ between shells. This
// file supplies the half the engine cannot see: what a flag's value and each
// positional slot completes to. Command names, subcommands, and flag names in
// both forms complete automatically from the tree — there is no second table
// of the surface that could drift, and TestCompletionCoversTree walks the
// tree to enforce that.

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spinloop-ai/spinloop/internal/catalog"
	"github.com/spinloop-ai/spinloop/internal/cloud"
	"github.com/spinloop-ai/spinloop/internal/config"
	"github.com/spinloop-ai/spinloop/internal/daemon"
	"github.com/spinloop-ai/spinloop/internal/discovery"
	"github.com/spinloop-ai/spinloop/internal/fleet"
	"github.com/spinloop-ai/spinloop/internal/harness"
	"github.com/spinloop-ai/spinloop/internal/opencode"
)

// completionShells lists the supported shells in a stable order, for the
// `completion` argument's own completion and for error messages.
var completionShells = []string{"bash", "powershell", "zsh"}

// The engine's directive spelling: :0 lets the shell offer paths alongside
// the candidates, :4 says no.
const (
	directiveFile   = ":0"
	directiveNoFile = ":4"
)

// completionCmd prints the completion script the framework generates for the
// current command tree. Because a command named `completion` exists, Cobra
// leaves its own default (which would also support fish) alone.
func completionCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "completion <shell>",
		Short: "print a tab completion script for bash, zsh, or powershell",
		Long: `Prints the tab completion script for the given shell. Once it is in place,
TAB completes commands, flags, providers, harnesses, and your registered
aliases.

The script must be sourced by a running shell, or saved where a shell reads
it at start-up:

  bash:
    For the current session:
      $ source <(spinloop completion bash)
    Or for every new session, save the script once where bash reads
    completions (on macOS, ~/.bashrc can source it instead):
      $ spinloop completion bash > /etc/bash_completion.d/spinloop

  zsh:
    Save the script once as a completion function:
      $ mkdir -p ~/.zfunc && spinloop completion zsh > ~/.zfunc/_spinloop
    And have ~/.zshrc load it:
      fpath=(~/.zfunc $fpath)
      autoload -Uz compinit && compinit

  powershell:
    For the current session:
      > spinloop completion powershell | Out-String | Invoke-Expression
    Or put that line in the PowerShell profile to load it every session:
      > Add-Content $PROFILE "spinloop completion powershell | Out-String | Invoke-Expression"
`,
		Args:          cobra.ArbitraryArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return completionShells, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			if len(args) != 1 {
				return fmt.Errorf("completion needs a shell (supported: %s)", strings.Join(completionShells, ", "))
			}
			switch args[0] {
			case "bash":
				return c.Root().GenBashCompletionV2(os.Stdout, true)
			case "zsh":
				return c.Root().GenZshCompletion(os.Stdout)
			case "powershell":
				return c.Root().GenPowerShellCompletionWithDesc(os.Stdout)
			default:
				return fmt.Errorf("unsupported shell %q (supported: %s)", args[0], strings.Join(completionShells, ", "))
			}
		},
	}
	return c
}

// cmdCompletion is the seam the suite calls the `completion` command through.
// It dispatches through a full root: the printed script is generated for the
// whole tree, which only the root can see.
func cmdCompletion(args []string) error {
	return execCmd(newRootCmd(), append([]string{"completion"}, args...))
}

// The completion functions below are the value half of the surface. Each
// swallows its own failure and returns (nil, NoFileComp): a broken config or
// catalogue means "no candidates", never an error, so a completion attempt
// can never spew over the user's prompt.

// aliasNames returns the registered alias names, or none when the config
// cannot be read.
func aliasNames() []string {
	f, err := config.Load()
	if err != nil {
		return nil
	}
	return f.AliasNames()
}

// flagStr reads a value the user already typed for a flag off the command's
// parsed flags. By the time the engine calls a completion function it has
// parsed the words before the cursor, so a --providers override on the line
// is already in here.
func flagStr(c *cobra.Command, name string) string {
	if f := c.Flags().Lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
}

// compProviders offers the catalogue's provider names, honouring a
// --providers override already on the command line.
func compProviders(c *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	cat, err := catalog.LoadFrom(catalog.ResolveCatalogPath(flagStr(c, "providers")))
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return cat.SortedProviderNames(), cobra.ShellCompDirectiveNoFileComp
}

// compModels offers the models the --provider on the line currently serves,
// sourced live from its endpoint. Any failure (offline, timeout, no key)
// yields no candidates.
func compModels(c *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	name := flagStr(c, "provider")
	if name == "" {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	cat, err := catalog.LoadFrom(catalog.ResolveCatalogPath(flagStr(c, "providers")))
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	p, ok := cat.Providers[name]
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	models, err := discovery.Models(p, "", opencode.EnvResolver(""))
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return models, cobra.ShellCompDirectiveNoFileComp
}

// compHarnessNames offers the harness names.
func compHarnessNames(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return harness.Names(), cobra.ShellCompDirectiveNoFileComp
}

// compLogLevel offers the levels the log-level parser accepts.
func compLogLevel(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return daemon.LevelNames(), cobra.ShellCompDirectiveNoFileComp
}

// compDispatchBackends offers the dispatch backends spinloop factory
// accepts.
func compDispatchBackends(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return []string{"bare", "docker", "fargate", "agentcore"}, cobra.ShellCompDirectiveNoFileComp
}

// compFiles offers no static candidates and lets the shell fall back to
// filesystem paths.
func compFiles(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveDefault
}

// compDirs offers no static candidates and lets the shell fall back to
// directories only.
func compDirs(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveFilterDirs
}

// compNoValues is the completion for a value flag with nothing to enumerate:
// no candidates, no paths.
func compNoValues(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// completionPlaneTimeout bounds what completion will wait for the control
// plane. A shell should not hang on a network read: past this the candidates
// simply do not appear, which is the same outcome as a plane that cannot be
// reached, and completion still exits clean.
const completionPlaneTimeout = 2 * time.Second

// compCloudNodes offers the cloud nodes deployed on the control plane the
// caller's credentials and region resolve. A plane that cannot be resolved or
// reached yields no candidates rather than an error: completion must never
// fail, and being offline is not the operator's mistake.
func compCloudNodes(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return planeNodeNames(), cobra.ShellCompDirectiveNoFileComp
}

// planeNodeNames reads the plane's inventory for completion, offering
// nothing when it cannot.
func planeNodeNames() []string {
	ctx, cancel := context.WithTimeout(context.Background(), completionPlaneTimeout)
	defer cancel()
	plane, err := cloud.ResolvePlane(ctx, cloud.PlaneRequest{GetName: viperGetenv()})
	if err != nil {
		return nil
	}
	inv, err := cloud.ReadInventory(ctx, plane.Config)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(inv.Nodes))
	for _, e := range inv.Nodes {
		names = append(names, e.Name)
	}
	slices.Sort(names)
	return names
}

// compNodeNames completes a --node value: the node names of the fleet in force
// on the command line — the --fleet value where given, else SPINLOOP_FLEET,
// else ./fleet.yaml when one sits in the working directory — followed by the
// cloud nodes the resolved plane holds. The fleet leads because a command
// acting on a fleet acts on its nodes. An unreadable fleet yields just the
// plane's nodes, and an unreachable plane just the fleet's: completion must
// never fail, and either source may simply be absent.
func compNodeNames(args []string) ([]string, cobra.ShellCompDirective) {
	return nodeCandidates(args, false)
}

// nodeCandidates is the shared body of the --node completions. withGateway
// adds the reserved gateway name alongside the fleet's node names when the
// fleet in force names a gateway section: `logs` is the one command that
// reads it (`--node gateway`), so only its slot asks, and every other
// surface keeps completing a name it could only reject. The name rides with
// the fleet because it belongs to the fleet file, and before the plane's
// nodes because the plane is never consulted for it.
func nodeCandidates(args []string, withGateway bool) ([]string, cobra.ShellCompDirective) {
	var names []string
	seen := map[string]bool{}
	add := func(more ...string) {
		for _, n := range more {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	target := ""
	for i, w := range args {
		switch {
		case w == "--fleet" || w == "-f":
			if i+1 < len(args) {
				target = args[i+1]
			}
		case strings.HasPrefix(w, "--fleet="):
			target = strings.TrimPrefix(w, "--fleet=")
		}
	}
	if target == "" {
		// SPINLOOP_FLEET next, through a fresh instance: completion runs
		// without resolve(), and the shared cliViper may hold a stale --fleet
		// binding from a command that ran earlier in this process.
		target = newCLIViper().GetString("fleet")
	}
	if target == "" {
		if _, err := os.Stat(fleet.DefaultFile); err == nil {
			target = fleet.DefaultFile
		}
	}
	if target != "" {
		if cfg, err := fleet.Load(target); err == nil {
			add(cfg.Names()...)
			if withGateway && cfg.Gateway != nil {
				add(fleet.ReservedNodeName)
			}
		}
	}
	add(planeNodeNames()...)
	return names, cobra.ShellCompDirectiveNoFileComp
}

// compNodes is compNodeNames under Cobra's flag-completion signature, for a
// fleet command's --node: the fleet in force feeds the names. Parsing eats
// --fleet out of the positional args before this runs, so the flag's own
// value is appended for compNodeNames to find; on a launch, where parsing is
// off, the raw words are already there.
func compNodes(c *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	return compNodesFleet(c, args, false)
}

// compLogNodes is compNodes for `logs` alone, the one command where the
// reserved gateway name reads something: the fleet's own gateway. It is
// offered whenever the fleet in force declares one, whether or not that
// gateway is cloud-deployed — completion must not reach for the network to
// decide a candidate, and the read itself explains an undeployed gateway.
func compLogNodes(c *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	return compNodesFleet(c, args, true)
}

// compNodesFleet is the flag-completion plumbing both --node slots share:
// appending the parsed --fleet value so the raw scan in nodeCandidates can
// find the fleet in force.
func compNodesFleet(c *cobra.Command, args []string, withGateway bool) ([]string, cobra.ShellCompDirective) {
	words := args
	if c != nil {
		if f := c.Flags().Lookup("fleet"); f != nil && f.Value.String() != "" {
			words = append(append([]string{}, args...), "--fleet", f.Value.String())
		}
	}
	return nodeCandidates(words, withGateway)
}

// Positional slots. The engine hands a command's ValidArgsFunction the
// positional arguments already on the line, which is how a fixed-arity slot
// knows it has been filled.

// noPositionals is a command with no positional arguments at all.
func noPositionals(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// itemIDSlot is the work subcommands' own positional — an item's id. There
// is no local registry to draw candidates from the way aliasSlot has
// aliasNames (an id only means anything against a specific run's work
// list, reached over the network, which completion does not call out to):
// it offers none, only suppressing file completion so typing an id is not
// interrupted by filename suggestions that are never valid ids.
func itemIDSlot(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// aliasSlot is the Spinloop slot: registered names plus a path, for the first
// positional only.
func aliasSlot(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return aliasNames(), cobra.ShellCompDirectiveDefault
}

// aliasOnlySlot is the unalias slot: registered names; a path is meaningless.
func aliasOnlySlot(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return aliasNames(), cobra.ShellCompDirectiveNoFileComp
}

// fileSlot is a single path argument.
func fileSlot(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return nil, cobra.ShellCompDirectiveDefault
}

// keepSlot is `cloud keep <duration> [spinloop]`: a duration first, then the
// optional Spinloop.
func keepSlot(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	switch len(args) {
	case 0:
		return nil, cobra.ShellCompDirectiveNoFileComp
	case 1:
		return aliasNames(), cobra.ShellCompDirectiveDefault
	default:
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
}

// launchValueFlags are the open flags that take a detached value;
// --spinloop/-O takes an optional attached value and consumes no word, and
// --no-wake takes none.
var launchValueFlags = map[string]bool{
	"--harness":      true,
	"-H":             true,
	"--providers":    true,
	"--fleet":        true,
	"-f":             true,
	"--node":         true,
	"-n":             true,
	"--prefer":       true,
	"--wake-timeout": true,
	"--working-dir":  true,
	"-w":             true,
}

// launchSlot completes one word of an `open` command line. The command runs
// with Cobra's flag parsing off, so the engine calls this for everything and
// hands over the words before the cursor unparsed: the Spinloop may be a
// leading positional or an attached --spinloop/-O value; a detached flag right
// before the cursor is asking for its own value; beyond the Spinloop every word
// belongs to the launched harness and spinloop offers nothing.
func launchSlot(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	// --flag=<partial>, the form zsh and PowerShell pass as one word.
	if eq := strings.IndexByte(toComplete, '='); eq > 0 && toComplete[0] == '-' {
		switch toComplete[:eq] {
		case "--spinloop", "-O":
			return aliasNames(), cobra.ShellCompDirectiveDefault
		case "--node", "-n":
			return compNodeNames(args)
		case "--working-dir", "-w":
			return compDirs(nil, nil, "")
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	// Completing a flag name: the names the engine collected from the
	// command's flag set stand as the offering.
	if strings.HasPrefix(toComplete, "-") {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if len(args) > 0 {
		last := args[len(args)-1]
		// bash splits --flag=<partial> into --flag, "=", <partial>, so a lone
		// "=" before the cursor means the flag word before it wants a value.
		if last == "=" && len(args) > 1 {
			last = args[len(args)-2]
		}
		if strings.HasPrefix(last, "-") && !strings.Contains(last, "=") {
			// A detached flag right before the cursor is asking for its value.
			switch last {
			case "--harness", "-H":
				return harness.Names(), cobra.ShellCompDirectiveNoFileComp
			case "--providers", "--fleet", "-f":
				return nil, cobra.ShellCompDirectiveDefault
			case "--node", "-n":
				return compNodeNames(args)
			case "--working-dir", "-w":
				return compDirs(nil, nil, "")
			case "--prefer", "--wake-timeout":
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
		}
	}
	// Count the positionals already on the line, skipping flags and the
	// words they consume (-- the bash-split --spinloop = "" triple included).
	n, skip, terminated := 0, false, false
	for _, w := range args {
		switch {
		case skip:
			skip = false
		case w == "=":
			skip = true
		case w == "--":
			terminated = true
		case strings.HasPrefix(w, "-"):
			if eq := strings.IndexByte(w, '='); eq > 0 {
				// An attached value is consumed within the word.
			} else if launchValueFlags[w] {
				skip = true
			}
		default:
			n++
		}
	}
	if terminated || n > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return aliasNames(), cobra.ShellCompDirectiveDefault
}

// compStatic marks a flag whose value completion is named by hand, so
// defaultFlagCompletions leaves it alone.
const compStatic = "spinloop.completion"

// compRegister names a flag's value completion. Registering under the long
// name covers the shorthand too: both spellings resolve to the same flag.
func compRegister(c *cobra.Command, name string, f cobra.CompletionFunc) {
	if fl := c.Flags().Lookup(name); fl != nil {
		if fl.Annotations == nil {
			fl.Annotations = map[string][]string{}
		}
		fl.Annotations[compStatic] = []string{}
	}
	c.RegisterFlagCompletionFunc(name, f)
}

// defaultFlagCompletions sweeps the tree and gives every value-taking flag
// no command has named the completion it would have had under the old table
// anyway: no candidates, no paths. Under the old hand table an unknown value
// flag was mistaken for a boolean and its value completed like a positional
// argument; a command tree cannot make that mistake.
func defaultFlagCompletions(root *cobra.Command) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		c.Flags().VisitAll(func(f *pflag.Flag) {
			if f.NoOptDefVal == "" {
				if _, ok := f.Annotations[compStatic]; !ok {
					c.RegisterFlagCompletionFunc(f.Name, compNoValues)
				}
			}
		})
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
}
