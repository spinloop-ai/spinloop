# spinloop daemon-client

Drive a daemon through a narrow, machine-readable client boundary. The command
resolves Spinloop aliases and credentials inside the CLI; it never exports a
deploy config, environment values, or a daemon token.

```sh
export DAEMON_TOKEN='replace-with-a-token'
spinloop daemon-client start my-model --daemon-url http://127.0.0.1:4242
spinloop daemon-client list --daemon-url http://127.0.0.1:4242 --token-env DAEMON_TOKEN
spinloop daemon-client metrics --instance-id engine-1 --daemon-url http://127.0.0.1:4242 --token-env DAEMON_TOKEN
spinloop daemon-client stop --instance-id engine-1 --daemon-url http://127.0.0.1:4242 --token-env DAEMON_TOKEN
```

Successful stdout is only the daemon's JSON response. Failures write a
sanitised diagnostic to stderr and no JSON result. Daemon redirects are never
followed, so neither `Authorization` nor a start/stop body can be forwarded to
another origin.

## Start

`start` takes a registered Spinloop alias, a path, or a URL. With no positional
argument, `SPINLOOP_ALIAS` selects the alias. The Spinloop and its preset are
read once and used for one start request. Process environment overrides the
adjacent `.env`, and the Spinloop's `ENV` instructions override both. An
explicit `SPINLOOP_CONFIG_DIR` remains in force throughout resolution.

The daemon URL defaults to `http://127.0.0.1:4242`. Use `--daemon-url` for
another control endpoint. Outbound source and daemon URLs must be absolute
HTTP(S); scheme-relative references are not treated as local paths. HTTP(S)
URLs with userinfo, a query, or a fragment are rejected. Credential references
and credential values are also rejected in the host, path, and every other URL
component, including encoded forms. Malformed `BASEURL` and URL values fail
before preset or daemon network I/O.

URL-valued `PARAM`, preset, and retained `ServeArgs` values are checked in
absolute, scheme-relative, bare, and percent-encoded forms. In particular,
`PARAM mmproj-url = //user:password@example.com/projector` and encoded
equivalents are refused before preset or daemon I/O; parsed preset values are
refused before derivation. Ordinary non-URL values such as `org/model`, local
paths, scalar values, and email addresses are not rejected merely because they
contain URL punctuation.

A remote `PRESET` URL must be literal: an environment reference that expands to
a remote URL is refused before the preset fetch. Safe expansion is retained
only for a local preset path. Environment references in request-bound
`PARAM` and preset values are refused rather than expanded without a
containment check. A remote Spinloop source itself may need to be fetched
before its contents can be inspected.

The daemon bearer token is resolved internally and sent only in the
`Authorization` header. For `start`, it can come from the selected alias's
layered `SPINLOOP_API_TOKEN`, an explicitly selected `--auth-alias`,
`--token-env`, or `--api-token-file`. Tokenless loopback start is allowed only
when no explicit credential source was selected; an explicitly selected but
empty credential is an error. A non-loopback daemon always requires a token.

An engine key is separate from the daemon token. Supply it with
`--engine-key-env <variable>` or as a literal `api-key`/`hf-token` in the
preset/PARAM layers. The key travels only in the start request's engine
credential field. It is checked recursively against every deploy-config field
and the derived engine arguments, including `MODEL $ENGINE_KEY`, URLs, and
credential flags; duplication anywhere else refuses the request. Runners
without a key-file option refuse gated starts. `api-key-file` references are
not accepted by this boundary in any layer, regardless of runner; use an
environment variable instead.

## List, metrics, and stop

These operations use the instance-scoped daemon contract and require an
explicit credential source. They never use ambient `SPINLOOP_API_TOKEN` as an
implicit fallback:

- `list` calls `GET /v1/engines` and returns a valid instance envelope.
- `metrics` requires one `--instance-id` and calls that instance's metrics route.
- `stop` requires one `--instance-id`, verifies that the instance envelope
  contains that target, and sends only that ID in the stop request.

Instance IDs must be non-empty, unambiguous path segments. Missing, null, `..`,
escaped, repeated, or credential-bearing IDs are rejected before a request.
Stop never falls back to origin/main's singular stop route, never guesses an
instance from status, and never defaults to `all:true`. Empty, null, malformed,
aggregate, or different-instance responses are errors; a successful metrics or
stop response must identify the requested instance. Stop confirmation remains
in the desktop UI.

## Authentication flags

| Flag | Meaning |
| ---- | ------- |
| `--daemon-url` | Daemon control API base URL; defaults to loopback port 4242 |
| `--auth-alias` | Registered alias whose layered environment supplies the daemon token |
| `--token-env` | Name of the environment variable holding the daemon token |
| `--api-token-file` | Read the daemon token from this file |
| `--engine-key-env` | Name of the environment variable holding the engine key (start only) |
| `--instance-id` | One explicit instance for metrics or stop (required) |

Pass only one daemon-token source. The token is never written to a config file,
log, argument, URL, or JSON response. Request and response credential checks
use decoded, recursively compared JSON values so JSON escaping cannot bypass
them. Unknown response fields are discarded rather than proxied.

See [the daemon guide](../guides/daemon.md) and [the HTTP control API](../http-api.md)
for the daemon-side authentication and lifecycle behaviour.
