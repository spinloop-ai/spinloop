<p align="center">
  <img src="docs/img/spinloop_logo.png" alt="spinloop" width="512">
</p>

<p align="center">
  Spin up your agent loop. One CLI to run a fleet of LLMs on local machine / LAN / Tailscale or in AWS.
</p>

<p align="center">
  <code>spinloop</code> is a CLI for deploying models, observing them, fetching metrics and connecting them to your coding agent. A static, zero-dependencies binary you can run anywhere.
</p>

---

```sh
brew install spinloop-ai/tap/spinloop
```

`spinloop` runs a model where it suits you — on this machine, on any machine on
your network, or on a cloud GPU that exists only while you are using it — and
then points your coding agent at whichever one is serving it. A `Spinloop`
file describes the model once, and every step below works from that one
description.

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
model refs and quirks, and none of it is written down where you need it.

`spinloop` is the supply line for your coding agent. Tell it the provider you
want and it configures the agent for you: one command to pick any model from a
built-in catalogue, merging settings into what you already have without touching
the rest, with secrets read from a local `.env` and never hard-coded into your
config.

## Serve a model, then point your agent at it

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

### Then point your agent at it

Wherever the model ended up, this part is the same:

```sh
spinloop harness apply   # point your agent at that model
spinloop harness open    # launch the agent, now running it
spinloop code            # the same launch, in one word
```

opencode, Pi and lucinate are the harnesses spinloop configures, chosen when you
launch. The endpoint `spinloop serve` exposes is a plain OpenAI-compatible API,
so any client that speaks it — OpenClaw, Hermes, or anything else — can use the
model directly, without being configured as a harness.

Not serving it yourself? The same commands point an agent at a hosted model:
`spinloop harness add -p openrouter -m deepseek/deepseek-v4-flash`, then
`spinloop harness open`.

## Supported providers

Every provider below is built in — name it with `-p` and `spinloop` fills in the
base URL, package and key variable for you. Run `spinloop provider list` to see
them, and `spinloop provider list --models <provider>` to fetch live model ids.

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

Need one that isn't listed? Add it yourself — see
[Adding providers and models](docs/commands/provider.md).

## Documentation

The site is at [docs.spinloop.ai](https://docs.spinloop.ai); the source is the
[`docs/`](docs/) directory, built with MkDocs Material (`scripts/docs-serve.sh`
serves it locally).

- [Getting started](docs/getting-started.md) — install to launched agent, end to end
- [The `Spinloop` file](docs/spinloop-file.md) — full syntax and examples
- [Command reference](docs/commands/index.md) — a page per command
- [Guides](docs/index.md#where-next) — local serving, daemon nodes, cloud deployment, fleets, the gateway, and more
- [Examples](examples/) — ready-to-apply Spinloops, with walkthroughs

## Contributing

Issues and pull requests are welcome. Adding a provider, adding a harness, and
what a change needs before it can be merged are covered in
[`docs/maintainer/development.md`](docs/maintainer/development.md).

## License

[MIT](LICENSE).
