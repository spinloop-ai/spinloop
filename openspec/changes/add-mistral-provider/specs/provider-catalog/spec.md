## ADDED Requirements

### Requirement: Mistral hosted provider

The catalogue SHALL include a `mistral` provider for Mistral's hosted API at
`https://api.mistral.ai/v1`, overridable with `MISTRAL_BASE_URL`. Its opencode
block SHALL name the `@ai-sdk/mistral` package, whose client reads the list of
`thinking` and `text` parts Mistral's reasoning models return as message
content. Its key SHALL be read from `MISTRAL_API_KEY` and SHALL be required.

#### Scenario: Applying the provider with a key set

- **WHEN** a selection names `mistral` with model `mistral-5-flash` and
  `MISTRAL_API_KEY` set
- **THEN** the opencode provider block names `@ai-sdk/mistral`, carries
  `baseURL` `https://api.mistral.ai/v1` and an `apiKey` that references
  `MISTRAL_API_KEY` without writing the key, and the default model is
  `mistral/mistral-5-flash`

#### Scenario: Applying the provider without a key fails

- **WHEN** a selection names `mistral` with `MISTRAL_API_KEY` set nowhere
- **THEN** the command fails with an error naming `MISTRAL_API_KEY`, and no
  config is written

#### Scenario: The endpoint is overridden from the environment

- **WHEN** a selection names `mistral` with `MISTRAL_BASE_URL` set
- **THEN** the opencode provider block's `baseURL` is that value

### Requirement: Mistral is offered only to harnesses that read its replies

The `mistral` provider SHALL declare neither a `pi` nor a `lucinate` block.
Both harnesses talk to providers in the OpenAI Chat Completions format, whose
string `content` cannot carry the list of parts Mistral's reasoning models
return, so each SHALL report the provider as unsupported.

#### Scenario: Mistral is not offered to the Pi harness

- **WHEN** the user targets the Pi harness with the `mistral` provider
- **THEN** the command reports the provider as unsupported by the Pi harness,
  and no Pi config is written

#### Scenario: Mistral is not offered to the lucinate harness

- **WHEN** the user targets the lucinate harness with the `mistral` provider
- **THEN** the command reports the provider as unsupported by the lucinate
  harness, and no lucinate config is written
