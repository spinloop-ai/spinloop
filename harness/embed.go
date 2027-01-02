// Package harness embeds the production TypeScript scaffold.
//
// The Node project intentionally lives at the repository root. Go's go:embed
// patterns are relative to the Go source file and cannot traverse parent
// directories or follow symlinks, so this package provides an embedding
// boundary for internal/runtime without moving the source into the Go tree.
package harness

import "embed"

// Assets contains production scaffold files only. The src/__test__ fixtures
// are test-only and are deliberately not embedded into spinloop binaries.
//
//go:embed main.ts src/*.ts src/model/*.ts src/domain/*.ts src/application/*.ts src/infrastructure/http/*.ts package.json tsconfig.json gitignore README.md
var Assets embed.FS
