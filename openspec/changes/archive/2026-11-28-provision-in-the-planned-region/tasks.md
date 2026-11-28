# Tasks

## 1. Bootstrap and bake work in the planned region

- [x] 1.1 Pass `CLOUD_VM_LLM_REGION`, `AWS_REGION` and `AWS_DEFAULT_REGION` set
  to the resolved region to every bootstrap and bake step (`stepRunner` gains
  an `env` argument). Verify: `go test ./cmd/spinloop/ -run 'StepsRunIn|ExecStep'`
- [x] 1.2 Resolve the provisioning commands' region through
  `cloud.ResolveRegion`, falling back to `us-east-1`. Verify:
  `go test ./cmd/spinloop/ -run TestResolveRegion_MatchesPlaneSearch`
- [x] 1.3 Read the CDK app's region from `CLOUD_VM_LLM_REGION` when no `region`
  context is given; require `availabilityZones` outside `us-east-1`. Verify:
  `cd remote && pnpm exec vitest run test/stack.test.ts`

## 2. `cloud ls` reports why a plane did not resolve

- [x] 2.1 `cloudConfigForPlane` returns `ResolvePlane`'s error, and
  `runCloudList` returns it. Verify: `go test ./cmd/spinloop/ -run TestCloudList`

## 3. Docs

- [x] 3.1 Update the `region` and `availabilityZones` rows in `remote/README.md`
  and the `--region` flag help on bootstrap and auth.
