# fleet-gateway Specification

## Purpose
One OpenAI-compatible endpoint in front of a fleet: a foreground process that
answers agent requests by choosing a node with the fleet's own selector, holds
each node's engine key, and wakes a node when nothing is serving what a request
asks for — so a machine running an agent needs nothing but a URL and one token.

## Requirements

### Requirement: The gateway command


`spinloop gateway` SHALL run in the foreground, the way `spinloop serve`
does, holding the fleet file it serves: `--fleet <path>` (with the `-f
<path>` short form) when given, otherwise `SPINLOOP_FLEET` when set, otherwise
`./fleet.yaml` in the working directory, and a missing file SHALL fail naming
the expected path, as the fleet commands do.


#### Scenario: The gateway starts and answers

- **WHEN** the user runs `spinloop gateway --listen :4000` in a directory
  holding a `fleet.yaml`
- **THEN** it prints the address to name in the fleet file's `gateway` section
  and serves requests until it is stopped

#### Scenario: An explicit fleet file is served

- **WHEN** the gateway is given a `--fleet` path
- **THEN** that file is the one it serves

#### Scenario: The environment names the file served

- **WHEN** the gateway is given no `--fleet` and `SPINLOOP_FLEET` names a file
- **THEN** that file is the one it serves

### Requirement: The gateway SHALL listen on an address


The gateway SHALL listen on an address given by `--listen`, defaulting to
port 4000 on all interfaces, and SHALL print the address to name in a fleet
file's `gateway` section when it starts. The gateway's own startup failures
SHALL be the fleet file's: a fleet file that does not parse, or that names a
token variable set nowhere, SHALL fail the gateway at startup naming the
problem, rather than listening and failing per request.


#### Scenario: A missing fleet file names itself

- **WHEN** the user runs `spinloop gateway` in a directory holding no
  `fleet.yaml` and passes no `--fleet`
- **THEN** it fails naming `./fleet.yaml`, and nothing listens

#### Scenario: A broken fleet file fails at startup

- **WHEN** the gateway's fleet file names a token variable that is set nowhere
- **THEN** the gateway fails at startup naming the node and the variable,
  rather than listening

### Requirement: Caller authentication


The gateway SHALL authenticate callers with one bearer token, on the same
terms the daemon's control API authenticates: the token MAY be supplied by a
file (`--api-token-file`), the environment (`SPINLOOP_API_TOKEN`), or the
command line (`--api-token`); giving more than one SHALL fail naming the
conflict. Requests without the correct token SHALL be rejected with `401`.


#### Scenario: A wrong token is rejected

- **WHEN** a request carries a missing or incorrect bearer token
- **THEN** the response is `401` and no node is contacted

#### Scenario: A tokenless non-loopback listen refuses to start

- **WHEN** the gateway would listen on a non-loopback address and no token is
  configured
- **THEN** startup fails saying a token is required for non-loopback exposure,
  naming every way one can be supplied

### Requirement: When no token is configured, the gateway


When no token is configured, the gateway SHALL refuse to listen on a
non-loopback address and SHALL say why, and listening on loopback without a
token SHALL be allowed. The caller's token authorises use of the gateway
only. It SHALL NOT be forwarded to a node's engine or control API: the
gateway reaches a node with the node's own credentials, resolved from the
fleet file the way every other fleet client does.


#### Scenario: A tokenless loopback is permitted

- **WHEN** the gateway listens on a loopback address with no token configured
- **THEN** it serves requests without authentication

#### Scenario: The caller's token stops at the gateway

- **WHEN** an authenticated request is routed to a node
- **THEN** the node is reached with the node's own credentials from the fleet
  file, and the caller's token is not sent to it

### Requirement: Listing the fleet's models


The gateway SHALL serve `GET /v1/models` returning, in the OpenAI list
shape, the union of the models a request can reach. For each node whose
state is `running`, the list SHALL carry the name it reports serving — the
served name when it reports one, otherwise the model id — and, where the
node reports one, the context size the node reports for that model.


#### Scenario: Running models are listed

- **WHEN** two nodes are running, one serving a model under an alias and one
  under its id, and a models request is made
