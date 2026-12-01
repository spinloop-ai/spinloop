# Cloud Endpoint Specification

## Purpose

Define how a cloud inference endpoint is discovered, controlled and told
what to serve from a Spinloop: the `spinloop cloud` command group.

## Requirements

### Requirement: Cloud command group



The system SHALL provide a `cloud` command group with the subcommands
`bootstrap`, `bake`, `auth`, `start`, `stop`, `restart`, `deploy`, `ls`, and
`keep`.



#### Scenario: Starting the endpoint

- **WHEN** the user runs `spinloop cloud start` and the endpoint reports ready
- **THEN** the base URL and API key are printed as `export` lines

#### Scenario: Starting warns when the network is not admitted

- **WHEN** the user runs `spinloop cloud start` and the endpoint reports ready
  but the TCP probe to the inference port fails
- **THEN** a warning is printed to stderr with a remediation command, and the
  command still exits 0

#### Scenario: Starting with a keep flag

- **WHEN** the user runs `spinloop cloud start --keep 4h` and the endpoint reports ready
- **THEN** the base URL and API key are printed as `export` lines, and the
  instance retention deadline is set to 4 hours from now

#### Scenario: Waiting through a cold start

- **WHEN** the endpoint reports that it is still starting
- **THEN** the command waits and retries until it is ready or the timeout
  passes, rather than failing on the first attempt

### Requirement: `start`, `stop`, `restart` and `deploy` each take


`start`, `stop`, `restart` and `deploy` each take an optional Spinloop path:
`start` SHALL boot the endpoint and block until it is serving, then perform
a quick TCP probe of the inference endpoint — if the probe fails, a warning
is printed to stderr explaining the network mismatch (see the Cloud Start
Probe specification) — and finally print the base URL and API key as shell
exports;


#### Scenario: Restarting the endpoint

- **WHEN** the user runs `spinloop cloud restart` for a running environment and
  the endpoint reports ready again
- **THEN** the instance was stopped and re-woken without being terminated, the
  command blocked until the model was serving again, and the environment's
  address is the one its configuration records

#### Scenario: Forcing a restart skips the engine stop

- **WHEN** the user runs `spinloop cloud restart --force` (or `-F`)
- **THEN** the instance is stopped without the engine being asked to shut down
  first, and the command then blocks until the model is serving again

#### Scenario: Restarting a stopped endpoint starts it

- **WHEN** the user runs `spinloop cloud restart` for an environment whose instance is already stopped
- **THEN** the instance is re-woken rather than replaced, and the command blocks
  until the model is serving again, as with a plain start

#### Scenario: A failed re-wake says how to recover

- **WHEN** the stop half of a restart has taken effect but the wake fails
- **THEN** the command fails saying the instance is stopped and that
  `spinloop cloud start` will bring it back
  `start` SHALL also accept a `--keep DURATION` flag that sets the
instance retention deadline to `now + DURATION`, preventing the idle sweep
from terminating it before that time (see the Cloud Keep specification);
  `stop` SHALL stop it immediately rather than waiting for its idle timer;
  `restart` SHALL stop the endpoint in the manner of a pause — without
terminating it, so its boot disk, its weights and its stable address are
preserved — and SHALL immediately start it again, blocking until it is
serving and reporting progress as `start` does (see the Reporting a start in
progress specification);
  `restart` SHALL accept a `--force` flag with a `-F`
short form that, when set, performs the stop without first asking the engine
to shut down (see the Endpoint Lifecycle specification for forced stops);
  `keep` SHALL set the `Retain-Until` tag on the environment's instance for
the given duration, without starting or stopping the instance (see the Cloud
Keep specification);
  `deploy` SHALL set what the endpoint serves.

### Requirement: `ls` SHALL list the registered cloud environments



