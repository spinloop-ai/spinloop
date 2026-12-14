# Read the work API's token from the project's .env

## Why

The `.env` beside a run's config file is spinloop's standing gap-filler —
exported values win, the file fills what the environment does not — and
every other token in the CLI obeys it: the fleet file's gateway token, the
cloud verbs' credentials, the harness launch's key. The work list API's
token alone did not: `spinloop factory` refused a non-loopback bind with
`SPINLOOP_WORK_API_TOKEN` sitting in the `.env` beside its factory.yaml,
and `spinloop work …` could not pick the token (or the API's address) up
from the project directory either. The asymmetry is invisible until it
bites — the same `.env` that feeds the gateway token mid-run refuses to
feed the run's own API.

## What Changes

- `spinloop factory` resolves its work-list API token flag → file →
  environment → **the `.env` beside the factory.yaml it loaded** (the
  items file's directory where no factory.yaml was read).
- `spinloop work …` (and `work board`) resolve the API's address and
  token flag → environment → **the working directory's `.env`**; the
  no-address refusal now names the `.env` as the third place to set it.
- The bind refusal names the `.env` among its remedies.
- The daemon's control API is unchanged: it names no directory and so
  reads no `.env` — a service has no project directory to mean.

## Impact

- Affected specs: `fleet-factory` (the token's sources), `work-commands`
  (address and token resolution).
- Affected code: `apiTokenFrom` (an optional directory argument), the
  factory and work commands' call sites, `LoadFactoryConfig` (records
  the path it read), the bind refusal's text.
- No new flags or variables; strictly more permissive — an existing
  setup resolves exactly as before, and a `.env` can now only fill a
  gap an exported value left.