- **THEN** the response lists the alias and the id, each once

#### Scenario: A running node's context size is listed

- **WHEN** a node is running, reporting a model and its context size, and a
  models request is made
- **THEN** the response lists that model with its context size

#### Scenario: A stopped node's wakeable model is listed

- **WHEN** a node is stopped, its own source describes a model, and waking is
  allowed for it, and a models request is made
- **THEN** the response lists the model the source describes, beside what the
  running nodes serve

### Requirement: For each node that is not


For each node that is not running and is a wake candidate — waking is
allowed for it (its own `wake` setting, or the fleet-wide one when it names
none) and it names a model to start with — the list SHALL additionally carry
that model, under the same served-name-first naming a wake would start it
with — a daemon node's own Spinloop source describes it, and a cloud node's
own stats reply carries it — with the context size the config it would start
with declares.


#### Scenario: A stopped node's wakeable model is listed with its context size

- **WHEN** a node is stopped, its own source describes a model and its
  context size, and waking is allowed for it, and a models request is made
- **THEN** the response lists that model with the context size the source
  declares

#### Scenario: A stopped node's model is not listed when wake is off

- **WHEN** a node is stopped and waking is not allowed for it, and a models
  request is made
- **THEN** the response lists only what the running nodes serve

#### Scenario: A deployed cloud environment's model is listed

- **WHEN** a cloud environment is stopped, its stats reply reports what its
  stored deploy config would serve, and waking is allowed for it, and a models
  request is made
- **THEN** the response lists that model beside what the running nodes serve

### Requirement: A running node


A running node SHALL contribute nothing but what it reports: a running
engine is never displaced, so its source's model is not a request the
gateway would answer from it — nor is its source's context size: the size a
running node reports is the size it is serving.


#### Scenario: A deployed cloud environment's model is listed with its context size

- **WHEN** a cloud environment is stopped, its stats reply reports what its
  stored deploy config would serve and the context size it declares, and
  waking is allowed for it, and a models request is made
- **THEN** the response lists that model with the context size the stored
  deploy config declares

#### Scenario: A stopped cloud environment's model is not listed

- **WHEN** a cloud environment is stopped and has nothing deployed, and a
  models request is made
- **THEN** the response does not list it: the gateway has nothing stored to
  start it with

#### Scenario: A running node's source adds no second model

- **WHEN** a running node reports one model and its source describes another,
  and a models request is made
- **THEN** the response lists only what the node reports

### Requirement: An undeployed cloud node environment — one


An undeployed cloud node environment — one whose stats read fails outright,
having no deploy config to read — and a node for which waking is not allowed
SHALL contribute nothing beyond what is running, and duplicates SHALL be
listed once. The model a node would be started with SHALL be resolved at
most once in a short window shared by all models requests, so a burst does
not re-read every node's source or re-fetch every cloud node's stats.


#### Scenario: A burst of models requests resolves each source once

- **WHEN** several models requests arrive within the window in which a node's
  source or a cloud node's status is resolved
- **THEN** each node's source or status is read once for the burst

#### Scenario: Nothing reachable lists nothing

- **WHEN** no node is running and nothing is wakeable — no stopped node
  describes a model, or waking is not allowed for any of them — and a models
  request is made
- **THEN** the response is an empty list, not an error

### Requirement: Routing a request to a node


The gateway SHALL serve `POST /v1/chat/completions` and `POST
/v1/completions` by choosing a node and reverse-proxying the request to that
node's engine. The choice SHALL be the fleet's own selection: every node's
state is considered, a node matches when what it reports serving — its model
id or its served name — equals the model the request names, and matching
nodes are ranked by the fleet file's activity preference, ties broken by
fleet-file order.


#### Scenario: A request goes to the node serving its model

- **WHEN** one node is running the model a request names and another is
  running a different model
- **THEN** the request is proxied to the first node and the engine's reply
  reaches the caller unmodified

#### Scenario: The engine key is swapped, not the caller's token

- **WHEN** a request is routed to a node whose engine is gated, and the node's
  fleet entry names the key
