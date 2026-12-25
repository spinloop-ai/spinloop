# Spec Delta

## MODIFIED Requirements

### Requirement: Daemon lists aliases with safe metadata

The daemon SHALL list aliases from its own registry through `GET /v1/aliases`, returning deterministic allow-listed metadata without reading a client's registry, source contents, credentials, serve arguments, or credential-bearing URLs. Every entry SHALL have `status: "ok"` or `"missing"`; failed entries SHALL contain only `alias` and `status`.

#### Scenario: List uses the daemon registry
- **WHEN** the client has a different alias registry or Spinloop files
- **THEN** only aliases registered on the daemon are returned

#### Scenario: Metadata does not disclose secrets
- **WHEN** an alias source contains an engine credential or credential-bearing URL
- **THEN** no metadata field, error, or log contains that credential or URL

#### Scenario: Resolution failure returns no partial list
- **WHEN** any registered alias cannot be resolved
- **THEN** the response is a complete list with that alias marked `status: "missing"` and no resolver details, while other aliases remain listed
