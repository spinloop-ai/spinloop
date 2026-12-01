# Tasks

## 1. Gateway card — model and rendering

- [x] 1.1 Add a gateway entry to the dashboard model (a parallel slice to the node entries, in file order after the nodes), resolved in `dashModelFor` from the fleet file's gateway section — verify with a unit test that a fleet file naming a gateway carries a card after the nodes and that a file naming none carries none
- [x] 1.2 Add the gateway card's health poll (a `GET /health` against the gateway's URL with the fleet file's gateway token), shown on the card as up or the failure reason — verify with a test against a fake gateway server that an answering gateway reads up, an unreachable one reads with its reason, and a wrong token reads as the reason
- [x] 1.3 Render the gateway card in the grid (address + reachability, same tile shape and selection treatment as the nodes) — verify with a render test that the card appears in the grid, is selectable, and shows the reachability facts
- [x] 1.4 Gate the actions and the key help for the gateway card (start/stop/keep/abort drive nothing, and the key help does not name them (the format, refresh and quit keys are board-level and keep working)) — verify with a test that pressing the keys on the card drives nothing and the footer omits the node keys
- [x] 1.5 Add the gateway card to the grid tests and the header (the count line counts the card, or names it alongside the nodes) — verify with the existing dashboard test suite passing

## 2. Gateway details screen

- [x] 2.1 Open the gateway's details screen on enter (replacing the grid, closing on escape, leaving the refresh running behind it) — verify with a test that enter opens the screen, escape closes it, and node refresh continues while it is open
- [x] 2.2 Render the details screen's status section (address + reachability, the same facts the card shows) — verify with a render test
- [x] 2.3 Probe the gateway stack for a log group (the same read `gateway show` performs: the stack + `GetGatewayFunctionInfo`), without making any AWS call until the details screen is opened — verify with a test that the probe runs on open, not on board open, and that a stack that is not deployed is reported as not cloud-deployed
- [x] 2.4 Stream the gateway's log lines for a cloud-deployed gateway, following new output on the same tick the node detail view uses, with pause/resume (f) and wrap toggle (w) shared with the node detail view — verify with a test that a fake log group's events appear and that pause stops new lines while resume fetches whatever was written in the meantime
- [x] 2.5 State the streaming limit for a non-cloud gateway (the details screen says log streaming is only available for cloud-deployed gateways, with the address and reachability still shown) — verify with a test
- [x] 2.6 Wire the log-follow state machine for the gateway (gen, busy, follow, offset, content, note) the way the node detail view does — verify with the existing detail-view test suite passing, with new tests for the gateway path

## 3. Cloud log reader for the gateway's log group

- [x] 3.1 Add a reader for the gateway's own log group (sibling to `FetchLogs` in internal/cloud), bounded by a tail cap, reusing the follow cursor discipline — verify with unit tests over a fake CloudWatch Logs API (tail, overlap re-read, missing group, failure)
- [x] 3.2 Wire the reader to the details screen's log chain — verify with a test that the chain polls the reader and folds events into the log pane

## 4. Tests and docs

- [x] 4.1 Update the dashboard tests for the gateway card (grid, selection, keys, detail screen, status, streaming) — verify with `go test ./...` and the dashboard test file at full coverage
- [x] 4.2 Update docs and the dashboard help text (the `spinloop dashboard` help names the gateway card and its details screen) — verify with the help text rendering and the docs check
