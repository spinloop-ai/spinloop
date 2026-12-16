# Design

## Context

`gateway show` lives in `cmd/spinloop/gateway_hosting.go` as `gatewayShowCmd`
with its body `runGatewayShow` and its fleet-file fallback `showFleetGateway`;
both are already keyed on `-v/--verbose`. Its command name appears in
`gateway.go`'s registration, the gateway docs, and comments in
`internal/cloud` and `dashboard_gateway.go`.

The runtime side has no status command. `runRuntimeDeploy` ends by calling
`runtimeHarnessARN`, which runs `agentcore status --json` through the
`runRuntimeCapture` seam and hands the parsed document to
`runtime.FindHarnessARN`, a tree walk that guesses at any `arn`-shaped key.
The CLI's own document is narrow and known:

```json
{
  "projectName": "myproject",
  "target": "default",
  "region": "us-east-1",
  "resources": [
    {"resourceType": "harness", "name": "strands",
     "deploymentState": "deployed", "arn": "arn:aws:...:harness/…",
     "children": [ ... ]}
  ]
}
```

`deploymentState` is `deployed` when the stack published the resource and
`local-only` when the project carries it without a deployment. Everything the
harness carries — the model, the gateway's `apiBase`, the credential provider
ARN, the memory setting, the limits — is in `app/<name>/harness.yaml`, the
scaffold `spinloop runtime deploy` writes, so those facts need no second AWS
call.

## Goals / Non-Goals

**Goals:**

- One verb, `status`, for "what is deployed and is it live", on both halves
  of the run time; the same key-and-value layout and the same `-v` contract.
- The live read degrades the way `gateway status` degrades: a fact that
  cannot be read is noted to stderr, the facts that can be read still print.

**Non-Goals:**

- No `show` alias, no deprecation notice, no migration shim (stated in the
  proposal).
- No new AWS calls beyond the one `agentcore status --json`; no `agentcore`
  invocation ever carries a credential (the existing invariant stands).
- Not changing `runtime deploy`'s output beyond leaving `runtimeHarnessARN`
  to share the new parse.

## Decisions

**Rename in place, do not move files.** `gatewayShowCmd` becomes
`gatewayStatusCmd`, `runGatewayShow` becomes `runGatewayStatus`,
`showFleetGateway` becomes `printFleetGateway`; the flag set, the output
labels and the fallback rules do not move. Tests move with them:
`gateway_show_test.go` is renamed to `gateway_status_test.go` and retargeted,
which keeps the existing coverage of the cloud path, the fleet-file path and
the verbose diagnostics intact rather than rewriting it.

**Parse the status document in `internal/runtime`, not in `cmd`.** A typed
`StatusReport` (project, target, region, and `Resources []StatusResource`
with `Type`, `Name`, `State`, `Arn`) built by `ParseStatus(output string)`
gives the status command something to render and the existing ARN guess a
defined fallback: `FindHarnessARN` stays for a document whose resources the
typed read does not name, so `runtime deploy`'s closing ARN line keeps
working on an older or unusual CLI. Alternatives: keep tree-walking for
everything — rejected, it cannot tell a `local-only` harness from a deployed
one, which is the whole answer the command exists to give.

**New file for the command.** `cmd/spinloop/runtime_status.go` holds the
builder and the rendering; `runtime.go` is already the deploy's flow and the
templates. Reading the scaffold reuses `internal/runtime`: a
`HarnessScaffold(project, name)` read of `app/<name>/harness.yaml` returning
model, apiBase, credential ARN, memory mode and limits, tolerant of a missing
or unusual file (the lines are simply absent), and stripping the
`litellm_proxy/` prefix it writes, the inverse of `HarnessYAML`.

**Which failures fail.** Same shape as the gateway: a project that does not
carry the harness at all is a missing deployment, so it fails naming
`spinloop runtime deploy`; a live read that cannot be made (CLI absent, no
credentials, no stack) notes the reason and prints the project's own facts,
and a harness that is registered but `local-only` prints its state and exits
successfully — "not deployed yet" is the answer, not an error. Cobra's own
unknown-subcommand error is what `gateway show` now yields, so no code
carries the removal.

## Risks / Trade-offs

- [The scaffold is spinloop-generated, so a hand-written harness may not
  match its shape] → every scaffold line is optional; the state and ARN come
  from the live read, which is the part that matters.
- [`agentcore status --json` output drifts between CLI versions] → the typed
  parse is tolerant (unknown fields ignored, missing lines omitted) and
  `FindHarnessARN` remains as the fallback for the ARN.
- [Renaming a verb breaks muscle memory and any script calling `gateway
  show`] → accepted in the proposal; the unknown-subcommand error names the
  group's verbs, and the docs and the `init` instructions carry the new one.
