package harness

import (
	"errors"
	"io/fs"
	"testing"
)

func TestAssetsContainProductionFilesButNotTestFixtures(t *testing.T) {
	if _, err := Assets.ReadFile("src/main.ts"); err != nil {
		t.Fatalf("production asset is not embedded: %v", err)
	}
	if _, err := Assets.ReadFile("src/__test__/secret-version.test.ts"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("test fixture should not be embedded, got %v", err)
	}
}
