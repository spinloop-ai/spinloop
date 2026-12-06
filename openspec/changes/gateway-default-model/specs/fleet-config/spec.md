# fleet-config — Delta

## ADDED Requirements

### Requirement: The gateway section MAY name a default model

A fleet file's `gateway` section MAY declare `defaultModel`, the model the
fleet's gateway answers a completion request with when the request names no
model. It belongs to the section for the reason `url` does: it describes how
this fleet's gateway serves, and both the gateway that holds the file and a
launch routed at the gateway read it from there. A section declaring no
`defaultModel` leaves the gateway's behaviour exactly as it is: a request
naming no model is refused. The declaration SHALL name a model the way the
gateway lists it — a served name or a model id — and holds no secret, so
nothing about the file's other disciplines changes.

#### Scenario: A section names a default model

- **WHEN** a fleet file declares a `gateway` section with a `url` and a
  `defaultModel`, and the file is read
- **THEN** the declared model is available to the gateway that serves the
  file, and to a launch routed at the gateway

#### Scenario: A section naming no default model changes nothing

- **WHEN** a fleet file declares a `gateway` section naming a `url` and no
  `defaultModel`
- **THEN** the file is valid, and a request naming no model is refused by the
  gateway as it is today