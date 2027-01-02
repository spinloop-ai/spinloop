# spinloop work

Work the [factory](factory.md)'s work list — the backlog it works —
from the shell, as a client of the [work list API](factory.md#the-work-list-api)
the factory serves: add an item, read the work, read an item's kept
output, stop a running item, re-queue a failed one, remove an item, set an
item's priority — or watch the whole run on a live board.

```sh
spinloop work add --url http://127.0.0.1:4010 --id fix-parser --prompt "fix the failing tests" --dir ./parser --model qwen3-27b
spinloop work list --url http://127.0.0.1:4010
spinloop work logs --url http://127.0.0.1:4010 fix-parser -f
spinloop work abort --url http://127.0.0.1:4010 fix-parser
spinloop work retry --url http://127.0.0.1:4010 fix-parser
spinloop work remove --url http://127.0.0.1:4010 docs-refresh
spinloop work priority --url http://127.0.0.1:4010 fix-parser 10
spinloop work board --url http://127.0.0.1:4010
```

Each subcommand takes the API's address from `--url` — the one the
factory prints at its start — else the `SPINLOOP_WORK_API_URL` environment,
else the working directory's `.env`, and presents the API's token as a
bearer on every call it makes. The token
comes from `--api-token`, else `--api-token-file`, else the `SPINLOOP_WORK_API_TOKEN`
environment, else that same `.env`; two of the flags at once is a refusal naming both, and a loopback
API needs none.

The run's view of the items is the source of truth: the commands call the API
and report its answer. The API applies the items file's validation on an
item's fields, and it holds the file, the state, and the records the commands
would otherwise work — so a refusal reads the way the API states it. A command
that names no address fails before it calls the API, naming `--url` and
`SPINLOOP_WORK_API_URL`, and a command that cannot reach the API fails naming the
address — the cue to start the run, or to fix the reach.

## Adding an item

```sh
spinloop work add --url http://127.0.0.1:4010 --id fix-parser \
  --prompt "fix the failing tests" --dir ./parser --model qwen3-27b \
  --tag gpu=a100 --priority 10
```

The API add path uses the same item grammar as the items file, with `prompt`
as its JSON field:

```sh
curl -fsS -X POST -H 'Content-Type: application/json' \
  -d '{"id":"fix-parser","prompt":"fix the failing tests","dir":"./parser","model":"qwen3-27b"}' \
  http://127.0.0.1:4010/v1/items
```

The old `--instructions` flag and `instructions` JSON field are refused, not
accepted as aliases; use `--prompt` and `prompt`. Workflow steps use `prompt`
or `run` in `workflows.yaml`, but the add path carries plain items only.

The item's fields come from the flags and go to the API's add path, where the
API applies the items file's validation on them — the prompt, working
directory and model present, the tags well-formed `key=value` pairs, no key
named twice —
and the file stays a valid items file after the write. An add naming a
[workflow](../../guides/workflows.md) is refused: workflow
items enter through the items file — the add path carries plain items. An id the file already
carries is refused, naming it, and an id the state beside the file has recorded
`done` or `failed` is refused too, naming the record: an ended item is not
worked again under its own id. The API answers once the item is in the file,
and the command reports its answer: a refusal reads the way the API states it.

## Listing the work

Piped or redirected:

```sh
spinloop work list --url http://127.0.0.1:4010
# a           backlog   qwen3-27b    -           -                     -
# b           running   qwen3-27b    -           2026-09-14T10:00:00Z  -
# c           done      qwen3-27b    -           2026-09-14T09:00:00Z  2026-09-14T09:30:00Z
# d           failed    qwen3-27b    -           -                     2026-09-14T08:00:00Z
# e           running   qwen3-27b    implement   2026-09-14T10:00:00Z  -
```

On a terminal, a heading row and the columns aligned:

```sh
spinloop work list --url http://127.0.0.1:4010
# ID  STATE    MODEL      STEP        STARTED               ENDED
# a   backlog  -          -           -                     -
# b   running  qwen3-27b  -           2026-09-14T10:00:00Z  -
# c   done     qwen3-27b  -           2026-09-14T09:00:00Z  2026-09-14T09:30:00Z
# d   failed   qwen3-27b  -           -                     2026-09-14T08:00:00Z
# e   running  qwen3-27b  implement   2026-09-14T10:00:00Z  -
```

Every item in the work list with its record, in the file's order: the id, its
state — `backlog`, `running`, `done` or `failed` — the model it runs
against, the step a [workflow
item](../../guides/workflows.md) is on (a dash where the
item names no workflow), and when it started and ended. Piped or redirected, one plain line per
item, a dash where a value is absent, so a program can split the columns; on a
terminal, the columns line up as a table instead, each as wide as its widest
value — the heading included — and the state in its colour. An item with no
record is `backlog`. The list reads the work list API the factory serves
— the run's view of the items, the source of truth. `spinloop work ls` is the
same list.

## Reading an item's log

```sh
spinloop work logs --url http://127.0.0.1:4010 fix-parser
```

Prints an item's kept output — its step's, and the factory's
`spinloop: `-prefixed state notes — through the API's log path. An item with
nothing in its log yet — still `backlog`, with no launch noted — prints as
empty, not a fault. An id the run does not carry is refused, naming it.

```sh
spinloop work logs --url http://127.0.0.1:4010 fix-parser -f
```

`-f`/`--follow` polls for new output and prints it as it arrives, the way
`tail -f` does. It keeps polling through `backlog` and `running` — run it
right after `work add` and it waits for the item to start, then streams
its output — and stops once the item is `done` or `failed`, once it drops
out of the work list (a `work remove` elsewhere), or on your own
interrupt.

## Aborting an item

```sh
spinloop work abort --url http://127.0.0.1:4010 fix-parser
```

Stops a running item through the API's abort path: the item's agent or shell
step is stopped the way a clean interrupt stops it — the polite signal, the
grace, then the hard end — and its record removed. The item is back in the backlog, and the run's
next pass admits it again.

Only a running item can be aborted: an id the file does not carry is refused,
naming it, and an item the run records `backlog`, `done` or `failed` is refused
too, naming the item and its state. The API answers once the item is stopped,
and the command reports its answer: a refusal reads the way the API states it.

## Retrying a failed item

```sh
spinloop work retry --url http://127.0.0.1:4010 fix-parser
```

Puts a failed item back in the backlog through the API's retry path: its record
is removed, and the run's next pass admits it again. The item's fields in the
items file are unchanged, and its kept output from the failed attempt stays
until the new attempt writes over it. A [workflow
item](../../guides/workflows.md) resumes at the step it
failed on: its record stands, the failed step pending again and the steps
before it standing done — the completed steps are not run twice.

Only a failed item can be retried: an id the file does not carry is refused,
naming it, and an item the run records `backlog`, `running` or `done` is refused
too, naming the item and its state. The API answers once the item is back in
the backlog, and the command reports its answer: a refusal reads the way the
API states it.

## Removing an item

```sh
spinloop work remove --url http://127.0.0.1:4010 docs-refresh
```

Takes an item out of the work list through the API's remove path. The
foreground API takes the item out of the items file, its record out of the state
beside it, and its kept output from the logs beside it — the file a valid items
file after the removal. The hosted API instead removes the durable item and
record and its S3 output, and commits a removal fence so a late dispatch cannot
start a harness; it does not delete machine-local files. Its accepted removal
returns `202 Accepted`, meaning the durable change was committed, not that a
step has finished.

A running item cannot be removed: the refusal names it and the abort that goes
first. An id the items file or durable backlog does not carry is refused,
naming it. The API answers once the item is out, and the command reports its
answer.

## Setting an item's priority

```sh
spinloop work priority --url http://127.0.0.1:4010 fix-parser 10
```

Sets an item's priority through the API's priority path: the item's new rank,
higher first, re-written into the items file — the run's view of the item
carries it too, so the loop's next admission pass reads the item at that
rank. The item's id, prompt, working directory and tags stand unchanged,
as do its record, its kept output and its position in the file. A negative
priority is as valid as a positive one, and an id the file does not carry is
refused, naming it. The API answers once the file carries the new priority,
and the command reports its answer: a refusal reads the way the API states it.

## Watching the board

```sh
spinloop work board --url http://127.0.0.1:4010
```

The board: the same work list as a live kanban — four columns,
`Backlog`, `Running`, `Done`, `Failed`, a card per item — re-read from
the API on a cadence, so a card moves as the run works it. It is a
client of the API like every other command here: it reads no file and
writes no file, and every action it offers goes through the same paths
the one-shot commands call.

Each card carries the item's id, its prompt clipped to the card's
width, and its priority where it has one; a running card adds the model
it runs against and how long it has been up, counting up as you watch. A
[workflow item](../../guides/workflows.md)'s card shows
the step it is on in place of the prompt — the step's name and its
position among the item's steps, as `implementation (2/3)` — and its detail
shows the steps in the workflow's order, each one's name, state and
times, the failed step's reason beside it. States
wear the colours `work list` gives them.

Keys are offered in the footer only where they would do something for
what the cursor stands on:

- `↑`/`↓`/`←`/`→` move the selection — sideways to the next column
  holding a card.
- `enter` opens the item's detail: its full prompt — or, where the
  item names a [workflow](../../guides/workflows.md),
  its steps in place of the prompt — dir, tags, model,
  timings and failure reason, with its kept output tailed beneath as
  `work logs -f` tails it, ending when the item ends or drops out.
  `esc` returns; the board cannot be quit from inside the detail.
- `a` aborts a running item, `t` retries a failed one, `x` removes one that
  is not running — the retry and the removal each ask first, and declining
  sends nothing. A refusal from the API
  reads on the status line the way the API states it.
- `n` opens the add form — the same add `work add` sends, through the
  API's add path. Its six fields stand before you at once (id,
  prompt, dir and model marked required); `up`/`down` step the field
  cursor, `enter` advances, and on the last field sends. The form
  keeps the API's refusal visible for a corrected send; `esc` closes
  an empty form and, with anything typed, asks before discarding.
  The board keeps moving behind it.
