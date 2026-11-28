# Spec Delta

## ADDED Requirements

### Requirement: Bootstrap and bake work in the region the plan names

Bootstrap and bake SHALL resolve their region in the same order the node
commands search for a plane: the `--region` flag, then `SPINLOOP_CLOUD_REGION`,
then `AWS_REGION`, then the region of the AWS profile the credentials belong
to, falling back to `us-east-1` only where none of those names one. Every
package-manager, `cdk` and bake step SHALL run against that region, so the
control-plane and image stacks are deployed, and AMIs baked, in the region the
plan printed.

#### Scenario: The plane is deployed where the plan said

- **WHEN** `AWS_REGION=eu-west-2` is set and the user runs
  `spinloop cloud bootstrap --region us-west-2 --yes`
- **THEN** the plan names `us-west-2`, and every step runs with its region set
  to `us-west-2`

#### Scenario: Bootstrap and the node commands agree on the region

- **WHEN** `SPINLOOP_CLOUD_REGION` is set and the user runs
  `spinloop cloud bootstrap`, then `spinloop cloud ls`
- **THEN** both use the region `SPINLOOP_CLOUD_REGION` names

### Requirement: A region without default zones stops before creating anything

Where the region bootstrap targets has no default availability zones and none
are given, the CDK project SHALL fail synthesis naming the `availabilityZones`
setting, before any AWS resource is created.

#### Scenario: Zones are missing outside us-east-1

- **WHEN** bootstrap targets a region other than `us-east-1` and no
  `availabilityZones` value is given
- **THEN** synthesis fails naming `availabilityZones`, and no stack is created
  or changed
