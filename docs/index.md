# spinloop

Sovereign inference in a single binary. Spin up your agent loop. Scale to a
self-hosted software factory when you're ready.

New here? Start with **[Getting started](getting-started.md)** — install to
launched agent in a couple of minutes.

## What people use it for

- Run a model on your laptop and [point your coding agent at it](guides/harness.md)
- [Serve a GPU box on the LAN](guides/fleet.md) to the whole team, watched from one board
- [Run a model too big for your machine](guides/cloud.md) on a cloud GPU that stops when you do
- [Run a software factory](guides/software-factory.md): hand the fleet a queue of work and come back to a stream of changes
- [Give every tool one endpoint](guides/gateway.md): the whole fleet behind a single OpenAI-compatible URL

## One file, every machine

A `Spinloop` file names a model and an engine. Commit it beside the code:

```dockerfile
# Spinloop
PROVIDER llamacpp
MODEL    unsloth/Qwen3.6-35B-A3B-GGUF:UD-Q4_K_XL
CONTEXT  128k
PARAM    temp = 0.7
```

`spinloop serve` runs it here. `spinloop code` points your agent at it. The
same file targets a machine on your LAN, a cloud GPU that stops when you do,
or a hosted API — change `PROVIDER` and nothing else. Name it with
`spinloop alias` and the short name works wherever a path goes.

## Where next

| | |
| --- | --- |
| [Serve a model locally](guides/local-serving.md) | Run an inference engine on this machine from a `Spinloop`, and point the agent at it |
| [Open your coding agent](guides/harness.md) | Configure the agent for a provider and model, and launch it |
| [From a Hugging Face model](guides/hugging-face.md) | Turn a model page's reference into a `Spinloop` that serves it |
| [Run a daemon node](guides/daemon.md) | Keep an engine supervised over the HTTP control API, so anything can start, stop, and watch it |
| [Deploy to a cloud GPU](guides/cloud.md) | The same `Spinloop`, on a machine that stops when you do |
| [Run a fleet](guides/fleet.md) | One spinloop observing and driving every machine you run |
| [Serve the fleet as a gateway](guides/gateway.md) | The whole fleet under one OpenAI-compatible endpoint |
| [Run a software factory](guides/software-factory.md) | A file of work items, run by one-shot agents at the pace the run declares |
| [Workflows](guides/workflows.md) | Items as named sequences of steps — design, implement, review — the item's workspace the handoff between them |
| [The workspace store](guides/workspace-store.md) | An item's durable files: every attempt works a clean scratch, and only a clean end syncs back |
| [Command reference](commands/index.md) | A page per command |
| [Troubleshooting](troubleshooting.md) | The things that go wrong, and how to tell which |
| [FAQ](faq.md) | The questions asked most |
