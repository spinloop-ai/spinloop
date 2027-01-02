# Tasks

## 1. Shared gateway fleet-file discovery

- [x] 1.1 Add a gateway-specific helper that defaults an empty resolved fleet path to `fleet.yaml`, and use it for the foreground gateway, deploy, status and logs while leaving the Lambda raw-flag path unchanged; verify with command tests that explicit flag, environment and working-directory precedence all select the expected file.
- [x] 1.2 Remove deploy's empty-path rejection and update its flag help and missing-file failure to name the expected `fleet.yaml`, `--fleet` and `SPINLOOP_FLEET`; verify with deploy dry-run tests for a discovered file and for a directory with no fleet file.
- [x] 1.3 Update `docs/commands/gateway.md` and the gateway flag documentation to state the shared `--fleet` → `SPINLOOP_FLEET` → `./fleet.yaml` order; verify the documented deploy example works without requiring an explicit fleet argument.

## 2. Deploy caller-token discovery

- [x] 2.1 Reuse the existing gateway token and dotenv parsing with the working directory as the `.env` directory for deploy; verify tests for `SPINLOOP_GATEWAY_API_TOKEN`, the `OPENAI_API_KEY` fallback, and explicit flag/exported-variable precedence over `.env`.
- [x] 2.2 Keep the missing-token refusal before any build and verify that `.env` is not staged and the resolved token is absent from the ZIP, plan, logs and stack outputs; run the gateway hosting tests covering these checks.
- [x] 2.3 Update `docs/commands/gateway.md` and `docs/env-vars.md` with the deploy-time `.env` token sources and precedence; verify the documentation names both variables and still states that the token is not written to the ZIP or outputs.

## 3. Integration verification

- [x] 3.1 Run `gofmt` on changed Go files, `go test ./...`, `go vet ./...`, and `go test ./... -cover`; verify all pass and total coverage remains at least 80%.
- [x] 3.2 Run `openspec validate` for `gateway-deploy-fleet-fallback` and review the final diff for unintended changes to fleet targeting, launch routing or Lambda fleet-path resolution; verify validation passes and the diff is limited to this change.

## Workflow follow-up

- Archive `gateway-deploy-fleet-fallback` after implementation and review, syncing its delta spec into `openspec/specs/lambda-gateway-hosting/spec.md`.
