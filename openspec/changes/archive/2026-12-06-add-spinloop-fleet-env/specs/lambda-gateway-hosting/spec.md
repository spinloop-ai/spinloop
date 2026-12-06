# Spec Delta

## MODIFIED Requirements

### Requirement: Deploying the gateway to Lambda

The CLI SHALL provide `spinloop gateway deploy`, which SHALL name the fleet
file to serve by `--fleet <path>` or by `SPINLOOP_FLEET`, build the gateway for
the Lambda runtime, stage the function ZIP with the fleet file and every
Spinloop source it names baked in, deploy the gateway stack through the
existing `remote/` CDK project, and print the Function URL to name in the fleet
file's gateway section. The deploy SHALL NOT create any Elastic IP, EC2
instance or environment, and SHALL NOT start an AMI bake. With neither the flag
nor the variable, the deploy SHALL fail naming both ways to give the file,
before anything is built.

#### Scenario: A successful deploy yields the gateway

- **WHEN** the user runs `spinloop gateway deploy --fleet ./fleet.yaml`
  and confirms the plan
- **THEN** the gateway stack is deployed, the function ZIP carries the fleet
  file and its sources, and the output names the Function URL to name in the
  fleet file's gateway section

#### Scenario: The plan is shown before anything is built

- **WHEN** the user runs `spinloop gateway deploy`
- **THEN** the account, region, gateway-stack resources, cost caveat and
  commands are printed before the build, the CDK deploy or any AWS-mutating
  command runs

#### Scenario: The environment names the fleet file deployed

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file
- **THEN** that file is the one staged and served

#### Scenario: Neither flag nor variable fails naming both

- **WHEN** the user runs `spinloop gateway deploy` with no `--fleet` and no
  `SPINLOOP_FLEET`
- **THEN** the command fails naming `--fleet` and `SPINLOOP_FLEET` as the ways
  to give the fleet file, and nothing is built