# Tasks

## 1. Factory command family

- [ ] 1.1 Move configuration scaffolding to `spinloop factory init`, remove the top-level `runtime` registration, and verify factory init tests plus an unknown-command check for `spinloop runtime`.
- [ ] 1.2 Add `spinloop factory bootstrap` with plan, dry-run, confirmation, infrastructure provisioning, and Function URL output; verify dry-run makes no AWS changes and bootstrap validation tests pass.
- [ ] 1.3 Combine hosted factory and custom runtime diagnostics in `spinloop factory status`, remove the runtime status entrypoint, and verify combined output and credential-redaction tests.
- [ ] 1.4 Make `spinloop factory deploy` orchestrate AgentCore runtime deployment after bootstrap while preserving the Fargate path; verify deployment-order, validation, and existing factory command tests.
- [ ] 1.5 Update command documentation and references for `factory init`, `factory bootstrap`, `factory deploy`, `factory status`, and removal of `runtime`; verify documentation builds and help output matches.

## 2. AgentCore dispatcher and cloud resources

- [ ] 2.1 Extract the shared invocation-claim and runtime-call service from `agentcoreLauncher` and adapt foreground callers; verify existing factory and AgentCore tests pass.
- [ ] 2.2 Add the hosted dispatcher entrypoint that reads the attempt ID, opens the durable attempt store, reads the full row, conditionally claims invocation, and invokes the recorded runtime; verify duplicate, terminal, stale-claim, and secret-reference tests.
- [ ] 2.3 Add dispatcher Lambda, EventBridge Pipe target, staged runtime metadata, scoped IAM, and encrypted DLQ wiring; verify remote factory-stack tests and the cloud-identifier scan.
- [ ] 2.4 Add dispatcher recovery tests for pipe failure, ambiguous invocation, lease expiry, and exact-session stop confirmation; verify failed deliveries remain fenced and #362 remains a separate follow-up.

## 3. Integration and verification

- [ ] 3.1 Add a mocked datastore-write-to-AgentCore integration test covering outbox delivery, conditional invocation, factory API start/completion, S3 evidence, and duplicate delivery; verify the item reaches its expected durable state without a second invocation.
- [ ] 3.2 Run `go test ./...`, `go test -race ./...`, `go vet ./...`, build, and coverage checks; verify all pass and total coverage remains at least 80%.
- [ ] 3.3 Run remote `pnpm build` and `pnpm test`, strict OpenSpec validation, formatting checks, and `scripts/check-no-cloud-identifiers.sh`; verify all pass.

## Workflow follow-up

- Apply this change only after the plan is reviewed.
- Archive the change and sync delta specs after implementation and verification.
- Run a live AWS E2E separately with explicit credentials, resource scope, and cleanup confirmation.
