# The items file

The items file (`work.yaml` by default) is the factory's backlog: a list of
items, each describing one unit of work. Most operators never hand-edit this
file. Items arrive through [`spinloop work add`](../commands/work.md), the
[live board](../commands/work.md#watching-the-board), or
[GitHub Actions](https://github.com/spinloop-ai/github-actions). The file
format is documented here for the cases where you do need to read or write it
directly.

```yaml
# work.yaml
- id: fix-the-parser
  prompt: fix the failing tests
  dir: ./parser
  model: qwen3-27b

- id: add-release-notes
  workflow: design-build       # a workflow from workflows.yaml, instead of a prompt
  dir: ./release-notes

- id: bump-the-deps
  prompt: run the dependency upgrade and resolve the breakages
  dir: ./
  priority: 10                 # optional; higher first
  tags:                        # optional; pacing labels the concurrency limits count
    - kind=batch
```

The file is found at `./work.yaml` in the working directory, or named with
`--items <path>`. It is re-read while the factory runs: a new item enters
the backlog, and an item dropped from the file keeps its recorded end.

## Fields

| Field      | Required? | Meaning |
| ---------- | --------- | ------- |
| `id`       | yes       | Unique in the file; the state and the per-item log are keyed by it. No path separators or dot segments |
| `prompt`   | one of `prompt`/`workflow` | The task the agent is given, whole. Beside a `workflow`, the item's brief is appended to the first subsequent agent step |
| `workflow` | one of `prompt`/`workflow` | A [workflow name](workflows.md) from `workflows.yaml`, or a qualified repository/path ID: a named sequence of steps in the item's workspace |
| `dir`      | yes       | The item's own directory: everything the factory keeps about that item's launch lives under it |
| `model`    | no        | The model the item's agent runs against, as the gateway serves it; the run's default (`factory.yaml`'s `model:`) when absent |
| `priority` | no        | An integer, higher first; items of one rank go in file order |
| `tags`     | no        | `key=value` pairs, pure pacing labels: the run's concurrency limits count the items carrying a tag against that tag's limit |

An item carries `prompt`, a `workflow`, or both. With both, the item's
prompt is appended to the first subsequent agent step's own prompt; later
agent steps carry their definitions alone, and shell steps run unchanged.
An item with neither is a fault naming the item unless `factory.yaml` sets
`workflow.default`. The old item-level `instructions` field is refused
rather than accepted as an alias for `prompt`.

A file the factory cannot parse stops it before it works an item, naming
the fault. `run` belongs to a workflow step, not to an item or the add API.

## See also

- [Run a software factory](../guides/software-factory.md): operating the factory
- [The factory files](factory-files.md): `factory.yaml`, `workflows.yaml`, `context.yaml`
- [`spinloop work`](../commands/work.md): adding and managing items from the shell
- [Workflows](../guides/workflows.md): named sequences of steps
