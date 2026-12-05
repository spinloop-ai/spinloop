# fleet-client — Delta

## ADDED Requirements

### Requirement: `--node gateway` reads the fleet's gateway logs

`spinloop logs --node gateway` SHALL read the fleet's gateway's own output —
the same source the dashboard's gateway card streams: the deployed gateway
function's log group, read with the caller's own AWS credentials. The fleet
SHALL resolve as it does for every other target — the `--fleet` file, or the
working directory's `fleet.yaml` — except that the name SHALL NOT fall through
to the control plane: `gateway` names the fleet's gateway section, never a
cloud node. A fleet that names no `gateway` section SHALL fail naming the
missing section. A gateway that is not cloud-deployed SHALL fail saying the
gateway's logs are only streamable for a cloud-deployed one.

A one-shot read SHALL print the gateway's most recent output within the
`--since` window, up to `--limit` lines of it. `-f`/`--follow` SHALL keep
printing new output as it arrives. `--format json` SHALL carry the same facts
in the machine-readable shape the command already uses. `--source` and
`--instance` narrow a cloud node's logs and SHALL NOT narrow the gateway's;
given them, the gateway's log is read as it would be without them. Because a
single source is read, the lines SHALL carry no node prefix.

#### Scenario: The deployed gateway's log is read

- **WHEN** the operator runs `spinloop logs --node gateway --fleet ./fleet.yaml`,
  the file names a `gateway` section, and the gateway's stack is deployed
- **THEN** the gateway function's most recent output is printed — the events
  the dashboard's gateway card shows

#### Scenario: A foreground gateway says its log is not streamable

- **WHEN** the operator runs `spinloop logs --node gateway` and the gateway is
  not cloud-deployed
- **THEN** the read fails saying the gateway's logs are only streamable for a
  cloud-deployed gateway

#### Scenario: A fleet with no gateway section

- **WHEN** the operator runs `spinloop logs --node gateway` against a fleet
  file that names no `gateway` section
- **THEN** the command fails naming the missing section

#### Scenario: The gateway's log can be followed

- **WHEN** the operator runs `spinloop logs --node gateway -f`
- **THEN** the backlog is printed, and new output keeps being printed as it
  arrives, until interrupted

#### Scenario: The name never falls through to the plane

- **WHEN** the operator runs `spinloop logs --node gateway` with no fleet file
  in the working directory
- **THEN** the command fails naming the fleet file it looked for, and does not
  consult the control plane for a cloud node of that name
