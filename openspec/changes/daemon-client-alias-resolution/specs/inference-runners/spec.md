# Spec Delta

## ADDED Requirements

### Requirement: Context fallback uses the runner's own flag
When a Spinloop does not state `CONTEXT`, deployment derivation SHALL read the context from the selected runner's own preset/PARAM vocabulary: vLLM `max-model-len`, MTPLX `context-window`, and llama.cpp `ctx-size`. It SHALL NOT apply another runner's key or render a duplicate flag.

#### Scenario: vLLM max-model-len is retained
- **WHEN** a vLLM preset contains `max-model-len = 32768` and no Spinloop `CONTEXT`
- **THEN** the deploy config carries context size 32768 and the start arguments carry `--max-model-len 32768` exactly once

#### Scenario: MTPLX context-window is retained
- **WHEN** a MTPLX preset contains `context-window = 16384` and no Spinloop `CONTEXT`
- **THEN** the deploy config carries context size 16384 and the start arguments carry `--context-window 16384` exactly once