- `p` sets a card's priority — a one-field form, pre-filled with the item's
  current rank, through the API's priority path. It takes digits and a
  leading minus; a refusal stays in the form for a corrected send, and `esc`
  closes it sending nothing.
- `r` reads again at once; `q` or `Ctrl+C` leaves.

When the API goes quiet the board does not go with it: it keeps
drawing its last reading, marks the title bar with its age, and shows
the failure itself in red, in the API's own words, until a good read
returns.

The board needs an interactive terminal. Piped or redirected, it
refuses and names `spinloop work list` as the command for the same
work into a pipe.

## What it does not do

- It reads no file and writes no file: the commands never touch the items file,
  the state, or the logs directly, and every mutation goes through the API the
  run owns.
- It never runs an agent or shell command, and never starts or stops one: an
  abort asks the run to stop its agent or shell step, and the run's own grace
  bounds the stop.
- It does not re-run a `done` item, and a `failed` one only when asked with
  `work retry`. A `done` or `failed` record stands against the id's re-add,
  the way the factory's does.
- An abort is a stop, not a cancel of the work: the item goes back to the
  backlog and is worked again on a later pass. To keep it out, remove it.

## Flags

| Flag | Meaning |
| ---- | ------- |
| `--url <address>` | The work list API's base address — `add`, `list`, `logs`, `abort`, `retry`, `remove`, `priority`, `board` |
| `--api-token <value>` | The work list API's bearer token — every subcommand |
| `--api-token-file <path>` | The file the work list API's bearer token stands in — every subcommand |
| `--id <id>` | The item's id — `add` |
| `--prompt <text>` | The prompt the item's agent is given — `add` |
| `--dir <path>` | The directory the step works in — `add` |
| `--tag <key=value>` | A tag the item carries; repeatable — `add` |
| `--priority <n>` | The item's priority, higher first — `add` |
| `-f`, `--follow` | Keep printing new output as it arrives — `logs` |

Where `--url` is not given, the address comes from the `SPINLOOP_WORK_API_URL`
environment, else the working directory's `.env` — the flag beating the
environment where both are given. Where
neither token flag is given, the token comes from the `SPINLOOP_WORK_API_TOKEN`
environment, else the same `.env`, and a loopback API needs none at all.

## See also

- [Working a backlog against the fleet](../../guides/work-items.md) — the feature this
  command family drives
- [`spinloop factory`](factory.md) — the run the commands talk to,
  and the [work list API](factory.md#the-work-list-api) they call
