# spinloop metrics

What every engine you run is doing with its hardware — resource use, token and
request counters, and what the node it runs on is.

```sh
spinloop metrics                      # the fleet.yaml in this directory
spinloop metrics --fleet ./cluster.yaml
spinloop metrics --node prod           # one cloud node, no file needed
spinloop metrics --daemon http://127.0.0.1:4242 --instance-id engine-1
spinloop metrics --daemon "unix://$HOME/.config/spinloop/daemon/spinloop.sock" --watch
spinloop metrics -w                   # redraw in place every 60 seconds
spinloop metrics --cost               # add what each priceable node has spent
```

## Which target

The target can be named in these ways:

| | target |
| --- | --- |
| `--node <name>` (`-n`) | that node of the fleet in force; with no fleet named, a cloud node on the control plane when none holds the name |
| `--fleet <path>` (`-f`) | that fleet file |
| `--daemon <endpoint>` | one daemon directly, using an HTTP(S) URL or a `unix://<path>`/`unix:<path>` endpoint |
| `--daemon-socket <path>` | legacy explicit Unix socket target; prefer `--daemon unix:<path>` |
| `SPINLOOP_FLEET` | that fleet file, where the flag is absent |
| neither | the `fleet.yaml` in the working directory |

An explicit `--daemon` or `--daemon-socket` selects direct mode and cannot be combined with `--node` or `--fleet`. Ambient `SPINLOOP_DAEMON_URL` and `SPINLOOP_DAEMON_SOCKET` do not select direct mode on their own. Use `--api-token-file` or `--token-env` for an explicit bearer token; ambient `SPINLOOP_API_TOKEN` is not a fallback. UDS requires an owner-only socket and parent directory and never falls back to TCP. `--watch` works with a direct daemon; `--cost` remains cloud-only and is ignored for it.

`--fleet` names the fleet and `--node` the node within it, so the pair
narrows the read to that node alone — and a name the named file lacks fails
naming it and its nodes. Beside a *discovered* `fleet.yaml`, a name the file
lacks falls back to a cloud node of that name. With none of them resolvable
the command fails naming all of them.

## Formats

`--format` selects one of four. All four report the same facts; they differ in
how much of the screen they spend.

| format | what it draws |
| --- | --- |
| `gauge` (default) | a header line per node, then the current reading as gauges |
| `bar` | the same, with each series as a sparkline of the retained history |
| `table` | every fact on its own line, then the counters and figures |
| `json` | one object per node, for a program to read |

`table` is the one to use when you want everything a node can say:

```
node:         prod
state:        running
instance:     i-0abc123
instanceType: g6e.xlarge
runner:       llamacpp
model:        org/qwen3-27b
version:      1.41.0
endpoint:     http://198.51.100.1:8000/v1
uptime:       2h 15m 0s
active:       2m 5s ago

  running:          1
  prompt tokens:    12000
  …
```

## Which flags apply to which nodes

Some facts only one kind of node has. A flag that asks for one applies to the
nodes that can answer it and leaves the rest exactly as they read without it —
a fleet of daemons asked for a cost shows no cost and still succeeds.

| flag / field | cloud node | daemon node |
| --- | --- | --- |
| `--cost` | priced from its instance type and region | — |
| `instance`, `instanceType` | reported | — |
| `version` | reported | — |
| `endpoint` | reported | — |
| everything else | reported | reported |

A daemon node runs on a machine you already own: it has no hourly rate, no
instance id, and no address the control plane publishes. Its release is on its
[status](status.md) row instead.

## Watching

`-w`/`--watch` redraws every 60 seconds, clearing the screen each time rather
than accumulating scrollback, and exits cleanly on interrupt. For an
interactive view that also drives the nodes, use
[`spinloop dashboard`](dashboard.md).

## See also

- [`spinloop status`](status.md) — what each engine is, one row each
- [`spinloop logs`](logs.md) — what they have said
- [`spinloop dashboard`](dashboard.md) — these readings, live and interactive
