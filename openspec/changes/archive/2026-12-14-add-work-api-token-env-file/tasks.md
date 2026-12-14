# Tasks: Read the work API's token from the project's .env

## 1. The chain

- [x] 1.1 `apiTokenFrom` takes a directory: after the environment comes
  up empty, the `.env` beside it fills the gap; an empty directory
  reads no file (the daemon's world).
- [x] 1.2 `LoadFactoryConfig` records the file it read (`Path`, never
  authored, never serialized), so the run knows which directory's
  `.env` is its own.
- [x] 1.3 The factory passes factory.yaml's directory (the items
  file's where none was read); the work commands pass the working
  directory, for both the token and `SPINLOOP_WORK_API_URL`.

## 2. Refusals name the new place

- [x] 2.1 The bind refusal names the `.env` beside factory.yaml.
- [x] 2.2 The work command's no-address failure names the `.env`;
  the command's long help says the same.

## 3. Tests

- [x] 3.1 `apiTokenFrom`: `.env` fills the gap, environment wins,
  flags beat both, no directory reads nothing, a missing `.env` is
  empty rather than a fault.
- [x] 3.2 `workTarget`: the working directory's `.env` feeds address
  and token; exported values and `--url` still win.
- [x] 3.3 Command level: factory.yaml in its own directory — the
  `.env` beside it gets a non-loopback bind past the refusal, and
  removing it refuses again.
- [x] 3.4 `LoadFactoryConfig` records the path; the absence test
  keeps the zero value honest.

## 4. Docs

- [x] 4.1 `docs/commands/factory.md`: the token's sources table and
  the API section.
- [x] 4.2 `docs/commands/work.md`: the address/token resolution, and
  the board's and the parent command's help.
