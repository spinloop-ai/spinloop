# Tasks

## 1. Go: Lambda mode for the gateway

- [x] 1.1 Add `github.com/aws/aws-lambda-go` (+ pin for the streaming response type) and a Lambda mode of `spinloop gateway` (selected by the `SPINLOOP_LAMBDA=1` environment variable the function carries — the runtime invokes the ZIP's binary with no arguments): same fleet resolution, token resolution, startup checks and `gateway.New` as the foreground path, but the serve path registers the handler with the AWS Lambda adapter (event → `http.Request` → handler → `events.LambdaFunctionURLStreamingResponse`) instead of opening a listener. Verify: `go test ./...` passes and a unit test exercises the event/response translation and the streaming response.
- [x] 1.2 Make the Lambda mode fail the same way the foreground path does — missing fleet file, token variable set nowhere, node whose source cannot resolve — naming the problem, before serving. Verify: a cold-start test asserts the failure text.
- [x] 1.3 Build the binary for `linux/arm64` and verify it boots in a Lambda-like harness (a local `lambda`-style invocation or a smoke test) serving `/health`. Verify: the smoke test answers `200`.

## 2. CDK: gateway stack in remote/

- [x] 2.1 Add a gateway stack (`cloud-vm-llm-gateway`) to `remote/lib/`: a custom-runtime Lambda (ARM_64, 900 s timeout, log group with bounded retention) with a Function URL (`authType: NONE`, `invokeMode: RESPONSE_STREAM`), a function role scoped to `lambda:InvokeFunctionUrl` on the start and stats control-plane functions and `cloudformation:DescribeStacks` on the control-plane stack, and a CloudFormation output for the Function URL. Verify: `pnpm test` passes with new stack tests asserting the URL mode, the role's actions and the output.
- [x] 2.2 Wire the stack into `remote/bin/app.ts` and document the new stack in `remote/README.md`/`remote/docs/architecture.md`. Verify: the stack deploys (dry-run/synth succeeds) and the docs name it.

## 3. CLI: `spinloop cloud gateway`

- [x] 3.1 Add `cmd/spinloop/cloud_gateway.go` (+ tests): `spinloop cloud gateway deploy --fleet <path>` — reads the fleet file and every Spinloop source it names, stages the ZIP (binary + `/var/task/config/fleet.yaml` + sources), drives the CDK deploy of the gateway stack through the same version-matched-sources machinery as bootstrap, and prints the Function URL to name in the fleet file's gateway section. Consent gate: plan + explicit confirmation, `--dry-run`, `--yes`. Verify: `go test ./...` passes with tests asserting the plan output, the dry-run/yes semantics, the ZIP layout (fleet file + sources, no secret) and the URL print.
- [x] 3.2 Add `spinloop cloud gateway destroy` — removes the gateway stack, same consent semantics, never touching any other stack or resource. Verify: a test asserts the destroy plan names only the gateway stack and that `--dry-run` makes no changes.
- [x] 3.3 Register the `gateway` subcommand under `cloud` and make it appear in `--help` and tab completion. Verify: `spinloop cloud gateway --help` lists deploy and destroy, and `spinloop --help` lists `gateway` under `cloud`.

## 4. Fleet + docs

- [x] 4.1 Extend the fleet-gateway documentation to name the Lambda hosting path and the `spinloop cloud gateway` command. Verify: the docs site builds and the gateway docs name the command.
- [x] 4.2 Update AGENTS.md's orientation map with the new command and stack. Verify: the map names `cloud_gateway.go` and the gateway stack.

## 5. Network: the gateway reaches cloud nodes

- [x] 5.1 Run the gateway's function VPC-attached to the control plane's VPC (public subnets, the same shape the engines launch into) with the gateway's own security group (outbound only), and record the gateway's security group id in the well-known SSM parameter `/cloud-vm-llm/gateway/security-group-id`. Verify: `pnpm test` passes with gateway-stack tests asserting the VPC attach, the gateway security group, the SSM parameter and the outputs, and the stack refuses to synthesize without the VPC/subnets.
- [x] 5.2 Reconcile the environment deploy's ingress to admit the deploying machine's CIDR **and** the gateway's security group (read from the SSM parameter, best-effort), so the gateway reaches every deployed cloud node regardless of the deploying machine's address. Verify: `pnpm test` passes with tests asserting the reconciliation admits both sources and that a torn-down gateway is not admitted.
- [x] 5.3 Update the openspec change (design.md, spec.md, tasks.md) and the docs (cloud.md, gateway.md) to name the SG-to-SG network route. Verify: the spec and the docs name the route and the reconciliation.

## 6. Integration check

- [x] 6.1 Run the full suite and the CDK suite: `go test ./...`, `pnpm test` (remote/), and `gofmt -w ./...`. Verify: both suites pass and coverage stays >= 80%.