- **THEN** the engine receives the key's value as its authorisation, and the
  caller's token is not sent to the engine

### Requirement: A request naming


A request naming no model SHALL be refused saying so, not routed at a guess.
A node whose daemon reports the engine not ready SHALL NOT be selected: the
state turns running when the engine's process exists, which is before the
weights are fetched and loaded, and during that window nothing is listening
on the engine's port. A node whose daemon reports no readiness at all SHALL
NOT be disqualified: the absence of a reading is not evidence of
not-readiness.


#### Scenario: Each cloud node is reached with its own plane key

- **WHEN** the gateway serves two cloud nodes the control plane holds different
  keys for, and the fleet file's `apiKeyEnv` holds a third value
- **THEN** a request routed to either node reaches its engine with that node's
  own plane key

#### Scenario: A streamed reply passes through

- **WHEN** a streamed completion is requested and the chosen engine streams its
  reply
- **THEN** the caller receives the stream as the engine sent it

### Requirement: When nothing is serving the model the


When nothing is serving the model the request names, a node already running
it whose engine has not answered yet SHALL be waited for rather than passed
over: it is loading the weights the request needs, so it serves sooner than
anything a wake would start from cold, and waking a second node would leave
two engines up for one request.


#### Scenario: An engine error is the caller's error

- **WHEN** the chosen engine refuses the request
- **THEN** the engine's refusal reaches the caller and no other node is tried

#### Scenario: A request naming no model is refused

- **WHEN** a completion request carries no model
- **THEN** it is refused saying the request names no model, and no node is
  contacted

### Requirement: The wait SHALL be bounded by the


The wait SHALL be bounded by the wake timeout, SHALL name the node it holds
the request for, and a node that does not answer in time SHALL fail the
request naming it, leaving its engine running. Waiting is not waking: a
fleet whose wake is off SHALL still hold a request for a node already
loading the model it named, since no engine is being started.


#### Scenario: A loopback-bound engine is not selected

- **WHEN** the only node serving the wanted model reports its engine bound to
  loopback and names no engine override, and the node is not reached over
  loopback
- **THEN** the request fails saying the engine answers only on that machine,
  naming the bind and the override as the fixes

### Requirement: The request's body SHALL reach the chosen


The request's body SHALL reach the chosen engine unmodified, and the
engine's reply SHALL reach the caller unmodified, including a streamed
reply, which the gateway SHALL pass through without holding it back.


#### Scenario: A not-ready engine is not selected

- **WHEN** the only node running the model a request names reports its engine
  not ready, and the fleet's wake is off
- **THEN** the request fails naming that node marked not ready, and nothing is
  started

### Requirement: The gateway SHALL replace


The gateway SHALL replace the caller's authorisation with the engine key it
holds for that node — resolved the way every other fleet client resolves it:
for a cloud node, the key the control plane holds for that node, and for a
daemon node, the value its fleet entry names — and SHALL send no
authorisation at all to an engine that needs none. The gateway SHALL NOT
retry a failed request at another node: the reply the chosen engine gives is
the reply the caller gets.


#### Scenario: A request waits for an engine that is still starting

- **WHEN** no node is serving the model a request names, one node is running
  it but its engine has not answered yet, and no other node is running it
- **THEN** the request is held for that node and answered when its engine
  answers, and no other node is started

### Requirement: The engine's address SHALL be resolved the


The engine's address SHALL be resolved the way routing resolves it: the
node's declared engine override as given, otherwise the node's host with the
port and path the engine reports.


#### Scenario: A still-starting engine that does not answer fails the request

- **WHEN** a node is running the model a request names, its engine has not
  answered yet, and it does not answer within the wake timeout
- **THEN** the request fails saying so, naming the node, and the engine is left
  running

### Requirement: Where a node reports its engine's host


Where a node reports its engine's host — a cloud node environment, whose
control plane publishes the instance's address and which the fleet file
names by environment alone — that reported host SHALL be used in place of
the node's host, so the request reaches the instance rather than an address
the fleet file never held.


#### Scenario: Wake off still waits for an engine already starting

- **WHEN** the fleet file declares the wake policy off and the only node
  running the model a request names has not answered its engine yet
