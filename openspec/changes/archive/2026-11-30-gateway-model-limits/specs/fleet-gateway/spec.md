# Spec Delta

## MODIFIED Requirements

### Requirement: Listing the fleet's models

The gateway SHALL serve `GET /v1/models` returning, in the OpenAI list shape,
the union of the models a request can reach. For each node whose state is
`running`, the list SHALL carry the name it reports serving — the served name
when it reports one, otherwise the model id — and, where the node reports one,
the context size the node reports for that model. For each node that is not
running and is a wake candidate — waking is allowed for it (its own `wake`
setting, or the fleet-wide one when it names none) and it names a model to
start with — the list SHALL additionally carry that model, under the same
served-name-first naming a wake would start it with — a daemon node's own
Spinloop source describes it, and a cloud node's own stats reply carries it —
with the context size the config it would start with declares. A running node
SHALL contribute nothing but what it reports: a running engine is never
displaced, so its source's model is not a request the gateway would answer
from it — nor is its source's context size: the size a running node reports is
the size it is serving. An undeployed cloud node environment — one whose
stats read fails outright, having no deploy config to read — and a node for
which waking is not allowed SHALL contribute nothing beyond what is running,
and duplicates SHALL be listed once. The model a node would be started with
SHALL be resolved at most once in a short window shared by all models
requests, so a burst does not re-read every node's source or re-fetch every
cloud node's stats.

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

#### Scenario: A burst of models requests resolves each source once

- **WHEN** several models requests arrive within the window in which a node's
  source or a cloud node's status is resolved
- **THEN** each node's source or status is read once for the burst

#### Scenario: Nothing reachable lists nothing

- **WHEN** no node is running and nothing is wakeable — no stopped node
  describes a model, or waking is not allowed for any of them — and a models
  request is made
- **THEN** the response is an empty list, not an error
