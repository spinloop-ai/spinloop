# Design

## Variable ownership

`SPINLOOP_API_TOKEN` belongs to the daemon control API. The gateway uses
`SPINLOOP_GATEWAY_API_TOKEN`, with `OPENAI_API_KEY` as its fallback. The hosted
factory supervisor uses the same gateway variable; the old
`SPINLOOP_FACTORY_GATEWAY_TOKEN` name is removed rather than kept as another
fallback.

## Foreground and status precedence

Explicit `--api-token-file` or `--api-token` comes first. For environment and
file sources, exported values win over `.env` values. Within each layer the
order is:

1. `SPINLOOP_GATEWAY_API_TOKEN`
2. the fleet gateway section's `tokenEnv` (status only)
3. `OPENAI_API_KEY`

The foreground gateway does not consult the fleet gateway section for its own
token; it uses the gateway-specific variable and fallback directly, including
the `.env` beside the fleet file. `gateway status` additionally considers the
fleet section's `tokenEnv`, preserving the deployed-stack `.env` behaviour from
the previous change.

`gateway deploy` does not read the fleet file or its `.env` for a token. It uses
`--api-token`, exported `SPINLOOP_GATEWAY_API_TOKEN`, or exported
`OPENAI_API_KEY`, and passes the resolved value to CDK as
`SPINLOOP_GATEWAY_API_TOKEN`. Direct CDK invocation also accepts the fallback.

## Hosted factory

The factory still resolves the gateway token through its existing
`--token-env`/fleet-file source rules. It stages that value in the runtime
secret under `SPINLOOP_GATEWAY_API_TOKEN`. The Fargate supervisor reads that
variable and falls back to `OPENAI_API_KEY` when it is absent. The variable is
reserved against factory YAML overrides and is removed from the launched
harness environment along with the other supervisor credentials.
