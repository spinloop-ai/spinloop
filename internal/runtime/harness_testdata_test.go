package runtime

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
)

// harnessTestAsset reads test-only fixtures from the source tree. They are
// deliberately not part of the production harness embed or generated app.
func harnessTestAsset(t *testing.T, name string) string {
	t.Helper()
	_, file, _, ok := goruntime.Caller(0)
	if !ok {
		t.Fatal("locating the harness test fixture directory")
	}
	path := filepath.Join(filepath.Dir(file), "..", "..", "harness", filepath.FromSlash(name))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading harness test asset %s: %v", name, err)
	}
	return string(data)
}
