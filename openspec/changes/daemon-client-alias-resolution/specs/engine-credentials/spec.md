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

### Requirement: Daemon-client credential forms are inspected
The daemon client SHALL inspect every selected preset/PARAM layer for `api-key`, `hf-token`, and `api-key-file`, including dashed spellings and file references later overridden by literals. It SHALL reject `api-key-file` regardless of runner before transport.

#### Scenario: A file reference cannot be overridden away
- **WHEN** a selected layer contains `api-key-file` and a later layer contains a literal credential
- **THEN** the client refuses the file reference rather than forwarding or ignoring it

### Requirement: Daemon-client credential values are recursively contained
Before transport, the daemon client SHALL recursively compare decoded request and response values against the daemon token and every known engine credential, including JSON-escaped and URL-encoded forms. The engine key SHALL be checked against the complete deploy config and derived argv, not only against the daemon token or a raw JSON substring.

#### Scenario: MODEL $ENGINE_KEY is refused
- **WHEN** the selected engine key is referenced by `MODEL $ENGINE_KEY` or duplicated literally in a deploy field or derived argument
- **THEN** no daemon request is sent and the diagnostic contains no key

#### Scenario: Escaped JSON cannot bypass containment
- **WHEN** a request or response contains an engine credential using JSON escapes
- **THEN** structured recursive comparison rejects it rather than relying on raw encoded-text containment

#### Scenario: Retained ServeArgs cannot hide URL credentials
- **WHEN** a retained argument contains `mmproj-url = //user:password@example.com/projector` or an encoded equivalent
- **THEN** URL-valued parameter validation rejects it before daemon persistence or transport
