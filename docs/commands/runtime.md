# spinloop runtime

Deploy a **spinloop-managed Node.js 22 TypeScript Strands agent** as a custom
[Amazon Bedrock AgentCore Runtime V2](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/runtime-v2-optimize.html),
so the [factory](factory.md) can dispatch items through `--dispatch agentcore`.
The AgentCore CLI performs `add runtime`, `build`, `deploy`, and `status`; spinloop
does not create a managed harness, write `harness.yaml`, or create a managed
credential provider.

```sh
spinloop runtime init      # creates factory.yaml and workflows.yaml
spinloop runtime deploy    # validates, builds and deploys the custom runtime
spinloop runtime status    # reports live and recorded deployment facts
spinloop factory           # dispatches per factory.yaml
```

## The project and fleet

Create an empty AgentCore project first; spinloop does not silently create or
replace a project:

```sh
npm install -g @aws/agentcore
agentcore create --name myproject --template empty
```

The project must contain `agentcore/agentcore.json`. Deploy also needs a fleet
file with a `gateway` section naming the gateway URL and the environment variable
holding its bearer token. The token is read from the environment (then the `.env`
beside the fleet file), stored only in AWS Secrets Manager, and never passed to
the AgentCore CLI as an argument or written into the scaffold.

The custom runtime requires an S3 workspace. Set `workspace.store: s3` and
`workspace.bucket`; a local workspace is refused before provisioning. Deployment
checks the bucket before creating the secret, runtime, or other resources. A
missing bucket is created only when `workspace.create-if-not-exists: true` is
explicitly configured; otherwise the error names both fixes.

## Configuration

`spinloop runtime init` writes `factory.yaml` and `workflows.yaml`. An existing
`factory.yaml` is refused unless `--force` is supplied. The custom fields are:

| factory.yaml field | Deploy flag | Meaning |
| --- | --- | --- |
| `dispatch-agentcore-project` | `--project` | Existing AgentCore CLI project directory. |
| `dispatch-agentcore-runtime` | `--name` | Custom Runtime V2 name. `dispatch-agentcore-harness` is refused as managed configuration. |
| `model` | `--model` | Model alias the Strands agent asks the fleet gateway for. |
| `dispatch-agentcore-gateway` | `--gateway` | Optional gateway endpoint override. Without it, `--fleet` supplies the gateway section. |
| `dispatch-agentcore-gateway-token-env` | `--gateway-token-env` | Environment variable holding the token for an explicit gateway; never the token itself. |
| `dispatch-agentcore-region` | `--region` | AWS region. Otherwise `AWS_REGION`, a recorded target, or standard AWS configuration is used. |
| `dispatch-agentcore-factory-api-url` | `--factory-api-url` | Optional default factory completion API address; the factory may provide it per attempt. |
| `instructions` | `--instructions` | Custom agent system prompt. |
| `max-iterations`, `max-tokens`, `timeout-seconds` | matching flags | Per-invocation agent limits. |
| `workspace` | — | Required S3 bucket, optional prefix/excludes, and explicit bucket-creation permission. |
| `state.logs-bucket`, `state.logs-prefix` | — | Optional separate S3 destination for attempt transcripts and results; requires the DynamoDB state section. Deployment metadata can supply these when omitted. |

An explicit flag wins over the file field by field. The same file's `dispatch`,
`harness`, `env`, `baseDir`, `startup`, and `shutdown` fields configure the
factory's other backends; the custom runtime carries its own remote configuration.

## What deploy does

1. Resolves and validates the project, runtime name, model, gateway, region,
   instructions, limits, and S3 workspace. Invalid or missing configuration fails
   before resources are changed.
2. Validates or explicitly creates the workspace bucket.
3. Creates or updates the deterministic Secrets Manager secrets
   `spinloop/runtime/<runtime>/gateway` and
   `spinloop/runtime/<runtime>/factory-api` through the AWS SDK. Only their ARNs
   are supplied to the runtime; tokens and secret values are not logged or
   persisted in project files. A redeploy reuses the recorded factory API secret
   and, when the current configuration omits the URL, the recorded factory API
   URL so active attempts keep their credential derivation key and completion
   endpoint.