- **THEN** the request is held for that node and answered when the engine
  answers, since waiting starts nothing

### Requirement: A node that reports its engine bound


A node that reports its engine bound to loopback, without an override taking
responsibility for reachability, SHALL NOT be selected: it answers only on
its own machine, and where no other node serves the wanted model the request
SHALL fail saying so and naming the fix.


#### Scenario: A burst of requests does not fan out per request

- **WHEN** several requests arrive within a couple of seconds of each other
- **THEN** the fleet is queried once for the burst, and the requests are
  answered from that reading

### Requirement: The gateway SHALL reuse node state it


The gateway SHALL reuse node state it has recently read — a reading taken
within the last couple of seconds — rather than query every node on every
request, so a burst of requests does not pay a fan-out each. The freshness
of the reading SHALL NOT matter to the choice: the same fleet in the same
state chooses the same node. Each routed request SHALL be logged as one line
when it completes — model, node, request and reply bytes, stream flag, status
and timings — and SHALL log no request body.


#### Scenario: A routed request leaves one log line

- **WHEN** a request is routed and answered
- **THEN** the gateway's log gains one line naming the model, the node, the
  request's size and the reply's size in bytes, whether it asked to stream,
  and the status the caller received, and carries no part of the request
  body

#### Scenario: A streamed request shows its first byte

- **WHEN** a routed request asks for a streamed reply
- **THEN** its log line marks it as streaming, and reports when the caller's
  first byte arrived beside the total time the gateway held the request

#### Scenario: An engine that fails to answer leaves the same one line

- **WHEN** a routed request's engine fails to answer
- **THEN** the gateway's log gains one line whose outcome is the failure —
  the status the caller received and the error — and no second line

### Requirement: Waking a node for a request


When no running node serves the model a request names, and waking is allowed
for at least one candidate, the gateway SHALL start an engine on a node that
is not running one, and SHALL hold the request until the engine answers.
Waking is allowed for a node when its own `wake` setting says so, or, when
it names none, the fleet file's wake policy does.


#### Scenario: A cold request wakes a node and is served

- **WHEN** no node is running the model a request names, one node's Spinloop
  source describes it, and waking is allowed for it
- **THEN** that node is started with its own config, gated with the key its
  fleet entry names, and the request is answered once the engine answers

#### Scenario: A cold request wakes a deployed cloud node

- **WHEN** no node is running the model a request names, one cloud node's
  stats reply reports it is deployed to serve it, and waking is allowed for
  it
- **THEN** that node's instance is started, its own stored deploy
  config decides what it serves, and the request is answered once its engine
  answers

### Requirement: The behaviour described here SHALL apply

The behaviour described here SHALL apply.

#### Scenario: An undeployed cloud node is not a wake candidate

- **WHEN** the only node whose name could match a request is a cloud node
  naming a node the plane's inventory does not carry
- **THEN** it is not started, and the failure says nothing is deployed to
  serve the model, naming the deployment path

#### Scenario: An existing node is a candidate though a read failed

- **WHEN** a cloud node's node is in the plane's inventory as deployed to
  serve the model a request names, but its stats read failed because the caller's
  credentials were rejected on that call
- **THEN** the node is still considered a candidate, and the failure the caller
  sees is the rejected credential rather than "nothing is deployed to serve it"
  A node is a wake candidate when it
is not running, waking is allowed for it, and it names a model to start
with, matching the one the request asks for: - A daemon node names one
through the Spinloop source it names — its `file` field, a registered alias
named after it, or a same-named directory beside the fleet file, resolved
the way `spinloop fleet start` resolves it — describing a config whose model
or served name is the one the request asks for. - A cloud node names one
through its own stats reply, which reads the node's stored deploy config
directly and so carries its model id whether the node is running or stopped
— unlike its status reply, which only relays the deploy config while
running, and unlike the stats reply itself, which carries no served name.

### Requirement: Whether such a node


Whether such a node exists at all SHALL be settled by the plane's inventory
of deployed nodes rather than inferred from that read failing: a cloud node
whose node the plane does not hold names nothing and is not a candidate, and
a node whose node the plane does hold stays a candidate even when a
particular read of it fails for an unrelated reason.


