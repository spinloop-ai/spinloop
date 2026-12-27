# Spec Delta: fleet-factory

## ADDED Requirements

### Requirement: A gateway outage degrades the run

Where the gateway does not answer — at startup or on a pass — and the stop
is not the operator's interrupt, the run SHALL continue rather than end: it
admits no new item while the gateway is down, and its running agents are
not stopped. It SHALL keep checking and resume admission by itself when the
gateway answers, and SHALL say out loud when it enters and leaves the
degraded state, naming the gateway.

#### Scenario: Startup against a silent gateway warns and waits

- **WHEN** the operator starts the command against a gateway that does not
  answer
- **THEN** the command logs a warning naming the gateway and what the check
  answered, still prints its banner and serves the work list API, works no
  item while the gateway stays silent, and begins admitting once it
  answers

#### Scenario: A blip pauses admission and recovers

- **WHEN** the gateway stops answering for a few passes and then answers
  again
- **THEN** the run admits nothing while it is down, admits backlog items
  again once it answers, and the command never exits

#### Scenario: In-flight agents ride out the outage

- **WHEN** the gateway stops answering while items are in flight
- **THEN** their agents keep running untouched, and no item is stopped for
  the outage

#### Scenario: The outage is visible

- **WHEN** the run is in the degraded state
- **THEN** the run's log carries the gateway's name and what the check
  answered, and the work list API's `/health` says the gateway is down and
  since when, beside its own being up

#### Scenario: A worked backlog survives a gateway restart

- **WHEN** the gateway process is restarted while the run works a backlog
- **THEN** the run waits out the restart, admits nothing during it, and
  works the backlog on without the operator doing anything

### Requirement: The run's patience with an outage is bounded by the operator

Where the operator declares no patience, the run SHALL wait for the gateway
as long as it takes. Where a declared patience — the `--gateway-patience`
flag over factory.yaml's `gateway-patience` — is outlasted by an outage,
the run SHALL end the way a clean interrupt does, naming the gateway and
its silence, and the command SHALL exit non-zero.

#### Scenario: No patience, no end

- **WHEN** the operator sets no patience and the gateway is down longer
  than any bound
- **THEN** the run waits, degraded, and does not end

#### Scenario: Patience outlasted ends the run

- **WHEN** the run declares a patience and the gateway stays silent past
  it
- **THEN** the run ends naming the gateway and the duration of its silence,
  its agents are stopped, their items are back in the backlog, and the
  command exits non-zero

#### Scenario: Patience also bounds a startup outage

- **WHEN** the gateway never answers from startup and the run declares a
  patience that the silence outlasts
- **THEN** the run ends naming the gateway and the duration of its silence,
  works no item, and the command exits non-zero

#### Scenario: The flag outranks the file

- **WHEN** factory.yaml sets a patience and the flag names another
- **THEN** the flag's patience is the run's

### Requirement: An item that ends in error while the gateway is down returns to the backlog

Where an item's agent ends in error while the run is in the degraded state,
the item SHALL return to the backlog rather than be recorded failed: the
outage is the environment's fault, not the item's. The return SHALL be
noted in the item's log naming the gateway outage, and the item SHALL be
eligible for admission the way any backlog item is once the gateway
answers again. An item whose agent ends in error while the gateway is
answering SHALL be recorded failed exactly as before.

#### Scenario: A gateway-blamed failure is not the item's

- **WHEN** the gateway is down and an in-flight item's agent ends in error
- **THEN** the item shows backlog, not failed, its log notes the gateway
  outage, and the recovered run works it again by itself

#### Scenario: A workflow step dies in the outage and keeps its progress

- **WHEN** a workflow item's step's agent ends in error while the gateway
  is down
- **THEN** the item is back in the backlog at that step, its completed
  steps stand done, and the recovered run resumes it at the step it died on

#### Scenario: An ordinary failure still stands failed

- **WHEN** an item's agent ends in error while the gateway answers its
  health check
- **THEN** the item is recorded failed with its reason, as always

## MODIFIED Requirements

### Requirement: It SHALL authenticate to the gateway with

It SHALL authenticate to the gateway with a bearer token resolved the way
the fleet file's gateway section resolves one: a flag naming the environment
variable, defaulting to `OPENAI_API_KEY` — the section's own variable where
the gateway comes from the file and the flag was not given — and, where the
gateway comes from the file, the value read from the process environment
first, then the `.env` beside the fleet file.

#### Scenario: An unreachable gateway stops the command

- **WHEN** the operator runs the command naming a gateway that does not
  answer, or that refuses its token
- **THEN** the command logs a warning naming the gateway and what went
  wrong, works no item until the gateway answers, and ends only where the
  declared patience is outlasted or the operator interrupts

### Requirement: A

A gateway it cannot reach, or will not authenticate it to, SHALL leave the
command running degraded with a warning naming the gateway, unless the
declared patience is outlasted — then the command stops with a message
naming the gateway. The command SHALL take a `--create-item-dirs` flag,
defaulting to false: where it is set, the factory creates an item's missing
directory before launching its agent; where it is not, a missing directory
fails the item.

#### Scenario: A non-loopback API without a token refuses

- **WHEN** the operator runs the command with a non-loopback listen address,
  and no API token set
- **THEN** the command fails before it works an item, naming the token

## REMOVED Requirements

### Requirement: A gateway that stops answering ends the run

**Reason**: Any transient gateway blip — a restart, a network hiccup, a
scale-to-zero cold start — ended the run and left every mid-blip failure
standing failed, so a long-running backlog needed an operator to notice and
restart it. The run now degrades instead: it waits out the outage and
recovers by itself, under "A gateway outage degrades the run".

**Migration**: Behaviour under the removed requirement is replaced by
"A gateway outage degrades the run", "The run's patience with an outage is
bounded by the operator", and "An item that ends in error while the gateway
is down returns to the backlog". An operator who wants the old boundless
exit sets `--gateway-patience` short enough to stand for "give up quickly".
The clean-end mechanics the removed requirement invoked — agents stopped,
items back in the backlog — stand unchanged for a patience expiry and for
the operator's interrupt.
