# Design

## Context

See proposal.md — Why. The constraints that shape the approach:

- The CLI is Cobra + pflag; `cmd/spinloop/cli_viper.go` is the one place that
  reads the `SPINLOOP_*` variables the CLI layer owns, and `resolve(cmd)` —
  run at the top of every `RunE` — binds the running command's flags to the
  one Viper instance so a flag with an env counterpart resolves
  pflag-changed > env > flag default "through the one mechanism, instead of a
  re-implementation at the call site". The migration's own words: every
  binding today "is a no-op that exists so the precedence stays one mechanism
  if a flag ever names one of them". `--fleet` is that flag: `SPINLOOP_FLEET`
  is the first CLI-owned variable with a flag spelling.
- Viper v1.21.0's `find()` order (verified in the module source) is:
  override → bound pflag **when `HasChanged()`** → `AutomaticEnv` (prefix
  `SPINLOOP_`) → config → kv store → `SetDefault` → the flag's default value.
  So `cliViper.GetString("fleet")` after `resolve(c)` answers exactly
  `--fleet` when given > `SPINLOOP_FLEET` > `""`.
- Fleet-file resolution today funnels through two paths: `resolveFleetTarget`
  (the `fleet` group and the read verbs) and `fleet.Resolve` (the launch path,
  the gateway, the orchestrator, `fleet route`). Both take the flag's value as
  given; neither knows about the environment. That stays true — the variable
  is resolved before either is called.
- The launch path (`code`/`harness open`) parses its own flags
  (`splitHarnessArgs`, `DisableFlagParsing`) into `routeOptions`; Viper reads
  `Changed`/`Value` live off the bound pflags, so the binding in `resolve(c)`
  answers correctly after the body's own parse.
- Shell completion runs through `__complete` without `RunE`, so `resolve()`
  never runs there; the shared `cliViper` may hold a stale flag binding from
  another command in the same process (the test suite runs many).
- The Lambda-hosted gateway resolves its fleet file through its own variable,
  `SPINLOOP_FLEET_PATH`, then the ZIP-baked default; the function's
  environment is the stack's, never the operator's shell.

## Goals / Non-Goals

**Goals:**

- `SPINLOOP_FLEET` names the fleet file for every command that takes a
  `--fleet` flag, with one resolution mechanism and one documented precedence.
- The variable behaves as an explicit statement of a fleet file — the way
  `SPINLOOP_ALIAS`'s Spinloop is — so `--node` narrowing and the failure
  wordings follow the flag's rules, not discovery's.
- Every failure that names the ways to give a fleet names the variable too;
  flag help names it the way `--region` names `SPINLOOP_CLOUD_REGION`.
- An unset or empty variable changes nothing: the existing suite passes
  untouched apart from the error-wording assertions it pins.

**Non-Goals:**

- No change to `spinloop up` (it takes no flags and reads only the working
  directory's `fleet.yaml`), to the `.env`-beside-the-fleet-file token
  resolution, or to `fleet logs`' long-form-only `--fleet` (the variable has
  no short-form conflict to settle).
- No change to the Lambda function's runtime chain (`SPINLOOP_FLEET_PATH`,
  then the baked-in default), and no `SPINLOOP_FLEET` read inside it.
- No new `SPINLOOP_NODE` or variable for any other flag; this change is the
  fleet file alone.

## Decisions

### D1 — The variable counts as naming the file explicitly

