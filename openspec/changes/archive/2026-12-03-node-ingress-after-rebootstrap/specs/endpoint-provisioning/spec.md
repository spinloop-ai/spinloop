# Spec Delta

## ADDED Requirements

### Requirement: Bootstrap warns of nodes the control plane cannot reach

Bootstrap SHALL read every node's security group by the node tag directly from
EC2, so the read works with no control plane deployed. When no control-plane
stack exists and a node's group does, the plan SHALL warn, before the
confirmation prompt, that the node will not start until redeployed. After a
successful bootstrap it SHALL warn the same way of each node whose group does
not admit the stack's current control-plane security group on the daemon
port.

#### Scenario: Recreating the control plane names existing nodes before consent

- **WHEN** bootstrap runs where no control-plane stack exists but a node's
  security group does
- **THEN** the plan names that node, says it will not start until redeployed,
  and gives its redeploy command, before anything is created

#### Scenario: A node left admitting an old control plane is named after bootstrap

- **WHEN** bootstrap completes and a node's security group admits a security
  group other than the control plane's current one on the daemon port
- **THEN** bootstrap names that node with its redeploy command, and names no
  node whose group admits the current one

#### Scenario: No warning when every node is reachable

- **WHEN** bootstrap completes and every node's group admits the control
  plane's current security group on the daemon port
- **THEN** no node-access warning is printed

### Requirement: The node-access warning gives the fix

The node-access warning SHALL give the redeploy command for every node it
names (`spinloop cloud deploy --node <name> --overwrite`) and the fleet form
(`spinloop fleet deploy --all --overwrite`). It SHALL be written to stderr,
with its heading in bold red only when stderr is a terminal. When reading the
nodes' or the control plane's security group fails after a bootstrap,
bootstrap SHALL print a shorter warning naming the failure and the redeploy
command, and SHALL NOT fail.

#### Scenario: A failed check still says what to do

- **WHEN** the node security groups cannot be read after a bootstrap
- **THEN** bootstrap succeeds and warns that it could not check, naming the
  failure and the redeploy command

#### Scenario: A redirected warning carries no escape codes

- **WHEN** bootstrap's stderr is not a terminal
- **THEN** the warning is plain text
