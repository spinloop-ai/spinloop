# Tasks

## 1. Strict schema and public `prompt` rename

- [x] 1.1 Update `internal/factory/workflows.go` and `items.go` for `prompt`/`run`, presence-aware YAML decoding, exactly-one-input validation, and explicit refusal of old `instructions` fields; verify the workflow and item parsing tests pass.
- [x] 1.2 Rename work-item, API, CLI, and board surfaces to `prompt`, including `work add --prompt` and API JSON, while refusing old flags and fields; verify the factory API, work command, board, and CLI tests pass.
- [x] 1.3 Rename `factory.yaml` custom-runtime `instructions` to `prompt` and `runtime deploy --instructions` to `--prompt`, including init templates and strict old-name refusal; verify the factory-config and runtime command tests pass.
- [x] 1.4 Route an item-level prompt to the first subsequent agent step, reject a brief with no subsequent agent step, and retain existing model/gateway prerequisites for shell-only workflows; verify mixed shell/agent admission tests pass.

## 2. Durable launch and definition state

- [x] 2.1 Carry resolved `prompt` or multiline `run` through dispatch items, attempt records, DynamoDB attributes, outbox intents, and recovery paths; verify the durable state, outbox, attempt, and hosted correctness tests pass.
- [x] 2.2 Compare step kind and an input fingerprint as well as step name so prompt/run changes and script edits fail under recorded progress; verify the definition-change tests pass.
- [x] 2.3 Implement explicit old-durable-field refusal and document the backup/rewrite migration without aliases; verify a legacy row fails with an actionable error and the migration instructions are present.

## 3. Bare, Docker, and Fargate shell execution

- [x] 3.1 Generalise the bare launcher and lifecycle wrapper for `/bin/sh -c`, with the fixed non-secret metadata environment and no provider/session setup; verify wrapper and bare dispatch tests, including metadata and credential-absence cases.
- [x] 3.2 Add the Docker shell path using the workspace mount without harness provider configuration, preserving lifecycle, logs, and container stopping; verify the Docker dispatch tests pass.
- [x] 3.3 Add Fargate and hosted-supervisor shell execution with durable logs, workspace sync, ECS stopping, and no command-line duplication of large scripts; verify Fargate/supervisor tests, including a script larger than 8192 characters.
- [x] 3.4 Verify mixed prompt/run ordering, workspace handoff, non-zero shell failure without sync, retry/abort/restart, shell failure during gateway outage, and launch notes that do not claim model use; verify the workflow, workspace, and factory integration tests pass.

## 4. AgentCore runtime support

- [x] 4.1 Add `run` to the AgentCore invocation schema and payload with prompt/run XOR and a scaffold version that makes old runtimes refuse shell steps with a redeploy instruction; verify the AgentCore contract and runtime scaffold tests pass.
- [x] 4.2 Implement generated TypeScript shell execution after the execution claim, with the metadata-only environment, streamed logs, clean-only workspace sync, cancellation, and factory completion; verify the generated runtime behaviour tests and `go test ./internal/runtime/...` pass.
- [x] 4.3 Update runtime init/deploy templates and documentation for `prompt`, `run`, metadata variables, no secrets, and the redeploy requirement; verify template tests and the relevant documentation checks pass.

## 5. Examples, documentation, and local external repository

- [x] 5.1 Update Spinloop examples, workflow guides, command/API docs, and init examples to `prompt`/`run` and the non-secret metadata contract; verify relevant old fields are gone from those surfaces and the docs build passes.
- [x] 5.2 Update the relevant work-item example/configuration in `~/projects/cloudfleet` without overwriting its existing modified or untracked files; verify the diff contains only intended prompt changes and no credentials.

## 6. Integration verification

- [x] 6.1 Run `gofmt`, `go vet ./...`, `go test ./... -cover`, and `openspec validate --all --strict`; verify formatting, vetting, tests, strict specs, and total coverage of at least 80%.
- [x] 6.2 Run the available bare, Docker, Fargate, hosted-supervisor, and AgentCore integration checks plus the documentation build; verify each available backend and the docs complete successfully.
- [x] 6.3 Review the diffs in Spinloop, `~/projects/cloudfleet`, and the catalogue for unintended changes, old external names, and secret values; verify only the requested files and non-secret metadata changes remain.

## 7. Catalogue publication

- [x] 7.1 Update every `spinloop-ai/spinloop-workflows` bundle and its README to `prompt`, including a multiline `run` example; verify all YAML parses and no workflow-step `instructions` remains.
- [x] 7.2 Fetch the latest `main`, reconcile without force-pushing, and push the verified catalogue update directly to `main` as requested; verify the remote `main` contains the prompt-based bundles and the push is a fast-forward.
