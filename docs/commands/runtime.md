# spinloop runtime

Deploy a **spinloop-managed Node.js 22 TypeScript Strands agent** as a custom
[Amazon Bedrock AgentCore Runtime V2](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/runtime-v2-optimize.html),
so the [factory](factory.md) can dispatch items through `--dispatch agentcore`.
The AgentCore CLI performs `add runtime`, `build`, `deploy`, and `status`; spinloop
does not create a managed harness, write `harness.yaml`, or create a managed
credential provider.

```sh
spinloop runtime init <project-name>  # creates the empty project and configuration
spinloop runtime deploy               # validates, builds and deploys the custom runtime
spinloop runtime status               # reports live and recorded deployment facts
spinloop factory                      # dispatches per factory.yaml
```

## The project and fleet

`spinloop runtime init <project-name>` creates an empty AgentCore project and
writes `factory.yaml` and `workflows.yaml`. An existing named project is refused
unless `--overwrite` is supplied. `--overwrite` also replaces an existing
`factory.yaml` and `workflows.yaml`; the old `--force` flag is not used.

`runtime deploy` still requires an existing project and does not create or
replace one. If the named project is missing, deploy suggests running
`spinloop runtime init <project-name>`. The project must contain
`agentcore/agentcore.json`. Deploy also needs a fleet file with a `gateway`
section naming the gateway URL and the environment variable holding its bearer
token. The token is read from the environment (then the `.env` beside the fleet
file), stored only in AWS Secrets Manager, and never passed to the AgentCore CLI
as an argument or written into the scaffold.

Install Node.js 22 and the AgentCore CLI with `npm install -g @aws/agentcore`
before running `spinloop runtime init <project-name>`. Node.js 22 includes npm;
ensure its global bin directory is on `PATH`. Deployment checks that npm is
available and runnable before provisioning. It also downloads the production
harness sources from GitHub before any AWS operation: clean releases use the
matching version tag and development builds use `main`. Use
`spinloop runtime deploy --ref <git-ref>` to select a different harness source.
The ref-keyed cache is reused only after all required production files have
been validated; test fixtures and dependency directories are not deployed.

The custom runtime requires an S3 workspace. Set `workspace.store: s3` and
`workspace.bucket`; a local workspace is refused before provisioning. Deployment
checks the bucket before creating the secret, runtime, or other resources. A
bucket known to be missing is created only when
`workspace.create-if-not-exists: true` is explicitly configured; otherwise the
error names both fixes. A `HeadBucket` 403 is not proof of absence and is not
sufficient workspace validation: deployment must perform object-level access
validation and fail before runtime or secret resources if the workspace cannot
be used.

## Configuration

`spinloop runtime init <project-name>` writes `factory.yaml` and `workflows.yaml`.
An existing `factory.yaml` or `workflows.yaml` is refused unless `--overwrite`
is supplied. The custom fields are:

| factory.yaml field | Deploy flag | Meaning |
| --- | --- | --- |
| `dispatch-agentcore-project` | `--project` | Existing AgentCore CLI project directory. |
| `dispatch-agentcore-runtime` | `--name` | Custom Runtime V2 name. `dispatch-agentcore-harness` is refused as managed configuration. |
| `model` | `--model` | Model alias the Strands agent asks the fleet gateway for. |
| `dispatch-agentcore-gateway` | `--gateway` | Optional gateway endpoint override. Without it, `--fleet` supplies the gateway section. |
| `dispatch-agentcore-gateway-token-env` | `--gateway-token-env` | Environment variable holding the token for an explicit gateway; never the token itself. |
| `dispatch-agentcore-region` | `--region` | AWS region. Otherwise `AWS_REGION`, a recorded target, or standard AWS configuration is used. |
| `dispatch-agentcore-target` | `--target` | AgentCore deployment target. The recorded target is reused on redeploy; conflicting regions and ambiguous targets are refused. |
| `dispatch-agentcore-factory-api-url` | `--factory-api-url` | Optional default factory attempt API address; the factory may provide it per attempt. |
| `instructions` | `--instructions` | Custom agent system prompt. |
| `max-iterations`, `max-tokens`, `timeout-seconds` | matching flags | Per-invocation agent limits. |
| `workspace` | — | Required S3 bucket; normalized relative prefix (default `workspaces`), optional excludes, and explicit bucket-creation permission. The normalized prefix is shared by metadata, runtime environment, object keys and IAM. |
| `state.logs-bucket`, `state.logs-prefix` | — | Optional separate S3 destination for attempt transcripts and results; requires an existing DynamoDB state section with table and namespace. Deployment metadata can supply missing values only when that section exists; otherwise factory startup refuses rather than falling back to the workspace bucket. |