#### Scenario: The request is held while the engine loads

- **WHEN** the woken node reports running while its engine is still loading
- **THEN** the request waits, and is answered when the engine answers, rather
  than failing against an endpoint that refuses connections

### Requirement: A node is started with what it


A node is started with what it names, never with a config invented for the
request: a daemon node is started with the Spinloop source's config; a cloud
node node is started as it is — its stored deploy config decides what it
serves, and the gateway pushes it nothing new. Candidates whose stored
config already names the model SHALL be tried first, since they have the
weights, and the rest in fleet-file order.


#### Scenario: A wake that does not finish in time fails the request

- **WHEN** a woken node's engine does not answer within the wake timeout
- **THEN** the request fails saying so, naming the node, and the engine is left
  running

### Requirement: A node that refuses the start —


A node that refuses the start — a runner or model it cannot serve — SHALL
NOT fail the request while other candidates remain. A daemon engine started
this way SHALL be gated with the key the node's fleet entry names, supplied
by the gateway: the gateway is the client that starts the engine, so the key
the client sets is the key the engine takes.


#### Scenario: Concurrent cold requests share one wake

- **WHEN** two requests arrive at once for a model nothing is serving, and one
  node's source describes it
- **THEN** that node is started once, and both requests are answered from the
  same engine

### Requirement: The behaviour described here SHALL apply. A cloud


The behaviour described here SHALL apply. A cloud node node's engine is
gated by its own key, resolved the same way a request already routed to it
resolves one; the gateway does not change it.


#### Scenario: Concurrent cold requests share one cloud node wake

- **WHEN** two requests arrive at once for a model nothing is serving, and one
  cloud node's stats reply reports it is deployed to serve it
- **THEN** that node's instance is started once, not once per request,
  and both requests are answered once its engine answers

### Requirement: The wait


The wait SHALL be bounded by a wake timeout, defaulting to five minutes and
overridable by `--wake-timeout`; exceeding it SHALL fail the request saying
the engine did not answer in time, and the started engine SHALL be left
running rather than stopped, so a slow load — or, for a cloud node, a slow
boot — is not thrown away.


#### Scenario: A woken engine takes the gateway's key

- **WHEN** the gateway starts an engine on a daemon node whose fleet entry
  names an engine key
- **THEN** the engine is gated with that value, the gateway's requests to it
  carry it, and no reply to any caller contains it

### Requirement: When several requests ask for a model


When several requests ask for a model nothing is serving at once, the
gateway SHALL start at most one engine per node and answer every request
from it: the first request's wait is the wait the rest join, regardless of
the node's kind.


#### Scenario: Wake refused by the fleet file

- **WHEN** waking is not allowed for any node that could serve the model a
  request names, and no node is serving it
- **THEN** nothing is started, and the request fails naming the node whose
  source describes the model and the command that would start it

### Requirement: A daemon node's own control API refuses


A daemon node's own control API refuses a second concurrent start on its
own, but a cloud node's control plane does not, so the gateway SHALL NOT
rely on that alone: two requests racing to wake the same node SHALL be
coalesced before either reaches the node, not just reconciled after one of
them answers. A node another request woke first SHALL be used the same way,
and only once its engine answers.


#### Scenario: A cloud node opted out is not woken though the fleet wakes

- **WHEN** the fleet file's wake policy is `on`, a stopped cloud node
  declares its own `wake: off`, and it is the only node that names the
  model a request asks for
- **THEN** it is not started, and the failure names it and says waking is
  disabled for that node

### Requirement: A request for a model nothing is


A request for a model nothing is serving, and for which waking is not
allowed on any node that names it, SHALL fail without starting anything,
naming the nodes and what they could serve, and the command that would start
one.


#### Scenario: Nothing can serve the model

- **WHEN** no node is running the model a request names, no node's Spinloop
  source describes it, and no cloud node is deployed with it
- **THEN** the request fails, naming each node and why it cannot serve the
  model, and nothing is started

### Requirement: A


