# Design

## Context

The gateway serves the same handler in the foreground (`spinloop gateway`) and
in Lambda (`runGatewayLambda`), both built from `buildGatewayHandler`, which
constructs `gateway.New(cfg, token, gateway.Options{...})`. The handler is
self-contained and stateless apart from its in-memory reading cache, so it is
the one place every hosting of the gateway can report from. The daemon
already carries its build-time version the same way: `internal/daemon` holds
`Version` (set from `main.version` at construction) and the `/v1/status`
response reports it; `spinloop status` / `metrics` / `fleet status` read it
back. The gateway has no equivalent — it is where a fleet's "what's serving"
and "is it healthy" questions get answered, and today it cannot answer "is it
on the release I expect?".

See proposal.md for motivation. See the specs for the requirements.

## Goals / Non-Goals

**Goals:**

- The gateway's `/health` response carries the gateway's build-time version string, so the gateway reports itself in every hosting of it.
- `spinloop gateway show` prints the version in both scenarios — cloud-hosted (stack deployed) and non-cloud-hosted (stack absent) — probed from the gateway's own `/health`, never from the stack's outputs.
- The non-cloud path works with no AWS credentials at all.
- The version line is additive and backward compatible: a caller that ignores the new field sees the same health answer it got before.

**Non-Goals:**

- The deploy recording the version as a stack output or function env var — the version comes from the gateway itself, not from the deployment record.
- A new `/v1/version` endpoint — `/health` already answers "is the gateway up" without touching any node, which is exactly what a version probe needs.
- Changing the health path's authentication — it stays behind the caller token gate, as it is today.
- The verbose cloud diagnostics changing — they read the function's own configuration, unchanged.

## Decisions

### 1. The version is threaded into the handler, not read back from the stack

`gateway.Options` gains a `Version string` field (nil means `"dev"`, mirroring
the daemon's default), and `buildGatewayHandler` sets it from the binary's
build-time `main.version`, the same string the daemon reports. The `/health`
response becomes `{"ok": true, "version": "<string>"}`.

Alternative considered: record the version at deploy time as a stack output or
`SPINLOOP_VERSION` function env var and read it back in `show`. Rejected — the
deploy is the one thing the version would be read from, but the deployed
binary is what actually serves requests; a stack output can only ever describe
what the deploy believed, not what the function is running. Probing the
gateway's own health path makes the version a fact about the running gateway,
which is the whole point. It also covers the non-cloud scenario for free: the
foreground gateway carries the same build-time string, so no separate
local-binary code path is needed.

### 2. The probe is a read-only GET on /health, 5s timeout

`gateway show` probes the gateway it reports — the stack's Function URL in the
cloud path, the fleet file's gateway section in the non-cloud path — with one
`GET /health` and a 5-second timeout (the same bound the dashboard's gateway
health poll uses). The probe never mutates anything and never logs the token.
The probe is made with the caller token, the way the dashboard makes it: the
cloud path resolves it from `--api-token` or `SPINLOOP_API_TOKEN` (the same
source the deploy uses, and the same one the foreground command resolves), and
the non-cloud path resolves it from the gateway section's `tokenEnv`. A missing
token is not a hard failure — the probe is refused, the version line is omitted,
and the reason is noted to stderr, the way a node that does not answer its
status is reported in `fleet status` rather than failing the whole command.

Alternative considered: making `/health` unauthenticated so the probe needs no
token. Rejected — the caller gate is the gateway's own contract ("requests
without the token are refused 401"), and loosening it for a diagnostic would
weaken the surface for every caller. The token is a machine-local secret the
operator already holds to run the command.

### 3. Show picks the path by the stack's state, with graceful degradation

The show command keeps its region resolution, then:

1. Loads AWS credentials and reads the gateway stack (`ReadStackInfo`).
   - Stack deployed → **cloud path**: print the URL, stack state and region as
     today, probe the Function URL's `/health`, print `version:`, and — with
     `--verbose` — print the diagnostics as today.
   - Stack absent ("stack %q is not deployed") → **non-cloud path**: read the
     fleet file (`--fleet`, default `./fleet.yaml`), get its gateway section,
     probe that URL's `/health`, print the address and `version:`. AWS
     credentials are not required for this path.
   - Stack read fails otherwise (network, permissions) → fail naming the
     stack, exactly as today. The stack state is a deploy fact; silently
     dropping it would hide a real failure.
2. Credentials fail to load at all → **non-cloud path** directly, with a stderr
   note saying the stack could not be read. This is the case the non-cloud
   scenario exists for — a machine with no AWS at all — and a hard error here
   would make the non-cloud path unreachable. The fleet file's gateway section
   names the same Function URL in a deployed-cloud setup, so the probe still
   reports the deployed gateway's version.

The non-cloud path has no stack state line — there is no stack to report — and
no diagnostics (the diagnostics are the function's own configuration). A
`--verbose` in the non-cloud path is a no-op rather than a partial output.

Alternative considered: always read the fleet file and probe it, dropping the
stack read. Rejected — the stack state ("is this deploy healthy") is the
deployed gateway's own answer and is the reason the cloud path exists; a
fleet file alone cannot report it. The stack read stays, with the fleet file
as the fallback.

### 4. Failure shape in the non-cloud path

- Fleet file missing → fail naming the expected path, the way the fleet
  commands do.
- Fleet file present but names no gateway section → fail naming the file and
  the gateway section to add.
- Gateway unreachable or probe refused → print the address, omit the version,
  note the reason to stderr, succeed. The address is the fact worth printing;
  the version is best-effort.
- Token variable named by the section but set nowhere → the probe cannot be
  made; print the address, omit the version, note the reason to stderr
  (the same health-skip shape the dashboard draws).

### 5. Output shape

Cloud path (unchanged lines, plus one):

```
gateway:     <Function URL>
stack:       cloud-vm-llm-gateway (<state>)
region:      <region>
version:     <version>
```

Non-cloud path:

```
gateway:     <gateway address>
version:     <version>
```

The version line is printed in both verbose and non-verbose output — the
user asked for the version in `gateway show`, not only in `--verbose` — and
the column alignment matches the existing output.

## Risks / Trade-offs

- [The probe adds a network round-trip to a read command] → Bounded by a 5s
  timeout, read-only, and never required for the deploy facts; a failure is a
  stderr note, not a failed command.
- [The stack-read fallback could hide a real stack problem] → Only the
  definitively-absent stack falls back; other read failures fail as today.
- [A probe with a missing token prints no version, which could look like a
  broken gateway] → The stderr note names the token and the fix.
- [The health path gains a field, which a downstream caller might not expect]
  → Additive and backward compatible: existing readers ignore unknown fields;
  the response shape is `{"ok": true, "version": "..."}`.
- [The non-cloud path leans on the fleet file's gateway section, which is
  machine-local state] → It is the same source of truth the dashboard and the
  harness launches use, so the address shown is the address the fleet file
  points at — the same one a launch would use.

## Migration Plan

No migration: the health response is additive, `gateway show` gains a line,
and the non-cloud path is a new branch of an existing command. The deploy is
unchanged. Rollback is reverting the commit; the new field is ignored by old
callers.

## Open Questions

(none — the design above settles every question the proposal left open)