Workspace and log prefixes are normalized once and the same canonical values are
used in deployment metadata, runtime environment, object keys and IAM policies.
At factory startup, only explicitly authored destinations are compared with the
recorded deployment: omitted workspace and log prefixes inherit its canonical
values, while a conflicting authored destination is refused before resource
access. A separate logs bucket without that DynamoDB state section is refused;
it is not silently replaced by the workspace bucket.

An explicit flag wins over the file field by field. The same file's `dispatch`,
`harness`, `env`, `baseDir`, `startup`, and `shutdown` fields configure the
factory's other backends; the custom runtime carries its own remote configuration.

## What deploy does

1. Resolves and validates the project, runtime name, model, gateway, target,
   region, account, instructions, limits, and S3 workspace. Invalid or missing
   configuration fails before resources are changed. The selected region is
   passed to `add runtime` and `build`; the selected target and region are passed
   to `deploy` and `status` (and to `add runtime` only where the CLI supports
   `--target`). Workspace operations use the selected region. The npm availability
   probe and harness source retrieval run before STS or any resource access. Recorded deployment identity is
   validated, and the AWS caller account is verified with a bounded STS call before
   any bucket or secret mutation; subsequent AWS calls also carry explicit deadlines.
2. Validates or explicitly creates the workspace bucket in the selected region.
3. Creates or updates the deterministic Secrets Manager secrets
   `spinloop/runtime/<runtime>/gateway` and
   `spinloop/runtime/<runtime>/factory-api` through the AWS SDK. Only their ARNs
   are supplied to the runtime; tokens and secret values are not logged or
   persisted in project files. Returned and recorded ARNs are checked for the
   selected region, account, runtime and secret kind. A redeploy reuses the
   recorded factory API secret only when it matches, and inherits an omitted
   factory API URL and normalized workspace/log destinations from the last good
   metadata. A separate logs destination is used by the factory only with an
   existing DynamoDB state section; otherwise startup refuses rather than silently
   using the workspace bucket. A deployed runtime's target, region, account,
   gateway, factory endpoint or S3 destinations cannot change in place; drain
   active work and use a new runtime name or project.
4. Writes a scoped policy document and, on first deployment, runs
   `agentcore add runtime --language typescript --protocol HTTP --platform-version V2`.
   On redeploy it reconciles the existing runtime entry while preserving unrelated
   resources and environment entries.
5. Writes the spinloop-managed application under `app/<runtime>/`, installs its
   dependencies with `npm install --ignore-scripts --no-audit --no-fund
   --workspaces=false --prefix .`, and removes all AWS settings from the npm
   subprocess environment so dependency installation cannot inherit the
   deployment credential chain. The flags keep npm inside the generated app
   rather than an ancestor workspace. A previous pnpm dependency tree or
   lockfile is moved aside and restored if installation fails, then removed only
   after a successful npm install. The gateway credential is also removed.
   AgentCore then runs `agentcore build --region <region>` and
   `agentcore deploy --target <target> --region <region>`.
6. Reads `agentcore status --target <target> --region <region> --json`, validates
   the returned target, region and Runtime V2 ARN, and records the Runtime V2 ARN, region, target,
   model, endpoint, and secret references in **`agentcore/spinloop-runtime.json`**.
   If the ARN cannot be read, deploy reports an error rather than claiming a usable
   deployment. A previously deployed metadata record is left untouched until the
   replacement deployment succeeds.

The generated application contains real TypeScript code, not a placeholder,
and includes `spinloop.config.json` with non-secret deploy-time values and
secret references. The validated loader reads that file relative to the app.
Explicit deployment environment values take precedence over file values;
legacy invocation fields are fallbacks only when both deployment sources omit
an optional setting. Per-attempt limits retain payload-first precedence, with
environment and then file defaults. Credential values are never written to the
configuration.

