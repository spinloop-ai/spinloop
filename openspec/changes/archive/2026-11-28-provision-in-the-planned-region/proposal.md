# Proposal

## Why

`spinloop cloud bootstrap` prints a plan naming the region it will deploy to,
resolved from `--region` or `AWS_REGION`, but never passes that region to the
CDK project. The CDK app reads only its own `region` context value, which
defaults to `us-east-1`, so every step deploys to `us-east-1` whatever the plan
said. `remote/scripts/bake` has the same default, so `spinloop cloud bake`
bakes in `us-east-1` too. The node commands (`ls`, `start`, `deploy`, …) search
for the plane in the region resolved from `SPINLOOP_CLOUD_REGION`, then
`AWS_REGION`, then the AWS profile's region. An operator whose `AWS_REGION` is
not `us-east-1` therefore bootstraps a plane that `spinloop cloud ls` does not
find.

`spinloop cloud ls` makes it worse: the plane lookup returns an error naming
the account and region searched and how to choose another, but the command
discards that error and fails instead with "the control plane reports no stats
endpoint to list nodes from — re-bootstrap it", which sends the operator back
to bootstrap, the step that caused the mismatch.

## What Changes

- Bootstrap and bake run every CDK and bake step with `CLOUD_VM_LLM_REGION`,
  `AWS_REGION` and `AWS_DEFAULT_REGION` set to the region the plan names.
- The CDK app takes its region from `CLOUD_VM_LLM_REGION` when no `region`
  context value is given.
- Bootstrap, bake, auth and seed resolve the region in the same order as the
  node commands (`--region`, `SPINLOOP_CLOUD_REGION`, `AWS_REGION`, the AWS
  profile's region), and fall back to `us-east-1` only where none of those
  names one.
- The default availability zones apply only in `us-east-1`. In any other region
  with no `availabilityZones` context value, synthesis fails naming the key,
  before `cdk bootstrap` or a deploy creates anything.
- `spinloop cloud ls` fails with the plane lookup's own error when the plane
  cannot be resolved, rather than the missing-stats-endpoint error.

## Capabilities

### Modified Capabilities

- `endpoint-provisioning`: bootstrap and bake deploy and bake in the region the
  plan names, resolved the same way the node commands search for a plane.
- `remote-environments`: listing a plane that cannot be resolved reports why.

## Impact

- `cmd/spinloop/cloud_bootstrap.go`, `cloud_bake.go`, `cloud_auth.go`,
  `cloud.go` and their tests.
- `remote/lib/config.ts`, `remote/test/stack.test.ts`, `remote/README.md`.
- The CDK side takes effect from the release that carries it, because
  bootstrap downloads the `remote/` sources at the binary's own tag.
- An operator whose `AWS_REGION` differs from the region their plane is in
  must now name the plane's region (`--region` or `SPINLOOP_CLOUD_REGION`)
  when re-bootstrapping, or the plan names, and synthesis targets, the other
  region.