4. Writes a scoped policy document and, on first deployment, runs
   `agentcore add runtime --language typescript --protocol HTTP --platform-version V2`.
   On redeploy it reconciles the existing runtime entry while preserving unrelated
   resources and environment entries.
5. Writes the spinloop-managed application under `app/<runtime>/`, installs its
   npm dependencies, and runs `agentcore build` and `agentcore deploy`.
6. Reads `agentcore status --json` and records the Runtime V2 ARN, region, target,
   model, endpoint, and secret references in **`agentcore/spinloop-runtime.json`**.
   If the ARN cannot be read, deploy reports an error rather than claiming a usable
   deployment. A previously deployed metadata record is left untouched until the
   replacement deployment succeeds.

The generated application contains real TypeScript code, not a placeholder:

- `POST /invocations` validates the attempt and returns `202 Accepted` immediately,
  then starts the Strands agent loop as a background task.
- `GET /ping` returns `Healthy` or `HealthyBusy` while background attempts are
  active. Health timestamps change only on a health transition.
- The agent uses the fleet gateway through `OpenAIModel` and refreshes its token
  from Secrets Manager. S3 workspace tools read and write attempt files.
- The completion client writes transcript/result objects to S3 and calls
  `POST /v1/attempts/{attemptID}/completion`. A staged transcript is written
  before the workspace upload; only the post-upload transcript marked
  `workspaceCommitted: true` is final recovery evidence. Once an upload starts,
  an ambiguous S3 outcome is not reported as an ordinary failed attempt; the
  factory's abort/removal fences remain authoritative and recovery reconciles
  the attempt. The client retries the same body and idempotency key after
  transient failures within a bounded deadline. While the agent runs it also
  extends the durable claim through
  `POST /v1/attempts/{attemptID}/heartbeat`; heartbeat and completion use the
  same attempt-scoped credential. The runtime has no DynamoDB client.

The runtime execution policy grants only the required S3 object operations
and `secretsmanager:GetSecretValue` on the gateway and factory API secrets. It
grants no direct DynamoDB state-table permission. Factory API and fleet gateway HTTP calls use
their bearer credentials; spinloop does not invent broad IAM invoke permissions
for those endpoints. If an operator uses IAM-authenticated HTTP endpoints, the
factory/deployment integration must supply a separately scoped invoke policy.

## Factory invocation contract

The factory workstream supplies the following JSON payload to `InvokeAgentRuntime`.
`attemptId` and `claim` are the durable identity and active claim. The runtime
reads the deployment's factory API secret through `factoryApiSecretArn` and derives
an attempt-scoped HMAC credential in memory. Neither the secret nor the derived
credential is written to the project, deployment package, or invocation payload.

```json
{
  "attemptId": "attempt-123",
  "claim": "claim-456",
  "prompt": "Implement the requested change",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop-runtime-factory-api",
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
recorded at deployment. Completion is durable factory state, not the
`/invocations` response or the `/ping` health state. The final S3 transcript
includes its exact `logLocation`; a staged or uncommitted transcript is not a
successful recovery result. If the completion response or runtime process is
lost, factory recovery can submit the final result without invoking the agent
again. An ambiguous invocation is watched until its claim lease expires rather
than assumed dead.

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
  "state": "deployed",
  "model": "qwen3.6-27b",
  "endpoint": "https://abc123.lambda-url.us-east-1.on.aws/v1",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "arn:aws:secretsmanager:us-east-1:123456789012:secret:spinloop-runtime-factory-api",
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
endpoint. `state` and `arn` come from `agentcore status --json` when available.
If the CLI or credentials cannot answer, the reason is noted on stderr and the
local `agentcore/spinloop-runtime.json` facts are still printed. A project with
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
| `-v`, `--verbose` | Add limits, workspace/log locations, factory API address, and resources without credentials. |
