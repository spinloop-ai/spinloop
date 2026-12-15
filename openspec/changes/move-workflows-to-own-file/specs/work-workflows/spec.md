# Spec Delta

## RENAMED Requirements

- FROM: `### Requirement: Named workflows in factory.yaml`
- TO: `### Requirement: Named workflows in workflows.yaml`

## MODIFIED Requirements

### Requirement: Named workflows in workflows.yaml

Workflow definitions live in `workflows.yaml`: a map of workflow name to
an ordered list of steps, read at startup and held for the run. The
command reads `--workflows` where it names a file; otherwise it reads
`workflows.yaml` beside the factory.yaml the run loaded — beside the
items file where no factory.yaml was read. Where neither stands, the run
holds no definitions. Each step SHALL carry a `name` — unique within the
workflow, and safe as a file name — and its `instructions`, and MAY
carry `tags`. A file that does not parse, a step missing its name or
instructions, a duplicate or unsafe step name, or a malformed tag SHALL
fail the command before it works an item, naming the file, the workflow
and the fault.

#### Scenario: A workflow definition is read

- **WHEN** workflows.yaml carries a workflow of three ordered steps
- **THEN** the run holds that workflow, and an item naming it runs its
  three steps in the order the file declares

#### Scenario: A step with no instructions fails the command

- **WHEN** a workflow carries a step with a name and no instructions
- **THEN** the command fails before it works an item, naming the workflow
  and the step at fault

#### Scenario: A step named twice is refused

- **WHEN** a workflow names two steps with the same name
- **THEN** the command fails before it works an item, naming the workflow
  and the duplicated step name

#### Scenario: A step name that is not a file name is refused

- **WHEN** a workflow carries a step whose name holds a path separator
- **THEN** the command fails before it works an item, naming the workflow
  and the step name

#### Scenario: No workflows section changes nothing

- **WHEN** no workflows.yaml stands where the run looks
- **THEN** the run holds no workflow definitions, and items that name no
  workflow are worked exactly as they were

#### Scenario: A definition change takes effect on a restart

- **WHEN** workflows.yaml is edited while the run works
- **THEN** the run keeps the definitions it started with, until it is
  restarted

#### Scenario: --workflows names the definitions file

- **WHEN** the operator runs the factory with `--workflows` naming a file
  elsewhere
- **THEN** the run reads its definitions from that file, wherever the
  factory.yaml stands

## ADDED Requirements

### Requirement: A stale workflows section in factory.yaml is refused

A factory.yaml that carries a `workflows` section SHALL be refused
before the run works an item, naming `workflows.yaml` as the fix — a
definition on disk is never silently ignored. Other keys factory.yaml
does not know keep being tolerated as they were.

#### Scenario: A factory.yaml carrying a workflows section is refused

- **WHEN** factory.yaml still carries a `workflows` section while the run
  starts
- **THEN** the command fails before it works an item, naming factory.yaml
  and pointing the section at workflows.yaml
