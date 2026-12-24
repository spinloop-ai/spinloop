# spinloop model

Start, stop, inspect, and list models through a daemon's control API. These commands are daemon-only: top-level [`spinloop serve`](serve.md) remains the foreground engine launcher.

## Start a model

```sh
spinloop model serve --runner llamacpp --model org/model:Q4 \
  --context 128k --parallel 2 --served-name friendly
```

`model serve` accepts an explicit deployment; it does not read a Spinloop, alias registry, preset, environment file, fleet file, or stored deployment.

| Flag | Meaning |
| --- | --- |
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

Stop requires exactly one of `--instance-id` or `--all`; it never stops everything by default. The command asks for confirmation on stderr and declines by default. Use `--yes` for an unattended stop. A declined or abandoned prompt sends no request.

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

Credentials, source contents, serve arguments, and credential-bearing URLs are never included. If any alias cannot be resolved, the daemon returns a sanitised error rather than a partial list.

## Daemon URL and authentication

Every model command resolves its daemon URL in this order:

1. `--daemon <url>`
2. `SPINLOOP_DAEMON_URL`
3. `http://127.0.0.1:4242`

The URL must be absolute HTTP(S), without userinfo, query, or fragment. Non-loopback calls require HTTPS and an explicitly selected bearer token; loopback HTTP may be tokenless.

Select a daemon token with exactly one of:

- `--api-token-file <path>` — read and trim the token from a file
- `--token-env <variable>` — read the token from a named environment variable

Ambient `SPINLOOP_API_TOKEN` is not an implicit client fallback. Tokens are sent only in the Authorization header and are not written to disk, URLs, logs, or output.

Successful commands write only the daemon's JSON result to stdout. Progress, prompts, and diagnostics go to stderr; long operations keep reporting their current situation there.
