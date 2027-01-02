# spinloop model

Start, stop, inspect, and list models through a daemon's control API. These commands are daemon-only: top-level [`spinloop serve`](serve.md) remains the foreground engine launcher.

## Start a model

Start an alias registered on the daemon:

```sh
spinloop model serve inkling-2-mini
# Equivalent explicit flag form:
spinloop model serve --alias inkling-2-mini
```

The daemon resolves the alias in its own registry, including its daemon-local Spinloop, environment, and preset. The client does not read its own alias registry or source files. Alias mode does not send deploy config or engine credentials and cannot be combined with the explicit deployment flags below.

Alternatively, provide an explicit deployment:

```sh
spinloop model serve --runner llamacpp --model org/model:Q4 \
  --context 128k --parallel 2 --served-name friendly
```

Explicit mode does not read a Spinloop, alias registry, preset, environment file, fleet file, or stored deployment.

| Flag | Meaning |
| --- | --- |
| `--alias` | Daemon-local alias to start; may instead be supplied as the single positional argument |
| `--runner` | Local inference runner: `llamacpp`, `omlx`, `vllm`, `mtplx`, or `unsloth` |
| `--model` | Model reference; required where the runner needs one |
| `--context` | Context size, using the existing human-friendly size forms |
| `--parallel` | Positive number of concurrent request slots |
| `--served-name` | Name the model is served under |
| `--base-url` | Engine bind URL, translated to the runner's host and port arguments |
| `--param` | Repeatable runner parameter as `key=value` or a bare key; typed options take precedence |
| `--engine-key-env` | Name of an environment variable holding the per-start engine key |

Parameters use the selected runner's existing flag vocabulary and are not environment-expanded. Credential parameters are refused; use `--engine-key-env` for an engine key.

## Stop a model

```sh
spinloop model stop --instance-id engine-1
spinloop model stop --all --yes
```

Stop requires exactly one of `--instance-id` or `--all`; it never stops everything by default. The command asks for confirmation on stderr and declines by default. Use `--yes` for an unattended stop. A declined or abandoned prompt does not send a request.

## Show instance status

```sh
spinloop model status
spinloop model status --instance-id engine-1
```

Without an ID, `model status` returns the daemon's instance list. With an ID, it returns only that instance and verifies the response identity. Both forms return the daemon's raw JSON on stdout.

## List daemon aliases

```sh
spinloop model ls
```

`model ls` reads `GET /v1/aliases` on the daemon, not the client's alias registry. The response has an `aliases` array in deterministic alias-name order. Each entry contains only safe metadata:

- `alias`
- `sourceKind` (`local` or `remote`)
- `provider`
- `model`
- optional `servedName` and `contextSize`
- `status: "ok"` for resolved aliases or `status: "missing"` for failures; missing entries contain only `alias` and `status`

Credentials, source contents, serve arguments, credential-bearing URLs, and resolver error details are never included. A missing alias does not prevent the other aliases from being listed.

## Daemon endpoint and authentication

Model commands accept one endpoint setting: `--daemon <endpoint>` or `SPINLOOP_DAEMON_URL`. The flag overrides the environment, followed by the default `http://127.0.0.1:4242`.

- **TCP:** use an absolute HTTP(S) URL.
- **Unix domain socket:** use `unix://<path>` or `unix:<path>`. For an absolute path, use `unix:///absolute/path` or `unix:/absolute/path`; relative paths are also accepted.

For example:

```sh
spinloop model status --daemon "unix://$HOME/.config/spinloop/daemon/spinloop.sock"
# Equivalent opaque form:
spinloop model status --daemon "unix:$HOME/.config/spinloop/daemon/spinloop.sock"
```

A TCP URL must not contain userinfo, query, or fragment. Non-loopback calls require HTTPS and an explicitly selected bearer token; loopback HTTP may be tokenless. UDS clients verify an owner-only socket and parent directory; tokenless access relies on that filesystem boundary. The original `--daemon-socket` and `SPINLOOP_DAEMON_SOCKET` settings remain accepted for compatibility but are hidden from help; they cannot be combined with a daemon URL.

Select a daemon token with exactly one of:

- `--api-token-file <path>`, read and trim the token from a file
- `--token-env <variable>`, read the token from a named environment variable

Ambient `SPINLOOP_API_TOKEN` is not an implicit client fallback. Tokens are sent only in the Authorization header and are not written to disk, URLs, logs, or output.

Successful commands write only the daemon's JSON result to stdout. Progress, prompts, and diagnostics go to stderr; long operations keep reporting their current situation there.
