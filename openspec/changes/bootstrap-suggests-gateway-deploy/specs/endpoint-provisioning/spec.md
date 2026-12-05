# endpoint-provisioning — Delta

## MODIFIED Requirements

### Requirement: Bootstrap SHALL

Bootstrap SHALL NOT start any AMI bake; the bake is a separate `spinloop
cloud bake` step. Bootstrap SHALL NOT create any Elastic IP or EC2 instance,
and SHALL NOT register an environment; those belong to `spinloop cloud
deploy`. Bootstrap SHALL NOT reimplement the infrastructure; it SHALL
orchestrate the existing CDK project. On success, bootstrap SHALL signpost
`spinloop cloud bake` as the next step, ahead of `spinloop cloud deploy`, and
SHALL alongside them suggest `spinloop gateway deploy` as an optional next
step: hosting the gateway needs only the control plane bootstrap has just
deployed, and is never a prerequisite for a cloud node, so the suggestion is
marked optional and displaces neither the bake nor the deploy step.

#### Scenario: Bootstrap signposts the bake

- **WHEN** `spinloop cloud bootstrap` completes
- **THEN** its output names `spinloop cloud bake` as the next step, ahead of
  `spinloop cloud deploy`

#### Scenario: The gateway deploy is suggested as optional

- **WHEN** `spinloop cloud bootstrap` completes
- **THEN** its output names `spinloop gateway deploy` alongside the bake and
  deploy signposts, marked as optional

#### Scenario: Orchestration stops on a failed step

- **WHEN** any step in the sequence fails
- **THEN** bootstrap stops and reports which step failed rather than continuing