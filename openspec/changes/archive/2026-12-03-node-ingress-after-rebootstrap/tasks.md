# Tasks

## 1. Reading node access

- [x] 1.1 Add `internal/cloud/nodeaccess.go`: `NodeIngresses` lists node security groups by the `cloud-vm-llm:env` tag with their daemon-port sources; `ControlPlaneSecurityGroup` reads the stack's `ControlPlaneSg*` security group from its resources. Verify with `nodeaccess_test.go`.

## 2. Bootstrap warning

- [x] 2.1 In `cmd/spinloop/cloud_bootstrap.go`, warn in the plan when no stack exists and node groups do; after the run, name each node whose group does not admit the current control-plane security group, with its redeploy command; bold red heading on a terminal only; a failed read prints a shorter warning. Verify with the `TestBootstrap_*Warn*` tests.

## 3. Redeploy without a CIDR

- [x] 3.1 In `remote/lambda/shared/environments.ts`, make the CIDR optional in `ensureEnvSecurityGroup`: keep the group's current engine-port CIDRs when none is given, allow a new group with none only when a gateway is deployed (`MissingIngressError` otherwise). Verify in `remote/test/env-security-group.test.ts`.
- [x] 3.2 In `remote/lambda/deploy/index.ts`, reconcile the group on every deploy; refuse a new node with no CIDR and no gateway before allocating anything.
- [x] 3.3 In `cmd/spinloop/cloud.go`, let a redeploy without `--allowed-cidr` proceed (ingress unchanged), and send a first deploy with no CIDR when the public IP cannot be detected. Verify in `TestCloudDeploy_OverwriteGuard`.
- [x] 3.4 Update `docs/commands/cloud.md` and `docs/commands/gateway.md`.
