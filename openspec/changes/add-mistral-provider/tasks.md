# Tasks

## 1. Catalogue entry

- [x] 1.1 Add the `mistral` provider to `internal/catalog/providers.yaml`: description, name `Mistral`, `npm: "@ai-sdk/mistral"`, `apiKeyEnv: MISTRAL_API_KEY`, `apiKeyRequired: true`, `options.baseURL: https://api.mistral.ai/v1`, `optionsFromEnv.baseURL: MISTRAL_BASE_URL`, no `pi` or `lucinate` block, with a comment saying why. Verify: `go build ./... && ./spinloop provider list mistral` shows `MISTRAL_API_KEY (required)` and opencode/strands only.

## 2. Tests

- [x] 2.1 Catalogue test: building the opencode block for `mistral` with `MISTRAL_API_KEY` set yields `npm` `@ai-sdk/mistral`, `baseURL` `https://api.mistral.ai/v1`, an env reference for the key, and default model `mistral/mistral-5-flash`; with `MISTRAL_BASE_URL` set the `baseURL` follows it. Verify: `go test ./internal/catalog/...`.
- [x] 2.2 Catalogue test: with `MISTRAL_API_KEY` unset, building the block fails with an error naming `MISTRAL_API_KEY`. Verify: `go test ./internal/catalog/...`.
- [x] 2.3 Harness tests: `harness add -H pi -p mistral` and `-H lucinate -p mistral` report the provider as unsupported and write no config. Verify: `go test ./cmd/spinloop/...`.

## 3. Docs

- [x] 3.1 Add a Mistral example to the `harness add` examples in `docs/commands/harness.md`, and name Mistral in the provider lists in `docs/index.md` and `docs/faq.md`. Note in the example that it is opencode-only and why. Verify: the pages name `mistral` and `MISTRAL_API_KEY`.

## 4. Launch opencode with --standalone

- [x] 4.1 Add a `LaunchArgser` interface in `internal/harness` and implement it for opencode: `--standalone` ahead of the forwarded arguments when `opencode --version` reports major 2 or later, unchanged when the forwarded arguments already pick a server. Verify: `TestOpencodeLaunchArgs`, `TestOnlyOpencodeAddsLaunchArgs`.
- [x] 4.2 Apply the arguments in `launchAgent`. Verify: `TestCmdOpen_OpencodeStandaloneCarriesKeyFromDotEnv` (args start with `--standalone`, env carries the `.env` key, config holds `{env:MISTRAL_API_KEY}`).
- [x] 4.3 Document the launch in `docs/maintainer/internals.md` and the `code` command docs. Verify: both mention `--standalone`.

## 5. Refuse strands for mistral

- [x] 5.1 Add `strandsUnsupported` to the catalogue schema, check it in `strands.Supports` and `strands.Render` (with its own error), and set it on `mistral`. Verify: `spinloop provider list mistral` lists opencode only; `TestRender_RefusesStrandsUnsupportedProvider`, `TestCmdAdd_MistralUnsupportedByPiLucinateAndStrands`.

## 6. Verification

- [x] 6.1 Run `gofmt -l .`, `go vet ./...` and `go test ./... -cover`; all clean, total coverage stays at or above 80%.
- [x] 6.2 Apply `PROVIDER mistral` / `MODEL mistral-5-flash` to a scratch opencode config (`XDG_CONFIG_HOME` in a temp dir) and check the written block names `@ai-sdk/mistral` and references `{env:MISTRAL_API_KEY}`.

## Workflow follow-up

- Add `mistral` to spinloop-lint's provider list (separate repository).
- Archive this change before merging.
