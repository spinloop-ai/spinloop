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
The custom runtime requires an S3 workspace and durable DynamoDB state for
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