A model no node is running and no node names — no daemon source describes it
and no cloud node is deployed with it — SHALL fail the same way regardless
of any wake setting: nothing to wake with, and the failure SHALL say so
rather than trying to start a node with nothing.


#### Scenario: A sourceless node is not woken

- **WHEN** the only node that could take a request names no Spinloop source
  that resolves
- **THEN** it is not started, and the failure names it and the ways a source
  could have been given

### Requirement: Request body limit



The gateway SHALL read a completion request's body in full or refuse it: a
body larger than the limit SHALL be answered `413` with a message naming the
limit in bytes and the `--max-request-bytes` flag, and SHALL NOT be parsed or
forwarded. The limit SHALL default to 64 MiB and SHALL be set by
`--max-request-bytes`, which SHALL be a positive number of bytes. The gateway
SHALL forward to an engine only a body it read in full, byte for byte.



#### Scenario: A body under the limit is routed

- **WHEN** a completion request whose body is just under the limit reaches the gateway
- **THEN** it is routed and its full body is forwarded to the engine

#### Scenario: A body over the limit is refused with 413

- **WHEN** a completion request whose body is larger than the limit reaches the gateway
- **THEN** the gateway answers `413` naming the limit and `--max-request-bytes`, not `400`, and no engine receives anything

#### Scenario: The limit is set by a flag

- **WHEN** the gateway is started with `--max-request-bytes 2097152`
- **THEN** a 1.5 MiB body is routed and a 3 MiB body is answered `413` naming 2097152

#### Scenario: A non-positive limit fails at startup

- **WHEN** the gateway is started with `--max-request-bytes 0`
- **THEN** it fails at startup naming the flag, and nothing listens

### Requirement: Paths the gateway does not serve



A path other than `/v1/models`, `/v1/chat/completions`, `/v1/completions`, and
the gateway's own health path SHALL be answered with `404` naming the paths the
gateway serves. The health path SHALL answer that the gateway is up and report
the gateway's build-time version string, without contacting any node, so an
operator can tell the gateway down from the fleet down and can answer "is this
gateway on the release I expect?" without SSH access.



#### Scenario: An unknown path is named as such

- **WHEN** a request is made to a path the gateway does not serve
- **THEN** the response is `404` and names the paths it does serve

#### Scenario: The health path does not touch the fleet

- **WHEN** the health path is requested and every node is unreachable
- **THEN** it still answers that the gateway is up

#### Scenario: The health path reports the version

- **WHEN** the health path is requested
- **THEN** the response carries the gateway's build-time version string alongside that the gateway is up

### Requirement: Showing a non-deployed gateway

When no gateway stack is deployed, `spinloop gateway show` SHALL read the
fleet file's gateway section — `--fleet <path>` or `SPINLOOP_FLEET`, default
`./fleet.yaml` — and
probe the gateway it names: the gateway's own `/health`, reached with the
token the section names (resolved the way a caller's token is resolved
elsewhere, and never printed). The command SHALL print the gateway's address
and the version the gateway reported. AWS credentials are not required for
this path.

#### Scenario: Show prints the address and the version

- **WHEN** the user runs `spinloop gateway show` and no gateway stack is deployed
- **THEN** the output names the gateway's address and the version the gateway's health path reported

#### Scenario: An unreachable gateway still prints the address

- **WHEN** the gateway named by the fleet file does not answer its health path
- **THEN** the output still names the gateway's address, the version line is omitted, and the reason is noted to stderr

#### Scenario: No gateway section fails naming the fix

- **WHEN** the user runs `spinloop gateway show`, no gateway stack is deployed, and the fleet file names no gateway section
- **THEN** the command fails naming the fleet file and the gateway section to add

#### Scenario: The environment names the fleet file shown

- **WHEN** the user runs `spinloop gateway show` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file with no gateway section
- **THEN** the failure names the variable's file and the section to add

### Requirement: Serving the fleet's topology


The gateway SHALL serve the fleet's topology over a read endpoint, behind
the same caller authentication as everything else it serves: a caller with
the token gets it, a caller without does not, exactly as on its other paths.


