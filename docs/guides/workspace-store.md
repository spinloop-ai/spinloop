# The workspace store

An item's files are a contract, not a shared mount. Every attempt an
agent makes — a workflow step, a retry, a plain item's single run — works
a **scratch** directory mirrored exactly from the item's durable
**workspace store**, and only an attempt that ends cleanly syncs back.
That one rule is what lets the same item run as a process on your host,
in a container, or in a cloud session with no shared filesystem at all,
and still hand its files to the next attempt intact.

It is a second axis to [`--dispatch`](../reference/commands/factory.md#where-an-items-step-runs-dispatch),
chosen independently: *where the agent runs* is the dispatch's, *where
the files live between attempts* is the
[`workspace`](../reference/commands/factory.md#factoryyaml-environment-and-lifecycle-scripts)
section's, in [`factory.yaml`](../reference/commands/factory.md).

## How an attempt works

```
 store                    scratch                  agent
───────────            ─────────────              ────────
               mirror in (exact) ──▶           the attempt runs:
 workspace-store/          workspace/          edits, builds, writes
        ▲                        │
        └── sync back (exact) ◀──┘   only on a clean end
```

- **Mirror in** wipes the scratch and lays the store down exactly. The
  agent starts from precisely what the item's last clean attempt ended
  with — no more, no less.
- **Sync back** replaces the store with the scratch exactly, deletions
  included: a file a step removed is gone from the store and from every
  later step.
- **A failed, aborted or interrupted attempt syncs nothing.** The wreck
  dies with its scratch; the retry mirrors the store as it stood. This is
  the whole point: `work retry` resumes from the last good state, never
  from a half-written one.

The item's log carries the story: `workspace: mirrored 4.2 MB from the
store` at the start, `workspace: synced 4.4 MB back to the store` at a
clean end, or the reason the attempt stored nothing.

## Choosing a store

| Store | Where the files live | Needs |
| --- | --- | --- |
| `local` (the default) | `workspace-store/` beside the scratch, on the factory host | nothing |
| `s3` | one current snapshot pointer per item; legacy snapshots use `<prefix>/items/<item-id>.tar.gz`, while `agentcore` stages at `<prefix>/staging/<PathEscape(item)>/<PathEscape(attempt)>/<PathEscape(claim)>.tar.gz` | a bucket, and AWS credentials on the factory host and, for `agentcore`, its runtime execution role (the recorded deployment region pins the bucket) |

```yaml
# factory.yaml
workspace:
  store: s3          # or: local (the default)
  bucket: my-workspaces
  create-if-not-exists: true # optional; default false — 'factory deploy' creates the bucket
  prefix: workspaces       # optional
  excludes:                # optional; replaces the defaults
    - node_modules         # defaults: node_modules, .venv
```

Workspace and log prefixes are normalized once and the same canonical values
are used in deployment metadata, runtime environment, object keys and IAM. For
`agentcore`, omitted prefixes inherit the recorded deployment values; only
explicitly authored destinations are compared, and a conflict is refused before
resource access. A separate logs bucket requires an existing DynamoDB state
section with table and namespace; without it, factory startup refuses rather
than silently using the workspace bucket.

`local` is right when the factory host *is* where work happens — the bare
and docker backends. `s3` is mandatory under
[`--dispatch agentcore`](../reference/commands/factory.md#where-an-items-step-runs-dispatch)
and for hosted `fargate`: neither the custom Runtime V2 agent nor a hosted
Fargate task can use the factory host's local store, and the combination is
refused at startup rather than silently losing files. The custom runtime's
execution role has scoped S3 access to the workspace objects. It is
also simply the right choice for a backlog you want to be durable beyond one
machine: the bucket keeps a snapshot per item, and if you turn on versioning,
every step boundary becomes a restore point.

The snapshot omits `node_modules` and `.venv` by default — installed
trees are not state, and the next attempt installs what it needs — while
`.git` rides along: a repository the work cloned *is* state. Snapshots are
untrusted input: absolute links and links containing `..` are refused, and the
custom runtime rejects symbolic and hard links during extraction. Workspace
reads and writes use real-path confinement so a link cannot escape the scratch
directory.

## The bucket's permissions

Three identities touch the bucket, and each is asked for exactly its
own job:

| Identity | Touches it | Needs |
| --- | --- | --- |
| `spinloop factory deploy` | checks the bucket and workspace access; a known missing bucket is created only where `create-if-not-exists: true`; a `HeadBucket` 403 is unverifiable and requires object-level validation before runtime or secret resources | the bucket/workspace checks, plus `s3:CreateBucket` to honour the option |
| `spinloop factory` | reads and writes item snapshots and mirrors durable logs | `s3:GetObject` and `s3:PutObject` on the relevant prefixes |
| the custom AgentCore runtime execution role | reads the current snapshot pointer and the attempt-scoped context bundle, and writes only attempt-specific staging and transcript, result and log objects; calls the factory start, heartbeat and completion APIs | prefix-scoped S3 read (including `attempts/<attempt>/context.tar.gz`), staging/log `PutObject` and `ListBucket` access and factory API access — no canonical snapshot write or direct DynamoDB state-table permission |

**Creation is the deploy's, alone.** The factory never creates a
bucket; `create-if-not-exists` is its permission *alone*, and a
backlog that finds its bucket missing fails rather than quietly
provisioning cloud resources. The deploy asks once, before runtime
resources or credentials are created, so a refusal costs nothing; a created
bucket is narrated with the versioning hint, and versioning stays the
operator's choice. Custom runtime deployment validates the configured
workspace before provisioning its resources.

**The factory's check is the work item's, not more.** At startup —
before admitting an item — it proves the bucket stands and that its
identity can read and write the items' prefix: a known missing bucket, a
missing `s3:GetObject`, or a missing `s3:PutObject` each fail the
startup naming the grant and the resources to grant it on. The probe's
own write is a zero-byte key it removes immediately, and its cleanup
tolerates a missing `s3:DeleteObject` — a scoped identity that can
never delete anything still works the backlog, leaving at worst an
empty key beside the items. A `HeadBucket` 403 is not proof of absence;
for the factory it passes only when the object-level probe succeeds, so
an identity scoped to objects alone — the minimum policy above, nothing
bucket-level at all — runs unchanged. This is the factory's fallback, not
a deployment validation rule: runtime deployment treats 403 as
unverifiable and requires object-level validation, failing before runtime or
secret resources if the workspace cannot be used.

A minimum policy for a factory identity, no more than items need:

```json
{"Version":"2012-10-17","Statement":[
  {"Effect":"Allow","Action":["s3:GetObject","s3:PutObject"],
   "Resource":"arn:aws:s3:::my-workspaces/workspaces/*"}
]}
```

## An item brings what it works on

Because an item starts from an empty store, it brings its inputs in its
prompt:

```yaml
- id: fix-parser
  prompt: |
    Clone https://github.com/acme/parser into ./repo and work there.
    The parser rejects a trailing newline; fix it and add a test.
  dir: ./parser
  model: qwen3-27b
```

The clone belongs to the attempt that made it: clean, and every later
step of a workflow finds the repository already mirrored in. Failed, and
the retry clones again into a clean scratch. Nothing is seeded, ever —
which also means an item's `dir` needs no preparation. See
[Working a backlog](work-items.md#self-contained-items).

## Migrating an existing backlog

Items have always started clean — nothing from before the store survives
silently:

- **A `workspace/` already holding files** when an item is admitted for
  the very first time — an old pre-seeded checkout, a manual run's
  remains — is moved whole to `dir/relocated-<stamp>/`, never deleted,
  and the move is noted in the item's log.
- **A `workspace-store/` directory standing without the factory's
  marker** (`.spinloop-synced`, written by the first real sync) was never
  a store: it retires aside the same way, and the log says so. A store
  *with* the marker is the item's durable state and is kept.
- **`work remove`** takes the local store with the item — it is the
  factory's own directory. The scratch and the `relocated-` directories
  hold your files and stay put.

## The mechanics per backend

- **bare** — host file copies: mirror and sync are `cp`-round-trips
  through a temporary directory that swaps into place, so a sync cut
  short mid-copy leaves the old store standing, marker and all.
- **docker** — the container mounts the scratch exactly as always and
  never sees the store; the sync-back is the factory host's, run only
  after the container exits clean.
- **agentcore** — the custom AgentCore Runtime V2 agent owns the workspace
  contract. The factory's start decision supplies the current snapshot pointer;
  legacy fixed-key snapshots remain readable when no pointer exists. The runtime
  writes a staged intent before the first upload; after a known successful
  upload it writes a post-upload staged intent and then the final `succeeded`
  transcript with the exact attempt/claim, `logLocation` and `workspaceLocation`.
  It uploads only to an immutable attempt/claim staging key and reports completion
  through the authenticated factory API. `workspaceCommitted: true` is not proof
  of promotion: the factory validates the transcript and exact locations, then
  promotes the pointer and commits the attempt outcome in one conditional
  transaction. Successful recovery requires both the final transcript and that
  durable pointer commit. A failed completion may have no workspace or log object
  when the corresponding write failed, and is not successful evidence. A failed,
  aborted or replaced attempt can leave an unreachable staging object, but cannot
  overwrite the last good snapshot; ambiguous staging or completion remains
  fenced for recovery. The runtime has no direct DynamoDB state-table access and
  no managed harness prompt or invocation flow.

Where a backend uses presigned URLs, they are credentials while they live:
they are masked out of every log line and error message.

## When a sync fails

Durability is part of the step's contract, so a sync that cannot
complete fails the step, naming itself — and the store keeps the last
good snapshot:

| What happens | What the item sees |
| --- | --- |
| factory cannot read the items' prefix | the run refuses at startup — `s3:GetObject`, named with its resources |
| factory cannot write the items' prefix | the run refuses at startup — `s3:PutObject`, named likewise |
| the bucket is missing when the factory starts | the run refuses, pointing at `factory deploy` and `create-if-not-exists` |
| mirror-in cannot read the store | the attempt fails *before the agent runs* — `workspace mirror-in failed` |
| sync-back cannot write the store | the work is not durable, so the step did not succeed — `workspace sync-back failed` |
| the attempt fails, aborts or is stopped | the canonical store keeps the last good snapshot and the retry mirrors clean; `agentcore` may leave an unreachable staging object |
| agentcore staging or completion is ambiguous | the attempt remains fenced for recovery; an old staging object cannot replace the current pointer |
| agentcore + `store: local` | refused at startup, naming `workspace.store` and `workspace.bucket` |

A step that failed only on a sync-back is the interesting one: the agent
finished its work, but the store never got it, so `work retry` re-runs
that step from the state before it — duplicated effort on purpose, in
exchange for never silently losing an item's output.

## Where next

- [`spinloop factory`](../reference/commands/factory.md#the-workspace-store) — the
  reference: the `workspace` section, the item's directory layout, the
  per-backend startup semantics
- [The factory files](../reference/factory-files.md) — the reference for `factory.yaml`'s `workspace` section alongside `work.yaml`, `workflows.yaml` and `context.yaml`
- [Working a backlog](work-items.md) — items as self-contained jobs
- [Workflows](workflows.md) — the store as the handoff between steps
- [`spinloop factory`](../reference/commands/factory.md) — the custom Runtime V2
  scaffold, bootstrap and deployment, which carry the store from the first
  draft of your factory.yaml
