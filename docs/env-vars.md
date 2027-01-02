# Environment variables

The environment variables spinloop reads. Secrets (API keys, tokens) are resolved
from the environment or a `.env` beside the Spinloop — never written into an
`Spinloop` or a `fleet.yaml`/config file.

## spinloop's own

| Variable | Used by | Meaning |
| --- | --- | --- |
| `SPINLOOP_CONFIG_DIR` | everything | spinloop's config directory, used **verbatim** (no `spinloop` segment appended). Overrides `XDG_CONFIG_HOME` and `~/.config`. Everything spinloop owns lives here: `config.json` (default-harness preference + alias registry), the stored control-plane credential, the `keystore/` file credential store, the daemon state dir, and the CDK source cache. Nothing about the cloud's nodes lives here — those are the control plane's own record. Set it when there is no usable `$HOME` — e.g. a systemd service. See [config resolution](#config-directory-resolution). |
| `SPINLOOP_HARNESS` | all harness commands | Which harness to configure/launch (`opencode`, `pi`, `lucinate` or `strands`). Precedence: `--harness`/`-H` flag > `SPINLOOP_HARNESS` > stored preference > `opencode`. |
| `SPINLOOP_ALIAS` | every command that takes a Spinloop path | A name registered with [`spinloop alias`](commands/alias.md), used when the command is given no path. Precedence: the path or alias argument > `SPINLOOP_ALIAS` > `./Spinloop`. It holds a registry name, never a path, and a same-named file in the working directory does not shadow it. It decides *which* Spinloop is the default, not *whether* one is applied — a bare `spinloop harness open` still applies nothing, and `spinloop alias` ignores it. |
| `SPINLOOP_PROVIDERS` | `spinloop provider list`, `spinloop harness add`, `spinloop harness apply`, … | Path to a `providers.yaml` that overrides the built-in catalogue. Precedence: `--providers` flag > `SPINLOOP_PROVIDERS` > embedded. |
| `SPINLOOP_BASE_URL` | `spinloop harness add`, `spinloop harness apply` | Base-URL override for the provider being configured. Precedence: `--base-url`/`-u` > `SPINLOOP_BASE_URL` > the provider's own option var > the catalogue default. |
| `SPINLOOP_FLEET` | every command that takes `--fleet` | The fleet file to act on, for a shell that works one fleet all day. Precedence: `--fleet`/`-f` flag > `SPINLOOP_FLEET` > `./fleet.yaml` in the working directory. It counts as naming the file explicitly, the way `SPINLOOP_ALIAS`'s Spinloop does: it beats a `fleet.yaml` in the working directory, and `--node` narrows within the file it names, with no fall-through to the control plane — only a *discovered* `fleet.yaml` answers to the plane. Not the [Lambda-hosted gateway](commands/gateway.md#hosting-it-on-aws-lambda)'s variable: the function serves the file `SPINLOOP_FLEET_PATH` names, and never reads this one. |
| `SPINLOOP_DAEMON_URL` | `spinloop model`; explicit endpoint resolution for `spinloop logs`, `status`, and `metrics` | Daemon control API endpoint. Precedence: `--daemon` flag > `SPINLOOP_DAEMON_URL` > `http://127.0.0.1:4242`. Accepts HTTP(S) URLs and `unix://<path>` or `unix:<path>` UDS endpoints. Non-loopback TCP calls require HTTPS and an explicitly selected bearer token. |
| `SPINLOOP_DAEMON_SOCKET` | `spinloop model`; explicit endpoint resolution for `spinloop logs`, `status`, and `metrics` | Deprecated compatibility setting for a daemon control API Unix socket path. Precedence: hidden `--daemon-socket` flag > `SPINLOOP_DAEMON_SOCKET`. Prefer a `unix:` endpoint on `--daemon` or `SPINLOOP_DAEMON_URL`; it is mutually exclusive with either. UDS clients require an owner-only socket and parent directory; tokenless access relies on that boundary. |
| `SPINLOOP_API_TOKEN` | `spinloop daemon`, `spinloop serve` (API mode) | Bearer token for the daemon control API. One of three peer sources, alongside `--api-token-file` and `--api-token`; two at once is an error. From a service manager prefer the file form — see [serve](commands/serve.md). A non-loopback listen without any of them refuses to start. The [work list API](commands/factory.md#the-work-list-api) does not read this variable — its token is `SPINLOOP_WORK_API_TOKEN` below. |
| `SPINLOOP_GATEWAY_API_TOKEN` | `spinloop gateway`, `spinloop gateway deploy`, `spinloop gateway status`, hosted factory supervisor | Bearer token for the [gateway](commands/gateway.md)'s callers. `gateway deploy` sets it on the function at deploy time (never in the ZIP, the command line, or the stack outputs). Deploy sources are `--api-token`, exported `SPINLOOP_GATEWAY_API_TOKEN`, exported `OPENAI_API_KEY`, then both variables from the working directory's `.env`; explicit flags and exported variables beat `.env`. `OPENAI_API_KEY` is the fallback when the gateway-specific variable is not set. `gateway status` also uses the fleet file gateway section's `tokenEnv` and the `.env` beside the fleet file. |
| `SPINLOOP_WORK_API_URL` | every `spinloop work` subcommand | The [work list API](commands/factory.md#the-work-list-api)'s base address, where `--url` is not given — the environment counterpart of `SPINLOOP_WORK_API_TOKEN` below. Precedence: `--url` > `SPINLOOP_WORK_API_URL`; a command given neither fails, naming both. |
| `SPINLOOP_WORK_API_TOKEN` | every `spinloop work` subcommand, `spinloop factory` | The [work list API](commands/factory.md#the-work-list-api)'s bearer token — the API the work commands call and the factory serves, whose own variable this is: the daemon's `SPINLOOP_API_TOKEN` and the gateway's `SPINLOOP_GATEWAY_API_TOKEN` are not sources of it. One of three peer sources, alongside `--api-token-file` and `--api-token`; two at once is an error. `spinloop factory` reads it for the API it serves; the work commands read it for the API they call. A non-loopback listen without any of them refuses to start. |
| `SPINLOOP_CLOUD_KEYSTORE` | `spinloop cloud auth` | Set to `file` to keep the stored control-plane credential in the owner-only file under the config directory, even where an OS keystore is reachable — the opt-out for a machine whose keystore is locked or unreachable. Unset, the OS keystore is used where available. See [credentials](commands/cloud.md#credentials). |
| `SPINLOOP_LOG_LEVEL` | `spinloop daemon`, `spinloop serve` | How much spinloop records about the control API and the supervised engine: `debug`, `info` (default), `warn` or `error`. Precedence: `--log-level` flag > `SPINLOOP_LOG_LEVEL` > `info`. An unrecognised value refuses to start rather than falling back to the default. Under `spinloop serve` the `.env` beside the Spinloop can set it; the daemon reads no Spinloop, so there it comes from the environment its service manager gives it. Records go to stderr; see [what gets logged](commands/serve.md#what-gets-logged). |
| *(per-node, named by `tokenEnv`)* | `spinloop fleet` | A fleet node's bearer token. `fleet.yaml` names the variable rather than holding the value; it resolves from the environment, then the `.env` beside the fleet file. See [the fleet file](fleet-file.md#tokens). |
| *(per-node, named by `engineTokenEnv`)* | `spinloop fleet`, `spinloop harness open` | The key a fleet node's **engine** is gated with. Resolved the same way, and supplied by the client when it starts that engine — so the node holds no key of its own and the two ends cannot disagree. For a `kind: cloud` node it is only a fallback: the key comes from the control plane. See [the fleet file](fleet-file.md#tokens). |
| *(fleet-wide, named by `apiKeyEnv`)* | `spinloop fleet`, `spinloop harness open`, `spinloop gateway` | The fallback key for a `kind: cloud` node's engine, used only when the control plane cannot supply that node's key, for every cloud node that does not name its own `engineTokenEnv`. Resolved the same way. See [the fleet file](fleet-file.md#tokens). |

For top-level `spinloop logs`, `status`, and `metrics`, `SPINLOOP_DAEMON_URL` and `SPINLOOP_DAEMON_SOCKET` do not select direct mode by themselves. An explicit `--daemon` or legacy `--daemon-socket` flag is required; once selected, the same endpoint precedence, UDS validation, and conflict rules as the model commands apply.

## Cloud (`spinloop cloud`)

| Variable | Meaning |
| --- | --- |
| `SPINLOOP_CLOUD_START_URL` | Override the start Lambda Function URL from the cloud config. |
| `SPINLOOP_CLOUD_STOP_URL` | Override the stop Lambda Function URL. |
| `SPINLOOP_CLOUD_DEPLOY_URL` | Override the deploy Lambda Function URL. |
| `SPINLOOP_CLOUD_STATS_URL` | Override the stats Lambda Function URL. |
| `SPINLOOP_CLOUD_ENV_URL` | Override the env Lambda Function URL. |
| `SPINLOOP_CLOUD_UPDATE_URL` | Override the update Lambda Function URL (drives `keep`). |
| `SPINLOOP_CLOUD_SCHEDULE_URL` | Override the schedule Lambda Function URL (drives `schedule`). |
| `SPINLOOP_CLOUD_REGION` | Override the AWS region (else `AWS_REGION`, else the region in the Function URL host). |
| `SPINLOOP_CLOUD_PACKAGE_MANAGER` | Pin the package manager (`pnpm`/`npm`) `spinloop cloud bootstrap`, `bake` and `gateway deploy` use. |
| `SPINLOOP_FLEET_PATH` | `spinloop gateway` in the Lambda runtime | The fleet file path the Lambda-hosted gateway serves. Default `/var/task/config/fleet.yaml` — the path the [function ZIP](commands/gateway.md#hosting-it-on-aws-lambda) bakes the fleet file and its sources under. |

These state the plane outright. Each overrides one endpoint of the plane your
credentials resolve; a complete-enough set (start and stop suffice) *is* a
plane, resolved with no stack read at all — which is how CI drives a plane
without permission to describe one. `--node <name>` is still required, and the
name you give *is* the node identifier the control plane acts on:

```sh
SPINLOOP_CLOUD_START_URL=... SPINLOOP_CLOUD_STOP_URL=... SPINLOOP_CLOUD_REGION=... \
  spinloop cloud start --node ci
```

## Standard variables spinloop honours

| Variable | Meaning |
| --- | --- |
| `XDG_CONFIG_HOME` | Base for spinloop's config dir (`$XDG_CONFIG_HOME/spinloop`) when `SPINLOOP_CONFIG_DIR` is unset. |
| `AWS_REGION` | AWS region for the cloud control calls when the cloud config names none. |
| `HF_TOKEN` | Hugging Face token. Read by `spinloop hf` (sent as a bearer for gated or private repos) and used to seed gated model weights during `spinloop cloud deploy`. Precedence in `hf`: `HF_TOKEN` > `HUGGING_FACE_HUB_TOKEN` > the token file. |
| `HUGGING_FACE_HUB_TOKEN` | Hugging Face token, the second of the two `spinloop hf` reads, after `HF_TOKEN`. |
| `HF_HOME` | Base of the Hugging Face home: its `token` file (third in `hf`'s token order) and, when `HF_HUB_CACHE` is unset, the hub cache lives at `$HF_HOME/hub`. |
| `HF_HUB_CACHE` | The Hugging Face hub cache `spinloop hf` checks for a copy already on disk, before the hub. Default `$HF_HOME/hub`, else `~/.cache/huggingface/hub`. |
| `HF_ENDPOINT` | The hub host `spinloop hf` reads repo metadata from. Default `https://huggingface.co`. |
| `LLAMA_CACHE` | llama.cpp's cache `spinloop hf` also checks for a copy already on disk — a model `llama-server` downloaded lives here, not in the hub cache. Default the platform's user cache directory (`~/.cache/llama.cpp` on Linux, `~/Library/Caches/llama.cpp` on macOS). |
| `OPENAI_API_KEY` | The key spinloop resolves for OpenAI-compatible, oMLX and MTPLX providers (from the environment or the adjacent `.env`). |
| `UNSLOTH_API_KEY` | The key for the `unsloth` provider: the `sk-unsloth-…` key Unsloth Studio prints when `unsloth run` starts. For a local Studio it can stay unset: spinloop then reads the key Studio stores under `~/.unsloth/studio/auth/`. Set it for a Studio on another machine. |

Each provider in the catalogue also names its own key variable (and sometimes a
base-URL or region variable); `spinloop provider list` shows the provider details, and the
key is resolved the same way — environment first, then the `.env` beside the
Spinloop.

## Config directory resolution

spinloop resolves its config directory once, in this order:

1. `SPINLOOP_CONFIG_DIR`, used verbatim;
2. `$XDG_CONFIG_HOME/spinloop`;
3. `~/.config/spinloop`.

If none of those can be determined — no override, no `XDG_CONFIG_HOME`, and no
resolvable home (as under a bare systemd service) — spinloop fails with an error
naming `SPINLOOP_CONFIG_DIR`, rather than silently reading or writing a bogus
path. This is why the cloud instance's `spinloop daemon` unit pins
`SPINLOOP_CONFIG_DIR=/var/lib/spinloop`.
