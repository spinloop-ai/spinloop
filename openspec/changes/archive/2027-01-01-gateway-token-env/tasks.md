# Tasks

## 1. Separate daemon and gateway token variables

- [x] 1.1 Add shared `SPINLOOP_GATEWAY_API_TOKEN` and `OPENAI_API_KEY` names in
      `internal/fleet`, and use the gateway variable in the gateway listener's
      refusal message.
- [x] 1.2 Add gateway token resolution for the foreground command: explicit
      flags/files, exported gateway variable and fallback, then the fleet
      file's `.env`. Verify: `go test ./cmd/spinloop/ -run TestGatewayTokenResolution`.
- [x] 1.3 Update `gateway deploy` and `gateway status` to use the new variable
      and fallback while keeping deploy environment-only and status's optional
      fleet-file lookup. Verify: gateway hosting and status tests pass.

## 2. Replace the hosted factory variable

- [x] 2.1 Stage the hosted supervisor's gateway credential as
      `SPINLOOP_GATEWAY_API_TOKEN` instead of `SPINLOOP_FACTORY_GATEWAY_TOKEN`.
- [x] 2.2 Read that variable in the Fargate supervisor with `OPENAI_API_KEY`
      fallback, reserve it against factory YAML overrides, and remove it from
      the launched harness environment. Verify: factory supervisor tests pass.
- [x] 2.3 Update the CDK gateway stack and direct-invocation config to set and
      read `SPINLOOP_GATEWAY_API_TOKEN`, with the fallback.

## 3. Tests, examples, and docs

- [x] 3.1 Update gateway, fleet-env, factory, and remote tests for the new
      variable and fallback; update the gateway Docker example.
- [x] 3.2 Update `docs/commands/gateway.md`, `docs/guides/gateway.md`,
      `docs/env-vars.md`, `docs/index.md`, and the factory work-list wording.
- [x] 3.3 Validate the OpenSpec change and run the full Go and remote test
      suites, coverage, vet, and formatting checks.