#### Scenario: A caller with the token reads the topology

- **WHEN** a caller sends the gateway's token to the topology endpoint
- **THEN** it gets every node with its tags, state, and serving facts, and
  the file's wake policy and ranking

#### Scenario: A caller without the token is refused

- **WHEN** a caller sends no token, or the wrong one, to the topology
  endpoint
- **THEN** it is refused the way the gateway's other paths refuse it

### Requirement: The reply SHALL describe each node of


The reply SHALL describe each node of the fleet the gateway holds: its name,
its kind, its tags as the fleet file declares them, its state, and its
serving facts — the model it serves when it is running, the name it serves
that model under where it reports one, whether its engine has answered, and
when it was last active.


#### Scenario: A stopped node reports what it would start

- **WHEN** a node is not running, names a model to start with, and waking is
  allowed for it
- **THEN** the topology names that model as what a request would start the
  node with

#### Scenario: A stopped, deployed cloud node reports what it would start

- **WHEN** a cloud node is stopped, its stats reply reports its stored
  deploy config, and waking is allowed for it
- **THEN** the topology names that config's model as what a request would
  start it with, the same way a daemon node's is named

### Requirement: For a node that is not running


For a node that is not running, the reply SHALL name the model a request
would start it with, where the node names one — a daemon node's own source,
or a cloud node's own stats reply — and waking is allowed for it (its own
`wake` setting, or the fleet's when it names none); a node that names no
such model, or for which waking is not allowed, SHALL report none. A node
that does not answer SHALL be reported as such in the fleet's order, not
fail the whole reply.


#### Scenario: A dead node does not sink the reply

- **WHEN** one of the fleet's nodes does not answer and a caller reads the
  topology
- **THEN** that node is reported as not answering, in the fleet's order, and
  the rest of the fleet is reported as usual

### Requirement: The reply SHALL carry the fleet file's


The reply SHALL carry the fleet file's fleet-level settings the way the file
declares them: whether the fleet wakes and how it ranks, each absent where
the file declares it not. The gateway's fleet file remains the single source
of truth for the topology: the reply is what the file says and what the
nodes report, and the gateway holds no copy of either beyond what it already
holds.


#### Scenario: Absent settings are absent

- **WHEN** the fleet file declares no preference
- **THEN** the topology names no ranking, rather than one the file never
  declared

### Requirement: Refreshing a cloud node's engine key



The gateway SHALL keep each cloud node's engine key, as read from the control
plane, in memory for the life of the process and never write it to disk. When a
cloud node's engine answers a request with `401` and the key sent came from the
plane, the gateway SHALL read the key from the plane again and, if it differs,
send the same request once more to the same node with the new key. This is not
a retry at another node.



#### Scenario: A key changed since it was read is picked up

- **WHEN** a cloud node is redeployed with a new key after the gateway read its
  old one, and a request is then routed to it
- **THEN** the engine's first `401` leads the gateway to read the new key and
  send the request again, and the caller receives the engine's answer to that
  second attempt

#### Scenario: An unchanged key is not retried

- **WHEN** a cloud node's engine answers `401` and reading the key from the
  plane again returns the same key
- **THEN** the engine's `401` reaches the caller unchanged, and the request is
  not sent again

#### Scenario: At most one resend per request

- **WHEN** a request is resent with a newly read key and the engine answers
  `401` again
- **THEN** that `401` reaches the caller, and the request is not sent a third
  time

#### Scenario: A fallback key is not refreshed

- **WHEN** a cloud node's key came from the fleet file's references because
  the plane could not be read, and its engine answers `401`
- **THEN** the `401` reaches the caller unchanged

#### Scenario: Deployment order does not matter

- **WHEN** the gateway is started before its cloud nodes are deployed, and the
  nodes are then deployed each with its own generated key
- **THEN** requests routed to each node are answered, without restarting the
  gateway or changing its environment

### Requirement: A cloud node needs no key reference at gateway startup



The gateway SHALL NOT fail at startup because a cloud node, and the fleet file,
name no engine key reference: the key comes from the control plane. A key
reference that is named but set nowhere SHALL still fail startup naming the node
and the variable.