`SPINLOOP_FLEET` beats a `fleet.yaml` discovered in the working directory, and
`--node` narrows within the file it names with no fall-through to the control
plane — only a *discovered* file answers to the plane. Rationale: the spec's
existing line is "a file that happens to be there is not a statement of
intent, but a flag is" — a variable the operator set is a statement of intent,
and `SPINLOOP_ALIAS` sets the precedent (its Spinloop "counts as one named
explicitly: a fleet.yaml in the working directory is not picked up for it").
Alternative considered: treat the variable as discovery-like (plane fallback
for `--node` still applies). Rejected — it would make the variable mean two
things depending on the flag beside it, and an operator who set it expects it
to answer for the fleet the way the flag does.

### D2 — Resolution runs through the one Viper binding, not per-site `os.Getenv`

Each command that takes `--fleet` resolves its path with
`cliViper.GetString("fleet")` after `resolve(c)` — wrapped in one documented
helper, `resolvedFleetFile()`, beside `fleetFileEnv` in `fleet.go`. Rationale:
this is the mechanism the Cobra/Viper migration built `resolve()` for, and its
ownership table is the contract; a per-registration `os.Getenv` default would
re-implement the rule at fourteen sites and read the environment at command
construction rather than at run. Alternatives considered:

- *Bake `os.Getenv(fleetFileEnv)` into each flag's default at registration.*
  Rejected per above — fourteen copies of the rule, construction-time reads,
  and it splits the variable's readership.
- *Have `resolve()` write the env answer into the bound `--fleet` flag's
  value when unchanged.* Rejected — a buried side effect on every resolved
  command that muddies "the value the user passed", and it would need to
  single out `--fleet` anyway (a generic application would touch `--providers`
  and friends, whose env counterparts internal packages own by spec).

### D3 — Consumption sites stay shape-preserving

Every `RunE` keeps its body and swaps only the path it passes on:
`resolveFleetTarget(..., fleetTarget{fleetPath: resolvedFleetFile()})`,
`runFleetRoute(ctx, resolvedFleetFile(), ...)`,
`orchestratorGateway(c, gatewayAddr, resolvedFleetFile(), tokenEnv)`, and so
on. The launch path assigns `route.fleetPath = resolvedFleetFile()` after
`splitHarnessArgs` (the body's own parse has run by then), leaving
`routeOptions.fleetFile()` and everything downstream unchanged — the variable
arrives as the flag's value would. `fleet route`'s discovery guard
(`target == "" && spinloopPath == "" && !spinloopAliasInForce()`) needs no
change: a set variable makes `target` non-empty, exactly as a flag would.

### D4 — The Lambda branch keeps the raw flag value

`spinloop gateway`'s `RunE` splits: the Lambda branch passes the pflag value
as it stands (always empty in the function — the runtime invokes the binary
with no arguments), and the foreground branch passes `resolvedFleetFile()`.
The function's chain — `SPINLOOP_FLEET_PATH`, then the ZIP-baked default —
therefore cannot be reached by the CLI variable even if an operator's shell
export leaked into the function environment. Rationale: the hosted runtime's
contract is the stack's, and pinning it costs one branch. Alternative
considered: let the variable ride the flag default everywhere including Lambda.
Rejected — it would silently reorder the function's resolution in a way no
spec describes.

### D5 — Completion reads the variable through a fresh Viper instance

`compNodeNames` gains the variable between the line's explicit `--fleet`/`-f`
word and `./fleet.yaml` discovery: an explicit flag on the line still wins,
then `SPINLOOP_FLEET`, then discovery. The read goes through
`newCLIViper().GetString("fleet")` — the same mechanism, a fresh instance —
because completion runs without `resolve()`, and the shared `cliViper` may
hold a stale `--fleet` binding from a command that ran earlier in the same
process (the test suite runs many commands in one process; the migration's own
comment names this hazard). `compNodes` needs no change: it appends the
parsed flag's value when one was given, and the variable case falls through to
`compNodeNames`' read.

### D6 — Error and help wordings name the variable

Failures that enumerate the ways to give a fleet gain it: the fleet client's
"no fleet at …" error (`internal/fleet`), `fleet route`'s "no fleet to route
… through", `gateway deploy`'s missing fleet file, and the launch's
"`--fleet` needs a Spinloop" (now "`--fleet` or `SPINLOOP_FLEET` needs a
Spinloop" — the error names the variable that concerned the operator). Help:
`fleetFileUsage` becomes "path to the fleet file (default: $SPINLOOP_FLEET,
then ./fleet.yaml)" — the `--region` precedent — `gateway deploy`'s usage says
"required unless SPINLOOP_FLEET is set", the launch flag's usage and the
command Longs that enumerate the fleet-file sources name the variable too.
Rationale: cli-ux requires an error to "name the file, flag or environment
variable it concerns", and a usage that does not mention the variable sends
the operator back to the docs for nothing.

## Risks / Trade-offs

- **Stale `cliViper` bindings across commands in one process** → `resolve()`
  already rebuilds the instance per `RunE`; completion deliberately uses a
  fresh instance (D5); the precedence tests run each surface through the
  `cmdX` seams the suite already uses.
- **Error-wording changes break tests that pin the old strings**
  ("`--fleet` needs a Spinloop", "pass --fleet <path>") → the change updates
  those assertions in the same commit; the new wording is asserted too, so the
  variable cannot be dropped from a message again unnoticed.
- **The fleet-routing spec carries pre-existing scrambled requirement/scenario
  pairings** (truncated requirement titles, scenarios attached to the wrong
  block) → the MODIFIED deltas reproduce the physical blocks verbatim and edit
  only what this change touches; no attempt to re-order the spec here.
- **An operator's exported `SPINLOOP_FLEET` silently changes what commands
  act on** → the name is spinloop-specific, the flag always wins, and the
  variable is documented in `docs/env-vars.md` with its precedence; the same
  exposure `SPINLOOP_ALIAS` and `SPINLOOP_HARNESS` already carry.
- **Coverage drops below 80% if the fourteen surfaces are wired without
  tests** → each surface gets a precedence test through its command seam, in
  the same change (tasks.md sequences tests with the wiring).

## Migration Plan

Single change, no persistent state: the variable is process-local, nothing on
disk changes, and an unset variable reproduces today's behaviour exactly.
Rollback is a revert; operators can step around it by unsetting the variable.

## Open Questions

None.