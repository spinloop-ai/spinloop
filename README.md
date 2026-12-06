<p align="center">
  <img src="docs/img/spinloop_logo.png" alt="spinloop" width="512">
</p>

<p align="center">
  Spin up your agent loop.<br>
  <em>Your own software factory, running on inference you control.</em>
</p>

<p align="center">
  <code>spinloop</code> runs a fleet of LLMs on your own hardware (local, LAN,
  Tailscale, or a cloud GPU that starts/stops when you do) and works a backlog against
  it. Each item is delivered by an agent running against your inference fleet.
  From one file you serve a model, point any coding agent at it, or turn a
  queue of work into changes.
</p>

---

```sh
brew install spinloop-ai/tap/spinloop
```

## Why spinloop

Your coding agent is only as good as the model behind it, and the model you
want changes by the day — a frontier model on OpenRouter for the hard stuff, a
local Qwen on llama.cpp when you're offline, Claude on Bedrock for work.
Switching between them should take a second. It usually doesn't.

Every agent keeps its config somewhere different, in a shape of its own.
Pointing one at a new provider means opening that file by hand and getting four
things exactly right: the base URL, the model id, the package it loads, and the
name of the environment variable holding your key. One stray brace and the agent
won't start. Local models are the worst of it — each runtime has its own ports,
model refs and quirks, and the details don't live anywhere you can consult them.

`spinloop` is the supply line for your coding agent. Tell it the provider you
want and it configures the agent for you: one command picks any model from a
built-in catalogue, merges the settings into what you already have without
touching the rest, and reads secrets from a local `.env` instead of hard-coding
them into your config.

## Serve a model

### 1. On this machine

A `Spinloop` says what to run. It travels with the project, like a Dockerfile:

```dockerfile
# Spinloop
PROVIDER llamacpp
MODEL    unsloth/Qwen3.6-35B-A3B-GGUF:UD-Q4_K_XL   # HF repo, or a .gguf path
CONTEXT  32768
```

```sh
spinloop serve              # runs llama-server with that model
```

llama.cpp, vLLM, MTPLX, oMLX and Unsloth Studio all run from those same few
lines — change `PROVIDER` and the same file serves the model on a different
engine.

<p align="center">
  <img src="docs/img/serve_metrics.png" alt="The spinloop serve view: Gemma4 running locally under llama.cpp, with live engine and machine metrics" width="900">
</p>

### 2. On every machine you own

`spinloop serve` holds a terminal open for as long as the model runs.
`spinloop daemon` doesn't — leave it on a machine and that machine serves a model
whenever you want one.

```sh
spinloop daemon     # on each machine that will serve; ready on :4242
spinloop status     # on your machine: one row per node
spinloop dashboard  # the same fleet, as a board you leave open
```

Start the whole fleet with `spinloop up`, or one node with `spinloop fleet start gpu-box`.

<p align="center">
  <img src="docs/img/fleet_dashboard.png" alt="The spinloop dashboard: four nodes serving Qwen3.8-27B under llama.cpp, and a fifth cloud node not yet deployed" width="900">
</p>

### 3. On a cloud GPU, for as long as you need one

`spinloop cloud` drives a scale-to-zero instance in your own AWS account: it
boots when you ask, loads the model, and stops itself once you stop using it.

```sh
spinloop cloud start     # boot, wait for the model to load, print the endpoint
spinloop cloud keep 4h   # hold it against the idle sweep while you work
spinloop cloud stop      # terminate now, rather than waiting for the idle timer
```

## Then point your agent at it

Wherever the model ended up, launch is one word:

```sh
spinloop code
```

`spinloop code` launches the active harness; give it `-O` (or a `Spinloop`
path) and it applies that file first. Under the hood it is `spinloop harness
open`, so `harness apply` is there when you want to apply the file once and keep
launching separately.

spinloop configures three harnesses — opencode, Pi and lucinate — and you choose
which at launch. It also serves a plain OpenAI-compatible endpoint, so OpenClaw,
Hermes, or any other client that speaks it can use the model directly, with no
harness configuration needed.

Not serving it yourself? `spinloop code` still works: add the hosted model once
with `spinloop harness add -p openrouter -m deepseek/deepseek-v4-flash`, then
launch it the same one word.

Beyond one model at a time, `spinloop orchestrator` works a whole backlog of
items across the fleet, each a one-shot agent a [GitHub Action or the `work`
CLI](docs/commands/work.md) drops into the queue.

## Supported providers

The catalogue ships with every provider below. Name one with `-p` and `spinloop`
fills in the base URL, package and key variable for you. Run
`spinloop provider list` to see them, and
`spinloop provider list --models <provider>` to fetch live model ids.

| Provider | `-p` name | What it is |
| --- | --- | --- |
| OpenRouter | `openrouter` | Hosted model aggregator — hundreds of models behind one key |
| AWS Bedrock | `amazon-bedrock` | Claude and other models, authenticated with your AWS credentials |
| Google Vertex AI (Gemini) | `google-vertex` | Gemini models on GCP, via your Google credentials |
| Google Vertex AI (Claude) | `google-vertex-anthropic` | Anthropic Claude on GCP, via your Google credentials |
| Ollama | `ollama` | Local Ollama server |
| llama.cpp | `llamacpp` | Local (or remote) llama-server |
| oMLX | `omlx` | Local oMLX server on Apple Silicon |
| vLLM | `vllm` | Local or self-hosted vLLM server |
| MTPLX | `mtplx` | Local MTPLX server on Apple Silicon |
| Unsloth Studio | `unsloth` | Local Unsloth Studio server |
| OpenAI-compatible | `openai-compatible` | Any endpoint that speaks the OpenAI API |

Need one that isn't listed? You can add your own — see
[Adding providers and models](docs/commands/provider.md).

## Documentation

Full documentation is at [docs.spinloop.ai](https://docs.spinloop.ai):

- [Getting started](docs/getting-started.md) — install to launched agent, end to end
- [The `Spinloop` file](docs/spinloop-file.md) — full syntax and examples
- [Command reference](docs/commands/index.md) — a page per command
- [Guides](docs/index.md#where-next) — local serving, daemon nodes, cloud deployment, fleets, the gateway, and more
- [Examples](examples/) — ready-to-apply Spinloops, with walkthroughs

## Contributing

Issues and pull requests are welcome. The
[development guide](docs/maintainer/development.md) explains how to add a
provider or a harness, and what a change needs before it can be merged.

## License

[Apache-2.0](LICENSE).
