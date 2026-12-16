# Tasks

## 1. Rename the gateway's verb

- [x] 1.1 Rename `gatewayShowCmd`, `runGatewayShow` and `showFleetGateway`
      and their comments in `cmd/spinloop/gateway_hosting.go`, and register
      the verb in `cmd/spinloop/gateway.go`; verify `spinloop gateway status
      --help` prints and `spinloop gateway show` fails with the
      unknown-subcommand error.
- [x] 1.2 Retarget the tests to the new verb — rename
      `cmd/spinloop/gateway_show_test.go` to `gateway_status_test.go` and
      update the subcommand lists and comments in
      `cmd/spinloop/gateway_hosting_test.go`, `cmd/spinloop/fleet_env_test.go`
      and `cmd/spinloop/dashboard_gateway*.go`; verify `go test ./cmd/spinloop/`.

## 2. Read the deployed state

- [ ] 2.1 Add `StatusReport`/`ParseStatus` to `internal/runtime` for the
      `agentcore status --json` document, with tests for a deployed harness, a
      `local-only` harness, a document with no resources, and output that is
      not JSON; verify `go test ./internal/runtime/`.
- [ ] 2.2 Add a tolerant read of `app/<name>/harness.yaml` to
      `internal/runtime`, with tests for a scaffold spinloop wrote, a missing
      file, and a hand-written scaffold missing keys; verify
      `go test ./internal/runtime/ -cover`.
- [ ] 2.3 Have `runtimeHarnessARN` use the typed parse, keeping
      `FindHarnessARN` as its fallback; verify the existing `runtime deploy`
      tests still pass.

## 3. `spinloop runtime status`

- [ ] 3.1 Build the command in `cmd/spinloop/runtime_status.go`
      (`--factory-config`, `--project`, `--name`, `-v/--verbose`), resolving
      project and harness the way `deploy` does, and register it in
      `cmd/spinloop/runtime.go`; verify `runtime --help` lists `status` and a
      bad project fails naming both the flag and the `factory.yaml` field.
- [ ] 3.2 Render the report — project, harness, target, region, state, ARN,
      model, endpoint — and the degraded paths; verify with tests covering a
      deployed harness, a `local-only` harness, an unregistered harness, an
      absent AgentCore CLI, and a project with no spinloop scaffold.
- [ ] 3.3 Render the `--verbose` additions — memory setting, the three limits,
      the credential provider, and one line per other deployed resource —
      never a credential; verify with a test that plain output omits every one
      of them.
- [ ] 3.4 Point `runtime init`'s "check the deployment" step at `spinloop
      runtime status`; verify the `runtime init` test asserts the new line.

## 4. Documentation

- [x] 4.1 Rename the verb through `docs/commands/gateway.md` and
      `docs/guides/gateway.md` — headings, examples, and the flag table;
      verify no `gateway show` remains in `docs/` and that the flag table
      matches `--help`.
- [ ] 4.2 Document `spinloop runtime status` in `docs/commands/runtime.md` —
      its output, its flags and what it reads — and update its
      "After the deploy" and getting-started pointers; verify the documented
      flags match `--help`.
- [ ] 4.3 Update the comments in `internal/cloud` and `cmd/spinloop` that
      still name `gateway show`; verify `grep -rn "gateway show" docs cmd
      internal openspec/specs` is clean.

## 5. Integration checks

- [ ] 5.1 Run `go test ./... -cover` (total ≥ 80%), `go vet ./...`, `gofmt -l
      .` and `openspec validate gateway-and-runtime-status --strict`, and fix
      whatever they report.

## Workflow follow-up

- Archive `gateway-and-runtime-status` once the change is applied, so the
  delta lands in the main specs, then merge.