`ls` SHALL list the registered cloud environments (see the Cloud
Environments specification). `bootstrap` SHALL stand up the account-level
AWS control plane (once per account) by obtaining and driving the CDK
project, and takes its own flags rather than a Spinloop path (see the
Endpoint Provisioning specification). `bake` SHALL start an AMI bake for
each runner named, and takes runner names rather than a Spinloop path (see
the Endpoint Provisioning specification).



#### Scenario: Listing environments

- **WHEN** the user runs `spinloop cloud ls`
- **THEN** the registered environments are listed rather than any endpoint being
  contacted

#### Scenario: Setting a keep deadline

- **WHEN** the user runs `spinloop cloud keep 2h`
- **THEN** the instance retention tag is set and the deadline is reported

#### Scenario: Bootstrap is a recognised subcommand

- **WHEN** the user runs `spinloop cloud bootstrap`
- **THEN** the command is dispatched to the provisioning flow rather than
  reported as unknown

#### Scenario: Bake is a recognised subcommand

- **WHEN** the user runs `spinloop cloud bake llamacpp`
- **THEN** the command is dispatched to the bake flow rather than
  reported as unknown

### Requirement: `auth` SHALL store, report, and clear the



`auth` SHALL store, report, and clear the long-lived control-plane
credential, and takes its own flags rather than a Spinloop path (see the
Cloud Auth specification). An unrecognised subcommand SHALL fail naming the
accepted ones.



#### Scenario: Auth is a recognised subcommand

- **WHEN** the user runs `spinloop cloud auth`
- **THEN** the command is dispatched to the credential store, report, and clear
  flow rather than reported as unknown

#### Scenario: Unknown subcommand

- **WHEN** the user runs `spinloop cloud frobnicate`
- **THEN** the command fails listing the accepted subcommands, which include
  `bootstrap`, `bake`, `auth`, and `keep`

#### Scenario: The read verbs are not in the group

- **WHEN** the operator runs `spinloop cloud status`, `spinloop cloud
  metrics` or `spinloop cloud logs`
- **THEN** each fails naming the top-level verb that replaced it, and the
  group's help lists none of them

### Requirement: Reporting a start in progress



Because the endpoint blocks until the model is serving, `start` SHALL report
that it is waiting rather than appear to hang: it SHALL say what is
happening before the first attempt and repeat at intervals with the elapsed
time, and SHALL report how long it took once ready. Progress SHALL be
written to standard error and the resulting exports to standard output, so
the command's output can be evaluated directly while a person watching still
sees progress.



#### Scenario: A cold start is not silent

- **WHEN** the endpoint takes minutes to become ready
- **THEN** the command explains what it is waiting for and continues to report
  the elapsed time until it succeeds

#### Scenario: Waiting for capacity is not reported as booting

- **WHEN** the most recent reply reports no capacity in any zone and no newer
  attempt is in flight
- **THEN** the periodic progress line says it is waiting for capacity, not that
  the instance is still starting

### Requirement: The periodic progress line SHALL reflect the



The periodic progress line SHALL reflect the situation the start is actually
in so it does not misdescribe what is happening. When the most recent reply
reported that no capacity is available anywhere — so no instance is booting
— and no newer attempt is in flight, the line SHALL say it is waiting for
capacity rather than that the instance is starting.



#### Scenario: Booting is reported as starting

- **WHEN** the most recent reply reports the instance is booting, or no attempt
  has returned yet
- **THEN** the periodic progress line says it is still starting

### Requirement: Once a newer attempt has



Once a newer attempt has been issued and has not yet returned, that
no-capacity reply no longer describes the situation — a refusal comes back
within seconds of trying each zone, whereas a successful attempt holds its
request while the instance boots — so the line SHALL say it is starting.
Before any attempt has returned, the line SHALL also say it is starting.



#### Scenario: Booting after a capacity wait is not reported as waiting

- **WHEN** the most recent reply reported no capacity in any zone and the
  client has since issued another attempt that finds capacity and is booting
- **THEN** the periodic progress line says it is starting, not that it is still
  waiting for capacity

### Requirement: Each per-poll retry notice (reporting the



