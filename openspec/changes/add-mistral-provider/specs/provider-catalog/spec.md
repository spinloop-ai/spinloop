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

The `mistral` provider SHALL declare neither a `pi` nor a `lucinate` block,
and SHALL be marked unsupported by the strands harness. All three talk to
providers in the OpenAI Chat Completions format, whose string `content`
cannot carry the list of parts Mistral's reasoning models return, so each
SHALL report the provider as unsupported and write nothing.

#### Scenario: Mistral is not offered to the Pi harness

- **WHEN** the user targets the Pi harness with the `mistral` provider
- **THEN** the command reports the provider as unsupported by the Pi harness,
  and no Pi config is written

#### Scenario: Mistral is not offered to the lucinate harness

- **WHEN** the user targets the lucinate harness with the `mistral` provider
- **THEN** the command reports the provider as unsupported by the lucinate
  harness, and no lucinate config is written

#### Scenario: Mistral is not offered to the strands harness

- **WHEN** the user targets the strands harness with the `mistral` provider
- **THEN** the command reports the provider as unsupported by the strands
  harness, naming the unreadable reply content as the reason, and no strands
  wrapper is written

#### Scenario: The provider listing names opencode only

- **WHEN** the user runs `spinloop provider list mistral`
- **THEN** the listing names opencode as the only harness the provider
  supports

### Requirement: A provider MAY be marked unsupported by strands

A catalogue provider MAY declare `strandsUnsupported: true`. Such a provider
SHALL be reported as unsupported by the strands harness, with that reason,
even when it requires no option, and SHALL NOT be listed as a strands
provider.

#### Scenario: A marked provider is refused by strands

- **WHEN** a provider that declares `strandsUnsupported: true` is applied for
  the strands harness
- **THEN** the command fails, saying the provider's replies carry content the
  wrapper's model cannot read, and no wrapper is written
