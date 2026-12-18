## Why

Mistral's hosted API can only be reached today through the generic
`openai-compatible` provider, which configures opencode with
`@ai-sdk/openai-compatible`. Mistral 5 models always reason, and their chat
responses carry `content` (and `delta.content` when streaming) as a list of
`thinking` and `text` parts rather than a string. `@ai-sdk/openai-compatible`
rejects that shape, so every request fails in opencode with
`Invalid openai-compatible/openai-compatible-chat stream event`.
`@ai-sdk/mistral` parses those parts, but no built-in provider selects it.

## What Changes

- Add a built-in `mistral` provider to the catalogue for Mistral's hosted API
  (`https://api.mistral.ai/v1`). Its opencode block uses the
  `@ai-sdk/mistral` package. Its key is read from `MISTRAL_API_KEY`, the
  variable Mistral's own SDKs and opencode's built-in Mistral provider read,
  and is required. `MISTRAL_BASE_URL` overrides the endpoint.
- The provider declares no `pi` and no `lucinate` block, and a new
  catalogue flag, `strandsUnsupported`, rules out strands. All three harnesses
  talk to providers in the OpenAI Chat Completions format, which cannot carry
  Mistral's list-of-parts content, so they report the provider as
  unsupported rather than write a config that fails on the first reply.
  Tested against the API with `@strands-agents/sdk` 1.29.0: its chat adapter
  returned `[object Object]` text.
- `spinloop code` (and `harness open`) runs opencode 2 with `--standalone`.
  opencode's shared background service substitutes the config's
  `{env:VAR}` key references in its own environment, which does not hold the
  keys spinloop passes to the process it launches, so a key from a `.env`
  never reached the provider (`Missing or unsupported credentials`). With a
  private server in the launched process, the reference resolves there, and
  no key is written to disk. This applies to every provider opencode is
  launched with.
- Docs list the new provider alongside the other hosted ones.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `provider-catalog`: the built-in catalogue gains a `mistral` provider for
  Mistral's hosted API, opencode-only, with a required `MISTRAL_API_KEY`.
- `code-command`: a launch of opencode 2 runs it with `--standalone`.

## Impact

- `internal/catalog/providers.yaml` — one new provider entry.
- `internal/harness` and the launch in `cmd/spinloop` — opencode's launch
  arguments. The factory's dispatch is unchanged: it already passes the
  gateway token to opencode as a file.
- `spinloop provider list`, tab completion of `--provider` and the
  `PROVIDER` line of a Spinloop accept `mistral` through the catalogue; no Go
  code enumerates providers.
- Docs: `docs/commands/provider.md` and the harness guide name the provider.
- `spinloop-lint` (a separate repository) keeps its own list of known
  providers and needs the same addition before a Spinloop naming `mistral`
  lints clean.
