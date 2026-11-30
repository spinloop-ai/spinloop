# Proposal

## Why

`spinloop gateway` serves a fleet under one OpenAI-compatible endpoint, but it
is a foreground process on one machine: a fleet of cloud nodes — the scale-to-zero
environments the `cloud` feature provisions — still needs a long-lived host to
put a front door on, and that host is exactly the thing the fleet's nodes exist
to avoid. Hosting the gateway on AWS Lambda, behind a Lambda Function URL,
gives such a fleet a serverless front door: no long-lived host, one URL, one
token, and no extra infrastructure beyond the control plane it already has.

## What Changes

- **New hosting subcommands of `spinloop gateway`**: `deploy` (builds the gateway
  for the Lambda runtime, stages the function ZIP with the fleet file baked in,
  deploys the gateway stack via the existing `remote/` CDK project, and prints
  the Function URL to name in the fleet file's gateway section), `show` (prints
  the deployed gateway's Function URL and stack state, with `--verbose` adding
  the function's diagnostics, read live) and `destroy` (removes the stack).
  Consistent with `spinloop cloud bootstrap` and `spinloop cloud bake`: same
  downloaded sources, same package-manager driving, same explicit consent +
  `--dry-run`/`--yes`.
- **New gateway stack in `remote/`**: a custom-runtime Lambda (the Go gateway
  binary) with a Lambda Function URL. The URL is the only address the fleet is
  served under — `invokeMode: RESPONSE_STREAM` so a streamed engine reply
  passes through as it is produced, as the gateway's contract requires.
  Authentication is the gateway's own bearer token (the caller's token); the
  Function URL's own auth is `NONE`, so a caller is gated by the gateway exactly
  as a local deployment is.
- **A new Go entrypoint for the Lambda host**: the same `internal/gateway`
  handler, built for the Lambda runtime and served by the AWS Lambda Go adapter
  instead of a foreground listener. `internal/gateway` itself is unchanged.
- **The fleet file baked into the function ZIP** under `/var/task/config/`
  (the fleet file, and any Spinloop sources it names beside it), so the
  gateway resolves the fleet the way it always has — file paths relative to
  the fleet file's directory. Tokens are never baked in: the fleet file names
  variables, and values resolve from the function's environment variables.
- **A function IAM role** scoped to the plane: invoking the control-plane
  functions the gateway calls (start for a wake, stats for status/metrics)
  and describing the control-plane stack for discovery. No deploy, bake, seed,
  schedule or stop permissions.

No breaking changes: `spinloop gateway` (foreground) is unchanged and stays
the default hosting.

## Capabilities

### New Capabilities
- `lambda-gateway-hosting`: the `spinloop gateway` hosting subcommands (deploy,
  show, destroy), the gateway stack (Lambda + Function URL) in the `remote/`
  CDK project, the Lambda packaging of the gateway binary with the fleet file
  baked in, and the function's IAM role.

### Modified Capabilities
<!-- none -->

## Impact

- `cmd/spinloop/` — a new `gateway_hosting.go` (+ tests) and a Lambda-mode
  entrypoint for the gateway; the `gateway` command gains the hosting
  subcommand registration.
- `remote/` — a new gateway stack + Lambda asset build in the CDK project.
- `internal/gateway/` — unchanged; the Lambda host reuses `gateway.New`.
- New Go dependency: `github.com/aws/aws-lambda-go` (the AWS Lambda Go adapter).
- `openspec/specs/lambda-gateway-hosting/spec.md` — the new capability's spec.
