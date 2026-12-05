# Design

## Context

See proposal.md — Why. The work command family (`add`, `list`/`ls`, `abort`,
`retry`, `remove`, `logs`, `board`, `priority`) resolves the work list API's
address and token in one seam: `workTarget` in `cmd/spinloop/work.go`, which
every subcommand's `RunE` calls. The address comes only from `--url`; the
token resolves from `--api-token`, else `--api-token-file`, else
`SPINLOOP_API_TOKEN` (`daemon.TokenEnvVar`, read with `os.Getenv` in
`daemonToken`). The `work board` command is a subcommand of the same family
and goes through the same seam.

## Goals / Non-Goals

**Goals:**

- Every work subcommand resolves the API's address from `--url`, else
  `SPINLOOP_API_URL`, through the one seam that already resolves it, so the
  whole family — board included — gains the fallback at once.
- The failure where no address is named tells the operator both ways to name
  one.

**Non-Goals:**

- No change to how the token resolves, to the API itself, or to any command
  outside the work family.
- No config-file or stored-default address: the work commands hold no
  machine-local state today, and this change does not start any.

## Decisions

- **The variable is `SPINLOOP_API_URL`.** It pairs with
  `SPINLOOP_API_TOKEN`, the token of the same work list API, so the API's two
  credentials — its address and its token — read from one family of names,
  exactly as they already pair as `--url` and `--api-token`. It is unused
  elsewhere in the tool. Alternatives considered: `SPINLOOP_WORK_URL` (names
  the command group, but the variable is about the API the commands call, not
  about the commands), `SPINLOOP_ORCHESTRATOR_URL` (the orchestrator *serves*
  the API and never reads its address; the variable is client-side), and
  `SPINLOOP_URL` (too generic for a `SPINLOOP_` namespace already carrying
  named things).

- **Resolution sits in `workTarget`, read with `os.Getenv`.** Every subcommand
  already resolves its address there, so the fallback is one place and the
  board gains it for free. The read is a direct `os.Getenv`, the way
  `daemonToken` reads `SPINLOOP_API_TOKEN`: `cli_viper.go`'s ownership table
  keeps domain-owned `SPINLOOP_*` variables out of the CLI's Viper — reading
  one through Viper would create the second reader that table exists to
  prevent — and Viper's prefix binding would map `--url` to `SPINLOOP_URL`,
  not `SPINLOOP_API_URL`, so the flag's spelling could not bind it anyway.

- **The flag wins over the environment.** The same precedence the tool's
  other flag/env pairs use (`--base-url` over `SPINLOOP_BASE_URL`): an
  explicit ask on the command line beats inherited state, and a script can
  always override what the environment carries.

- **The no-address failure names both sources.** cli-ux requires an error to
  name the flag or environment variable it concerns; with two ways to name an
  address, the failure names both — `--url` first, the environment variable
  after — so the operator sees both repairs. The wording stays a lowercase
  phrase: "work add needs the work list API's address: --url or
  SPINLOOP_API_URL".

- **The value is used raw, not trimmed.** `SPINLOOP_API_TOKEN` and
  `SPINLOOP_FLEET_PATH` are both used as given; trimming one variable and not
  its neighbour would be the surprise.

## Risks / Trade-offs

- **An operator carrying `SPINLOOP_API_URL` for another purpose aims the work
  commands at the wrong API** → the failure wording and the docs name the
  variable and its scope, `--url` always overrides it, and the commands report
  whatever API they call answers, so a wrong address fails as a wrong address
  reads.
- **Tests that expect the no-address failure break where the variable happens
  to be set in the environment** → the new and touched tests set or clear the
  variable with `t.Setenv`, so the suite's answer does not depend on the
  machine it runs on.