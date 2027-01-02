# Run a daemon node

[`spinloop serve`](local-serving.md) runs an engine in front of you until one
of you exits. `spinloop daemon` is the long-lived form: it supervises multiple
engine instances over the [HTTP control API](../reference/http-api.md), so anything that can reach
the machine — a fleet, a gateway, a laptop across the network — can start it,
stop it, and watch it.

A daemon is what a **node** is: a machine on your network that serves engines
on request. A fleet is daemons, named.

## Run it

```sh
spinloop daemon                      # listens on :4242, binds all interfaces
spinloop daemon --loopback           # 127.0.0.1:4242; needs no token
spinloop daemon --api-socket         # default <resolved-config-dir>/daemon/spinloop.sock
spinloop daemon --api-socket <path>  # explicit filesystem socket
```

A bare `--api-socket` honours `SPINLOOP_CONFIG_DIR` and `XDG_CONFIG_HOME`.
UDS clients require an owner-only socket and parent directory; tokenless access relies on that boundary, and a configured
bearer token is still enforced. UDS is local transport, not TLS, and does not
replace the remote alias TLS and authentication rules at a proxy.

```sh
curl --unix-socket "$HOME/.config/spinloop/daemon/spinloop.sock" http://localhost/v1/engines
```

The daemon stays in the foreground itself — background it with tmux, systemd,
launchd, or a container. It writes each instance's output under
`daemon/instances/` in [spinloop's config directory](../reference/env-vars.md#config-directory-resolution)
and tracks each instance's state: `idle`, `running`, `stopped`, `crashed`. A crash
is reported, never auto-restarted.

## Authenticate it

Requests carry `Authorization: Bearer <token>`. The token comes from one of
three places — giving two at once is an error rather than a silent precedence:

| Source | Notes |
| ------ | ----- |
| `--api-token-file <path>` | The file's contents, trimmed. Use this from a service manager. |
| `SPINLOOP_API_TOKEN` | The environment. |
| `--api-token <value>` | The token itself — readable in `ps` by every local user. |

A non-loopback listen with no token **refuses to start**; a loopback one needs
none. A literal in a systemd unit file or plist is a secret in a config file
*and* in the process list, which is why the file form exists.

## What a node holds

**Explicit starts are client-driven**: `POST /v1/start` requires a complete
deploy config, and there is no legacy stored-config or stored-key fallback. A
node does not read a client's working-directory `Spinloop`, preset, or
`fleet.yaml`; passing a Spinloop path to the daemon itself is an error rather
than being quietly ignored.

Daemon-local aliases are the deliberate exception. The alias routes resolve
aliases registered in the daemon's own `Spinloop` configuration, including its
environment, presets, and any engine credential needed to start that alias.
They never read a client's working-directory `Spinloop` or a fleet file, and an
alias-start request cannot supply a deploy config or credential.

That is why a node and a client want different files. A client's Spinloop names
a model and a fleet; a node holds its own alias registry and instance state.
See [`examples/fleet-local/`](https://github.com/spinloop-ai/spinloop/tree/main/examples/fleet-local)
for the whole shape on one machine.

## The API

| Endpoint | Meaning |
| -------- | ------- |
| `GET /v1/aliases/{alias}` | Resolve safe metadata for a daemon-local alias |
| `POST /v1/aliases/{alias}/start` | Start the alias's daemon-local deployment |
| `GET /v1/engines` | List every engine instance |
| `GET /v1/engines/{instanceId}` | One instance's state and activity |
| `POST /v1/start` | Start from a required deploy-config body and return the new `instanceId` |
| `POST /v1/stop` | Stop one `instanceId` or explicitly `{ "all": true }` |
| `GET /v1/engines/{instanceId}/metrics` | One instance's metrics |
| `GET /v1/engines/{instanceId}/logs` | One instance's output, by offset |

The [full contract is `openapi.yaml`](../openapi.yaml); the
[HTTP control API page](../reference/http-api.md) walks the endpoints in detail.

## Gating the engine

An engine can require its own key, separately from the token above — one
authorises driving the node, the other authorises using its engine. For an
explicit `POST /v1/start`, the **caller** supplies the key in the start request.
For an alias start, the key comes from the daemon-local resolved alias snapshot,
not from the request body. The daemon writes either key to a private per-instance
file and points the engine at that path, so the key never appears in the node's
process list or another instance's files. The instance status route reports only
*that* a key is required, never what it is.

## Logging

Set `--log-level warn` on a node a fleet polls: a `spinloop status` refresh
every few seconds is a request each, and at that level polling is quiet while
a wrong token still shows up. Records go to stderr, so a service manager's journal or
log files keep them.

## Where next

- [`spinloop serve`](../reference/commands/serve.md) — the foreground form, engine by engine
- [The HTTP control API](../reference/http-api.md) — the endpoints in detail
- [Run a fleet](fleet.md) — daemons, named, from one place
- [`spinloop up`](../reference/commands/up.md) — the one-word start for a directory that holds a Spinloop
