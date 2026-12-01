# Tasks

## 1. Instance-side contract: non-loopback daemon behind a token

- [x] 1.1 Extend `remote/lambda/shared/daemon.ts` into a direct-HTTP client (`fetch` against the instance's VPC-private IP, `Authorization: Bearer <token>`), keeping the `DaemonMetrics`/`DaemonStatus` shapes and the parse gates. Verify: `pnpm --dir remote test` green for the daemon client tests.
- [x] 1.2 Write the boot's daemon unit with `--api-addr 0.0.0.0:4242 --api-token-file <token file>` in `remote/lambda/runners/daemon-boot.ts`, and render the boot's daemon-token fetch (a `cloud-vm-llm/<env>/daemon-token` secret, read via the instance's secrets grant, written root-only) into the boot script. Verify: `pnpm --dir remote test` green for the boot-script tests, including the new bind and the token file.
- [x] 1.3 Write the crash-nudge script fresh at every boot (reading the token file at runtime, never embedding it), replacing the baked `/usr/local/bin/spinloop-nudge` path in `remote/lambda/runners/daemon-boot.ts`. Verify: the boot-script tests assert the nudge script is written and carries no token; no AMI re-bake is required.

## 2. Control-plane stack: VPC-attached lifecycle Lambdas

- [x] 2.1 Add a `ControlPlaneSg` (outbound-only) to `remote/lib/llm-stack.ts`, record its id in the well-known SSM parameter `/cloud-vm-llm/control-plane/security-group-id` (destroyed with the stack), and pass it to the three lifecycle Lambdas. Verify: `pnpm --dir remote test` green for the stack tests, including the new SG, parameter and env wiring.
- [x] 2.2 VPC-attach the start, stop and stats Lambdas to the private subnets with the control-plane SG in `remote/lib/llm-stack.ts`, and narrow the SSM grants: start keeps the marker-read SendCommand/GetCommandInvocation grants (tag-scoped); stop and stats drop every SSM grant. Verify: `pnpm --dir remote test` green for the stack tests; the start Lambda's role no longer carries a plain SSM SendCommand grant beyond the marker.

## 3. Deploy: daemon-token provisioning and two-port ingress reconcile

- [x] 3.1 Add `ensureEnvDaemonToken` (generated once, never regenerated, explicit rotation only) and `daemonTokenSecretName` to `remote/lambda/shared/environments.ts`, wire it into the deploy Lambda's create/update path, and delete it on undeploy alongside the API key. Verify: `pnpm --dir remote test` green for the deploy and undeploy tests; the token is created on first deploy and left unchanged on redeploy.
- [x] 3.2 Extend `ensureEnvSecurityGroup` in `remote/lambda/shared/environments.ts` to reconcile both ports — the engine port (CIDR + gateway SG + control-plane SG) and the control API port (control-plane SG alone) — reading the control-plane SG id best-effort from the new parameter. Verify: `pnpm --dir remote test` green for the SG tests; a torn-down/unreadable control-plane record reconciles to CIDR + gateway SG and no control API rule, never a deploy failure.

## 4. Lambdas: direct HTTP daemon calls

- [x] 4.1 Rewrite the daemon call sites in `remote/lambda/shared/aws.ts` (`startEngineDaemon`, `stopEngineDaemon`) and `remote/lambda/start/index.ts` (`daemonAnswers`, `readDaemonActivity`, the health poll, `bootFailure`'s SSM path kept) to call the daemon at the instance's VPC-private IP with the per-environment token; drop the `isSsmAgentOnline` gate from the status branch. Verify: `pnpm --dir remote test` green for the start Lambda tests; the health poll and daemon probes make no SSM call.
- [x] 4.2 Rewrite the idle scrape and `stopEngineDaemon` call sites in `remote/lambda/stop/index.ts` to the direct-HTTP client (the stop Lambda keeps no SSM grant). Verify: `pnpm --dir remote test` green for the stop Lambda tests; the idle scrape reaches the daemon at the private IP.
- [x] 4.3 Rewrite the stats scrape and version read in `remote/lambda/stats/index.ts` to the direct-HTTP client. Verify: `pnpm --dir remote test` green for the stats tests; the metrics reply is unchanged in shape.

## 5. Documentation

- [x] 5.1 Update `remote/docs/architecture.md`, `docs/http-api.md` and `docs/maintainer/internals.md`: the SSM relay is gone — the lifecycle Lambdas run VPC-attached in the private subnets, reach the daemon at the private IP, and SSM remains only for the boot-failure marker. Verify: the docs read consistently with the code.
- [x] 5.2 Update the `daemon-api` and `daemon-api-contract` purposes (one prose line each) in `openspec/specs/` to say the Lambdas reach the API over the VPC network, not over SSM. Verify: `grep` shows no "over SSM" transport claim for the Lambdas in those two specs.

## 6. Integration

- [x] 6.1 Run the full suites — `pnpm --dir remote test`, `go test ./...`, `go vet ./...` — and fix anything the change broke. Verify: both suites green.
