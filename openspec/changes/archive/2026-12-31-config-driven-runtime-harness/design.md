# Design

## Context

`WriteScaffold` currently renders embedded assets by replacing `__SYSTEM_PROMPT__` in `agent.ts` and formatting `package.json`. Runtime settings are split between those substitutions and `SPINLOOP_*` environment variables. The CDK already resolves a CLI-matched ref and safely downloads its source from GitHub; the custom runtime should use the same source-retrieval pattern while generating an ordinary config-driven Node.js application.

## Goals / Non-Goals

**Goals:**

- Make each generated directory a self-contained Node.js application.
- Retrieve the production harness at the CLI-matched ref, with an explicit `--ref` override.
- Centralize deployment-owned dynamic values in a validated configuration file and environment overlay.
- Keep regeneration transactional and fail closed for hand-written or modified files.

**Non-Goals:**

- Changing the factory API, invocation schema, secret storage, AWS provisioning, or durable scaffold contract version.
- Allowing invocation payloads to override deployment-owned configuration.
- Changing the separate `remote/` pnpm project or the parked cloud-factory E2E.

## Decisions

### Version-matched source retrieval

`spinloop runtime deploy` will accept `--ref`. Without an override, it will use `cloud.ResolveRef(version, ref)`, giving clean releases their `v`-prefixed tag and development builds `main`. The deploy flow will use `internal/harnesssrc` to download only the production `harness/` subtree from GitHub's source archive into a separate ref-keyed cache under the spinloop config home.

The downloader will share the CDK archive-safety approach: bounded HTTP requests, confinement checks, and an allowlist of production scaffold files. Test fixtures, dependency directories, and other repository content will not enter the generated application. Source retrieval, required-file checks, and package-manifest validation will finish before STS, workspace, secret, or runtime provisioning so a fetch or semantic source failure cannot leave a partial deployment.

The deploy path will no longer consume embedded production assets. Local fixture files remain available to Go and Node tests and are never copied into a generated application merely because they exist in the source repository.

### Deploy-time configuration is data, not source substitution

`WriteScaffold` will serialize a spinloop-managed `spinloop.config.json` from the resolved `DeployOptions`. It will contain the runtime/package identity, scaffold contract marker, system prompt, model and gateway references, optional factory API references, region/account, workspace and log destinations, and invocation-limit defaults. It will contain secret references only, never secret values.

The TypeScript assets will be placeholder-free. `package.json` will remain a valid npm manifest, but its dynamic `name` and `scaffoldContractVersion` fields will be serialized from the same configuration model rather than interpolated with `fmt.Sprintf`. This preserves npm metadata while removing source templates.

The transactional writer will remain separate from asset loading so deployment can consume the downloaded source directory while tests use local fixtures. A `configSha256` digest lets pristine generated configuration refresh when options change while modified files still fail preflight. The root `main.ts` shim and existing generated-file transaction remain intact.

### One loader owns precedence

A new `src/config.ts` will read the application-local JSON file relative to `import.meta.url`, validate it with the existing `zod` dependency, and expose typed values to the existing modules. Environment lookups will remain at call time so deployment overrides and tests do not require module reloads.

For deployment-owned compatibility settings, precedence will be environment, then generated file, then the existing invocation fallback. Model, gateway, and secret-reference settings will use environment, then file, and will fail clearly when absent. Per-attempt limits will retain their current payload-first behavior, with environment and then file defaults. The system prompt will come from the generated file.

### Scaffold migration remains fail closed

The new config file will participate in the existing preflight and transaction. Exact pre-change generated files will remain recognizable through the existing hash/normalization migration path, independently of the downloaded cache; a marker alone will not authorize replacement. Locally edited or hand-written files will still be refused before any write.

## Risks / Trade-offs

- **CodeZip may omit a new application file** → include the config file in the generated app and test the generated directory independently of the repository.
- **GitHub retrieval can fail or return an incompatible archive** → use bounded requests, validate required production files, and stop before AWS provisioning with an error naming the ref.
- **Two configuration sources can diverge** → use one Go configuration model for both file and environment generation, with explicit precedence tests.
- **Legacy migration could overwrite local edits** → retain exact legacy recognition and transactional preflight; add modified-file and migration tests.
- **Configuration metadata can still be sensitive** → write it with the existing scaffold permissions and keep credential values out of it.

## Migration Plan

Redeployment will fetch and validate the selected harness ref before provisioning, then transactionally add the config file and replace only recognizable pristine generated source. Existing deployed invocation and completion behavior remains compatible; no live AWS deployment is part of this change. Rollback is to restore the previous generated application or redeploy with the previous spinloop version, without deleting locally modified files.