Each per-poll retry notice (reporting the state and the wait before the next
attempt) SHALL continue to be reported as it happens, independently of the
periodic line.



#### Scenario: Only the result is on standard output

- **WHEN** a start succeeds and its output is captured
- **THEN** standard output holds exactly the environment exports, with every
  progress line on standard error

### Requirement: Configurable start timeout




`start` SHALL wait for the endpoint up to an overall timeout that the user can
set, defaulting to 15 minutes when not given. The timeout SHALL be accepted as a
Go duration on a `--timeout` flag with a `-t` short alias, so a user may shorten
or lengthen the wait, e.g. `-t 5m`. When the timeout passes before the endpoint
is ready, `start` SHALL stop waiting and fail rather than block indefinitely.




#### Scenario: Shortening the wait

- **WHEN** the user runs `spinloop cloud start` with `-t 5m` (or `--timeout 5m`)
- **THEN** the command waits at most five minutes for the endpoint before
  giving up

#### Scenario: Default wait when unset

- **WHEN** the user runs `spinloop cloud start` without a timeout flag
- **THEN** the command waits up to fifteen minutes

### Requirement: Authenticated control requests



Requests to the control URLs SHALL be signed with the caller's own AWS
credentials, resolved in this order: explicit AWS environment credentials or
an explicit profile selection, then a stored control-plane credential for
the target region (see the Cloud Auth specification), then the remaining
standard credential sources — shared config files, SSO sessions, and
instance metadata.



#### Scenario: A request carrying a body is signed over it

- **WHEN** `spinloop cloud deploy` sends a configuration
- **THEN** the request is signed including the body's hash, not as an empty
  payload

### Requirement: The order applies to every signed control



The order applies to every signed control request, including the requests
the fleet issues on a cloud environment's behalf, which sign through the
same client as the `cloud` subcommands. Requests SHALL carry the hash of the
request body so that a request with a payload is signed over that payload.



#### Scenario: Credentials are missing

- **WHEN** no AWS credentials can be resolved
- **THEN** the command fails saying how to configure them

### Requirement: The behaviour described here SHALL apply



The behaviour described here SHALL apply. The only credentials Spinloop
stores of its own are the stored control-plane credentials, held in the OS
keystore (or, where no keystore exists, an owner-only file under the user's
config directory) and created or removed by `spinloop cloud auth` (see the
Cloud Auth specification).



#### Scenario: Credentials are expired

- **WHEN** `spinloop cloud status` runs with expired or invalid AWS credentials
  and the control endpoint rejects the signed request
- **THEN** the command fails with a non-zero exit and a message saying to
  refresh the AWS credentials, rather than printing a blank state

### Requirement: Every control subcommand — `start`, `stop`, `status`



Every control subcommand — `start`, `stop`, `status`, `deploy`, and
`metrics` — SHALL treat a non-success reply from the control endpoint as a
failure: it SHALL return an error and a non-zero exit, and SHALL NOT print
an empty or partial result as though the call succeeded. A rejected request
SHALL be reported with an actionable cause.



#### Scenario: The endpoint rejects a control request

- **WHEN** any control subcommand receives a non-success HTTP reply from the
  control endpoint
- **THEN** the command reports the failure with its status and cause, and does
  not present the empty reply as a successful result

### Requirement: When the request



When the request is rejected because the caller's AWS credentials are
expired or invalid, the command SHALL say to refresh them (env credentials,
a profile, or an SSO session; `spinloop cloud auth --store` where a stored
credential was in use), distinct from the case where the credentials are
resolvable but may lack permission to invoke the endpoint.



#### Scenario: The stored credential signs when the ambient chain has none

- **WHEN** a control-plane credential is stored for the region, no AWS
  environment credential or profile is set, and no other standard-chain source
  is available
- **THEN** the control request is signed with the stored credential

### Requirement: Deploying what the endpoint serves

