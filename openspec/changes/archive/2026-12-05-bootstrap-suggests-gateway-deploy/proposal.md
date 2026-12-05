# Proposal

## Why

After `spinloop cloud bootstrap` succeeds, the next steps it signposts are
`spinloop cloud bake` and `spinloop cloud deploy` — but a fleet of cloud nodes
can also be served under one OpenAI-compatible endpoint by hosting the gateway
on Lambda (`spinloop gateway deploy`), which needs only the control plane
bootstrap has just deployed. Nothing tells the operator that option exists, so
the hosted-gateway path goes undiscovered unless they already know of it.

## What Changes

- The success signposts of `spinloop cloud bootstrap` gain a third line
  suggesting `spinloop gateway deploy --fleet <path>`, marked as optional —
  alongside (not ahead of, and never a prerequisite for) the existing bake and
  deploy steps.
- The existing bake-then-deploy signposting is unchanged: bake stays ahead of
  deploy, and the gateway suggestion does not displace either.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `endpoint-provisioning`: the bootstrap success signpost requirement gains the
  optional gateway-deploy suggestion alongside the bake and deploy steps.

## Impact

- `cmd/spinloop/cloud_bootstrap.go` — the success message printed after the
  bootstrap sequence completes.
- `cmd/spinloop/cloud_bootstrap_test.go` — the signpost test asserts the new
  optional suggestion.
- Docs mentioning what bootstrap signposts (if any enumerate the steps).