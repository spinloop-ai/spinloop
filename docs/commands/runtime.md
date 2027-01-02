# Custom AgentCore Runtime V2

The former top-level `spinloop runtime` command family has been removed. The
[factory](factory.md) command family owns initialization, infrastructure
bootstrap, deployment, status and destruction; there is no compatibility alias.

```sh
spinloop factory init myproject  # create the named project and configuration
spinloop factory bootstrap       # provision hosted infrastructure
spinloop factory deploy          # deploy the custom runtime and dispatcher
spinloop factory status          # report hosted and runtime diagnostics
```

## Project and configuration

`spinloop factory init <project-name>` creates an empty AgentCore project through
the AgentCore CLI and writes `factory.yaml` and `workflows.yaml`. An existing
project or configuration file is refused unless `--overwrite` is supplied.
Overwrite replaces the local project scaffold and both configuration files; it
does not delete deployed AWS resources. The old `--force` flag is not accepted.

The generated configuration selects `dispatch: agentcore` and carries the
project, runtime name, model, gateway, workspace and invocation settings. It does
not create a managed harness, `harness.yaml` or a managed credential provider.
The boilerplate includes commented context registry guidance in `factory.yaml`
and a commented context-enabled workflow example in `workflows.yaml`; `init`
does not create `context.yaml` or enable context implicitly. The custom runtime
requires an S3 workspace and durable DynamoDB state for
hosted attempts. `factory bootstrap` creates the hosted table and log resources;
`workspace.create-if-not-exists: true` remains the explicit permission for the
custom runtime deployment flow to create a missing workspace bucket.

`factory deploy` does not create a missing project. If the named directory or
`agentcore/agentcore.json` is missing, it suggests
`spinloop factory init <project-name>`.

Install Node.js 22 and the AgentCore CLI with `npm install -g @aws/agentcore`
before running `spinloop factory init <project-name>`. Node.js 22 includes npm;
ensure its global bin directory is on `PATH`. Deployment checks that npm is
available and runnable before provisioning. It also downloads the production
harness sources from GitHub before any AWS operation: clean releases use the
matching version tag and development builds use `main`. Use
`spinloop factory deploy --ref <git-ref>` to select a different source ref. The
same ref selects the CDK `remote/` sources and the harness `harness/` sources;
their caches are separate. The ref-keyed harness cache is reused only after all
required production files have been validated; test fixtures and dependency
directories are not deployed.

The generated application installs with npm using
`--ignore-scripts --no-audit --no-fund --workspaces=false --prefix .`, and npm
subprocesses do not inherit AWS settings or the deployment credential chain.

The custom runtime requires an S3 workspace. Set `workspace.store: s3` and
`workspace.bucket`; a local workspace is refused before provisioning. Deployment
checks the bucket before creating the secret, runtime, or other resources. A
bucket known to be missing is created only when
`workspace.create-if-not-exists: true` is explicitly configured. A `HeadBucket`
403 is not proof of absence or sufficient workspace validation: deployment must
perform object-level access validation and fail before runtime or secret
resources if the workspace cannot be used.

## Bootstrap and deployment order

For hosted AgentCore dispatch, run bootstrap before deploy:

1. `factory bootstrap` provisions the API, durable state and dispatcher and
   prints the public Function URL. It needs no `agentcore/spinloop-runtime.json`
   and does not invoke an agent.
2. `factory deploy` reads that URL, builds and deploys the Node.js 22 TypeScript
   Strands agent as AgentCore Runtime V2, and records its ARN, region and target.
3. Deploy stages the sanitized `agentcore/spinloop-runtime.json` and supplies
   non-secret runtime identity, qualifier, region, target, factory API URL and
   secret reference to the dispatcher. Credentials and the project directory are
   not staged.

A runtime deployment failure leaves the bootstrapped infrastructure and the last
good metadata available for diagnosis and retry. Fargate continues to use its
existing supervisor deployment path.

## Generated application

Deployment writes the application under `app/<runtime>/`, including a
spinloop-managed `spinloop.config.json` containing non-secret deployment values
and secret references. The validated loader reads that file relative to the
application. Explicit deployment environment values take precedence over file
values; legacy invocation fields are fallbacks only when both deployment sources
omit an optional setting. Per-attempt limits retain payload-first precedence,
with environment and then file defaults. Credential values are never written to
the configuration, and a hand-written or locally modified generated configuration
is refused rather than overwritten.

