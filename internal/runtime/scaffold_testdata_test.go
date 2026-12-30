package runtime

import _ "embed"

//go:embed testdata/node-loader.mjs
var nodeLoader string

//go:embed testdata/secrets-manager-stub.js
var secretManagerStub string

//go:embed testdata/s3-stub.js
var s3Stub string

//go:embed testdata/security-lifecycle.test.ts
var securityLifecycleScript string

//go:embed testdata/secret-version.test.ts
var secretVersionScript string
