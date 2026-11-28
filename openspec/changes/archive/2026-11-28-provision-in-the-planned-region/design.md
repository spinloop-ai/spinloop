# Design

## Passing the region to the CDK project

The steps bootstrap and bake run (`pnpm`/`npm` scripts driving `cdk` and
`remote/scripts/bake`) are child processes, so the region reaches them through
the environment. `stepRunner` gains an `env` argument, appended after the CLI's
own environment, and every step is given `CLOUD_VM_LLM_REGION`, `AWS_REGION`
and `AWS_DEFAULT_REGION` set to the resolved region.

`CLOUD_VM_LLM_REGION` is used rather than `-c region=…` because the bake
script already reads it and takes no CDK context, and one variable serves
both. An explicit `region` context value in `cdk.json` or on the command line
still wins in `remote/lib/config.ts`. `AWS_REGION`/`AWS_DEFAULT_REGION` cover
the AWS CLI calls the bake script makes and `cdk bootstrap`'s own lookups.

## One region resolution

`resolveRegion` in `cmd/spinloop/cloud_bootstrap.go` calls
`cloud.ResolveRegion` — the function the node commands use to search for a
plane — and falls back to `us-east-1` only when it returns an error. The
fallback is kept for the provisioning commands because they have always had
one and the CDK project's own default is `us-east-1`; the node commands keep
having none, because guessing a region there means acting on a plane nobody
named.

## Availability zones outside us-east-1

The default zone list names us-east-1 zones. With the region now following
the plan, a non-us-east-1 bootstrap would synthesise a VPC in zones the region
does not have and fail partway through the deploy. `loadConfig` throws when the
region is not `us-east-1` and no `availabilityZones` value is given. `cdk
bootstrap` synthesises the app before it acts, so the throw stops the first
step before any stack is created.

Looking up the g6e zones from the CLI (`DescribeInstanceTypeOfferings`) and
passing them in was considered and left out: the README already documents the
command, and the instance type is a CDK setting the CLI does not read.

## `cloud ls` error

`cloudConfigForPlane` returns `(cloud.Config, error)`. `runCloudList` returns
the error; `errNoNode` treats it like an unreadable inventory, so its message
(pass `--node`) is unchanged.