- `POST /invocations` validates the attempt and returns `202 Accepted` immediately,
  then starts a background task. Before any workspace or agent work, that task
  obtains an atomic execution claim through `POST /v1/attempts/{attemptID}/start`.
  A different duplicate, or a terminal, aborted, removed, expired or fenced
  delivery, performs no workspace, agent, log or completion side effects and does
  not renew the lease; a same-key retry while the original attempt remains active
  returns the original decision without another execution or lease/revision
  renewal. A terminal or fenced replay never authorizes another execution. A
  payload `timeoutSeconds` creates
  the outer invocation signal for credential resolution, start, workspace and
  agent work. `SPINLOOP_TIMEOUT_SECONDS` is only an agent-loop fallback when the
  payload field is absent; it does not bound start, workspace or finalization.
  Start/completion retries and final log/delivery operations use independent
  bounded deadlines (240-second delivery/retry signals in the scaffold, with
  10-second HTTP request timeouts), so an expired invocation does not suppress
  recovery delivery.
- `GET /ping` returns `Healthy` or `HealthyBusy` while background attempts are
  active. Health timestamps change only on a health transition.
- The agent uses the fleet gateway through `OpenAIModel` and refreshes its token
  from Secrets Manager. S3 workspace tools read and write attempt files using
  real-path confinement. Untrusted snapshots containing symbolic or hard links
  are refused rather than followed outside the scratch workspace.
- The completion client writes transcript/result objects to S3 and calls
  `POST /v1/attempts/{attemptID}/completion`. It writes a staged intent before
  the first workspace upload. After a known successful upload it writes a
  post-upload staged intent and then the final `succeeded` transcript with the
  exact attempt/claim, `logLocation` and `workspaceLocation`. Workspace snapshots
  are uploaded only to immutable
  `<prefix>/staging/<PathEscape(item)>/<PathEscape(attempt)>/<PathEscape(claim)>.tar.gz`
  objects; the runtime never writes the canonical per-item snapshot.
  `workspaceCommitted: true` is a runtime assertion, not proof of pointer
  promotion. The factory validates the final transcript, exact log location and
  exact staged key, then promotes the current snapshot pointer and commits the
  attempt outcome in one conditional transaction. Successful recovery requires
  both the final transcript and that durable pointer commit; a staged transcript
  alone is never successful evidence. A failed completion may have no workspace
  or log object when the corresponding write failed, and is not successful
  recovery evidence. Ambiguous upload, final-write or completion outcomes remain
  fenced for recovery; an ambiguous upload is not retried or converted into an
  ordinary failure or success. An expired claim that never reached an ambiguous
  invocation is conditionally fenced when only a staged intent remains; an
  ambiguous session instead follows remote-stop confirmation. The client retries
  the same body and idempotency key after transient failures and
  revision/heartbeat conflicts within independent bounded deadlines. While the
  agent runs it extends the durable claim through
  `POST /v1/attempts/{attemptID}/heartbeat`; start, heartbeat and completion use
  the same attempt-scoped credential. The runtime has no DynamoDB client.

The runtime execution policy grants `s3:GetObject` on the workspace prefix,
`s3:PutObject` only beneath the attempt staging prefix and log prefix in their
respective buckets, prefix-conditioned `s3:ListBucket`, and
`secretsmanager:GetSecretValue` on the gateway and factory API secrets. It grants
no canonical snapshot write or direct DynamoDB state-table permission. Factory API
and fleet gateway HTTP calls use their bearer credentials; spinloop does not
invent broad IAM invoke permissions for those HTTP endpoints. The factory host's
AWS identity separately needs scoped `bedrock-agentcore:InvokeAgentRuntime` and
`bedrock-agentcore:StopRuntimeSession` permissions for the recorded runtime ARN
and qualifier; the runtime execution role receives no broad AgentCore invoke
grant.

## Factory invocation contract

The factory workstream supplies the following JSON payload to `InvokeAgentRuntime`.
`attemptId`, `claim` and `sessionId` are the durable identity, active claim and
runtime session. For credential delivery, the payload carries only the
deployment's factory API secret reference, `factoryApiSecretArn`; it carries
neither the secret nor a derived credential. The factory persists the attempt
credential's hash and that reference. The runtime reads the referenced secret
and derives the raw attempt-scoped HMAC credential in memory for `/start`,
`/heartbeat` and
`/completion`. Neither the secret nor the derived credential is written to the
project, deployment package, durable attempt row, or invocation payload.

