## Context

See proposal.md for why. The catalogue already holds hosted providers in two
styles: `openrouter`, `amazon-bedrock` and the Vertex providers rely on
opencode resolving its own built-in provider id and declare no `npm`; the
OpenAI-compatible engines name `@ai-sdk/openai-compatible` explicitly.
opencode also ships a built-in `mistral` provider id (from models.dev) backed
by `@ai-sdk/mistral`, which reads `MISTRAL_API_KEY`.

Verified against the live API on 2026-12-17 with `mistral-5-flash`:
`message.content` and `delta.content` are lists such as
`[{"type":"thinking","thinking":[{"type":"text","text":"..."}]},{"type":"text","text":"ok"}]`;
`reasoning_effort` accepts `low`, `high` and `max` but not `none`, so the
list shape cannot be switched off. `@ai-sdk/openai-compatible` 3.0.108 types
`content` as a string; `@ai-sdk/mistral` 4.0.103 has a `thinking` part schema.

## Goals / Non-Goals

**Goals:**

- A Spinloop or `harness add` naming `PROVIDER mistral` gives a working
  opencode config for Mistral 5 models, with no extra files.

**Non-Goals:**

- Teaching the strands wrapper to read list-of-parts content; strands is
  refused for `mistral` instead.
- Request-level settings such as `reasoning_effort`; the API's default
  (`high`) applies.
- A model list: the catalogue does not enumerate models.

## Decisions

- **Name `@ai-sdk/mistral` explicitly** rather than leave `npm` unset and rely
  on opencode's built-in `mistral` id. The provider block then carries its
  package whether or not the installed opencode's models.dev snapshot lists
  the selected model, and the catalogue entry states the one thing that makes
  it work. Leaving `npm` unset would follow the `openrouter` style but makes the
  fix depend on data outside spinloop.
- **Provider id `mistral`**, matching opencode's built-in id, so the block
  merges with opencode's own definition instead of adding a second Mistral
  provider to its model picker.
- **`MISTRAL_API_KEY`, required, no prefix check.** It is the variable
  Mistral's SDKs and opencode already read. Mistral keys have no documented
  stable prefix, so `apiKeyPrefix` is left unset rather than reject valid
  keys.
- **Static `baseURL` plus `MISTRAL_BASE_URL`.** `@ai-sdk/mistral` defaults to the
  same URL, but a static value keeps `spinloop harness show` and the strands
  wrapper explicit, and the variable allows Mistral's EU endpoint or a proxy.
- **No `pi` or `lucinate` block.** Both write an OpenAI Chat Completions
  client config; neither has a Mistral protocol to select. Reporting the
  provider as unsupported is the existing behaviour for a provider without
  the block.

- **`--standalone` on launch, not a key file.** opencode's `{env:}`
  references resolve in the process running its server. Writing resolved keys
  to a managed file was tried and works, but leaves every key in plain text at
  one predictable path, which credential-stealing malware looks for. Running
  the server in the launched process keeps keys in that process's memory.
  opencode 1 has no background service and no flag, so the launch reads
  `opencode --version` and adds the flag only for major version 2 or later.
  A forwarded `--standalone` or `--server` is respected.

- **A `strandsUnsupported` catalogue flag.** strands support is opt-out: the
  wrapper renders any provider without a required option as an OpenAI Chat
  Completions model. A streamed request to `mistral-5-flash` through
  `@strands-agents/sdk` 1.29.0's `OpenAIModel` (`api: 'chat'`) returned
  `[object Object]...` as text, because its chat adapter passes
  `delta.content` on as a string. Pi and lucinate are opt-in blocks, so
  leaving them out is enough there; strands needs the explicit flag.

## Risks / Trade-offs

- [A `spinloop code` session no longer shares opencode's background service]
  → it does not show in other opencode clients attached to that service. A
  harness applied with `harness apply` and then run as plain `opencode` still
  needs the key in the background service's environment.

- [`spinloop-lint` has its own provider list] → a Spinloop naming `mistral`
  fails lint until spinloop-lint adds it. Flagged for a follow-up there.
- [Older Mistral models return string content] → `@ai-sdk/mistral` handles
  both shapes, so the provider also serves non-reasoning Mistral models.
