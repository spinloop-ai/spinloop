# Spec Delta

## MODIFIED Requirements

### Requirement: Deploying the gateway to Lambda
The CLI SHALL provide `spinloop gateway deploy`, naming the fleet file to
serve by `--fleet <path>`, `SPINLOOP_FLEET`, or, when neither is given,
`./fleet.yaml` in the working directory, building the gateway for the Lambda
runtime, staging the function ZIP with the fleet file and every Spinloop source
it names baked in, deploying the gateway stack through the existing `remote/`
CDK project, and printing the Function URL to name in the fleet file's gateway
section.

#### Scenario: A successful deploy yields the gateway

- **WHEN** the user runs `spinloop gateway deploy --fleet ./fleet.yaml`
  and confirms the plan
- **THEN** the gateway stack is deployed, the function ZIP carries the fleet
  file and its sources, and the output names the Function URL to name in the
  fleet file's gateway section

#### Scenario: The plan is shown before anything is built

- **WHEN** the user runs `spinloop gateway deploy` in a directory holding a
  valid `fleet.yaml` and a caller token
- **THEN** the account, region, gateway-stack resources, cost caveat and
  commands are printed before the build, the CDK deploy or any AWS-mutating
  command runs

#### Scenario: The environment names the fleet file deployed

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file
- **THEN** that file is the one staged and served

#### Scenario: The working directory names the fleet file deployed

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet` and no
  `SPINLOOP_FLEET`, in a directory holding `fleet.yaml`
- **THEN** that file is the one staged and served

### Requirement: The gateway deploy creates no compute and no bake
The gateway deploy SHALL NOT create any Elastic IP, EC2 instance or
environment, and SHALL NOT start an AMI bake: the gateway stack is the whole
of what it builds. When neither `--fleet` nor `SPINLOOP_FLEET` is given, it
SHALL use `./fleet.yaml`; if that file is absent, it SHALL fail naming the
expected path, `--fleet` and `SPINLOOP_FLEET`, before anything is built.

#### Scenario: Neither flag nor variable fails naming both

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet`, no
  `SPINLOOP_FLEET` and no working-directory `fleet.yaml`
- **THEN** the command fails naming the expected path, `--fleet` and
  `SPINLOOP_FLEET` as the ways to give the fleet file, and nothing is built

### Requirement: The caller token is set from the deploy, not the ZIP
The deploy SHALL set the gateway's bearer token as the function's
`SPINLOOP_GATEWAY_API_TOKEN` environment variable, from `--api-token <value>`,
exported `SPINLOOP_GATEWAY_API_TOKEN`, exported `OPENAI_API_KEY` fallback, or
the working directory's `.env` values for `SPINLOOP_GATEWAY_API_TOKEN` and
`OPENAI_API_KEY` when the exported values are absent. Explicit flags and
exported variables SHALL take precedence over the `.env`. The deploy SHALL NOT
read node or engine token values from the fleet file or its adjacent `.env`;
the working directory's `.env` is consulted only for the two caller-token
variables above. The deploy SHALL NOT write the caller token to the ZIP, the
command line, the stack outputs or the plan, and SHALL NOT use the daemon's
`SPINLOOP_API_TOKEN`.

#### Scenario: The token is set at deploy time

- **WHEN** the user runs the deploy with `SPINLOOP_GATEWAY_API_TOKEN` set in the environment
- **THEN** the deployed function carries that value as `SPINLOOP_GATEWAY_API_TOKEN`, and requests without it are refused

#### Scenario: OPENAI_API_KEY is the deploy fallback

- **WHEN** the user runs the deploy with `SPINLOOP_GATEWAY_API_TOKEN` unset and `OPENAI_API_KEY` set
- **THEN** the deployed function carries the `OPENAI_API_KEY` value as `SPINLOOP_GATEWAY_API_TOKEN`

#### Scenario: The working directory .env supplies the gateway token

- **WHEN** the user runs the deploy with no `--api-token`, no exported gateway token and no exported `OPENAI_API_KEY`, and the working directory's `.env` sets `SPINLOOP_GATEWAY_API_TOKEN`
- **THEN** the deployed function carries that `.env` value as `SPINLOOP_GATEWAY_API_TOKEN`

#### Scenario: The working directory .env supplies the fallback token

- **WHEN** the user runs the deploy with no `--api-token`, no exported gateway token and no exported `OPENAI_API_KEY`, and the working directory's `.env` sets only `OPENAI_API_KEY`
- **THEN** the deployed function carries that `.env` value as `SPINLOOP_GATEWAY_API_TOKEN`

#### Scenario: Exported variables beat the working directory .env

- **WHEN** the user runs the deploy with an exported `SPINLOOP_GATEWAY_API_TOKEN` and a different value in the working directory's `.env`
- **THEN** the exported value is the one used for the deployed function

#### Scenario: No token at deploy time refuses to deploy

- **WHEN** the user runs the deploy with no token given, no exported gateway token or `OPENAI_API_KEY`, and no working-directory `.env` token
- **THEN** the deploy fails naming the fix, before anything is built
