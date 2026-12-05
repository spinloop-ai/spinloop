# Tasks

## 1. The address fallback in the work commands

- [x] 1.1 Add the `SPINLOOP_API_URL` fallback to `workTarget` in
  `cmd/spinloop/work.go`: the address resolves from `--url`, else the
  environment variable, and the no-address failure names both (`--url` first,
  the variable after). Verify with unit tests on `workTarget`: the environment
  supplies the address when the flag is absent, the flag wins when both are
  given, and the failure names both sources and returns no address.
- [x] 1.2 Cover the fallback end to end through the command layer in
  `cmd/spinloop`: a work subcommand run with no `--url` but `SPINLOOP_API_URL`
  set calls the API the variable names (bearer included), for both a
  one-shot command and `work board`'s target resolution. Verify the tests pass
  and that the existing no-address tests — updated to clear the variable with
  `t.Setenv` — still fail naming both sources and calling no API.
- [x] 1.3 Update the help text that words the address: the `work` group's
  long help and `work board`'s long help name `--url` else `SPINLOOP_API_URL`.
  Verify with `go run ./cmd/spinloop work --help` and
  `go run ./cmd/spinloop work board --help` reading the new wording.

## 2. Docs

- [x] 2.1 Document the variable in `docs/commands/work.md` — the intro that
  words `--url` and the command's environment table — and in
  `docs/commands/orchestrator.md` wherever it words how the work commands name
  the API. Verify the docs build (`scripts/docs-serve.sh` content or a plain
  read of the changed pages) and that no other page still says a work command
  fails naming only `--url`.

## 3. Integration check

- [x] 3.1 Run `gofmt -l ./cmd/spinloop`, `go vet ./...` and
  `go test ./... -cover` from the repo root: all clean, coverage still at or
  above 80%, and `openspec validate work-api-url-env` accepts the change.