The control plane is trusted. Deployment environment and generated configuration
values take precedence over payload compatibility fields; payload values are
fallbacks for older deployments, not a separate security policy. The runtime does not perform invocation-specific
endpoint, ARN or destination-conflict validation. S3 confinement, credential
redaction and durable attempt fencing still apply to runtime writes and agent
output.

```json
{
  "attemptId": "attempt-123",
  "claim": "claim-456",
  "sessionId": "session-789",
  "prompt": "Implement the requested change",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123",
  "itemId": "item-789",
  "workspaceBucket": "my-workspaces",
  "workspacePrefix": "workspaces",
  "logBucket": "my-logs",
  "logPrefix": "logs",
  "maxIterations": 25,
  "maxTokens": 4096,
  "timeoutSeconds": 600
}
```

The optional bucket, prefix, exclusion and limit fields default to the values
recorded at deployment. Before execution, the runtime calls
`POST /v1/attempts/{attemptID}/start` with the attempt, claim, session identity
and idempotency key, and uses only a `started: true` decision. Completion is
durable factory state, not the `/invocations` response or the `/ping` health
state. A successful final S3 transcript includes its exact `logLocation`; a
staged or uncommitted transcript is not a successful recovery result. A failed
transcript remains recoverable as a failure and may omit an object when its write
failed. If the completion response or runtime process is lost, factory recovery
can submit the final result
without invoking the agent again. An ambiguous invocation is watched while its
claim is live. If the lease expires, the factory requests `StopRuntimeSession`
for the recorded session and retains the abort marker and admission fence until
a successful stop response and the conditional durable confirmation commit; it
does not assume the remote process died or admit a replacement behind it.

## Deployment metadata

`agentcore/spinloop-runtime.json` is the dispatch and offline-status contract. It
contains no credential values:

```json
{
  "version": 1,
  "project": "./myproject",
  "runtime": "strands",
  "runtimeArn": "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/strands-abc",
  "region": "us-east-1",
  "target": "default",
  "account": "123456789012",
  "state": "deployed",
  "model": "qwen3.6-27b",
  "endpoint": "https://abc123.lambda-url.us-east-1.on.aws/v1",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop/runtime/strands/factory-api-abc123",
  "workspace": {
    "bucket": "my-workspaces",
    "prefix": "workspaces",
    "logsBucket": "my-logs",
    "logsPrefix": "logs",
    "excludes": ["node_modules", ".venv"]
  },
  "maxIterations": 25,
  "maxTokens": 4096,
  "timeoutSeconds": 600
}
```

The factory dispatch workstream should read this file rather than looking for a
managed harness ARN in CloudFormation outputs.

## Status

```sh
spinloop runtime status
spinloop runtime status --verbose
```

Status resolves `--project` and `--name` exactly as deploy does and prints the
custom runtime's project, name, target, region, live state, ARN, model, and
endpoint. `--target` and `--region` select the CLI deployment; without metadata,
a sole project target is resolved instead of silently using the CLI default.
`--fleet`, `SPINLOOP_FLEET` and `./fleet.yaml` follow the same precedence as
deploy for gateway credential lookup. Live target, region, runtime and ARN
mismatches are refused rather than mixing facts. A successful live reply for a
different requested runtime is an error, not a status outage. Only when the CLI
or credentials cannot obtain live status is the reason noted on stderr and the
local `agentcore/spinloop-runtime.json` facts still printed. A project with
neither a recorded nor registered custom runtime fails naming
`spinloop runtime deploy`.

`--verbose`/`-v` adds invocation limits, workspace and log locations, the factory
API address, and live resources. It never prints tokens, secret values, or
managed credential-provider details.

| Status flag | Meaning |
| --- | --- |
| `--factory-config <path>` | The factory.yaml to read, defaulting to `./factory.yaml`, where one exists. |
| `--project <dir>` | The AgentCore project to report on; `dispatch-agentcore-project` where not given. |
| `--name <name>` | The custom runtime to report on; `dispatch-agentcore-runtime` where not given. |
| `--target <target>` | AgentCore deployment target; recorded target or factory.yaml where not given. |
| `--region <region>` | AWS region; recorded region or factory.yaml where not given. |
| `--fleet <path>` | Fleet file used for gateway credential resolution; `SPINLOOP_FLEET` then `./fleet.yaml`. |
| `-v`, `--verbose` | Add limits, workspace/log locations, factory API address, and resources without credentials. |
