# Node ingress after the control plane is bootstrapped again

## Why

The control plane reaches each node's daemon (port 4242) over the VPC, admitted
by an SG-to-SG rule on the node's own security group naming the control plane's
security group. The deploy Lambda creates each node's group outside the
control-plane stack, so it outlives the stack. When the stack is torn down and
bootstrapped again, the new stack gets a new control-plane security group and
every existing node's group still names the old one: a start launches the
instance, the daemon comes up, the start Lambda cannot reach it, and the start
runs until the Lambda's 15-minute timeout with the engine never started.

Two things made this hard to recover from:

- Bootstrap said nothing about it.
- The deploy Lambda rewrote a node's ingress only when the deploy carried an
  allowed CIDR, and the CLI refused to redeploy an existing node without
  `--allowed-cidr`. So the fix needed the operator to restate an address that
  had not changed, and `fleet deploy` needed the same.

## What changes

- **Bootstrap warns about nodes it leaves unreachable.** Before the
  confirmation prompt, when no control-plane stack exists and nodes do, the plan
  names each node and says it must be redeployed. After a bootstrap, each node
  whose group does not admit the control plane's current security group on the
  daemon port is named, with the redeploy command for it. On a terminal the
  heading is bold red.
- **A redeploy no longer needs `--allowed-cidr`.** Without it, the deploy
  Lambda keeps the CIDRs the node's group already admits and still brings the
  gateway and control-plane rules up to date. `--overwrite` alone fixes a node
  stranded by a rebootstrap, from `cloud deploy` or `fleet deploy`.
- **A first deploy needs no CIDR when a gateway is deployed.** The CLI still
  defaults the CIDR to the caller's public IP. When that cannot be detected the
  deploy is sent with none, and the plane creates the node reachable through the
  gateway and the control plane only. With no gateway it refuses as before.

## Impact

- `cmd/spinloop/cloud_bootstrap.go`, `cmd/spinloop/cloud.go`
- `internal/cloud/nodeaccess.go` (new): reads node security groups from EC2 and
  the control-plane security group from the stack's resources
- `remote/lambda/shared/environments.ts`, `remote/lambda/deploy/index.ts`
- Takes effect for deploys once the control plane is updated with
  `spinloop cloud bootstrap`.
