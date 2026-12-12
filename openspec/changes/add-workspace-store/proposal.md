# Proposal: A workspace store under every dispatch backend

## Why

The workspace model is accidental, and it is breaking the product. Bare and
docker items work directly in a `workspace` directory that simply persists
on the factory host — so items implicitly "start from state" (a populated
directory, half-written files from a failed attempt, a previous operator's
checkout) when no such behaviour was ever intended, and a failed step's
litter silently feeds the retry. Agentcore items are the opposite failure:
each step lands in a fresh microVM with no workspace at all, so a
workflow's promise — step N+1 sees the files step N left — silently dies.
Neither backend has the contract; each has an accident, and they point in
opposite directions.

Name the contract instead: every step session works a local **scratch**
copy mirrored from a durable **workspace store** at attempt start, synced
back only on success. An item starts clean; steps inherit the store, never
each other's failed attempts; and the same sentence describes bare,
docker and agentcore.

## What Changes

- **BREAKING** — items start clean: a work item whose record shows no
  step progress begins its first attempt from an empty workspace. A
  pre-populated workspace directory is no longer inherited; anything found
  standing there at item start is relocated aside (never silently
  deleted) and noted in the item's log. Items that need an existing
  repository must bring it themselves — the instructions say `git clone`,
  the item's `dir` no longer carries code into the agent's view.
- **BREAKING** — a failed or stopped step's partial files are gone: its
  scratch is discarded, the store never saw them, and the retry mirrors a
  clean copy from the store. Today's bare "retry sees the wreck" behaviour
  is removed deliberately.
- The item's `workspace` subdirectory (bare/docker) becomes that per-
  attempt scratch: freshly mirrored on every launch. The persistent part
  moves to a named **workspace store**.
- Two orthogonal axes become config: the dispatch target (`dispatch:
  bare|docker|agentcore`, unchanged) and the workspace store — a new
  `workspace:` section in factory.yaml, `store: local` (default) or
  `store: s3` with `bucket`, `prefix`, `excludes`. `agentcore` +
  `local` is a config error refused at startup, naming the fix;
  `bare`/`docker` + `s3` is first-class — durable, inspectable item
  artifacts even on the factory host.
- The S3 store holds one snapshot object per item
  (`<prefix>/items/<item-id>.tar.gz`); agentcore sessions transfer it with
  `curl` and `tar` over short-TTL presigned URLs the factory signs — no
  AWS CLI, no execution-role grants, no VPC, no mounts.
- **BREAKING** — docker and startup/shutdown scripts keep running in the
  (now-ephemeral) `workspace` mount/directory; anything written by a
  failed container run or script no longer survives into a retry.
- Syncs are noted in the item's kept log (mirrored, synced, discarded —
  with byte counts; URLs masked).

## Capabilities

### New Capabilities

- `workspace-store`: the durable-state contract every dispatch backend
  satisfies — item-start-clean, per-attempt mirror, sync-back-on-success,
  store selection and combo validation, the local and S3 stores, log
  notices.

### Modified Capabilities

- `agent-dispatch`: bare's workspace clause (scratch, mirrored per
  attempt), the agentcore invocation's workspace clause (provisioned
  from the store; prompt names the directory), the `workspace` section
  added to the factory.yaml inventory.
- `runtime-deploy`: the deploy carries the workspace contract into the
  harness's system prompt when the store is S3 (agentcore needs the agent
  to work where the session puts the files).

## Impact

- **Code**: a new `internal/workspace` (store interface: local-directory
  and S3 implementations; presigning for agentcore transfers; the
  mirror/sync bracket shared by backends), `internal/factory` (dispatcher
  bracket around each launch attempt, config, log notices),
  `internal/factory/factoryconfig.go` (`workspace:` section),
  `internal/runtime` (prompt contract).
- **Specs**: chains after `add-work-item-workflows` (its per-step
  wording and step-retry semantics are the baseline this contracts onto).
- **AWS surface**: a bucket the operator names; presigned transfers from
  the factory's existing credentials. No CDK changes.
- **Docs**: `docs/commands/factory.md` (workspace section, the two axes,
  migration notes), `docs/guides/work-items.md` (items are
  self-contained; clone your repo), `docs/guides/workflows.md` (the
  handoff is now contractual on every backend), `docs/commands/runtime.md`.
