# Design

## Context

The daemon registers routes from `Routes()` and checks `docs/openapi.yaml` against them. Existing authentication and transport wrappers already cover TCP and UDS; ping must not call an engine or alias resolver.

## Goals / Non-Goals

**Goals:**
- Provide a cheap, read-only liveness response suitable for periodic clients.
- Keep ping subject to the same authentication and transport policy as the control API.

**Non-Goals:**
- No engine health check, alias resolution, metrics collection, or new listener.
- No unauthenticated remote health endpoint.

## Decisions

- **Add a small `PingResponse` and handler.** Return `200` with `{"status":"ok","version":"<daemon version>"}`; register `GET /v1/ping` in both the route list and handler map so existing drift tests enforce the contract. The version lets desktop clients perform compatibility checks without another request.
- **Reuse the existing middleware.** Ping goes through the same bearer authentication and transport wrappers as other control routes, and therefore works over permitted UDS without a separate security path. An unauthenticated ping was rejected because it could report connectivity without proving authorised access.
- **Update the published contract and tests together.** Add the path and schema to `docs/openapi.yaml`, with success, authentication, and read-only behaviour covered by daemon tests.

## Risks / Trade-offs

- **Ping could become an unauthenticated existence oracle** → keep it behind the existing authentication and transport checks.
- **Frequent polling could add load** → the handler performs no engine or alias work and returns a small fixed response.
- **Route or schema drift** → register through `Routes()` and update the OpenAPI contract in the same change; run the existing contract tests.

## Migration Plan

This is an additive API endpoint. Older clients can ignore it; rollback removes the route and its contract entries without changing existing endpoints.
