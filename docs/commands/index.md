# Commands

One page per command. `spinloop version` prints the version, and `spinloop
help` the usage summary.

| Command | What it does |
| ------- | ------------ |
| [`spinloop status`](status.md) | What every engine you run is doing, one row each — a fleet, or one cloud node |
| [`spinloop dashboard`](dashboard.md) | The live tiled view of the same, with the keys to drive it |
| [`spinloop metrics`](metrics.md) | What each engine is doing with its hardware, and what it has cost |
| [`spinloop logs`](logs.md) | What each engine has said — a daemon's log file, a cloud node's log store, or the fleet's gateway itself |
| [`spinloop code`](code.md) | Launch the active harness — a one-word shortcut for `spinloop harness open` |
| [`spinloop harness`](harness.md) | Configure the agent (add, remove, apply, unapply, show, export), launch it (open), and set the default (config) |
| [`spinloop provider`](provider.md) | Work with the provider catalogue (list, init) |
| [`spinloop serve`](serve.md) | Run the inference server for the model a `Spinloop` names |
| [`spinloop model`](model.md) | Start, stop, inspect, and list daemon model instances and aliases |
| [`spinloop daemon`](serve.md#the-control-api-and-spinloop-daemon) | Supervise an engine over the [control API](../http-api.md), so anything that can reach the machine can start, stop, and watch it |
| [`spinloop up`](up.md) | Start the engine this directory holds: the fleet, or the `Spinloop`'s server |
| [`spinloop fleet`](fleet.md) | Drive the engines on every machine you run: start, stop, deploy, route |
| [`spinloop gateway`](gateway.md) | Serve the fleet under one OpenAI-compatible endpoint |
| [`spinloop factory`](factory.md) | Work a backlog of items against the fleet, at the pace the run declares |
| [`spinloop work`](work.md) | Drive the factory's work list from the shell: add, list, logs, abort, retry, remove, priority — or watch it live on `board` |
| [`spinloop workflow`](workflow.md) | List, pull, show, and remove repository-backed workflows in spinloop's local cache |
| [`spinloop cloud`](cloud.md) | Run the model on a cloud GPU that stops when you do |
| [`spinloop runtime`](runtime.md) | Deploy a custom Node.js 22 TypeScript Strands agent on AgentCore Runtime V2, and report what is deployed |
| [`spinloop hf`](hf.md) | Write a `Spinloop` for a Hugging Face model, from its page reference |
| [`spinloop alias`](alias.md) | Name a `Spinloop` so the name works anywhere a path does |
| [`spinloop unalias`](unalias.md) | Drop a registered name |
| [`spinloop completion`](completion.md) | Tab completion for your shell |
