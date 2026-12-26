# Tasks

## 1. Ping endpoint

- [x] 1.1 Add the read-only `GET /v1/ping` route, response model, and handler using existing authentication and transport middleware, including the daemon version, and verify daemon tests cover success, `401`, UDS, and no engine/alias side effects
- [x] 1.2 Add the ping path and response schema, including `version`, to `docs/openapi.yaml` and related API prose, and verify the daemon route/OpenAPI drift tests pass

## 2. Verification

- [x] 2.1 Run the daemon tests, full Go test suite, and `go vet ./...` and verify they pass

## Workflow follow-up

- Archive the approved change and sync the main `daemon-api` spec before merging.
- Coordinate deployment with the desktop daemon-connected-menu change so clients do not rely on a missing ping route.
