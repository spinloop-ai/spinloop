# Spec Delta

## MODIFIED Requirements

### Requirement: Caller authentication

The gateway SHALL authenticate callers with one bearer token. The token MAY be
supplied by a file (`--api-token-file`), the command line (`--api-token`), the
environment (`SPINLOOP_GATEWAY_API_TOKEN`), or the `OPENAI_API_KEY` fallback
when `SPINLOOP_GATEWAY_API_TOKEN` is not set. Giving both token flags SHALL fail
naming the conflict. The foreground gateway SHALL also read these two variables
from the `.env` beside the fleet file after the process environment. The
daemon's `SPINLOOP_API_TOKEN` SHALL NOT be used as the gateway's token. Requests
without the correct token SHALL be rejected with `401`.

#### Scenario: A wrong token is rejected

- **WHEN** a request carries a missing or incorrect bearer token
- **THEN** the response is `401` and no node is contacted

#### Scenario: A tokenless non-loopback listen refuses to start

- **WHEN** the gateway would listen on a non-loopback address and no token is configured from any source
- **THEN** startup fails saying a token is required for non-loopback exposure, naming every way one can be supplied

#### Scenario: OPENAI_API_KEY is the fallback

- **WHEN** the gateway starts with `SPINLOOP_GATEWAY_API_TOKEN` unset and `OPENAI_API_KEY` set
- **THEN** the gateway uses `OPENAI_API_KEY` as its caller token

#### Scenario: The daemon token is not a gateway token

- **WHEN** only the daemon's `SPINLOOP_API_TOKEN` is set and the gateway would listen on a non-loopback address
- **THEN** startup refuses naming the gateway token sources
