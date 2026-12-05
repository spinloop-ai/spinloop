# Tasks

## 1. Implementation

- [x] 1.1 Add the optional `spinloop gateway deploy --fleet <path>` suggestion to the success signposts in `runCloudBootstrap` (`cmd/spinloop/cloud_bootstrap.go`), alongside the bake and deploy lines and marked optional, with the comment column aligned across the three lines. Verify: `go build ./...` and `go vet ./...` pass.
- [x] 1.2 Extend the bootstrap signpost test (`TestBootstrap_SignpostsTheBake` in `cmd/spinloop/cloud_bootstrap_test.go`) to assert the output names `spinloop gateway deploy` after the bake and deploy signposts, marked optional. Verify: `go test ./cmd/spinloop -run TestBootstrap_Signposts` passes.

## 2. Docs

- [x] 2.1 Check the user-facing docs for anything that enumerates what bootstrap signposts after success (`docs/commands/cloud.md`, `docs/guides/gateway.md`) and update the wording if it does, so the docs and the command agree. Verify: the docs mention the optional gateway suggestion where they describe bootstrap's next steps, or no change is needed because they do not enumerate them. (No change needed: no doc enumerates the post-bootstrap signposts; `docs/commands/cloud.md` already cross-references `spinloop gateway deploy` in its own section.)

## 3. Verification

- [x] 3.1 Run the full suite with coverage and format. Verify: `gofmt -l ./...` is empty and `go test ./... -cover` passes with total coverage >= 80%.
- [x] 3.2 Validate the OpenSpec change. Verify: `openspec validate bootstrap-suggests-gateway-deploy` passes.