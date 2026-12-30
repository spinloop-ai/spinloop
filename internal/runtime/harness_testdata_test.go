package runtime

import _ "embed"

//go:embed harness/src/__test__/support/node-loader.mjs
var nodeLoader string

//go:embed harness/src/__test__/support/secrets-manager-stub.js
var secretManagerStub string

//go:embed harness/src/__test__/support/s3-stub.js
var s3Stub string

//go:embed harness/src/__test__/security-lifecycle.test.ts
var securityLifecycleScript string

//go:embed harness/src/__test__/secret-version.test.ts
var secretVersionScript string
