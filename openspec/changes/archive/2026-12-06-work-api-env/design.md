# Design

## Context

See proposal.md — Why. The work command family (`add`, `list`/`ls`, `abort`,
`retry`, `remove`, `logs`, `board`, `priority`) resolves the work list API's
address and token in one seam: `workTarget` in `cmd/spinloop/work.go`, which
every subcommand's `RunE` calls. The address comes only from `--url`; the
token resolves through `daemonToken` — `--api-token`, else `--api-token-file`,
else `SPINLOOP_API_TOKEN` (`daemon.TokenEnvVar`) — the same resolution the
daemon command, the gateway command and `spinloop orchestrator` use, because
the work list API borrowed the daemon's token plumbing when it was built.
`spinloop orchestrator` serves the work list API and resolves its token the
same way (`cmd/spinloop/orchestrator.go`), and `internal/orchestrator`'s
non-loopback refusal names `daemon.TokenEnvVar`.

## Goals / Non-Goals

**Goals:**

- The work list API has its own environment pair — `SPINLOOP_WORK_API_URL`
  for the address, `SPINLOOP_WORK_API_TOKEN` for the token — read by the
  commands that call it and by the command that serves it, so the two ends
  cannot read different variables.
- Every work subcommand gains the address fallback through the one seam that
  already resolves it, board included.
- The daemon control API and the gateway keep `SPINLOOP_API_TOKEN` exactly as
  it is: same variable, same resolution, same refusals.

**Non-Goals:**

- No fallback from `SPINLOOP_WORK_API_TOKEN` to `SPINLOOP_API_TOKEN`: the
  work family reads one token variable, and the daemon's is not a second
  source of it.
- No change to how the token resolves from the two flags, to the work list
  API's paths or answers, or to any command outside the work family and the
  orchestrator.
- No config-file or stored-default address: the work commands hold no
  machine-local state today, and this change does not start any.

## Decisions

- **The pair is `SPINLOOP_WORK_API_URL` and `SPINLOOP_WORK_API_TOKEN`.** The
  `WORK_API` namespace says which API the variables belong to — the work list
  API the orchestrator serves — rather than leaving them on the generic
  `SPINLOOP_API_*` spelling shared with the daemon's and the gateway's token.
  `SPINLOOP_WORK_API_URL` pairs with `SPINLOOP_WORK_API_TOKEN` the way `--url`
  pairs with `--api-token`. Alternatives considered: keeping the address on
  `SPINLOOP_API_URL` (the spelling this change first carried — it pairs with
  a token variable the work family no longer reads, and reads as the generic
  API's address), and `SPINLOOP_ORCHESTRATOR_URL`/`_TOKEN` (the orchestrator
  *serves* the API and never reads its address; the variables are the client's
  and the run's shared naming of it).

- **The work list API's token variable lives in `internal/orchestrator` as
  `TokenEnvVar`,** mirroring `daemon.TokenEnvVar` in `internal/daemon`: the
  package that serves the API owns the variable's name, the package that
  refuses a tokenless non-loopback listen names it, and the commands that
  resolve it — `workTarget` and the orchestrator command — reference it. The
  daemon's and the gateway's refusals keep naming `daemon.TokenEnvVar`.

- **The token resolution is generalised over the variable's name, not
  duplicated.** `daemonToken`'s flag-and-file logic becomes
  `apiTokenFrom(literal, file, envVar)`, with `daemonToken` a thin call
  passing `daemon.TokenEnvVar`; the work family and the orchestrator command
  call `apiTokenFrom` with `orchestrator.TokenEnvVar`. Two sources at once
  stays a conflict rather than a precedence, for every family: a silent winner
  between two credentials is how an afternoon disappears into a 401 against
  the wrong value.

- **The address fallback sits in `workTarget`, read with `os.Getenv`.** Every
  subcommand already resolves its address there, so the fallback is one place
  and the board gains it for free. The read is a direct `os.Getenv`, the way
  the token's environment source is read: `cli_viper.go`'s ownership table
  keeps domain-owned `SPINLOOP_*` variables out of the CLI's Viper — reading
  one through Viper would create the second reader that table exists to
  prevent — and Viper's prefix binding would map `--url` to `SPINLOOP_URL`,
  not `SPINLOOP_WORK_API_URL`.

- **The flag wins over the environment.** The same precedence the tool's
  other flag/env pairs use (`--base-url` over `SPINLOOP_BASE_URL`): an
  explicit ask on the command line beats inherited state, and a script can
  always override what the environment carries.

- **The no-address failure names both sources.** cli-ux requires an error to
  name the flag or environment variable it concerns; with two ways to name an
  address, the failure names both — `--url` first, the environment variable
  after. The wording stays a lowercase phrase: "work add needs the work list
  API's address: --url or SPINLOOP_WORK_API_URL".

- **The values are used raw, not trimmed.** `SPINLOOP_API_TOKEN` and
  `SPINLOOP_FLEET_PATH` are both used as given; trimming one variable and not
  its neighbour would be the surprise.

## Risks / Trade-offs

- **An orchestrator started with `SPINLOOP_API_TOKEN` set stops serving a
  non-loopback address** — the work family no longer reads the daemon's
  variable → the refusal is loud and names `SPINLOOP_WORK_API_TOKEN`, the
  repair is one variable away, and a loopback run needs no token at all, so
  the local case is unaffected; the test suite pins that the daemon's variable
  no longer feeds the work family in either direction.
- **An operator carrying `SPINLOOP_WORK_API_URL` for another purpose aims the
  work commands at the wrong API** → the failure wording and the docs name
  the variable and its scope, `--url` always overrides it, and the commands
  report whatever API they call answers, so a wrong address fails as a wrong
  address reads.
- **Tests that expect the no-address failure break where the variable happens
  to be set in the environment** → the new and touched tests set or clear the
  variable with `t.Setenv`, so the suite's answer does not depend on the
  machine it runs on.