## Prompt and shell configuration

The custom runtime's top-level `factory.yaml` field is `prompt`, and the
override is `spinloop factory deploy --prompt`. The old `instructions` field
and `--instructions` flag are refused, not accepted as aliases; back up and
rewrite affected configuration before deploying the new binary.

`spinloop factory init` also writes a commented `workflows.yaml` example. A
step declares exactly one of `prompt` or a multiline `run`:

```yaml
design-build:
  - name: prepare
    run: |
      set -eu
      printf 'step=%s/%s dispatch=%s\n' \
        "$SPINLOOP_STEP_INDEX" "$SPINLOOP_STEP_COUNT" "$SPINLOOP_DISPATCH"
      printf 'ready\n' > SETUP.txt
  - name: design
    prompt: Use SETUP.txt and write DESIGN.md.
```

The custom agent's system prompt remains a `factory.yaml` `prompt` value;
workflow steps independently choose exactly one of `prompt` or `run`.

## Factory invocation contract

The factory supplies `attemptId`, `claim`, `sessionId`, the resolved input and
only the deployment's factory API secret reference. It never supplies the
secret or a derived credential. A prompt invocation has this shape:

```json
{
  "attemptId": "attempt-123",
  "claim": "claim-456",
  "sessionId": "session-789",
  "prompt": "Implement the requested change",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "<factory-api-secret-arn>",
  "itemId": "item-789"
}
```

A workflow invocation carries exactly one of `prompt` or `run`. For a shell
step, `run` contains the complete multiline command and the workflow/step
identity travels with it:

```json
{
  "attemptId": "attempt-124",
  "claim": "claim-457",
  "sessionId": "session-790",
  "run": "set -eu\nprintf 'ready\\n' > SETUP.txt",
  "workflow": "release",
  "step": "prepare",
  "stepIndex": 1,
  "stepCount": 3,
  "itemId": "item-789",
  "factoryApiUrl": "https://factory.example",
  "factoryApiSecretArn": "<factory-api-secret-arn>"
}
```

Before execution, the runtime calls `POST /v1/attempts/{attemptID}/start` and
uses only a `started: true` decision. Completion is durable factory state, not
the `/invocations` response or `/ping` health state. A successful final S3
transcript includes its exact `logLocation`; a staged or uncommitted transcript
is not successful recovery evidence.

## Shell steps

A `run` step executes with POSIX `/bin/sh -c` after the durable execution claim,
in the runtime's staged workspace. Output is staged and streamed to the attempt
log; only a clean exit syncs the workspace, while a failed or stopped step does
not promote partial work.

The command receives only the fixed non-secret metadata variables
`SPINLOOP_WORKFLOW`, `SPINLOOP_STEP`, `SPINLOOP_ITEM_ID`, `SPINLOOP_WORKSPACE`,
`SPINLOOP_STEP_INDEX` (1-based), `SPINLOOP_STEP_COUNT` and `SPINLOOP_DISPATCH`.
Credentials and the factory environment are not forwarded. Shell execution
requires a root runtime (which drops to `nobody`) or Linux user namespaces with
`unshare` and a verified `setpriv` capability drop; a runtime without a working
isolation probe refuses the step with isolation/redeploy guidance. For root
execution, the private staging parent is root-owned and traverse-only, and the
snapshot archive is not writable by the shell; a replaced workspace root is
refused before sync. Old AgentCore scaffolds must be redeployed with
`spinloop factory deploy` before using `run`; they refuse shell steps rather
than treating the command as an agent prompt.

## Status and metadata

`spinloop factory status` combines hosted factory diagnostics with the custom
runtime project, name, target, region, live state, ARN, model and endpoint.
`--verbose` adds invocation limits, workspace/log locations and non-secret
resources. Live target, region, runtime and ARN mismatches are refused. When the
CLI or credentials cannot obtain live status, the reason is noted and local
`agentcore/spinloop-runtime.json` facts are still printed; a hosted-status
failure does not suppress that local fallback. A successful live reply for a
different requested runtime is an error, not an outage fallback.

The metadata record contains references and addresses only, never raw gateway,
factory or AWS credentials. See [the factory guide](factory.md) for the complete
hosted configuration and dispatch contract.
