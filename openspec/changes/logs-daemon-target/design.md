# Design

## Context

`logsCmd`, `statusCmd`, and `metricsCmd` currently resolve fleet targets and use the fleet package's instance-aware calls and renderers. Log one-shot reads and follows have additional cursor and polling logic, while metrics has watch and cloud-cost paths. `internal/fleet.Client` already implements instance discovery, instance-scoped status/metrics/logs, bearer authentication, bounded responses, and typed per-node outcomes, but its daemon-node constructor only accepts a fleet-file host/port entry. The model commands in `cmd/spinloop` already contain the daemon URL validation and explicit token-source rules needed by a directly addressed daemon.

## Goals / Non-Goals

**Goals:**

- Make an explicitly supplied `--daemon` HTTP(S) or `unix:` endpoint, or legacy `--daemon-socket`, a first-class target for top-level `logs`, `status`, and `metrics` without requiring a fleet file.
- Reuse the existing fleet node, instance selection, fan-out, cursor/follow/watch, and rendering paths rather than adding separate readers.
- Preserve all existing fleet, cloud, gateway, model, and daemon API behaviour when the flag is absent.

**Non-Goals:**

- Changing the daemon HTTP API or adding a retired singular route.
- Changing cloud log-store queries or gateway log behaviour.
- Making `SPINLOOP_DAEMON_URL` implicitly override fleet target resolution.
- Making `model status` and top-level `status` byte-for-byte identical, or adding a new status output format.
- Adding direct targeting to the dashboard, routing, launch, or fleet/cloud signpost commands.

## Decisions

### Direct mode is opt-in and shared

Each of `logsCmd`, `statusCmd`, and `metricsCmd` will check whether its `--daemon` or explicit legacy `--daemon-socket` flag was changed. Only that state enters direct mode; ambient endpoint environment variables and the loopback default remain model-command resolution details and do not silently redirect existing fleet observations. Explicit positional/`--node`/`--fleet` selectors conflict with direct mode and fail before network I/O. The commands will expose the same `--api-token-file` and `--token-env` options for direct authentication, and will reuse the model endpoint/token validation helpers so their rules cannot drift.

### Construct one existing daemon node

Add an exported fleet constructor that builds a daemon node from a validated logical URL, optional Unix socket, and token, rather than synthesising a fleet YAML file or adding a URL-only field to the fleet file grammar. Give the synthetic node the stable label `daemon`; this keeps single-node log text unlabelled and keeps URLs and credentials out of JSON output. The node retains `fleet.Client`'s instance, status, metrics, and log methods, so `--instance-id` and ambiguity handling are identical to fleet daemon nodes. When a socket is selected, `fleet.Client` uses its UDS transport and never falls back to TCP.

### Share the observation fan-out seam

Introduce a small fan-out function/seam shared by the existing observation paths. Fleet configs continue to supply `Config.FanOut`; direct mode supplies the existing `FanOutNodes` over the one constructed node. Logs continue to use `QueriedLogsCall`, `LogsCallForInstance`, their cursor/follow logic, and their renderers. Status continues to use `StatusCall`/`StatusCallForInstance` and `renderFleetStatus`; metrics continues to use the instance-aware metrics calls, `renderFleetMetrics`, and its watch path. Cloud-only capabilities remain properties of the node kind, so daemon targets ignore log-store narrowing and cost pricing without special-case output logic.

### Preserve output contracts

Use `fleet.Client` for direct observation transport because it supplies typed outcomes, instance-aware API behaviour, and the existing UDS transport. Do not route these commands through `modelclient`'s raw-JSON operations. `model status` retains its raw JSON contract, top-level `status` retains its table, and logs retain their text/JSON formats; sharing target configuration does not imply sharing serialization.

## Risks / Trade-offs

- **Ambient environment could unexpectedly disable fleet behaviour** → Gate direct mode on each explicit flag and test that `SPINLOOP_DAEMON_URL` alone leaves old target resolution unchanged.
- **A second node implementation could drift on instances or following** → Construct the existing daemon node and share the existing fan-out/observation functions; test explicit IDs, ambiguity, cursor resumes, and metrics watches through the CLI seams.
- **Synthetic labels could leak endpoint details** → Use the fixed `daemon` label and test text and JSON output for absence of URLs and tokens.
- **Single-node failures could be hidden by fleet degradation rules** → Preserve established per-node outcome rendering and cover unreachable, unauthorised, missing-log, and unsupported-endpoint cases.
- **UDS could silently degrade to TCP** → Propagate the selected socket through `fleet.Client` and test both `unix:` forms plus the legacy flag, including unavailable-socket behaviour.
- **Output parity could break existing consumers** → Keep model raw JSON and top-level status tables distinct; treat any new machine-readable status format as a separate change.

## Migration Plan

No migration is required. Existing invocations retain their current behaviour; direct daemon access is opt-in through `--daemon`. Rollback is to remove the new flags and direct-target branches while leaving the shared fleet observation pipelines unchanged.
