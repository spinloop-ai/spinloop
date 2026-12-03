# Tasks

## 1. The gateway reports its version on /health

- [x] 1.1 Add `Version string` to `gateway.Options` in internal/gateway/gateway.go; default an empty value to "dev" in `New`. Set it from the binary's build-time version in `buildGatewayHandler` (cmd/spinloop/gateway.go), so both the foreground path and the Lambda path report the same build-time string the daemon reports. Verify: `go test ./internal/gateway/... -run TestHealth -v` and `go test ./cmd/spinloop/... -run TestBuildGatewayHandler -v`
- [x] 1.2 Add the `version` field to the /health response (`{"ok": true, "version": "<string>"}`). Verify: a new test in internal/gateway/gateway_test.go asserts the response body carries the version; the existing health tests still pass.

## 2. `gateway show` probes the deployed gateway's version (cloud path)

- [x] 2.1 Add a `--api-token` flag to `gateway show` (in addition to the existing `--region` and `--verbose`), resolved the way the deploy resolves it (`--api-token` or `SPINLOOP_API_TOKEN`), plus a `--fleet` flag for the non-cloud path (default `./fleet.yaml`). Verify: `go test ./cmd/spinloop/... -run TestGatewayShow -v`
- [x] 2.2 Add a health-probe helper (one GET /health, 5s timeout, token as the bearer, never logs the token) and wire it into `runGatewayShow`: after the stack read and the existing output, probe the stack's Function URL, print `version: <string>` (aligned with the existing output). A probe failure omits the line and notes the reason to stderr; the deploy facts still print and the command succeeds. Verify: new tests in cmd/spinloop/gateway_show_test.go covering the success case, the refused-probe case and the unreachable-gateway case, and the existing show tests still pass.
- [x] 2.3 Verify the version line prints in verbose output too and that verbose still prints the function diagnostics. Verify: existing verbose show tests pass; new assertion in the same test file.

## 3. `gateway show` probes the fleet file's gateway (non-cloud path)

- [x] 3.1 In `runGatewayShow`, when the stack is definitively absent (or no AWS credentials resolve), fall back to the fleet file: read `--fleet`/`./fleet.yaml`, get the gateway section, resolve the section's token from its `tokenEnv` (the way the dashboard resolves it), probe the gateway's /health, print the address and `version:`. Credentials-absent prints a stderr note saying the stack could not be read. Verify: new tests in cmd/spinloop/gateway_show_test.go covering the stack-absent fallback, the credentials-absent fallback, the unreachable-gateway case, and the missing fleet file / no gateway section failures.
- [x] 3.2 When the fleet file names no gateway section, fail naming the file and the gateway section to add; when the file is missing, fail naming the expected path. Verify: those two failures are asserted in the same test file.

## 4. Docs and specs

- [x] 4.1 Update docs/commands/gateway.md: the show output shape (the `version:` line, both scenarios), the `--fleet` and `--api-token` flags on show, and the health path's response carrying the version. Verify: `scripts/docs-serve.sh` (or a read of the page) shows the new output block; `openspec validate --change gateway-version-reporting` passes.

## 5. Full suite

- [x] 5.1 Run `go test ./...` and `go test ./... -cover` (total >= 80%), `go vet ./...`, `gofmt -w ./...`. Verify: all green.
