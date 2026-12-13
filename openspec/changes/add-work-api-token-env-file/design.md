# Design: Read the work API's token from the project's .env

## The directory is an argument, not a rule inside the resolver

`apiTokenFrom` gains a directory parameter rather than a discover-the-
project rule: the caller knows which file the run means — factory.yaml's
directory for the run, the working directory for a `work` command, no
directory for the daemon — and the resolver only opens `.env` beside the
one it is handed. The daemon passes empty and reads nothing: a service
has no project directory to mean, and the old "three sources because
these commands pick no token up from an adjacent `.env`" comment stays
true where it should.

## Which factory.yaml — the one that was read

`LoadFactoryConfig` records its resolved path on the config (`Path`,
`yaml:"-"`: never authored, never serialized, so nothing a host or a
container marshals changes shape). The `.env` the run reads is the one
beside the file the run actually loaded — where `--factory-config` points
elsewhere, the project's `.env` does not. Absent any factory.yaml the
items file's directory stands in, so the common layout (items, config,
`.env` in one project directory) works however the flags split it.

## Precedence stays the one rule

Exported value wins, `.env` fills a gap; flags beat both; two flags is a
conflict as ever. Nothing about a resolved token changes silently:
previously-strict setups resolve identically, and a `.env` can only ever
supply what nothing else named.
