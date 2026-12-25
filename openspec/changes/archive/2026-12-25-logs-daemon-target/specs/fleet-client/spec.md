# Spec Delta

## ADDED Requirements

### Requirement: An explicit daemon URL selects a direct observation target
`spinloop logs`, `spinloop status`, and `spinloop metrics` SHALL accept `--daemon <endpoint>` and read that control API directly without resolving a fleet file, node name, or cloud target. The explicit flag SHALL select direct mode; an ambient daemon URL or socket alone SHALL NOT change existing fleet-target behaviour.

#### Scenario: Direct daemon log read
- **WHEN** the operator runs `spinloop logs --daemon http://127.0.0.1:4242` in a directory with no fleet file
- **THEN** the daemon's engine log is read and printed

#### Scenario: Direct daemon status and metrics reads
- **WHEN** the operator runs `spinloop status --daemon <url>` or `spinloop metrics --daemon <url>`
- **THEN** the requested status or metrics are read from that daemon without a fleet file

#### Scenario: Ambient daemon URL does not select direct mode
- **WHEN** `SPINLOOP_DAEMON_URL` is set but `--daemon` is omitted
- **THEN** each command resolves its target as it did before this change

### Requirement: Direct daemon targets support Unix domain sockets
A direct `logs`, `status`, or `metrics` target SHALL accept the existing `unix:` endpoint forms and the explicit legacy `--daemon-socket` flag. The selected socket SHALL be used for every daemon request without a TCP fallback, with the same owner-only socket and bearer-token safeguards as the existing daemon clients.

#### Scenario: Direct observation over UDS
- **WHEN** the operator runs any of logs, status, or metrics with `--daemon unix:<path>` or `--daemon-socket <path>`
- **THEN** the daemon is reached through that Unix socket and the requested observation succeeds

#### Scenario: UDS does not fall back to TCP
- **WHEN** the selected Unix socket is unavailable
- **THEN** the command reports the socket failure and does not contact a TCP daemon

### Requirement: Direct and fleet targets cannot be ambiguous
An explicit `--daemon` SHALL NOT be combined with a positional node, `--node`, or `--fleet` where that command accepts one. Such a combination SHALL fail before any daemon request is made.

#### Scenario: Log target conflict
- **WHEN** the operator supplies `logs --daemon` together with `--node` or a positional node
- **THEN** the command reports the conflicting targets and contacts no daemon

#### Scenario: Status target conflict
- **WHEN** the operator supplies `status --daemon` together with `--node` or `--fleet`
- **THEN** the command reports the conflict and contacts no daemon

#### Scenario: Metrics target conflict
- **WHEN** the operator supplies `metrics --daemon` together with `--node` or `--fleet`
- **THEN** the command reports the conflict and contacts no daemon

### Requirement: Direct daemon authentication uses explicit credentials
A direct daemon read SHALL use the same URL validation and explicit bearer-token sources as the model commands: `--api-token-file` or `--token-env`, with loopback HTTP allowed tokenless and non-loopback access requiring HTTPS and an explicit token. Ambient `SPINLOOP_API_TOKEN` SHALL NOT be used as an implicit client fallback.

#### Scenario: Token file authenticates the read
- **WHEN** a direct daemon requires a bearer token and the operator supplies `--api-token-file`
- **THEN** the token is sent only in the Authorization header and the requested data is read

#### Scenario: Remote plain HTTP is refused
- **WHEN** a direct daemon URL uses non-loopback plain HTTP
- **THEN** the command fails before transport

#### Scenario: Ambient token is not a fallback
- **WHEN** an authenticated direct daemon is called with only ambient `SPINLOOP_API_TOKEN`
- **THEN** the command fails before sending a request

### Requirement: Direct daemon reads preserve instance selection
`--instance-id` SHALL select that daemon engine's status, metrics, or log through the instance-scoped endpoint. Without an ID, a daemon with one engine SHALL be read normally and a daemon with multiple engines SHALL return the existing ambiguity naming the available IDs rather than choosing or merging results.

#### Scenario: Explicit engine instance
- **WHEN** the operator supplies `--daemon <url> --instance-id engine-2` to logs, status, or metrics
- **THEN** only engine-2's requested data is returned

#### Scenario: Multiple instances require selection
- **WHEN** a direct daemon has two engine instances and no `--instance-id` is supplied
- **THEN** the read reports both available instance IDs and does not return an arbitrary engine's data

### Requirement: Direct daemon log options retain their daemon meaning
`--follow`, `--limit`, and `--format` SHALL behave as they do for a daemon node in a fleet, including cursor-based following without duplicate output. Cloud-only `--source`, `--since`, and `--instance` SHALL NOT narrow a direct daemon's single captured log.

#### Scenario: Following a direct daemon
- **WHEN** the operator follows a direct daemon and its engine appends output
- **THEN** only the appended output is printed on subsequent polls

#### Scenario: Cloud query flags do not narrow a daemon
- **WHEN** a direct daemon log read includes `--source boot --since 30m --instance i-0abc`
- **THEN** the daemon's captured engine log is read as it would be without those flags

### Requirement: Direct daemon metrics options retain their daemon meaning
`--watch` SHALL retain its existing refresh behaviour for a direct daemon. Cloud-only `--cost` SHALL NOT require or produce pricing for a daemon target.

#### Scenario: Watching a direct daemon
- **WHEN** the operator runs `metrics --daemon <url> --watch`
- **THEN** the direct daemon's metrics are refreshed using the existing watch behaviour

#### Scenario: Cost is not applicable to a daemon
- **WHEN** the operator runs `metrics --daemon <url> --cost`
- **THEN** metrics are read without a cloud price or a pricing error

### Requirement: Direct observation preserves command output contracts
Direct targeting SHALL NOT change each command's established output format. Top-level `status` SHALL retain its table, `model status` SHALL retain its raw JSON response, and logs SHALL retain their existing text and JSON rendering.

#### Scenario: Top-level status remains a table
- **WHEN** the operator runs `status --daemon <url> --instance-id engine-2`
- **THEN** the selected instance's status is rendered in the existing status table

#### Scenario: Model status remains raw JSON
- **WHEN** the operator runs `model status --instance-id engine-2`
- **THEN** the command returns the daemon's raw JSON response rather than the top-level status table

#### Scenario: Log JSON remains structured
- **WHEN** a direct daemon log read uses `--format json`
- **THEN** the output uses the existing per-node log envelope with a stable daemon label and no credentials
