# A backlog you can actually run

[`spinloop factory`](../../docs/commands/factory.md) working a
one-item backlog against a real (if fake-engined) gateway, with a
[`factory.yaml`](factory.yaml) shaping the launch — so you can see what an
item's environment and lifecycle hooks actually do before pointing this at
real work.

This example holds no gateway of its own: it points at
[`examples/gateway-docker`](../gateway-docker/), which is real enough for
this — a real `spinloop gateway` in front of two real daemons, answering
OpenAI-shaped chat completions from a fake engine. An opencode or Pi launch
through it gets back a real (canned) reply, not a connection refused.

```sh
# once, in examples/gateway-docker/
cp .env.example .env
docker compose up -d --build
set -a && . ./.env && set +a

# from this directory — picks up ./work.yaml and ./factory.yaml, both by
# being the defaults beside the command
spinloop factory --fleet ../gateway-docker/fleet.yaml -l
```

In another terminal:

```sh
spinloop work list --url http://127.0.0.1:4010
```

`describe-repo` runs once admitted — its actual working directory is
`workspace/`, the attempt's scratch: wiped at every attempt and mirrored
from the item's [workspace store](../../docs/guides/workspace-store.md)
(empty here, since the item has never stored anything), hence `work.yaml`'s
instructions reading `../README.md` rather than one already in its cwd.
`factory.yaml`'s `startup` sets a throwaway git identity before the agent
starts, and its `shutdown` line lands in the kept log after the agent's own
output:

```sh
cat work.yaml.logs/describe-repo.log
```

After a clean run the item's durable half stands beside the scratch:
`workspace-store/` is the store every *next* attempt mirrors — retry the
item and its agent starts from exactly what this one ended with.

## Trying `--dispatch docker`

The same backlog, the same `factory.yaml`, the agent in a container instead
of a bare process — build the image once, from the repository root:

```sh
docker build -t spinloop-agent:local -f ../../images/agent/Dockerfile ../../images/agent

spinloop factory --fleet ../gateway-docker/fleet.yaml -l \
  --dispatch docker --dispatch-image spinloop-agent:local
```

`docker ps` shows the container while `describe-repo` runs. Everything else —
the work list, the log, `factory.yaml`'s hooks — is the same either way; that
sameness is the point of `--dispatch` being one flag rather than two
different things to learn.

## The files

| File | What it is |
| --- | --- |
| [`work.yaml`](work.yaml) | One item: read this directory's own README and summarise it, against the `fake-model` the stack's gateway serves. Its `dir` is the item's own directory; the agent works in `dir/workspace/`, the scratch mirrored from the item's workspace store. |
| [`factory.yaml`](factory.yaml) | The `--dispatch` backend, the harness, the run's `concurrency`, a base directory for items' own `dir`, the [workspace store](../../docs/guides/workspace-store.md) (commented — the local default is used), environment variables, and `startup`/`shutdown` scripts — a flag on the command line still wins over its `dispatch:`/`harness:`/total. Found automatically, beside `work.yaml`. |

## See also

- [`examples/factory-workflows/`](../factory-workflows/) — the same
  gateway, a backlog whose item runs a named workflow of steps, each its
  own launch in the item's workspace
- [`spinloop factory`](../../docs/commands/factory.md) — the
  command this example drives, `--dispatch` and `factory.yaml` included
- [`examples/gateway-docker/`](../gateway-docker/) — the gateway this points
  at, and what is real and fake about it
- [`images/agent/`](../../images/agent/) — the official image `--dispatch
  docker` runs
