# Spec Delta

## MODIFIED Requirements

### Requirement: Work happens in a mirrored copy of the workspace

Every step attempt, whether its agent or shell command, SHALL work a local
scratch directory mirrored — an exact copy — from the item's workspace store
at attempt start, and SHALL sync it back to the store exactly only where the
attempt ends successfully. A failed, stopped or interrupted attempt SHALL
leave the store untouched.

#### Scenario: The next step inherits the last step's files

- **WHEN** a step ends successfully having written a file, and the next
  step's attempt mirrors
- **THEN** the scratch holds that file

#### Scenario: A failed attempt's litter dies with its scratch

- **WHEN** a step's agent or shell command writes a file and then ends in error
- **THEN** the store holds no trace of that file

#### Scenario: A retry mirrors clean

- **WHEN** a failed step is retried
- **THEN** its scratch is a fresh mirror of the store — none of the
  failed attempt's partial work stands in it

#### Scenario: A deleted file stays deleted

- **WHEN** a step removes a file and ends successfully
- **THEN** the synced-back store holds no copy of it

#### Scenario: A successful shell step hands off its files

- **WHEN** a multiline `run` step creates a file and exits successfully
- **THEN** the next step's scratch holds that file after the shell attempt's
  workspace is synced back

#### Scenario: A stopped shell step does not commit partial work

- **WHEN** a shell step is aborted or interrupted after writing a file
- **THEN** the workspace store remains at the last clean step's contents
