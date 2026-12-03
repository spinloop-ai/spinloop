# Design

## Context

Each node's security group is created by the deploy Lambda, outside the
control-plane stack, and names the control plane's security group by id on the
daemon port (4242) and the engine port. Deleting the stack fails to delete the
old control-plane group (`DELETE_FAILED … has a dependent object`) because the
node groups still reference it; the recreated stack gets a new group that no
node admits.

## Decisions

### Read node groups from EC2, not from the control plane

Bootstrap runs with the administrator's ambient credentials and may run when no
control plane exists, so the node inventory (served by the stats Lambda) is not
available. Node groups carry the `cloud-vm-llm:env` tag, so one
`DescribeSecurityGroups` call finds them all, whether or not a stack exists.

### Read the control-plane group from the stack's resources, not the SSM parameter

The CLI has no SSM client, and the old group still exists after a recreate, so a
lookup by name or tag can return either one. `ListStackResources` returns the
physical id of the group the stack holds now (logical id prefix
`ControlPlaneSg`).

### Warn in two places

Before consent, the only certain case is a stack created from nothing while node
groups exist. An update can also replace the group (a CDK change that forces
replacement), which is only known afterwards, so the post-run check compares each
node's daemon-port sources with the current group and names only nodes that do
not admit it. A failed read prints a short warning and does not fail the
bootstrap, which has already succeeded.

### Warn rather than fix

Bootstrap could rewrite the node groups itself, but that splits ingress ownership
between the stack and the deploy Lambda. The deploy Lambda stays the only writer;
bootstrap names the redeploy that fixes each node.

### Redeploy without a CIDR keeps the CIDR, refreshes the rest

Previously ingress was reconciled only when a CIDR was sent, so the fix needed the
operator to restate an unchanged address. Now every deploy reconciles: with no CIDR,
the CIDRs the group already admits on the engine port are kept. This never widens a
shared node's ingress (the reason the CLI refused before), and makes `--overwrite`
alone enough for both `cloud deploy` and `fleet deploy`.

### A first deploy with no CIDR only when a gateway exists

A group admitting no client is useless, which is why a CIDR was required. With a
gateway deployed, the node is reachable through it, so the requirement is dropped
in that case. The CLI still defaults to the caller's public IP and sends no CIDR
only when detection fails; the Lambda checks for the gateway before allocating the
EIP, so a refusal creates nothing.

## Risks

- Deploys made before the control plane is updated still use the old Lambda, which
  ignores ingress when no CIDR is sent. The redeploy fix applies once the plane is
  bootstrapped at this version.
