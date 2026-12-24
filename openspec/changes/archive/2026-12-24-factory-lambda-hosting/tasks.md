# Tasks: factory cloud hosting

## 1. Hosted configuration and API entrypoint

- [x] 1.1 Add hosted configuration validation for DynamoDB state, S3 workspaces and `dispatch: fargate` prerequisites; verify invalid combinations fail before deployment with `go test ./internal/factory ./cmd/spinloop`
- [x] 1.2 Add the distinct factory Lambda marker and API entrypoint dispatch ahead of the gateway marker; verify entrypoint tests show no gateway handler or local listener is started

## 2. Durable API and event-driven dispatch

- [x] 2.1 Implement the durable-state API handler with bearer authentication, transactional item/outbox writes and `202 Accepted` responses; verify tests cover add, list, log and control operations without an in-memory run view
- [x] 2.2 Wire DynamoDB Streams and EventBridge Pipe to ECS `RunTask` and the Fargate supervisor lifecycle; verify tests cover dispatch, fencing refusal, interruption and session-preserving recovery
- [x] 2.3 Implement durable hosted removal and the DELETE route, including running-item and missing-id refusals and `202 Accepted` responses; verify unit tests
- [x] 2.4 Add removal fencing for pending and late outbox deliveries; verify no harness starts after removal

## 3. CLI deployment and staging

- [x] 3.1 Add `factory deploy` plan, preflight, `--dry-run`, confirmation and `--yes` behaviour; verify command tests prove dry-run, decline and invalid configuration make no AWS changes
- [x] 3.2 Implement linux/arm64 ZIP staging for the API binary, configuration, items/workflows and sanitized runtime metadata; verify ZIP inspection tests show the required files and no tokens or credentials
- [x] 3.3 Add `factory status` live diagnostics and `factory destroy` planning with retained-state messaging; verify command tests cover output, secret absence and retention

## 4. CDK stack and AWS helpers

- [x] 4.1 Add the factory stack for the API Lambda, Function URL, DynamoDB table/outbox/stream, S3 bucket, ECS Fargate task runtime, EventBridge Pipe, scoped IAM and log groups with retained state resources; verify stack tests and `cdk synth` pass
- [x] 4.2 Register the stack and deployment scripts in `remote/`, and wire version-matched deploy/destroy through the CLI; verify package tests and CLI tests show the expected stack commands
- [x] 4.3 Add Go SDK live stack/resource readers and existing-resource shape validation; verify `go test ./internal/cloud ./cmd/spinloop` passes

## 5. Documentation and example

- [x] 5.1 Update the factory documentation with hosted configuration, deploy/status/destroy, durable API and dispatch behaviour, state retention and the unchanged foreground work-list API; link the cloud factory architecture note and verify the documented commands and examples
- [x] 5.2 Extend the integration example with an API/outbox/pipe/Fargate-stub dispatch path; verify the example script's assertions pass locally
- [x] 5.3 Update hosted API documentation and the integration example for `spinloop work remove` against the hosted handler; verify the documented request and response behaviour

## 6. Integration verification

- [x] 6.1 Run the full Go suite with race detection and coverage, and the `remote/` package tests; verify all tests pass and total coverage remains at least 80%
- [x] 6.2 Run strict OpenSpec validation and the spec-purpose check; verify zero failures and all Purpose sections are filled
- [x] 6.3 Run the full Go race/coverage suite and strict OpenSpec validation after hosted removal is implemented; verify total coverage remains at least 80%

## Workflow follow-up

- Archive the change after review and merge, then sync the delta specs into the main specs.
- Implement the outbox reconciler separately in [GitHub #362](https://github.com/spinloop-ai/spinloop/issues/362).