`spinloop cloud deploy` SHALL derive the deployment from the Spinloop, its
preset, and its PARAMs: `PROVIDER` SHALL select the inference engine,
`MODEL` or the preset's or a PARAM's Hugging Face reference SHALL name the
weights as a repository and optional quantisation, `CONTEXT` or the preset's
or a PARAM's context size SHALL set the window, `ALIAS` SHALL set the name
the endpoint serves under (defaulting to the repository),

#### Scenario: A preset drives both serving and deploying

- **WHEN** a Spinloop with a preset is deployed
- **THEN** the engine's arguments are the preset's, minus the settings the
  endpoint sets itself

#### Scenario: PARAMs deploy the way a preset does

- **WHEN** a Spinloop with no preset states `PARAM hf = org/model:quant`,
  `PARAM ctx-size = 32768`, and other PARAMs, and is deployed
- **THEN** the deployment names the repository and quantisation from the PARAM,
  sets the window from the PARAM's context size, and carries the remaining
  PARAMs as the engine's arguments minus the settings the endpoint sets itself

#### Scenario: A PARAM overrides the preset in a deployment

- **WHEN** a Spinloop's preset section sets `temp = 0.7` and the Spinloop says
  `PARAM temp = 1.0`
- **THEN** the deployed engine's arguments carry the PARAM's value
  and the preset's and the PARAMs' remaining settings SHALL become the engine's arguments, a PARAM standing over the preset's values where both set the same flag.

### Requirement: Settings the endpoint owns —



Settings the endpoint owns — host, port, model location, API key, context
size, alias, and metrics — SHALL be dropped from the preset and the PARAMs
alike, so one preset can both serve locally and deploy unchanged. The
request SHALL describe only what to serve, never where the weights are
stored. A `--dry-run` SHALL print the derived deployment without sending it.



#### Scenario: The Spinloop overrides its preset

- **WHEN** the Spinloop states a `MODEL` and `CONTEXT` that differ from the
  preset's
- **THEN** the Spinloop's values are deployed

#### Scenario: A provider that is not a self-hosted engine

- **WHEN** a Spinloop naming a hosted provider is deployed
- **THEN** the command fails saying that only a self-hosted engine can be
  deployed

### Requirement: `deploy` SHALL additionally accept a `--api-key-env <VAR>`



`deploy` SHALL additionally accept a `--api-key-env <VAR>` flag naming the
environment variable that holds the API key to store for the environment.
The flag names a variable, never a literal, and the CLI resolves it from the
process environment before sending it to the control plane to be stored as
the environment's key (see the Environment Deployment specification for how
it is stored and rotated).



#### Scenario: A local model file

- **WHEN** a Spinloop naming a local model file is deployed
- **THEN** the command fails saying to name a repository instead, because the
  endpoint fetches its own weights

#### Scenario: Deploying creates and registers the environment

- **WHEN** a deployment succeeds against a bootstrapped account
- **THEN** the named environment is created and registered in the registry, and
  the report says whether the weights still have to be fetched before it can
  serve

### Requirement: When a key is supplied, the deploy



When a key is supplied, the deploy report SHALL say so without printing the
value. Deploy SHALL target a named environment: in addition to deriving what
to serve, it SHALL create and register that environment on the control plane
(its Elastic IP, instance configuration, per-environment API key and
ingress, and SSM state), as defined by the Environment Deployment
specification. Deploying SHALL NOT start the instance.



#### Scenario: Deploying is not starting

- **WHEN** a deployment succeeds
- **THEN** the environment is configured but not started, and the report says
  whether the weights still have to be fetched before it can serve

#### Scenario: Deploying with a supplied key

- **WHEN** `spinloop cloud deploy` is given `--api-key-env SHARED_KEY` and that
  variable is set
- **THEN** the key is sent to the control plane to be stored for the
  environment, and the report says a key was applied without printing the value

### Requirement: Deploying resolves environment references



