# spinloop

`spinloop` points your coding agent at any model — local or hosted — with one
command. Tell it the provider you want and it configures the agent for you,
merging the settings into the config you already have instead of clobbering it.

New here? Start with **[Getting started](getting-started.md)** — install to
launched agent in a couple of minutes.

## One file, every machine

A `Spinloop` file names a model and an engine. Commit it beside the code:

```dockerfile
# Spinloop
PROVIDER llamacpp
MODEL    unsloth/Qwen3.6-35B-A3B-GGUF:UD-Q4_K_XL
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
| [Work a backlog](guides/work-items.md) | A file of work items, worked by one-shot agents at the pace the run declares |
| [Workflows](guides/workflows.md) | Items as named sequences of steps — design, implement, review — the item's workspace the handoff between them |
| [The workspace store](guides/workspace-store.md) | An item's durable files: every attempt works a clean scratch, and only a clean end syncs back |
| [Command reference](commands/index.md) | A page per command |
| [Troubleshooting](troubleshooting.md) | The things that go wrong, and how to tell which |
| [FAQ](faq.md) | The questions asked most |
