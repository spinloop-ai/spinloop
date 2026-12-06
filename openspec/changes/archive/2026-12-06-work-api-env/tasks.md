# Tasks

## 1. The environment pair for the work list API

- [x] 1.1 Name the API's own environment variables: `SPINLOOP_WORK_API_URL`
  as the address fallback in `workTarget` in `cmd/spinloop/work.go` (the
  address resolves from `--url`, else the variable, and the no-address failure
  names both — `--url` first, the variable after), and
  `SPINLOOP_WORK_API_TOKEN` as `orchestrator.TokenEnvVar` in
  `internal/orchestrator`, the package that serves the API, which its
  non-loopback refusal names. Verify with unit tests on `workTarget`: the
  environment supplies the address when the flag is absent, the flag wins when
  both are given, and the failure names both sources and returns no address.
- [x] 1.2 Generalise the token resolution over the environment variable's
  name rather than duplicating it: `daemonToken`'s flag-and-file logic becomes
  `apiTokenFrom(literal, file, envVar)` in `cmd/spinloop/serve_daemon.go`,
  with `daemonToken` a thin call passing `daemon.TokenEnvVar`. The work family
  and `spinloop orchestrator` resolve over `orchestrator.TokenEnvVar`; the
  daemon control API and the gateway keep `daemon.TokenEnvVar` untouched.
  Verify that two token flags at once stays a conflict for every family.
- [x] 1.3 Cover the pair end to end through the command layer in
  `cmd/spinloop`: a work subcommand run with no `--url` but `SPINLOOP_WORK_API_URL`
  set calls the API the variable names (bearer included, from
  `SPINLOOP_WORK_API_TOKEN`), for both a one-shot command and `work board`'s
  target resolution; and the daemon's `SPINLOOP_API_TOKEN` no longer feeds the
  work family — a run with only the daemon's variable set leaves the commands
  unauthenticated. Verify the tests pass and that the existing no-address
  tests — updated to clear the variable with `t.Setenv` — still fail naming
  both sources and calling no API.
- [x] 1.4 Point `spinloop orchestrator` at the API's own variable: the run's
  API token resolves through `apiTokenFrom` over `orchestrator.TokenEnvVar`,
  so the run it serves and the commands that call it read the same pair.
  Verify the orchestrator command's token tests — the environment source, the
  file, the conflict, and the tokenless non-loopback refusal — all read the
  new variable, and that the refusal names it.
- [x] 1.5 Update the help text that words the pair: the `work` group's and
  `work board`'s long help name `--url` else `SPINLOOP_WORK_API_URL`, and the
  token's environment source as `SPINLOOP_WORK_API_TOKEN`. Verify with
  `go run ./cmd/spinloop work --help` and
  `go run ./cmd/spinloop work board --help` reading the new wording.

## 2. Docs

- [x] 2.1 Document the pair: `docs/commands/work.md` — the intro that words
  `--url` and the command's environment table; `docs/env-vars.md` — the
  `SPINLOOP_WORK_API_URL` and `SPINLOOP_WORK_API_TOKEN` rows, and the
  `SPINLOOP_API_TOKEN` row's scope narrowed to the daemon and the gateway,
  saying the work list API does not read it; `docs/commands/orchestrator.md` —
  the API token's source table; `docs/guides/work-items.md` — the address
  wording. Verify the docs build (`scripts/docs-serve.sh` content or a plain
  read of the changed pages) and that no page still says a work command reads
  `SPINLOOP_API_URL` or takes its token from `SPINLOOP_API_TOKEN`.

## 3. Integration check

- [x] 3.1 Run `gofmt -l ./cmd/spinloop`, `go vet ./...` and
  `go test ./... -cover` from the repo root: all clean, coverage still at or
  above 80%, and `openspec validate work-api-env` accepts the change.