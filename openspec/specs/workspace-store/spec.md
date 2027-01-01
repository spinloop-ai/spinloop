# workspace-store Specification

## Purpose

The workspace store is the durable half of a work item's workspace: the
place its files live between step attempts, wherever the attempt itself
runs. Without it, steps on a session or in a container inherit nothing —
or worse, inherit an earlier failed attempt's half-written wreck. It
makes the handoff between steps a contract instead of a shared mount:
every attempt starts from exactly what the last clean one ended with, on
a host directory or a bucket, and nothing a failed attempt littered ever
comes back.

## Requirements

### Requirement: Work happens in a mirrored copy of the workspace

Every step attempt, whether its agent or shell command, SHALL work a local
scratch directory mirrored — an exact copy — from the item's workspace store
at attempt start, and SHALL sync it back to the store exactly only where the
attempt ends successfully. A failed, stopped or interrupted attempt SHALL
leave the store untouched.

#### Scenario: The next step inherits the last step's files

- **WHEN** a step ends successfully having written a file, and the next
  step's attempt mirrors
- **THEN** the scratch holds that file

#### Scenario: A failed attempt's litter dies with its scratch

- **WHEN** a step's agent or shell command writes a file and then ends in error
- **THEN** the store holds no trace of that file

#### Scenario: A retry mirrors clean

- **WHEN** a failed step is retried
- **THEN** its scratch is a fresh mirror of the store — none of the
  failed attempt's partial work stands in it

#### Scenario: A deleted file stays deleted

- **WHEN** a step removes a file and ends successfully
- **THEN** the synced-back store holds no copy of it

#### Scenario: A successful shell step hands off its files

- **WHEN** a multiline `run` step creates a file and exits successfully
- **THEN** the next step's scratch holds that file after the shell attempt's
  workspace is synced back

#### Scenario: A stopped shell step does not commit partial work

- **WHEN** a shell step is aborted or interrupted after writing a file
- **THEN** the workspace store remains at the last clean step's contents

### Requirement: A new item starts clean

An item's first-ever attempt SHALL mirror from an empty store. Anything
standing in the item's workspace or store when it is admitted for the
first time SHALL be relocated aside, never deleted, and the relocation
noted in the item's log. Attempts after the first re-mirror from the
store, which holds only what ended steps put there.

#### Scenario: A pre-populated workspace does not leak into the agent

- **WHEN** an item never yet worked has content in its `workspace`
  directory and starts its first attempt
- **THEN** the attempt works an empty scratch, the content stands
  relocated aside, and the log notes it

#### Scenario: A resumed item inherits

- **WHEN** a run restarts an item whose record shows a step done
- **THEN** the pending step's attempt mirrors the store the finished
  step left — a clean start is for new items alone

### Requirement: The workspace store is chosen independently of the dispatch

factory.yaml SHALL accept a `workspace` section: `store` of `local`
(default) or `s3`; the `s3` store requires `bucket`, MAY carry `prefix`
(default `workspaces`) and `excludes`, name patterns the snapshot omits.
A run dispatching `agentcore` with the `local` store SHALL be a startup
error naming the section, the clash and the fix.

#### Scenario: Local store is the default

- **WHEN** factory.yaml names no workspace section
- **THEN** items work with the local store and behaviour matches today's
  persistence location

#### Scenario: bare dispatches to S3 durably

- **WHEN** a bare run names `store: s3` with a bucket
- **THEN** each step's scratch syncs to and from the bucket at the attempt
  boundaries

#### Scenario: Agentcore with a local store is refused

- **WHEN** factory.yaml names `dispatch: agentcore` and a local workspace
  store
- **THEN** the command fails before working any item, naming the section
  and the fix

### Requirement: The local store persists on the factory host

The local store SHALL live in a `workspace-store` subdirectory of the
item's own directory, mirroring to and from the scratch with host file
copies. Docker attempts mirror on the host: the container sees the
scratch and never the store.

#### Scenario: The docker container sees only the scratch

- **WHEN** a docker item with the local store works an attempt
- **THEN** the container's mounted workspace is the scratch mirror and no
  store directory is mounted

#### Scenario: Local artifacts survive a restart

- **WHEN** the factory restarts mid-item with the local store
- **THEN** the resume mirrors the store from the host directory

### Requirement: The S3 store keeps one snapshot per item

The S3 store SHALL hold the item's workspace as
`<prefix>/items/<item-id>.tar.gz`, transferred by the factory through the
S3 API, or — for an agentcore session microVM — through a short-TTL
presigned URL the factory signs, fetched by the session's own `curl` and
one packer: `tar`, else `python3`, else `node`, probed once before the
session's first transfer and held for the run. The execution role SHALL
need no bucket grant, and the image no AWS CLI.

#### Scenario: The agentcore session needs curl and any one packer

- **WHEN** an agentcore attempt syncs with the bucket
- **THEN** the transfer rides a presigned URL with `curl` and the
  session's own packer, and the execution role is asked for nothing

#### Scenario: An image without tar syncs anyway

- **WHEN** a session's image carries no `tar` but carries `python3` or
  `node`
- **THEN** the mirror and the sync-back succeed through the packer the
  image has, on the same snapshot format the factory reads

#### Scenario: An image with no packer at all fails the attempt

- **WHEN** a session's image carries none of `tar`, `python3` or `node`
- **THEN** the attempt fails naming all three and that the fix belongs
  to the harness image

#### Scenario: The bucket is the artifact browser

- **WHEN** a step ends successfully under the S3 store
- **THEN** the item's snapshot object stands updated in the bucket,
  downloadable whole

### Requirement: Syncs are noted in the item's log

Each attempt's log SHALL carry the workspace syncs it performed — the
mirror with its size, and the sync-back, discard or seed-free clean start
— with every presigned URL and signature masked out.

#### Scenario: The log tells the workspace's story

- **WHEN** an attempt mirrors a store holding 4 MB, works, and syncs 4.1
  MB back
- **THEN** the item's log notes both movements with sizes and no URL

### Requirement: The factory verifies its bucket and creates nothing

`spinloop factory` SHALL NOT create a bucket. With an S3 store it SHALL
verify at startup, before admitting an item, that the bucket stands and
its identity can read and write snapshots there, refusing a missing
bucket or a missing `s3:GetObject` or `s3:PutObject` by name. A bucket
that refuses inspection while permitting the item's reads and writes
SHALL pass — the verification demands no grant working an item does not
need.

#### Scenario: The factory proves its access or refuses

- **WHEN** the factory starts against a bucket whose items it cannot
  read, or write, or whose bucket does not exist
- **THEN** it refuses at startup naming the missing grant and the
  resources to grant it on, and creates nothing itself

#### Scenario: A scoped identity works unmoved

- **WHEN** the factory's identity can read and write the items' prefix
  but cannot inspect the bucket itself
- **THEN** the startup verification passes and the run proceeds
