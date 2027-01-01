# Proposal

## Why

The generated AgentCore application currently receives deployment-specific values through Go string substitution in TypeScript and `package.json`, and its production source is embedded in the CLI. That makes the Node project a template rather than a self-contained, config-driven application and allows the CLI and harness source to drift. Deployment should use the same version-matched GitHub source pattern as the CDK.

## What Changes

- Resolve the harness ref from the running CLI version, with a `spinloop runtime deploy --ref` override, and download the production `harness/` subtree from GitHub before AWS provisioning.
- Use safe, ref-keyed source retrieval while keeping local fixtures available only to tests.
- Generate a non-secret `spinloop.config.json` in each application from the resolved deployment options.
- Make the TypeScript source placeholder-free and load validated configuration dynamically at runtime.
- Keep environment variables as deployment overrides where appropriate, with legacy invocation fields retained only as compatibility fallbacks; preserve existing per-attempt limit precedence and never persist credential values.
- Preserve `WriteScaffold`, `scaffoldContractVersion`, the root `main.ts` shim, generated-file protections, exact legacy migration, npm isolation, and test-only fixture exclusion.
- Add configuration, precedence, migration, source-retrieval, and behaviour coverage, and update the documentation.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `runtime-deploy`: the generated application SHALL be a self-contained Node.js application configured at deploy time through non-secret configuration data and environment values, rather than deployment-specific inline source templates. Deployment SHALL retrieve the corresponding harness source from GitHub using the CLI-matched ref or an explicit `--ref` override. Existing deployment, invocation, credential, and migration contracts SHALL remain compatible.

## Impact

Affected code and tests include `cmd/spinloop/runtime.go`, source retrieval under `internal/harnesssrc/`, `internal/runtime/harness.go`, the files under `harness/`, and related runtime tests. The change does not change the factory API, invocation schema, AWS deployment flow, or credential storage model.
