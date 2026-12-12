# Design: The workspace store contract

## The contract in one sentence

Every step attempt works a **scratch** copy, freshly mirrored from a
durable per-item **workspace store** at attempt start; a successful
attempt syncs the scratch back exactly; anything else leaves the store
untouched, and the retry re-mirrors clean.

Three corollaries the previous, per-backend design got wrong:

1. **Items are self-contained.** Starting an item from state that
   happened to sit in its directory was never intended; bare and docker
   supported it by accident (a persistent host directory) and agentcore
   broke the other way (no workspace at all). This change fixes both
   halves by naming the contract, not the storage.
2. **The mirror is per attempt, not per step.** A retry — after failure,
   abort or restart — never inherits the wreck. Partial writes are not
   workspace state.
3. **Dispatch target and workspace store are orthogonal axes.** The
   backends stop owning the workspace; a store interface does, and each
   backend borrows it at the attempt boundary.

## The axes

| dispatch \ store | `local` | `s3` |
| --- | --- | --- |
| `bare` | today's persistence location, now contract-shaped | durable artifacts per item |
| `docker` | host mirrors; container sees scratch only | same, bucket-backed |
| `agentcore` | **config error** — refused at startup | the session microVM's pull/push |

`workspace.store` defaults to `local`, so existing bare/docker runs keep
working where they live. `agentcore` + `local` fails the command at
startup naming the section and the fix (`store: s3` + a bucket) — no
silent degradation in either direction.

## Scratch, store, and the item's directory

- **Scratch** stays `<dir>/workspace` — the cwd every launch, startup
  script and docker mount already names, so those requirements and most
  docs hold verbatim. What changes is its life: wiped and re-mirrored at
  every attempt start, disposable after every attempt end.
- **Local store** is `<dir>/workspace-store`, host-to-host copy at the
  boundaries (same filesystem, so a `cp -a` round trip; semantics still
  exactly mirror, deletions included).

### Item start is clean — and destructive by relocation

"Item start" is the item's first-ever admission — an item never yet put
in flight. A retried item is an attempt restart, not an item start: its
wreck is wiped in silence by the per-attempt mirror, and the store —
which only ever saw successful steps — is what it inherits. At item start
the store is reset empty. Anything standing in `workspace` or
`workspace-store` at that moment — an operator's old checkout, a
pre-seeded repo — is **relocated** to `<dir>/relocated-<UTC-stamp>/`
rather than deleted, and the item log notes the move. Deleting the only
copy of someone's checkout is a different class of accident than
silently inheriting it; relocation makes the breaking change loud and
reversible.

The consequence for real use: an item that needs an existing repo must
clone it (or otherwise fetch it) in its instructions. That is honest —
the instructions are the item — and it makes items portable between
backends and machines, which the directory-carried model was not.

## Sync mechanics per backend

The bracket lives in the dispatcher around every launch attempt (not in
the Launcher interface): `MirrorIn(item, attempt)` before `Launch`,
`SyncBack(item, attempt)` only after a clean end. Local and S3 stores
implement both; agentcore overrides *where* the commands run.

- **bare**: in-process directory mirror on the factory host, then the
  process runs there as today.
- **docker**: same host-side mirror; the container mounts the scratch
  exactly as today and never sees the store.
- **agentcore**: the session microVM is the scratch's home. Bracket:
  `InvokeAgentRuntimeCommand` pull (`mkdir -p && curl <presigned GET> |
  tar xz`) → `InvokeHarness` with the prompt naming the path → clean
  turn end → `InvokeAgentRuntimeCommand` push (`tar cz | curl -T <-
  presigned PUT>`). Presigned URLs keep the session credentialed on
  nothing but the URL — no AWS CLI in the image, no execution-role
  grants, no VPC, no mounts, all GA. URLs masked in logs; TTL five
  minutes, minted at the command.

Exactness both ways: mirror-in wipes scratch first (the previous
attempt's litter cannot survive); sync-back replaces (the store never
keeps a file the step deleted). A workflow's steps are serialised — one
in flight — so a single writer owns an item's scratch and snapshot;
different items never share a store object (per-item key).

### Why not sync inside the harness app

The agentcore scaffold's entrypoint sits inside the model's turn: sync
failures would hide in transcripts, dead turns could skip pushes, and
our data path would live in CLI-scaffolded code spinloop doesn't own.
`InvokeAgentRuntimeCommand` is AWS's documented pattern for
deterministic pre/post work (no model reasoning, no token cost), and the
cold-start fear — pulled files lost if the compute recycles between
pull and invoke — dies because both run in the *same session*: the
resume re-attaches the session, and the bracket's idempotence makes a
re-pull cheap if a resumed-invoke ever fails before starting.

## Seeding — deleted, not deferred

The predecessor design seeded the first snapshot from the item's local
directory. Under "items start clean" that is the bug itself, so nothing
seeds. The S3 store's first-ever sync for an item mirrors from an empty
store; the bucket object is born on the item's first successful sync-back.
("Seed" survives only as the *relocation* of pre-existing content aside,
which is a guard rail, not an import.)

## Failures, as the matrix

| event | store | scratch next attempt |
| --- | --- | --- |
| step succeeds | replaced, exactly | mirrors the new state |
| step fails / agent errors | untouched | mirrors the untouched state |
| step stopped / run interrupted | untouched | mirrors the untouched state |
| push (sync-back) fails | untouched; **step fails**, naming the sync | mirrors old state — re-running the agent turn is the recovery, which workflows already make cheap |
| exec (pull) fails | untouched | step fails before the agent runs |

A failed push failing a clean agent turn is deliberate: durability is the
step's contract; a step whose work cannot be stored did not succeed.

## What BREAKS (and why each is the point)

| today | after | why it's the point |
| --- | --- | --- |
| items inherit a pre-populated `dir/workspace` | clean start; content relocated aside | "start from state" was an accident; items become self-contained and portable |
| failed step's partial files feed the retry | retry mirrors the store clean | half-written files are not workspace state |
| bare workspace grows forever across attempts | scratch disposable per attempt | the persistent thing is now the named store |
| agentcore steps see no files at all | steps inherit via the bucket | the workflow contract finally holds |
| agentcore needs no bucket | agentcore requires `store: s3` | nonsense combos are the operator's to fix, loudly |

## Rollout

- Chains after `add-work-item-workflows` — its per-step, retry-resumes
  semantics are the substrate; ship and archive that first.
- Defaults keep bare/docker runs working untouched; the migration note
  (pre-seeded dirs now relocate, clone in instructions) is documentation,
  not config churn.
- Agentcore users must add a bucket before the next deploy — accepted,
  per "config error for the user to resolve".
- Bucket lifecycle stays operator-side for v1 (a `remote/` stack minting
  it with versioning on is a natural follow-up).
