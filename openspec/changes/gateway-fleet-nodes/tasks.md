# Tasks

## 1. `gateway show` lists the configured node names

- [ ] 1.1 Add `--api-token` to `gateway show` and resolve it the way the deploy does — the flag, else `SPINLOOP_API_TOKEN` — failing naming the fix when neither resolves. Verify: the show tests still pass, plus a new test asserting the refusal.
- [ ] 1.2 Add the `/v1/fleet` probe: a bounded authenticated GET against the Function URL, decoding the topology and returning the configured node names in file order. Verify: a stubbed probe returns the names; a failing probe fails naming the gateway.
- [ ] 1.3 Print the node list as an aligned `nodes:` line after the region line. Verify: the show output names the configured node names in file order.
- [ ] 1.4 Tests: the node-list output, the probe failure naming the gateway, the missing-token refusal. Verify: `go test ./cmd/spinloop -run TestGatewayShow` passes.
- [ ] 1.5 Update `docs/commands/gateway.md`: `gateway show` prints the node list. Verify: the doc describes the new output.

## 2. The dashboard gateway card reports the node count

- [ ] 2.1 Fold the topology read into the card's single gateway round: `/health` and `/v1/fleet` together, one busy flag, folded into one message. Verify: a stubbed round lands the count on the card; a failing topology leaves the count unavailable without closing the view.
- [ ] 2.2 Report the count on the card tile and in the details screen's status section, with a waiting line before the first poll lands. Verify: the board renders `nodes: N` and the details screen shows the same line.
- [ ] 2.3 Refresh the card at the cloud-node cadence (60s), not the board tick: a per-card next-read deadline spent at round start. Verify: a test asserts the card is not started before its deadline and is started once it is due.
- [ ] 2.4 Tests: the count on the tile and in the details screen, the probe failure, the cadence. Verify: `go test ./cmd/spinloop -run 'TestDashGateway'` passes.
- [ ] 2.5 Update `docs/commands/dashboard.md`: the card shows the node count, refreshed on the cloud-node cadence. Verify: the doc describes the new line and cadence.

## 3. Integration

- [ ] 3.1 `go test ./...` and `go vet ./...` pass, and `go test ./... -cover` keeps the total at or above 80%. Verify: both commands exit 0.
