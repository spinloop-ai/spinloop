# spinloop status

What every engine you run is doing, one row each — whether that is a fleet of
machines, a single cloud node, or both.

```sh
spinloop status                       # the fleet.yaml in this directory
spinloop status --fleet ./cluster.yaml
spinloop status --node prod            # one cloud node, no file needed
spinloop status --daemon http://127.0.0.1:4242 --instance-id engine-1
spinloop status --daemon "unix://$HOME/.config/spinloop/daemon/spinloop.sock"
```

```
NODE     STATE         SERVING
studio   running       llamacpp  qwen3-27b  (up 2h 14m)  (active 3m ago)  (1.40.0)
gpu-box  stopped
prod     running       vllm  org/model  (active 12s ago)  (1.41.0)  (kept 3h 20m)  http://198.51.100.1:8000/v1
dead     unreachable   dial tcp 198.51.100.9:4242: connect: connection refused
```

Nodes are queried concurrently, so the command takes as long as the slowest
one rather than all of them added up. A node that cannot be reached is a row
saying why, not a failure: one unreachable machine never blanks the rest, and
the command still succeeds.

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

An explicit `--daemon` or `--daemon-socket` selects direct mode and cannot be combined with `--node` or `--fleet`. Ambient `SPINLOOP_DAEMON_URL` and `SPINLOOP_DAEMON_SOCKET` do not select direct mode on their own. Use `--api-token-file` or `--token-env` for an explicit bearer token; ambient `SPINLOOP_API_TOKEN` is not a fallback. UDS requires an owner-only socket and parent directory and never falls back to TCP. Direct status retains the table format; `model status` remains raw JSON.

`--fleet` names the fleet and `--node` the node within it, so the pair
narrows the table to that node's row alone — and a name the named file lacks
fails naming it and its nodes. Beside a *discovered* `fleet.yaml`, a name the
file lacks falls back to a cloud node of that name. With none of them
resolvable the command fails naming all of them — it does not go
looking for an engine on the machine you are sitting at. To watch a local
engine, [`spinloop serve`](serve.md) shows the one it runs; to read it from
elsewhere, run
[`spinloop daemon`](serve.md#the-control-api-and-spinloop-daemon) and name
that machine in a `fleet.yaml`.

## What a row says

- **state** — `idle`, `running`, `stopped` or `crashed`, or the reason the
  node did not answer.
- **serving** — the runner and model, then how long it has been up, how long
  since it last did work, and the spinloop version of the daemon running it.
- **not ready** — the engine's process exists but it has not answered its own
  health check, so it is not servable yet however long its uptime says. A
  cloud node whose endpoint the control plane reports unhealthy reads
  the same way.

A node that runs on a cloud instance adds what only it can report: the
release on it, where its engine answers, and how long it is retained. A daemon
node shows none of those — it has no answer for them — and the row is shorter
for it.

## Which flags apply to which nodes

| flag | applies to |
| --- | --- |
| `--node`, `--fleet`, `-O`/`--spinloop` | every target |

`status` takes no flag that only some node kinds can answer. `metrics` and
`logs` do — see their pages.

## See also

- [`spinloop dashboard`](dashboard.md) — the same facts, live and interactive
- [`spinloop metrics`](metrics.md) — what the engines are doing with the hardware
- [`spinloop logs`](logs.md) — what they have said
- [`spinloop fleet`](fleet.md) — driving the nodes rather than reading them
