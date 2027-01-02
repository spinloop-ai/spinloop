# spinloop serve

Run the inference server for the model an [`Spinloop` file](../reference/spinloop-file.md)
names — so the same file that points your agent at a local model can also start
the server behind it.

```sh
spinloop serve              # reads ./Spinloop and runs its PROVIDER's server
spinloop serve path/to/Spinloop
spinloop serve qwen3.6-27b  # a name registered with `spinloop alias`
spinloop serve https://example.com/Spinloop   # a URL, fetched instead of read from disk
spinloop serve --dry-run    # print the command without launching the server
```

With no argument, `SPINLOOP_ALIAS` names the Spinloop before `./Spinloop` is tried —
see [`spinloop alias`](alias.md#naming-one-for-the-whole-shell).

It prints the command before running it, and never touches your agent's
config — pair it with [`spinloop harness apply`](harness.md#spinloop-harness-apply) to point the agent at the
server.

## On a terminal, the serve view

Run `serve` on a terminal and the engine runs under a full-screen view rather
than forwarding its output: the engine's **metrics** above, its **log** below,
and a footer naming the keys the view answers to.

- **Metrics** — the same facts the dashboard's node detail screen shows
  for the same engine: state and uptime, what is served, last active, and the
  resource series — CPU, RAM, each GPU's utilisation and memory, the
  engine's generation speed where it reports one, and its prompt progress
  while it processes a prompt — with
  every series drawn in both formats at once, each on one line: a gauge of
  the current reading beside the bar of its retained history. The speed row
  has no gauge — a rate has no ceiling to fill against — so its t/s figure
  stands where the gauges start and its sparkline joins the other bars in
  their column; between refreshes a lapsed figure reads 0.00 t/s and its
  sparkline empties from the right as the engine falls quiet, rather than
  vanishing. The Prompt row, by contrast, fills its gauge against the true
  100% ceiling and carries the percent with an estimated time remaining
  where one can be made; it is drawn only while a prompt is being
  processed. Below them, the
  token and request counters. The reading comes from the daemon the serve
  process runs in-process and refreshes on the dashboard's own local cadence;
  a reading the view could not renew is shown with its age.
- **Log** — the engine's own output, tailed and followed, so new lines appear
  as they are written. A line wider than the pane wraps onto continuation
  rows rather than being cut, so none of it is lost. An engine that has
  written nothing yet shows a waiting note, not an empty pane.
- **Footer** — the view's keys, and nothing the view cannot do. Starting,
  stopping, keeping and aborting are not among them: the engine is serve's
  own, and leaving is what stops it.

| Key | What it does |
| --- | ------------ |
| `↑` / `↓` | Scroll the log one line; a press at either end leaves the window where it is |
| `pgup` / `pgdown` | Scroll the log by a page |
| `f` | Pause and resume the log's follow — the metrics section keeps refreshing either way |
| `w` | Turn log wrapping on and off — off cuts a long line at the pane's width |
| `q` or `Ctrl+C` | Leave — stops the engine and exits serve |

While the log's window is on the newest line it sticks to the tail: new
output appears as it is written. Scrolled away from it, the window stays put
and the new lines accrue behind it. Scrolling moves by lines, so a wrapped
line leaves and returns to the pane whole, its rows together. Pausing the
follow holds the window, and resuming fetches whatever the engine wrote in
the meantime — nothing is lost.

The engine's own exit closes the view and serve exits with the engine's exit
status, exactly as a foreground serve does. When the engine dies on its own —
a `PARAM` the engine rejects at startup, above all — serve also writes the
last of the captured engine log to stderr before it exits, under a header
naming the log's path, so the engine's own error lines outlive the closed view
instead of leaving the console with a bare exit status. A stop on request and
a clean exit print nothing extra.

Under the view, the engine's stdout and stderr are captured to the same
`daemon/engine.log` [spinloop's daemon](#the-control-api-and-spinloop-daemon)
writes, from the engine's first line — so with `--api` the control API's log
endpoint serves the engine's output rather than reporting the log missing.

Off a terminal — piped or redirected — there is no view: the engine's output
is forwarded to serve's own stdio as before, and the printed command stays on
stdout. On a terminal the view owns stdout, so the command serve prints goes
to stderr there. `--dry-run` never opens the view.

## The engine comes from `PROVIDER`

`PROVIDER` already names the engine, so `serve` needs no keyword of its own —
the same way [`spinloop cloud deploy`](cloud.md) picks the engine for a cloud
GPU:

| `PROVIDER` | `serve` runs |
| ---------- | ------------ |
| `llamacpp` | `llama-server` |
| `omlx` | [oMLX](https://omlx.ai) on Apple Silicon |
| `vllm` | `vllm serve` (the model as its positional argument) |
| `mtplx` | [`mtplx serve`](https://mtplx.com) on Apple Silicon |
| `unsloth` | [`unsloth run`](#unsloth-studio) (Unsloth Studio) |

Any other provider is an error: `serve` launches a self-hosted engine, and the
rest of the catalogue names endpoints somebody else runs.

Each engine reads its `PRESET` — and its `PARAM` lines — in its **own** flag
vocabulary. That matters: llama.cpp's short aliases would rewrite another
engine's keys (`m` to `--model`, `c` to `--ctx-size`), so a preset is never
portable between engines, and neither are PARAM lines.

## PARAM: engine flags in the Spinloop

A `PARAM` passes one engine flag the Spinloop's typed instructions don't cover,
straight in the Spinloop. It is repeatable — one `key = value` per line — and is
read in the same flag vocabulary a `PRESET` is read in, so for a llama.cpp
Spinloop `ngl` becomes `--n-gpu-layers` and `fa` becomes `--flash-attn`, while
vLLM's and MTPLX's long-form keys (`gpu-memory-utilization`,
`context-window`, …) pass through unchanged. The key is a single token; the
value is the rest of the line, so it may hold spaces and `=` signs, and a flag
that takes none may be written bare instead of given an empty value:

```dockerfile
PROVIDER llamacpp
ALIAS    qwen3.8-27b
CONTEXT  131072
PARAM hf = unsloth/Qwen3.8-27B-GGUF:UD-Q5_K_XL
PARAM ngl = 99
PARAM fa = on
PARAM jinja
```

Each PARAM renders the way a preset's flag does: a flag that takes no value
renders bare, whether written bare (`PARAM jinja`) or given a truthy value
(`PARAM jinja = 1`), and a falsy value (`0`, `off`, `false`, `no`) omits the
flag altogether; an empty value on any other flag renders it bare too
(`PARAM mmap =` becomes `--mmap`). Where the same flag is set in more than one
place, the Spinloop's own instructions win, then a PARAM, then the preset —
`PARAM ctx-size = 65536` loses to `CONTEXT 131072`.

A PARAM may also name the model: for llama.cpp (`hf`/`model`/`hf-file`),
MTPLX (`model`) and Unsloth (`model`/`hf`/`hf-repo`), a PARAM with such a key stands in for `MODEL`, read the way a
preset's model reference is read — so a Spinloop with no preset file at all
still serves (and deploys) its model. vLLM takes its model positionally, so a
PARAM cannot stand in for `MODEL` there, and `serve` says exactly that.

The same PARAMs ride into [`spinloop cloud deploy`](cloud.md), which reads the
model and the runner's flags from them the way it reads a preset — dropping the
settings the cloud owns. See [the `Spinloop` file](../reference/spinloop-file.md) for the
full rules.

## Parallelism

`CONTEXT` always means the context window a **single request** gets, whatever
engine serves it. `PARALLEL` sets the number of concurrent request slots, and
`spinloop` translates it per engine so `CONTEXT`'s meaning holds everywhere:

| `PROVIDER` | `PARALLEL n` becomes | Effect on `CONTEXT` |
| ---------- | --------------------- | -------------------- |
| `llamacpp` | `--parallel n` | Scaled: `--ctx-size` becomes `context * n` |
| `vllm`     | `--max-num-seqs n` | Unscaled: `--max-model-len` is unaffected |
| `omlx`     | `--max-concurrent-requests n` | No context flag either way |
| `mtplx`    | `--max-active-requests n` | Unscaled: `--context-window` is unaffected |
| `unsloth`  | `--parallel n` | Unscaled: `--context-length` is unaffected |

The `llamacpp` scaling exists because llama.cpp's own `--ctx-size` is a total
KV-cache budget it divides across `--parallel` slots — so without help, asking
for `CONTEXT 128k` with two parallel slots would silently give each request
64k. `spinloop` compensates by scaling: `CONTEXT 128k` + `PARALLEL 2` renders
`--ctx-size 256000 --parallel 2`, so each slot still gets the 128k the Spinloop
asked for.

`vllm` and `mtplx` need no such compensation: both share one dynamically-sized
KV-cache pool across concurrent requests via continuous batching rather than
dividing a fixed budget per slot, so their own context settings
(`--max-model-len`, `--context-window`) are already a per-request ceiling —
`PARALLEL` only caps how many requests run at once. `omlx` has no context flag
at all, so there is nothing to compensate there either. `unsloth` runs
llama.cpp underneath, but with one KV cache shared by every slot
(`--kv-unified`), so a single request can use the whole `--context-length`
and it is not scaled either.

If `PARALLEL` is left out entirely, it changes nothing — no `--parallel`-family
flag is added, and `CONTEXT` maps to the engine's context flag exactly as it
always has. It only applies to a Spinloop-stated `CONTEXT`: a `PRESET`'s (or a
PARAM's) own `ctx-size`, left unstated by the Spinloop, is not retroactively
scaled — the preset is trusted to already account for its own slots. Like
`CONTEXT`, `PARALLEL` overrides a preset's or a PARAM's own `np`/`parallel`,
`max-num-seqs`, or `max-concurrent-requests` value by the usual override rule.

`PARALLEL` is Spinloop-file-only — like `PRESET`, it has no meaning for a hosted
provider selection, so there is no `spinloop harness add --parallel`.

## llama.cpp

### Simple case — straight from the Spinloop

With no `PRESET`, `serve` builds the command from the Spinloop itself — its
typed instructions, and any `PARAM` lines:

```dockerfile
PROVIDER llamacpp
MODEL    unsloth/Qwen3.6-35B-A3B-GGUF:UD-Q4_K_XL   # an HF repo, or a .gguf path
ALIAS    qwen3.6                                    # llama-server --alias
CONTEXT  32768                                      # llama-server --ctx-size
PARALLEL 2                                          # llama-server --parallel (see below)
BASEURL  http://127.0.0.1:9931/v1                   # llama-server --host/--port
```

`MODEL` becomes `-hf` (a Hugging Face repo) or `-m` (anything that looks like a
path or ends in `.gguf`); `ALIAS`, `CONTEXT`, and `BASEURL` fill in the rest.

### Full control — a llama.cpp preset

For flags a Spinloop doesn't model — `-ngl`, `--jinja`, KV-cache types, draft
models — write them as [PARAM](#param-engine-flags-in-the-spinloop) lines in the
Spinloop, or point at a llama.cpp
[preset `.ini`](https://github.com/ggml-org/llama.cpp/blob/master/docs/preset.md):
a set of `llama-server` flags grouped under named `[model]` sections, with a
`[*]` section for shared defaults. Presets are built for the server's router
(multi-model) mode, so there's no clean way to launch a single model from one —
which is exactly what `serve` does.

```dockerfile
PROVIDER llamacpp
ALIAS    qwen3.6-35b-a3b   # selects the preset's [qwen3.6-35b-a3b] section
PRESET   ./preset.ini
```

`serve` flattens the `[*]` defaults and the matching section into explicit
`llama-server` flags, the section winning over the defaults. Anything the
**Spinloop** also states wins over both, so you can keep a shared preset and
tweak one field per project: `CONTEXT` overrides the section's `ctx-size`,
`BASEURL` its `host`/`port`, `ALIAS` its `alias`, and `MODEL` its `hf`/`model`.
Keys map straight to flags — `ctx-size = 262144` becomes `--ctx-size 262144`,
`hf` becomes `--hf-repo`, and boolean toggles like `mmap = 1` become a bare
`--mmap`. A value may pull an environment variable in — `$FOO`, `${FOO}`, or
`${FOO:-fallback}` (the fallback stands when the variable is unset or empty),
with `$$` for a literal `$` — as any Spinloop value may (see
[environment references](../reference/spinloop-file.md#environment-references)); in a
preset it is resolved when the preset is read to build the command, so a
shared preset can carry machine-specific paths and tags; a malformed
reference fails the command, naming the preset line. Which section
runs:

- `ALIAS` names the section.
- With no `ALIAS`, a preset holding exactly one section serves that one.
- Several sections and no `ALIAS` is an error — name one.

A relative `PRESET` path resolves against the Spinloop's own directory — or
against its URL, when the Spinloop itself was fetched from one — so the pair
can travel together either way. `PRESET` may also be an absolute URL of its
own, fetched only when `serve` builds the command, never merely because the
Spinloop was read. See [Fetching a Spinloop from a
URL](../reference/spinloop-file.md#fetching-a-spinloop-from-a-url).

## oMLX

[oMLX](https://omlx.ai) serves MLX models on Apple Silicon. It differs from
llama.cpp in one way that shapes everything else: it loads a whole **model
directory** and picks the model per request, rather than being launched with one
model. So a bare Spinloop is enough to start it:

```dockerfile
PROVIDER omlx
BASEURL  http://127.0.0.1:8000/v1   # omlx-cli serve --host/--port
```

- `BASEURL` sets the bind address. With none, oMLX's own defaults stand.
- `MODEL` and `ALIAS` keep their usual job of naming what the *agent* asks for;
  they are not launch flags.
- `CONTEXT` sizes the *harness's* window — oMLX has no context flag.
- `PARALLEL` becomes `--max-concurrent-requests` — see
  [Parallelism](#parallelism) above.

Everything else — the model directory, the memory guard, the SSD cache — comes
from `PARAM` lines, a `PRESET` written in oMLX's own flags, or from oMLX's
settings (`~/.omlx/settings.json`, and its admin panel):

```ini
[*]
model-dir = /Users/you/models

[default]                      # selected by the Spinloop's ALIAS
memory-guard            = safe
paged-ssd-cache-dir     = /Users/you/.omlx/cache
max-concurrent-requests = 16
```

Preset values are passed to the server verbatim, so `~` is not expanded — write
paths out in full.

`serve` never passes `--api-key`. It prints the command it runs, and oMLX takes
its key on the command line, so passing one would put the secret on your screen
and in the process table. If you want auth on the server, configure it in oMLX;
`spinloop harness add`/`apply` still picks up `OPENAI_API_KEY` for the agent's own config.

Note that oMLX can require a key even on localhost (it is an admin-panel
setting). Because the `omlx` provider is `apiKeyOptional`, `spinloop` only writes
the key reference when `OPENAI_API_KEY` is set **at apply time** — so if your
oMLX needs a key, set it before `add`/`apply`, not just before launching the
agent.

### Finding the binary

oMLX ships as a macOS app, so `serve` looks for `omlx-cli` on your `PATH` first
and falls back to `/Applications/oMLX.app/Contents/MacOS/omlx-cli`. If you've
only ever launched it from the menu bar, the fallback is the one that finds it.

## vLLM

```dockerfile
PROVIDER vllm
MODEL    Qwen/Qwen3.6-27B-FP8
ALIAS    friendly                          # vllm serve --served-model-name
CONTEXT  32768                             # vllm serve --max-model-len
PARALLEL 4                                 # vllm serve --max-num-seqs (see below)
BASEURL  http://0.0.0.0:8000/v1            # vllm serve --host/--port
```

`MODEL` is `vllm serve`'s positional argument, not a flag. `ALIAS`, `CONTEXT`,
and `BASEURL` fill in the rest, exactly as for llama.cpp. `PARALLEL` becomes
`--max-num-seqs` — a concurrency cap, not a context divisor: see
[Parallelism](#parallelism) above for why vLLM's `CONTEXT` is never scaled by
it, unlike llama.cpp's.

`--tensor-parallel-size`/`--pipeline-parallel-size` (sharding a model across
GPUs) are a different concept from `PARALLEL` and are not derived from it —
set them by hand as `PARAM` lines or in a `PRESET`.

## MTPLX

[MTPLX](https://mtplx.com) serves optimised models on Apple Silicon. Like
llama.cpp it is launched with one model, so a `MODEL` is required:

```dockerfile
PROVIDER mtplx
MODEL    Youssofal/Qwen3.8-27B-MTPLX-Optimized-Speed   # an HF repo, or a local path
ALIAS    qwen                                           # mtplx serve --model-id
CONTEXT  128k                                           # mtplx serve --context-window
PARALLEL 2                                              # mtplx serve --max-active-requests (see below)
BASEURL  http://127.0.0.1:8000/v1                       # mtplx serve --host/--port
```

- `MODEL` becomes `--model`, taken verbatim — an Hugging Face repo id or a local
  path alike. `--download` is always passed, so a repo that is not already
  local is fetched by the engine rather than failing the launch.
- `ALIAS` becomes `--model-id` — the name the model is served under.
- `CONTEXT` becomes `--context-window` — a per-request ceiling, never scaled by
  `PARALLEL`: see [Parallelism](#parallelism) above.
- `PARALLEL` becomes `--max-active-requests` — an admission cap on how many
  requests run at once. It never selects the engine's scheduling mode.
- `BASEURL` sets the bind address. With none, no bind flag is emitted and
  MTPLX's own defaults stand.

The scheduling mode (`--scheduler-mode`) is per-deployment tuning, not a
Spinloop field — set it as a `PARAM` line or in a `PRESET`, written in
MTPLX's own long-form flags.
`serve` passes the value through without checking it, so it must be valid for
the installed `mtplx` (`mtplx serve --help` lists the current modes). Every
preset key is passed through unchanged, so a preset is portable only to MTPLX,
as with every engine.

`serve` never passes `--api-key`, for the same reason as [oMLX](#omlx): it
prints the command it runs, and a key on the line would be in your screen and
the process table. A supervised engine (`--api` or the daemon) is gated with a
key file the daemon writes instead. Because the `mtplx` provider is
`apiKeyOptional`, `spinloop harness add`/`apply` only writes the key reference when
`OPENAI_API_KEY` is set at apply time.

### Finding the binary

`serve` looks for `mtplx` on your `PATH`. Install it from
[mtplx.com](https://mtplx.com) if it is not there.

## Unsloth Studio

[Unsloth Studio](https://unsloth.ai) installs an `unsloth` command whose
`unsloth run` loads one model and serves it over an OpenAI-compatible API,
using Studio's own llama.cpp build with Unsloth's GPU fitting and speculative
decoding defaults. A `MODEL` is required:

```dockerfile
PROVIDER unsloth
MODEL    unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL   # an HF repo (optionally :VARIANT), or a local path
ALIAS    qwen3.8-27b                           # the name the harness asks for (see below)
CONTEXT  64k                                   # unsloth run --context-length
PARALLEL 2                                     # unsloth run --parallel
BASEURL  http://127.0.0.1:8899/v1              # unsloth run --host/--port
```

That Spinloop runs:

```sh
unsloth run --api-only --disable-tools --model unsloth/Qwen3.8-27B-GGUF:UD-Q4_K_XL \
  --context-length 64000 --parallel 2 --host 127.0.0.1 --port 8899
```

- `MODEL` becomes `--model`, taken verbatim: an HF repo, `org/repo:VARIANT`
  for a GGUF quant, or a local path. Studio downloads a repo it does not have.
- `ALIAS` adds nothing to the command. Studio has no flag for a served name:
  it lists the model under its repo id and answers a chat request with the
  loaded model whatever name the request carries. So the harness can still
  ask for `qwen3.8-27b`. Don't pick an `ALIAS` that is the repo id of a
  *different* model you have downloaded, because Studio may try to switch to it.
- `CONTEXT` becomes `--context-length`, never scaled by `PARALLEL` (see
  [Parallelism](#parallelism)). By default Studio may cap the context further
  to fit your GPU memory; the banner it prints shows the length in use.
- `--api-only` (no web UI) and `--disable-tools` (no server-side web search
  or code execution) are always passed, the same switches Unsloth's own
  `unsloth start` uses for a coding agent. Set either to a false value in a
  `PARAM` or `PRESET` to drop it, e.g. `PARAM disable-tools = false`.
- Studio forwards flags it does not know to its llama-server, so llama.cpp
  keys such as `jinja` or `n-gpu-layers` can go in a `PARAM` or `PRESET` too.

Set a `BASEURL` with its own port. Studio's default is `8888`, which is also
where the Unsloth desktop app listens. If the port is taken, `unsloth run`
moves to the next free port without failing, and the harness keeps calling
the old one.

### The API key

Studio requires an API key on `/v1` by default. It creates the key itself
and prints it in its startup banner (`Authorization: Bearer sk-unsloth-…`).
There is no option to give it one. Studio stores the key in
`~/.unsloth/studio/auth/` and reuses it on every run.

When `UNSLOTH_API_KEY` is set nowhere (not in an `ENV` line, your shell, or
the `.env` beside the Spinloop) and the endpoint is local, spinloop reads the
stored key itself, and nothing needs exporting:

- **opencode:** `spinloop harness apply` writes a reference to Studio's key
  file into the config (`"apiKey": "{file:/Users/you/.unsloth/studio/auth/…}"`),
  never the key. opencode reads the file itself, so a plain `opencode` and
  opencode's background service both authenticate, however they were started.
- **Pi, lucinate and strands:** the config references `UNSLOTH_API_KEY`, and
  `spinloop code` starts the agent with it set.

If `UNSLOTH_API_KEY` is set when you apply, the opencode config references the
variable instead of the file.

This also works for a bare `spinloop code`, with no Spinloop. The provider is
then taken from the harness's default model (for opencode, `unsloth/…`), and
the endpoint from the harness's config. A harness with no default model, such
as Pi, is checked for every provider in its config.

- Pi, lucinate or strands started yourself, outside `spinloop code`, still
  needs `UNSLOTH_API_KEY` exported, because their config only references it.
- The opencode config holds the key file's path from when it was applied. If
  Studio ever stores its key under a new file name, apply the Spinloop again.
- A Studio on another machine (a non-local `BASEURL` or `UNSLOTH_BASE_URL`)
  never gets the local stored key. Export that Studio's key instead.
- If you turn on keyless access in Studio's settings, the key is ignored.
- Only the default key name is read. A Studio started with a different
  `--api-key-name` needs its key exported.

Because Studio cannot read a key from a file,
`spinloop daemon` cannot gate an `unsloth` engine with a key of its own, and a
start that asks it to is refused.

### Not supported yet

- No metrics: Studio serves llama-server's `/metrics` only to its owner key,
  so the serve view and the daemon have no token counters for it.
- No readiness check: Studio's health endpoint answers before the model has
  loaded, so the daemon reports no readiness for `unsloth`.
- No fleet wake or cloud deploy.

### Finding the binary

`serve` looks for `unsloth` on your `PATH`, then at
`~/.unsloth/studio/unsloth_studio/bin/unsloth`, where the Studio installer
puts it.

## The control API and `spinloop daemon`

`serve` is strictly foreground: it runs the engine in front of you until one
of you exits, and it does not expose a control API. `spinloop daemon` is the
long-lived agent: it supervises multiple engine instances, writes each
instance's output under `daemon/instances/` in
[spinloop's config directory](../reference/env-vars.md#config-directory-resolution),
and tracks each instance's state
(`idle`, `running`, `stopped`, `crashed` — a crash is reported, never
auto-restarted), and starts **nothing** until a start request asks. Stopping
the engine leaves the daemon answering; a signal or a control-listener failure ends it. The daemon
stays in the foreground itself; background it with tmux, systemd, launchd or
similar.

The daemon is a worker: **its inputs are its flags and its API, and nothing
else**. It reads no Spinloop, no preset and no `fleet.yaml`, and takes no Spinloop
path — passing one is an error rather than being quietly ignored. What a node
runs is decided by the client that asks: every start request carries its own
complete deploy config. There is no stored-config or stored-key fallback.

That is why a node and a client want different files. A client's Spinloop names a
model and a fleet; a node holds nothing. See
[`examples/fleet-local/`](https://github.com/spinloop-ai/spinloop/tree/main/examples/fleet-local)
for the whole shape on one machine.

The API listens on `:4242` (change with `--api-addr`; on the daemon,
`--loopback`/`-l` binds `127.0.0.1:4242` instead) and speaks JSON. Alternatively,
`--api-socket [<path>]` serves the same API over a filesystem Unix domain socket:
a bare flag uses `<resolved-config-dir>/daemon/spinloop.sock`, an explicit path overrides
it, and `--api-socket=` is rejected. It is mutually exclusive with `--api-addr`
and `--loopback`. See [HTTP Control API](../reference/http-api.md) for details, or
[`openapi.yaml`](../openapi.yaml) for the full contract:

| Endpoint | Meaning |
| -------- | ------- |
| `GET /v1/engines` | List every daemon engine instance |
| `GET /v1/engines/{instanceId}` | One instance's state, served model, log path, endpoint, and activity |
| `POST /v1/start` | Validate a required deploy-config body and start a new instance, returning its `instanceId` |
| `POST /v1/stop` | Stop exactly one `instanceId` or explicitly `{ "all": true }` |
| `GET /v1/engines/{instanceId}/metrics` | One instance's token counters plus host GPU/CPU/RAM |
| `GET /v1/engines/{instanceId}/logs` | A bounded slice of one instance's captured output, by offset |

Requests carry `Authorization: Bearer <token>`. The token comes from one of
three places, and giving two at once is an error rather than a silent
precedence:

| Source | Notes |
| ------ | ----- |
| `--api-token-file <path>` | The file's contents, trimmed. |
| `SPINLOOP_API_TOKEN` | The environment. |
| `--api-token <value>` | The token itself. |

A non-loopback TCP listen with no token refuses to start; a loopback one needs
none. UDS clients require an owner-only socket and parent directory; tokenless access relies on that boundary, and a
configured bearer token is still enforced.

Which to use is a question about who else can log in to that machine. A command
line is readable by every local user through `ps`, so `--api-token` discloses
the token to anyone with a shell there; the file and environment forms do not.
On a machine only you can reach, that costs nothing.

**From a service manager, use `--api-token-file`.** A literal in a unit file or
plist is a secret in a config file *and* in the process list — the worst of
both — while `systemd`'s `EnvironmentFile=` and launchd's `EnvironmentVariables`
are the environment form if you would rather keep it there.

This is also why the *engine's* key can never be given literally (see below):
each key is supplied by the client with one start and is kept only in that
instance's private key file, never as a daemon-wide stored fallback.

### Gating the engine

An engine can require its own API key, separately from the token above — one
authorises driving the node, the other authorises using its engine. **The
caller supplies it**, in the start request, and a node sources no key of its
own. The daemon writes it to a private per-instance file and points that engine
at the path, so the key never appears in the node's process list or leaks to
another instance; an engine with no key-file option is refused rather than
gated with a literal argument.

Because the client sets the key, it knows the key — which is what it gives the
agent it launches. The instance status route reports only *that* a key is
required, never what it is, and no endpoint returns it. A supervised engine gets its own `/metrics` endpoint switched on
(llama.cpp `--metrics`), which is where the token counters come from; GPU
readings come from `nvidia-smi` on Linux and from the I/O Kit accelerator
(`ioreg`) on macOS, where only utilisation and the GPU name are reported — no
GPU memory or temperature.

Those counters are also read every 15 seconds in the background, so the
instance status and metrics routes can both report `lastActiveAt` and
`idleSeconds` — how long it has been since the engine last had a request in
flight or moved a counter. Both endpoints answer from one record, so they
cannot disagree, and both keep answering after the engine stops: the point of
holding the record across a stop is that it still says when work last
happened.

## What gets logged

Both commands log what the API and the engine do: one line per API request
(method, path, status, how long it took, how many bytes came back, who asked),
and the engine's lifecycle — the start, what it resolved to serve, the stop,
and the exit.

Records are graded, which is what makes the level worth setting:

| Level | What you see |
| ----- | ------------ |
| `debug` | The above, plus every successful request summary and the full engine command line |
| `info` (default) | Starts, stops, clean exits, rejections and failures — successful requests are debug |
| `warn` | Only rejected requests (401, a bad cursor), a slow shutdown escalating to a kill, and crashes |
| `error` | Only crashes, failed starts, and requests that failed inside spinloop |

`--log-level warn` is the setting for a node a fleet polls: a `status`
refresh every few seconds is a request each, and at the default level polling is
quiet. `--log-level debug` is how to see the routine traffic; at `warn` the
polling disappears and a wrong token still shows up.

Records go to **stderr**, so a foreground `serve` keeps forwarding the engine's
own output untouched. Nothing rotates them — where they end up is your service
manager's business (`journalctl` under systemd, the log files launchd is
pointed at, `docker logs`). The bearer token never appears in a record, and
neither does any request or response body: a pushed deploy config can carry
credentials in its serve args, and the logs endpoint's replies are engine
output.

## Flags

| Flag | Meaning |
| ---- | ------- |
| `-n`, `--dry-run` | Print the server command without running it |
| `--log-level` | `debug`, `info` (default), `warn` or `error`; overrides [`SPINLOOP_LOG_LEVEL`](../reference/env-vars.md) |

The daemon additionally accepts `--api-addr` (control API listen address,
default `:4242`), `--loopback`/`-l` (bind `127.0.0.1:4242`, with no token
required), and `--api-socket [<path>]` (serve over UDS, using the default
`<resolved-config-dir>/daemon/spinloop.sock` when bare). Those daemon flags are not
serve flags.

## Notes

- `serve` needs the engine installed: `llama-server` on your `PATH` (e.g.
  `brew install llama.cpp`), or [oMLX](https://omlx.ai).
- For llama.cpp, a Spinloop with no `PRESET` must name a `MODEL` — or have a
  PARAM that names one (a `hf`/`model`/`hf-file` key). oMLX needs neither.

## See also

- [`spinloop up`](up.md) — the one-word form: this, from a directory holding
  the Spinloop
- [`spinloop fleet`](fleet.md) — one spinloop observing the daemons on every
  machine you run
- Worked examples with real models:
  [`examples/`](https://github.com/spinloop-ai/spinloop/tree/main/examples)
- [The `Spinloop` file](../reference/spinloop-file.md) — full syntax
