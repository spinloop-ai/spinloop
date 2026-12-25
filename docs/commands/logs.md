# spinloop logs

What every engine you run has said — through whatever the node answers with, a
daemon's log file or a cloud node's log store.

```sh
spinloop logs                         # every node in this directory's fleet.yaml
spinloop logs studio                  # just that node
spinloop logs --node prod              # one cloud node, no file needed
spinloop logs --node gateway           # the fleet's gateway itself
spinloop logs --daemon http://127.0.0.1:4242
spinloop logs --daemon "unix://$HOME/.config/spinloop/daemon/spinloop.sock" --instance-id engine-1
spinloop logs -f                      # follow
spinloop logs --node prod --source boot --since 30m
```

With no node named it reads every node in the target; naming one reads only
that one. Nodes are read concurrently, so the command takes as long as the
slowest rather than all of them added up. Lines are prefixed with their node's
name only when more than one node produced output — reading one node reads like
that node's own log.

## Which target

| | target |
| --- | --- |
| `--node <name>` (`-n`) | that node of the fleet in force; with no fleet named, a cloud node on the control plane when none holds the name |
| `--fleet <path>` | that fleet file |
| `--daemon <endpoint>` | one daemon directly, using an HTTP(S) URL or a `unix://<path>`/`unix:<path>` endpoint |
| `--daemon-socket <path>` | legacy explicit Unix socket target; prefer `--daemon unix:<path>` |
| `SPINLOOP_FLEET` | that fleet file, where the flag is absent |
| neither | the `fleet.yaml` in the working directory |

An explicit `--daemon` or `--daemon-socket` selects direct mode and cannot be combined with a positional node, `--node`, or `--fleet`. Ambient `SPINLOOP_DAEMON_URL` and `SPINLOOP_DAEMON_SOCKET` do not select direct mode on their own. Direct reads use `--api-token-file` or `--token-env` for an explicit bearer token; ambient `SPINLOOP_API_TOKEN` is not a fallback. UDS requires an owner-only socket and parent directory and never falls back to TCP.

**`--fleet` has no `-f` here.** `-f` is `--follow`, as it is on every other
tool that follows something, and a flag cannot carry two meanings on one
command line.

One name is not a node: `--node gateway` reads the fleet's own gateway — see
[The gateway itself](#the-gateway-itself).

## The gateway itself

`gateway` is a reserved name no fleet file can give a node, and
`--node gateway` reads the fleet's gateway's own output: the deployed gateway
function's log group, the same log the [dashboard](dashboard.md)'s gateway
card streams. Every completion leaves one line there — routed or refused —
and [the fields it carries](gateway.md#reading-the-gateways-logs) describe
each request without ever quoting it. Each cold start of the function also
announces the fleet it serves, so a stream of `starting` lines is the sound
of a scale-to-zero gateway waking.

```sh
spinloop logs --node gateway --fleet ./fleet.yaml
spinloop logs --node gateway -f        # follow it
```

- With [tab completion](completion.md) set up, `--node <TAB>` offers
  `gateway` alongside the fleet's node names whenever the fleet file in
  force declares a `gateway` section — no other command completes the name.
- The fleet resolves as it does for any target — `--fleet` or
  `SPINLOOP_FLEET`, or the
  `fleet.yaml` in the working directory — and the name never falls through to
  the control plane. A file naming no `gateway` section fails naming the
  missing section.
- `--since` bounds how far back the tail is read from (default 1h);
  `--limit`, `--follow` and `--format` work as they do for nodes.
  `--source` and `--instance` narrow nothing here and are ignored.
- A gateway that is not cloud-deployed — a foreground one, logging to its own
  terminal — has no log to stream, and the read says so. Deploy one with
  [`spinloop gateway deploy`](gateway.md).

## Which flags apply to which nodes

A daemon's log is one file on one machine, read from a byte offset. A cloud
node's is a store that can be queried. The three query flags apply to
the nodes that have one and leave the rest read as they would be without them —
so `--source boot` against a fleet of daemons returns their output rather than
nothing.

| flag | cloud node | daemon node |
| --- | --- | --- |
| `--source engine\|boot\|all` | selects which log | — |
| `--since <duration>` | bounds how far back (default 1h) | — |
| `--instance <id>` | restricts to one instance | — |
| `--follow`, `--limit`, `--format` | applies | applies |

## Following

`-f`/`--follow` keeps printing as output arrives, across every node in the
target at once. A node that goes unreachable mid-follow is reported rather
than dropped silently.

## See also

- [`spinloop status`](status.md) — what each engine is
- [`spinloop metrics`](metrics.md) — what they are doing with the hardware
- [`spinloop serve`](serve.md) — the log of an engine you are running in the foreground