When `spinloop cloud deploy` or a node wake derives a deployment from a
Spinloop, every value taken from the preset and from the `PARAM`
instructions SHALL have its environment references resolved (see the
Spinloop Files specification's Environment references requirement) against
the process environment at derivation time, so the resolved value — not the
raw reference — is what reaches the stored deployment configuration and the
engine's command.



#### Scenario: A PARAM reference deploys resolved

- **WHEN** `HF_TAG` is set to `Q8_0` and a Spinloop states
  `PARAM hf = org/model:$HF_TAG`, and is deployed
- **THEN** the deployment names the repository `org/model` and quantisation
  `Q8_0`, and no `HF_TAG` text reaches the engine's arguments

#### Scenario: The Spinloop's own ENV feeds a value

- **WHEN** a Spinloop states `ENV SLOT=3` and `PARAM seed = ${SLOT}000`, and
  is deployed or a node is woken with it
- **THEN** the derivation has applied the Spinloop's environment first, and
  the deployment's engine arguments carry the resolved seed

#### Scenario: A preset reference deploys resolved

- **WHEN** `TEMP` is set to `1.0` and a preset entry states
  `temp = ${TEMP}`, and the Spinloop is deployed
- **THEN** the stored configuration's engine arguments carry `--temp 1.0`

### Requirement: Names derived from resolved values (the model



Names derived from resolved values (the model, its quantisation, the served
name) SHALL be taken from the resolved form. A malformed reference SHALL
fail the derivation naming the offending preset line or PARAM key, and
nothing SHALL be sent to the control plane. A value with no references SHALL
derive exactly as before.



#### Scenario: Dry run shows the resolved deployment

- **WHEN** `spinloop cloud deploy --dry-run` derives from values carrying
  references
- **THEN** the printed deployment shows every value resolved, and nothing is
  sent

#### Scenario: A malformed reference stops the deploy

- **WHEN** a value carrying a malformed reference reaches derivation
- **THEN** deploy fails naming the offending preset line or PARAM key, and
  nothing is registered or sent

### Requirement: An environment reports when it last did work



`spinloop status --node <name>` SHALL report how long it has been since the
endpoint's engine last did any work, alongside the instance state and health
it reports already. The figure SHALL come from the activity the on-instance
daemon tracks, not from a measurement the control plane makes itself — one
answer, derived on the box, however it is asked for.



#### Scenario: A running endpoint reports its last activity

- **WHEN** the user runs `spinloop status --node <name>` against a running endpoint
  whose engine has served work
- **THEN** the output reports how long ago that work happened, labelled "last
  active", beside the state and health lines

### Requirement: The figure SHALL be labelled "last active"



The figure SHALL be labelled "last active", matching the wording and
duration formatting used everywhere else this fact appears, so the same fact
reads the same way in every command. Collecting it SHALL NOT make `status`
slower than its health check already makes it: the daemon SHALL be asked in
parallel with the health check rather than after it. Nor SHALL it introduce
a side effect — `status` SHALL remain a read, and SHALL still perform no TCP
probe.



#### Scenario: Status stays a read

- **WHEN** the user runs `spinloop status --node <name>`
- **THEN** nothing is started, stopped or probed in order to obtain the
  last-active figure

### Requirement: An environment's status degrades when activity cannot be read



`spinloop status --node <name>` SHALL omit the last-active figure rather
than fail, report zero, or imply inactivity, whenever the figure cannot be
obtained. That covers an endpoint whose engine has not yet done any work, a
daemon that cannot be reached or answers unrecognisably, and an instance
that is not running — reaching the daemon needs a running box, so a stopped
or undeployed environment has nothing to report about its engine.



#### Scenario: A stopped instance reports no activity figure

- **WHEN** the user runs `spinloop status --node <name>` and the instance is stopped or
  undeployed
- **THEN** the output reports the state as it does today and shows no
  last-active figure

#### Scenario: An unreachable daemon does not spoil the report

- **WHEN** the endpoint is running but its daemon cannot be reached
- **THEN** the state and health lines are reported as they are today, no
  last-active figure is shown, and the command succeeds

### Requirement: A failure to read the activity SHALL



A failure to read the activity SHALL NOT affect the rest of the report: the
state and health lines SHALL be exactly what they are today, and the command
SHALL still succeed.



#### Scenario: An engine that has done nothing yet

- **WHEN** the endpoint is running and its daemon reports no last-active time
- **THEN** no last-active figure is shown, rather than one implying the engine
  has been quiet since it started

### Requirement: Nodes are selected by name on the resolved plane



The endpoint's control URLs SHALL come from the control plane the caller's
credentials and region resolve, read from its stack outputs, plus the
`SPINLOOP_CLOUD_*` overrides where those state values directly; they SHALL
NOT come from a stored configuration file. A resolved plane names a start
URL, a stop URL, and the other control endpoints, and a region. The
endpoint's own base URL SHALL NOT need to be held anywhere: the control
calls report the address themselves.



#### Scenario: The flag selects the node

- **WHEN** the user runs `spinloop cloud status --node qwen3.6-27b-prod`
- **THEN** the control URLs come from the resolved plane and the node is
  the one named, wherever it was deployed from

#### Scenario: A node the plane lacks is named as such

- **WHEN** a `cloud` subcommand runs with `--node missing` and the resolved
  plane holds no node `missing`
- **THEN** it fails saying the plane holds no such node, naming the
  account and region resolved and that `spinloop cloud deploy --node missing`
  creates it

### Requirement: A `cloud` subcommand SHALL select which node



A `cloud` subcommand SHALL select which node it acts on with its `--node
<name>` flag, and the flag SHALL be required: the value is a node name on
the resolved plane. A `--node` value naming a node the plane does not hold,
and which the variables do not configure, SHALL fail saying the plane holds
no such node and how to create it, naming the account and region resolved.



#### Scenario: No flag acts on nothing

- **WHEN** a `cloud` subcommand runs with no `--node` flag
- **THEN** it fails naming the flag and listing the plane's nodes, and
  contacts no node

#### Scenario: An explicit Spinloop does not select a node

- **WHEN** a `cloud` subcommand is given a Spinloop as its argument and no
  `--node` flag
- **THEN** the command fails naming `--node`, having applied the Spinloop's
  `ENV` instructions and adjacent `.env` to the process environment, rather than
  assuming a node for it

### Requirement: A subcommand given no `--node` SHALL fail



A subcommand given no `--node` SHALL fail naming the flag and listing the
plane's nodes, and SHALL act on nothing. There is no node a command falls
back to: several of these subcommands change the state of a cloud instance,
an instance nobody named is not one to start, stop or terminate, and on a
shared plane an assumed name could act on a colleague's deployment. The name
`default` is an ordinary node name, carrying no special meaning.



#### Scenario: No address needs to be held anywhere

- **WHEN** a `cloud` subcommand runs against a node whose address has
  changed since it was deployed, and nothing local names any address
- **THEN** the subcommand works, because the endpoint reports its own address in
  the replies to `start` and `status`

#### Scenario: An instance is never stopped without being named

- **WHEN** the user runs `spinloop cloud stop` with no `--node`, with a
  node named `default` deployed on the plane
- **THEN** nothing is stopped: the command fails naming the flag, and `default`
  is not assumed

### Requirement: The Spinloop a subcommand is given as



The Spinloop a subcommand is given as an argument SHALL NOT select a node;
it SHALL be read only for its `ENV` instructions and the `.env` file beside
it, which the command applies before any AWS or control-plane work (see the
Cloud Local Node specification). Node variables SHALL override individual
values, and the region SHALL fall back to the standard AWS region variables.
A plane that cannot be resolved SHALL fail naming where it looked.



#### Scenario: default is an ordinary name

- **WHEN** the user runs a `cloud` subcommand with `--node default` and the plane
  holds a node `default`
- **THEN** it acts on that node, exactly as it would for any other name
