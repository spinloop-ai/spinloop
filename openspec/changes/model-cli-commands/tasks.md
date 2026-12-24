# Tasks

## 1. Model command skeleton and deployment mapping

- [ ] 1.1 Register the `spinloop model` group with `serve` and `stop`, and verify help, daemon URL default/environment/flag precedence, and completion behaviour with focused command tests
- [ ] 1.2 Implement the Spinloop-style deployment-option adapter that produces an explicit `daemon.StartRequest` without reading Spinloop, alias, environment, preset, or fleet files, and verify request-shape and validation tests

## 2. Daemon client and model operations

- [ ] 2.1 Reuse or add the narrow daemon client for explicit start and stop, and verify authentication, redirect refusal, bounded responses, and credential non-disclosure with client tests
- [ ] 2.2 Implement `model serve` and `model stop`, including exact stop-target validation and machine-readable daemon results, and verify command tests against a test daemon
- [ ] 2.3 Add user documentation for the model commands and verify the documented command forms, URL defaults, environment override, and help output

## 3. Lifecycle and delivery verification

- [ ] 3.1 Add regression coverage proving top-level `serve` remains foreground and `up` retains fleet-first dispatch with a `serve` fallback, and verify the targeted lifecycle tests
- [ ] 3.2 Run the full Go test suite, vet, strict OpenSpec validation, formatting checks, and the cloud-identifier guard, and verify all pass with total coverage at least 80%

## Workflow follow-up

- Archive `model-cli-commands` after review and verification.
