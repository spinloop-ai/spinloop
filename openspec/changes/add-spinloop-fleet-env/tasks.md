# Tasks

## 1. CLI-layer plumbing

- [x] 1.1 `cmd/spinloop/fleet.go`: add `const fleetFileEnv = "SPINLOOP_FLEET"` and the `resolvedFleetFile()` helper (`cliViper.GetString("fleet")`) with the doc comment naming the precedence (flag > variable > working directory's `fleet.yaml`) and pointing at `cli_viper.go`; update `fleetFileUsage` to "path to the fleet file (default: $SPINLOOP_FLEET, then ./fleet.yaml)".
- [x] 1.2 `cmd/spinloop/cli_viper.go`: update the header ownership list and the `resolve()` docstring — `SPINLOOP_FLEET` joins the CLI-owned variables and is the one with a flag spelling (`--fleet` binds to it); the no-flag-spelling paragraph is reworded accordingly.

## 2. Wire the `--fleet` surfaces

Each `RunE` resolves its path through `resolvedFleetFile()` after `resolve(c)`; bodies otherwise unchanged (design D3).

- [x] 2.1 `fleet.go`: `fleet start`, `fleet stop`, `fleet deploy` (the `fleetTarget` built in each `RunE`) and `fleet route` (`runFleetRoute`'s `path`).
- [x] 2.2 `status.go`, `metrics.go`, `dashboard.go`, `logs.go`: the `fleetTarget` each `RunE` passes on (`logs` keeps its long-form-only `--fleet`).
- [x] 2.3 `orchestrator.go`: `orchestratorGateway(c, gatewayAddr, resolvedFleetFile(), tokenEnv)`.
- [x] 2.4 `gateway.go`: the foreground branch serves `resolvedFleetFile()`; the Lambda branch keeps the raw pflag value with a comment — the function's chain (`SPINLOOP_FLEET_PATH`, then the baked-in default) is the stack's, never the CLI variable's (design D4).
- [x] 2.5 `gateway_hosting.go`: `gateway deploy` and `gateway show`.
- [x] 2.6 `gateway_logs.go`: `gatewayLogsSignpost(resolvedFleetFile())`.
- [x] 2.7 `code.go` (shared by `code` and `harness open`): after `splitHarnessArgs`, `route.fleetPath = resolvedFleetFile()` — the variable arrives as the flag's value would, so `routeOptions.fleetFile()`, `applyFromGateway` and the `--node` pin branches are unchanged.

## 3. Error wordings name the variable

- [x] 3.1 `internal/fleet/config.go` `Load`: the "no fleet at …" error names `SPINLOOP_FLEET` alongside `--fleet <path>`.
- [x] 3.2 `fleet.go` `runFleetRoute`: "no fleet to route … through" names `--fleet <path>`, `SPINLOOP_FLEET` and `--node <name>`.
- [x] 3.3 `gateway_hosting.go` `runGatewayDeploy`: the missing fleet file error names `--fleet <path>` and `SPINLOOP_FLEET`; the flag usage becomes "path to the fleet file to serve (required unless SPINLOOP_FLEET is set)".
- [x] 3.4 `main.go` `applyFromGateway`: "--fleet needs a Spinloop" becomes "--fleet or SPINLOOP_FLEET needs a Spinloop".

## 4. Help text

- [x] 4.1 `code.go`: the `--fleet` usage names the variable ("route through this fleet file (default: SPINLOOP_FLEET, then ./fleet.yaml, when the Spinloop is not named)").
- [x] 4.2 The command Longs that enumerate the fleet-file sources: `gateway.go` ("a --fleet path, SPINLOOP_FLEET, or ./fleet.yaml"), `status.go`/`metrics.go`/`dashboard.go`/`logs.go` target paragraphs, `commands.go` `fleetCmd` Long ("fleet.yaml by default; --fleet or SPINLOOP_FLEET names another"), and the orchestrator Long where it names the fleet file's source.

## 5. Shell completion

- [x] 5.1 `complete.go` `compNodeNames`: between the line's explicit `--fleet`/`-f` word and `./fleet.yaml` discovery, read the variable through a fresh `newCLIViper().GetString("fleet")` — completion runs without `resolve()`, and the shared instance may hold a stale binding from another command in this process (design D5). `compNodes` unchanged.

## 6. Tests

- [x] 6.1 New `cmd/spinloop/fleet_env_test.go` — precedence and semantics through the command seams: flag beats variable; variable beats a working-directory `fleet.yaml` (the two files name different nodes, so the output proves which was read); unset/empty changes nothing; `--node` + variable narrows within the named file and a name it lacks fails naming the file with no plane fallback.
- [x] 6.2 Per-surface resolution: `status`, `metrics`, `logs` (variable names the file; `-f` still means follow), `fleet route`, `fleet start`/`stop` (target resolution against a stub node), `orchestrator` (the variable's file supplies the gateway section and token variable), `gateway` (serves the variable's file), `gateway deploy --dry-run` (stages the variable's file), `gateway show` (reads the variable's file's gateway section), `gateway logs` (the signpost carries the variable's path), and a `code`/`harness open` launch routed through the variable's fleet.
- [x] 6.3 Error wordings: `fleet route` with nothing in force names the variable; `gateway deploy` with neither flag nor variable names both; the gateway-less launch failure says "--fleet or SPINLOOP_FLEET needs a Spinloop"; `internal/fleet` `Load`'s missing-file error names the variable.
- [x] 6.4 Lambda exclusion (`gateway_lambda_test.go` or `fleet_env_test.go`): with `SPINLOOP_LAMBDA=1`, `SPINLOOP_FLEET_PATH` set and `SPINLOOP_FLEET` also set, the function still serves `SPINLOOP_FLEET_PATH`'s file.
- [x] 6.5 Completion (`complete_test.go`): `--node` completion with `SPINLOOP_FLEET` set offers the variable's fleet's nodes ahead of the plane's; an explicit `--fleet` on the line beats the variable; no error and no candidates on a variable naming a file that cannot be read.
- [x] 6.6 Update the existing assertions the wording changes break: `code_fleet_test.go` ("--fleet needs a Spinloop"), `gateway_hosting_test.go` (the deploy error), and any signpost/route message assertions — alongside the new-wording assertions from 6.3.
- [x] 6.7 `gofmt`, `go vet ./...`, `go test ./... -cover` green with coverage >= 80%.

## 7. Docs

- [x] 7.1 `docs/env-vars.md`: a row for `SPINLOOP_FLEET` in the "spinloop's own" table — every command that takes `--fleet`, the precedence (`--fleet`/`-f` > `SPINLOOP_FLEET` > `./fleet.yaml`), that it counts as naming the file explicitly, and how it differs from `SPINLOOP_FLEET_PATH` (the Lambda function's own variable).
- [x] 7.2 `docs/fleet-file.md` and `docs/guides/fleet.md`: where they describe naming the fleet file, mention the variable; the command pages that document `--fleet` (`docs/commands/` — fleet, status, metrics, dashboard, logs, gateway, orchestrator, code, harness) gain a sentence each, matching the pages' existing flag documentation.
- [x] 7.3 `AGENTS.md`: the fleet bullet or the invariants note that `SPINLOOP_FLEET` is machine-local, like `SPINLOOP_ALIAS`.
- [x] 7.4 MkDocs build clean (`scripts/docs-serve.sh` or `mkdocs build` if available locally).