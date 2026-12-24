# Tasks

## 1. Model command skeleton and deployment mapping

- [x] 1.1 Register the `spinloop model` group with `serve` and `stop`, and verify help, daemon URL default/environment/flag precedence, and completion behaviour with focused command tests
- [x] 1.2 Implement the explicit deployment-option adapter for `--runner`, `--model`, `--context`, `--parallel`, `--served-name`, `--base-url`, repeatable `--param`, and `--engine-key-env`, and verify request-shape, runner-dialect, context, and validation tests without reading Spinloop, alias, environment, preset, fleet, or stored state
- [x] 1.3 Register `model status` with optional `--instance-id` and `model ls`, and verify help, URL/authentication flags, and completion behaviour with focused command tests

## 2. Daemon client and model operations

- [x] 2.1 Reuse or add a narrow daemon client for explicit start and stop, preserving raw daemon JSON and verifying explicit authentication, remote HTTPS, URL validation, redirect refusal, bounded responses, timeout handling, and credential non-disclosure with client tests
- [x] 2.2 Implement `model serve` and `model stop`, including exact stop-target validation, destructive-stop confirmation with `--yes`, machine-readable results, and progress on stderr, and verify command tests against a test daemon
- [x] 2.3 Add the daemon `GET /v1/aliases` list route with deterministic safe metadata, empty-list and sanitised-failure behaviour, OpenAPI coverage, and daemon contract tests
- [x] 2.4 Implement `model status` and `model ls` client operations, including instance identity checks, alias metadata handling, raw JSON output, and command tests against a test daemon
- [x] 2.5 Add user documentation for all model commands and the alias-list route, and verify command forms, explicit flags, URL defaults, environment override, authentication, stop confirmation, metadata safety, and help output

## 3. Alpha serve API removal

- [x] 3.1 Remove `serve`’s `-a`/`--api` and API-only `--api-addr` flags plus foreground API registration and serving, with no compatibility alias or special hint, and verify unknown-flag failures and no API listener
- [x] 3.2 Update the `daemon-api`, `daemon-alias-resolution`, `daemon-api-contract`, `serve-daemon`, `local-serving`, and `api-logging` delta specifications and the affected user and maintainer documentation, and verify no `serve --api` behaviour or documentation remains

## 4. Lifecycle and delivery verification

- [x] 4.1 Add regression coverage proving top-level `serve` remains foreground-only and `up` retains fleet-first dispatch with a `serve` fallback, and verify the targeted lifecycle tests
- [ ] 4.2 Run the full Go test suite, vet, strict OpenSpec validation, formatting checks, and the cloud-identifier guard, and verify all pass with total coverage at least 80%

## Workflow follow-up

- Archive `model-cli-commands` after review and verification.
