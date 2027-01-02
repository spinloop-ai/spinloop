package harness

import (
	"errors"
	"io/fs"
	"testing"
)

func TestAssetsContainProductionFilesButNotTestFixtures(t *testing.T) {
	for _, name := range []string{
		"main.ts", "src/main.ts",
		"src/domain/attempt.ts", "src/domain/active-attempts.ts", "src/domain/signals.ts",
		"src/application/ports.ts", "src/application/attempt-delivery.ts", "src/application/attempt-execution.ts",
		"src/infrastructure/http/invocation-schema.ts", "src/infrastructure/http/server.ts",
	} {
		if _, err := Assets.ReadFile(name); err != nil {
			t.Fatalf("production asset %s is not embedded: %v", name, err)
		}
	}
	if _, err := Assets.ReadFile("src/__test__/secret-version.test.ts"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("test fixture should not be embedded, got %v", err)
	}
}
