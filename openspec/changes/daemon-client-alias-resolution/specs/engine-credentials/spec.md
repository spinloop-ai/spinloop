# Spec Delta

## ADDED Requirements

### Requirement: The daemon client extracts credentials without exposing them
When the daemon client derives a start request, it SHALL recognise literal engine credentials in preset and PARAM layers using the selected runner's canonical flag names, remove credential flags from serve arguments, and pass the key only in the start request's engine credential field. It SHALL NOT print or write the literal key or the daemon bearer token.

#### Scenario: A canonical credential alias is not forwarded
- **WHEN** a llama.cpp preset uses `hft` for an engine key
- **THEN** the key is extracted under the canonical credential name and no `hft`, `hf-token`, or key value remains in serve arguments or output

#### Scenario: An unsupported key-file runner fails closed
- **WHEN** a start supplies an engine key for a runner that cannot read a key from a file
- **THEN** the client refuses the start before any daemon request and reports the unsupported credential form without the key
