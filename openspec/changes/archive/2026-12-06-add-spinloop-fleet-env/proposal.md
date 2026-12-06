# Proposal

## Why

Every machine-local runtime choice already has an environment variable —
`SPINLOOP_HARNESS`, `SPINLOOP_ALIAS`, `SPINLOOP_PROVIDERS`, `SPINLOOP_BASE_URL`
— but the fleet file does not: fourteen commands take `--fleet`, and the only
way to say "this shell is wearing a fleet" today is to repeat the flag on every
invocation or `cd` into the directory holding `fleet.yaml`. A shell that works
one fleet all day has to carry the flag, exactly the problem `SPINLOOP_ALIAS`
solved for the Spinloop.

## What Changes

- Add `SPINLOOP_FLEET`: the fleet file every command that takes a `--fleet`
  flag names when the flag is absent. Precedence: `--fleet`/`-f` flag >
  `SPINLOOP_FLEET` > the working directory's `./fleet.yaml`. Applies to the
  whole `--fleet` surface: `fleet route`/`start`/`stop`/`deploy`, `status`,
  `metrics`, `dashboard`, `logs`, `orchestrator`, `gateway`, `gateway
  deploy`/`show`/`logs`, and the `code`/`harness open` launch.
- The variable counts as naming the fleet file explicitly — the way
  `SPINLOOP_ALIAS`'s Spinloop is: it beats a working-directory `fleet.yaml`,
  and `--node` narrows within the file it names, with no fall-through to the
  control plane. Only a *discovered* `fleet.yaml` answers to the plane.
- Failures that name every way to give a fleet now name the variable too:
  `fleet route`'s "no fleet to route through", `gateway deploy`'s missing
  fleet file, the launch's "`--fleet` needs a Spinloop", and the fleet client's
  "no fleet at" error. Flag help names the variable, the way `--region` names
  `SPINLOOP_CLOUD_REGION`.
- `--node` shell completion offers the nodes of the fleet in force, which now
  includes the file the variable names (an explicit `--fleet` on the line
  still wins, then the variable, then `./fleet.yaml` discovery).
- The Lambda-hosted gateway is unaffected: `SPINLOOP_FLEET_PATH` remains the
  function's own spelling, and the CLI variable never reaches the function's
  resolution.
- Documentation: `docs/env-vars.md`, the fleet-file and command pages that
  describe naming the fleet file, and `AGENTS.md`.

## Capabilities

### New Capabilities

None — this extends how the fleet file is named, not a capability of its own.

### Modified Capabilities

- `fleet-config`: a new requirement — `SPINLOOP_FLEET` names the fleet file,
  with the flag/env/discovery precedence and its explicit-statement semantics;
  the "Resolution of fleet and node targets", "Where no target resolves" and
  `--fleet`/`-f` requirements gain the variable in their resolution chains and
  failure wordings.
- `fleet-routing`: the launch path's effective fleet file gains the variable —
  gateway routing, the "`--fleet` needs a Spinloop" failure, routing a worn
  Spinloop (including an explicitly named one), the `--node` pin.
- `fleet-client`: `fleet route`'s fleet-file resolution and its no-fleet
  failure name the variable.
- `fleet-gateway`: `spinloop gateway` serves the file the variable names;
  `gateway logs`' signpost names it as the fleet file in play.
- `lambda-gateway-hosting`: `gateway deploy` takes the fleet file to stage from
  `--fleet` or `SPINLOOP_FLEET`.
- `fleet-orchestrator`: the orchestrator's gateway-section lookup reads the
  file the variable names.
- `harness-remote-env`: "a fleet in force" on the harness launch path includes
  the file the variable names, so `--node` stays a fleet-node pin beside it.

## Impact

- `cmd/spinloop` — the fourteen `--fleet` registrations keep their shape; each
  command's body resolves its path through the CLI layer's one Viper instance
  (`cliViper.GetString("fleet")`, bound by `resolve()`), the mechanism the
  Cobra/Viper migration built for flags with an env counterpart — no
  re-implementation at the call sites. `cli_viper.go`'s ownership comments gain
  the variable. `complete.go`'s `--node` candidate source reads it for the
  fleet in force. Error and help wordings in `fleet.go`, `gateway_hosting.go`,
  `main.go` name it.
- `internal/fleet` — the "no fleet at" error names the variable alongside
  `--fleet`; no resolution logic moves.
- Behaviour of every `--fleet` command changes only in a shell that sets the
  variable; unset or empty, every command behaves exactly as today.
- Tests: precedence, explicit-statement semantics, each surface, the failure
  wordings, the Lambda exclusion, and completion — plus the existing suite
  untouched (coverage stays >= 80%).
- No new dependencies; no spec-locked behaviour changes for an unset variable.