#### Scenario: A cloud fleet with no key references starts

- **WHEN** the gateway's fleet file lists cloud nodes and declares no
  `apiKeyEnv`, and no cloud node names an `engineTokenEnv`
- **THEN** the gateway starts and listens

#### Scenario: A named but unset reference still fails startup

- **WHEN** the gateway's fleet file declares an `apiKeyEnv` that is set nowhere
  and lists a cloud node naming no `engineTokenEnv`
- **THEN** the gateway fails at startup naming the variable, rather than
  listening

### Requirement: `spinloop gateway logs` signposts to the command that reads them



`spinloop gateway logs` SHALL NOT stream logs itself: the gateway's logs are
read by `spinloop logs --node gateway`. Running it SHALL fail, naming
`spinloop logs --node gateway` as the command that reads the fleet's gateway
logs, and naming the fleet file in play — the `--fleet` value given to it when
one is given, `SPINLOOP_FLEET` where the flag was absent, otherwise the working
directory's default `fleet.yaml` — so the
command it names can be run verbatim.



#### Scenario: The signpost names the command and the fleet file

- **WHEN** the operator runs `spinloop gateway logs` in a directory holding a
  `fleet.yaml`
- **THEN** it fails naming `spinloop logs --node gateway` as the command that
  reads the gateway's logs, with the working directory's `fleet.yaml` as the
  fleet in play

#### Scenario: An explicit fleet file is named in the signpost

- **WHEN** the operator runs `spinloop gateway logs --fleet ./cluster.yaml`
- **THEN** the command it is pointed at names `--fleet ./cluster.yaml`

#### Scenario: The environment's file is named in the signpost

- **WHEN** the operator runs `spinloop gateway logs` with no `--fleet` and
  `SPINLOOP_FLEET` naming a file
- **THEN** the command it is pointed at names that file as the fleet in play

### Requirement: A refused completion leaves one log line

The gateway SHALL log every completion request it refuses — one line,
written as the refusal is answered, beside the routed line — naming the
status and the reason of the refusal and whatever of the request it parsed
before refusing, and it SHALL log no part of the request body.

#### Scenario: A refused request leaves one line naming its reason

- **WHEN** a completion is refused without being routed — too large, naming
  no model, malformed, or nothing in the fleet serving or startable —
- **THEN** the gateway's log gains one line naming the status and the
  refusal, and carries no part of the request body

#### Scenario: A refusal that read the request describes it

- **WHEN** a completion whose body was read in full is refused for naming no
  model or for the fleet holding nothing to serve it
- **THEN** its line names the model where it parsed one, the request's size
  in bytes, and the status the caller received

### Requirement: A wake is accounted for

When a request starts an engine that was not running, the gateway SHALL
account the wake with one line naming the node, the model brought up, and
how long the wake took.

#### Scenario: A woken node's line names its wait

- **WHEN** a cold request wakes a node and is answered
- **THEN** the log gains a line naming the node, the model, and a wake
  duration greater than zero

### Requirement: The gateway announces its startup

The gateway SHALL log one line when it begins serving — naming its fleet
file, listen address, authentication mode, wake policy and body limit.

#### Scenario: Startup names the configuration being served

- **WHEN** the gateway begins listening
- **THEN** its log gains one line naming the fleet file, the address, the
  authentication mode, the wake policy and the body limit

### Requirement: A node's change of standing is marked

When consecutive fleet readings report a node in a different standing —
becoming unreachable or reachable, starting or stopping its engine, or
changing what it serves — the gateway SHALL mark it with one line naming
the node and both standings. The first reading of a fleet marks nothing,
and a stable fleet is never marked.

#### Scenario: A node losing its engine is marked

- **WHEN** a node reported running is reported idle by a later reading
- **THEN** the log gains one line naming the node and both standings

#### Scenario: A first reading marks nothing

- **WHEN** the gateway takes its first reading of a fleet
- **THEN** no change line is logged whatever the nodes' standings

#### Scenario: A stable fleet marks nothing

- **WHEN** consecutive readings report every node in the standing it held
- **THEN** no change line is logged
