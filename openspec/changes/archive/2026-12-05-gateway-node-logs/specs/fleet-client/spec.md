# fleet-client — Delta

## ADDED Requirements

### Requirement: `--node gateway` reads the fleet's gateway logs

`spinloop logs --node gateway` SHALL read the fleet's gateway's own output —
the deployed gateway function's log group, read with the caller's own AWS
credentials: the same source the dashboard's gateway card streams. The fleet
SHALL resolve as it does for every other target, except that the name SHALL
NOT fall through to the control plane — `gateway` names the fleet's gateway
section, never a cloud node.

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

#### Scenario: The name never falls through to the plane

- **WHEN** the operator runs `spinloop logs --node gateway` with no fleet file
  in the working directory
- **THEN** the command fails naming the fleet file it looked for, and does not
  consult the control plane for a cloud node of that name

### Requirement: The gateway's log is read with the logs command's discipline

A one-shot read SHALL print the gateway's most recent output within the
`--since` window, up to `--limit` lines of it. `-f`/`--follow` SHALL keep
printing new output as it arrives, and `--format json` SHALL carry the same
facts in the machine-readable shape the command already uses. `--source` and
`--instance` SHALL NOT narrow the gateway's log: given them, it is read as it
would be without them. A single source is read, so the lines SHALL carry no
node prefix.

#### Scenario: The gateway's log can be followed

- **WHEN** the operator runs `spinloop logs --node gateway -f`
- **THEN** the backlog is printed, and new output keeps being printed as it
  arrives, until interrupted

#### Scenario: The flags that narrow nothing are ignored

- **WHEN** the operator runs `spinloop logs --node gateway --source boot
  --instance i-0abc`
- **THEN** the gateway's log is read as it would be without them, and the read
  does not fail for the flags
