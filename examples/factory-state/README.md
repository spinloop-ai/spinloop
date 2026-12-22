# Work that outlives the process

The [`state:` section](../../docs/commands/factory.md#where-the-work-stands-the-state-section)
puts the factory's backlog, records, abort asks, lease and logs in
DynamoDB and S3 instead of files, so the factory can die and be restarted
— here or on another machine — without losing or repeating work. This
example proves the whole contract end to end against locally emulated
AWS, and it is the CI integration test for the same contract: there is no
CI-only path that can drift from what you run by hand.

[ministack](https://github.com/ministackorg/ministack) stands in for
DynamoDB and S3 in one container on one port; a stub gateway answers
inference; stub agents work the items. Nothing here touches AWS: the
factory's real code speaks to the emulator over the SDK's own
service-endpoint overrides, under fake credentials.

The final hosted scene also starts `hostedstub`: its API and Fargate
supervisor run locally, while its polling outbox stand-in invokes pending
rows directly. It does **not** emulate DynamoDB Streams, EventBridge Pipe or
ECS; those remain real-AWS deployment concerns.

## Run it

```sh
./run-tests.sh          # or: ./run-tests.sh --keep, to poke at the rest afterwards
```

The script builds the binaries from your working tree, starts the stack,
and asserts the contract in eight scenes:

- **The absent table is refused** naming the shape it wants — and the
  helper (`provision`) then plays the operator: the factory itself
  creates nothing, ever.
- **The backlog works through the table**: an item added over the API
  enters as rows, runs to done, and its log — agent output and notes —
  stands in the S3 mirror.
- **A second factory is refused by name**: the lease holder reads
  `host:pid:random` in the refusal.
- **A killed holder's lease lapses**: SIGKILL mid-item; the immediate
  reopen is refused, and within the thirty-second term's lapse the next
  process takes the lease on its open and recovers the running item —
  failed, not re-run.
- **A cold host restores the truth**: with the scratch wiped and the
  earlier host's words planted in the bucket, recovery fails the plain
  item *naming the session* its agent may still be working, resumes the
  workflow at its interrupted step, and reads every log through the
  mirror its own scratch never held — the recovery note appended after
  the old host's words, not in place of them.
- **A new attempt writes onto the mirror** — its output stands in the
  durable copy, over the failed attempt's output the way `work retry`
  has always done.
- **A clean end gives the lease back** — the lease row is gone, and a
  waiting factory needs no lapse.
- **A hosted API item dispatches through the outbox** — `hostedstub` starts
  with `dispatch: fargate`, `harness: opencode`, `model: durable-model`, a
  separate DynamoDB namespace, a logs bucket and an S3 workspace bucket.
  Health requires the bearer token, an authenticated add returns `202`, and
  the polling stand-in runs the item to done. The item, record and outbox
  rows remain durable with no lease, and the S3 log carries the stub agent's
  output. A raw hosted `DELETE` returns `202`, removes the item, record and
  S3 log while leaving its `removal#` fence; `spinloop work remove` proves the
  same path through the CLI. Missing ids return `404`, and a planted running
  record returns `409` with the abort-first instruction without changing
  state. The staged `work.yaml` is intentionally empty: startup's
  `EnsureBacklog` seeds staged items, so this scene keeps that path distinct
  from the API add. The hosted process and binary are cleaned up even with
  `--keep`.

## Driving it yourself

With the stack left standing (`--keep`):

```sh
docker compose up -d
export AWS_ENDPOINT_URL_DYNAMODB=http://127.0.0.1:4566 \
       AWS_ENDPOINT_URL_S3=http://127.0.0.1:4566 \
       AWS_ACCESS_KEY_ID=local AWS_SECRET_ACCESS_KEY=local \
       AWS_REGION=us-east-1 AWS_EC2_METADATA_DISABLED=true
./.provision-bin -table spinloop-state rows e2e   # the rows the run stands
./.provision-bin objects                             # the mirrored logs
```

(`--keep` prints the exact paths.) The working sandbox under
`.state-sandbox/` keeps every log, launch record and refusal the run
made, and `run-tests.sh` shows the exact environment a stub-agent run
needs if you want to start one yourself and watch a cold host take the
lease and read the logs back from the bucket. The `provision` helper is also the
operator's cheat-sheet for real AWS: `up` is what a CDK stack or two
console clicks do for you there — one table, keys `ns` and `k`, both
strings, pay-per-request, and the logs bucket.

On real AWS you need only the `state:` section in a real
`factory.yaml` naming a real table and bucket; the emulator is the same
SDK surface, addressed differently.
