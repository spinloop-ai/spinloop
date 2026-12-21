# spinloop daemon-client

Drive a daemon through a narrow, machine-readable client boundary. The command
resolves Spinloop aliases and credentials inside the CLI; it never exports a
deploy config, environment values, or a daemon token.

```sh
spinloop daemon-client start my-model --daemon-url http://127.0.0.1:4242
spinloop daemon-client list --daemon-url http://127.0.0.1:4242
spinloop daemon-client metrics --instance-id engine-1 --daemon-url http://127.0.0.1:4242
spinloop daemon-client stop --instance-id engine-1 --daemon-url http://127.0.0.1:4242
```

Successful stdout is only the daemon's JSON response. Failures write a
sanitised diagnostic to stderr and no JSON result.

## Start

`start` takes a registered Spinloop alias, a path, or a URL. With no positional
argument, `SPINLOOP_ALIAS` selects the alias. The Spinloop and its preset are
read once and used for one start request. Process environment overrides the
adjacent `.env`, and the Spinloop's `ENV` instructions override both. An
explicit `SPINLOOP_CONFIG_DIR` remains in force throughout resolution.

The daemon URL defaults to `http://127.0.0.1:4242`. Use `--daemon-url` for
another control endpoint. URLs containing userinfo, query credentials, or
fragments are rejected before any source or daemon request.

The daemon bearer token is resolved internally and sent only in the
`Authorization` header. It can come from the selected alias's layered
`SPINLOOP_API_TOKEN`, an explicitly selected `--auth-alias`, `--token-env`, or
`--api-token-file`. A non-loopback daemon requires one of those explicit
credential sources; tokenless loopback sends no header.

An engine key is separate from the daemon token. Supply it with
`--engine-key-env <variable>` or as a literal `api-key`/`hf-token` in the
preset/PARAM layers. Credential flags are removed from serve arguments and the
key travels only in the start request's engine credential field. Runners without
a key-file option refuse gated starts. `api-key-file` references are not
accepted by this boundary; use an environment variable instead.

## List, metrics, and stop

These operations use the instance-scoped daemon contract:

- `list` calls `GET /v1/engines` and returns the instance envelope.
- `metrics` requires `--instance-id` and calls that instance's metrics route.
- `stop` requires `--instance-id` and sends only that ID in the stop request.

The CLI never infers an alias or instance from previously started engines, and
it never defaults to `all:true`. Stop confirmation remains in the desktop UI.
A daemon that only implements the older singular API returns an unsupported-
operation error rather than a fallback that could stop the wrong engine.

## Authentication flags

| Flag | Meaning |
| ---- | ------- |
| `--daemon-url` | Daemon control API base URL; defaults to loopback port 4242 |
| `--auth-alias` | Registered alias whose layered environment supplies the daemon token |
| `--token-env` | Name of the environment variable holding the daemon token |
| `--api-token-file` | Read the daemon token from this file |
| `--engine-key-env` | Name of the environment variable holding the engine key (start only) |
| `--instance-id` | Explicit instance for metrics or stop (required) |

Pass only one daemon-token source. The token is never written to a config file,
log, argument, URL, or JSON response.

See [the daemon guide](../guides/daemon.md) and [the HTTP control API](../http-api.md)
for the daemon-side authentication and lifecycle behaviour.
