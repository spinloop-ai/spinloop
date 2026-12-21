# Spec Delta

## ADDED Requirements

### Requirement: Daemon-client diagnostics are sanitised
A daemon-client failure SHALL be a lowercase, actionable phrase without a usage dump and SHALL NOT include credential values, environment values, URL userinfo, deploy configs, or raw secret-bearing daemon error bodies. Machine-readable stdout SHALL remain empty on failure; any narration SHALL go to stderr without secret material.

#### Scenario: A credential-bearing URL fails without echoing it
- **WHEN** a daemon URL contains userinfo
- **THEN** stderr names the URL field and the required correction but does not contain the userinfo or password

#### Scenario: A daemon error is not forwarded verbatim
- **WHEN** a daemon error body contains a token or engine key
- **THEN** the CLI reports a generic request failure and does not print the body

#### Scenario: Flag parsing does not echo a credential
- **WHEN** a repeated `--instance-id` or another flag value contains a credential
- **THEN** the CLI returns a generic flag diagnostic without the supplied value and sends no request

#### Scenario: JSON escapes do not hide a response credential
- **WHEN** a successful daemon response contains a known credential using JSON escapes
- **THEN** structured decoded comparison rejects the response instead of printing it
