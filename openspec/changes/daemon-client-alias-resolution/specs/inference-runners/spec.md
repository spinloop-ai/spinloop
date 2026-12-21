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

### Requirement: Final model fallback uses the selected dialect
When a Spinloop does not state `MODEL` or a canonical PARAM model, deployment derivation SHALL use the selected engine's canonical model key. It SHALL NOT apply llama.cpp's short aliases to MTPLX or another runner's vocabulary.

#### Scenario: MTPLX m is not a model
- **WHEN** a MTPLX preset contains `m = org/not-a-model` and no canonical `model` or Spinloop `MODEL`
- **THEN** derivation reports that no model is available instead of deploying `org/not-a-model`

#### Scenario: vLLM uses hf-repo
- **WHEN** a vLLM preset supplies `hf-repo` without a Spinloop `MODEL`
- **THEN** the deploy config uses that repository as its model
